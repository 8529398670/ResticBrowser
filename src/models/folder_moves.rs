//! Folders that are moved to another place inside their repo: what was asked,
//! and how far each has come, so one goes on after a restart. All of it is in
//! `control.db`.

use std::collections::HashMap;

use serde::{ Deserialize , Serialize };

use super::imports::Import;
use super::merges::{ Merge , State };
use super::moves;
use crate::db::{ FOLDER_MOVES , IMPORTS , MERGES , Tx };
use crate::encryption;
use crate::errors::{ Result , conflict , not_found };
use crate::time::Time;

/// A snapshot that has the folder, and the one that takes its place.
#[derive( Debug , Clone , Default , PartialEq , Serialize , Deserialize )]
#[serde( default )]
pub struct Pair {
	pub old: String,
	/// Empty until it is made.
	pub new: String,
}

#[derive( Debug , Clone , Default , PartialEq , Serialize , Deserialize )]
#[serde( default )]
pub struct FolderMove {
	pub id: String,
	pub repo: String,
	/// The whole path of the folder, and the one it gets: `/Misc/Notes`.
	pub from: String,
	pub to: String,
	pub state: State,
	pub problem: String,
	pub snapshots: Vec<Pair>,
	/// Files that would get the same path, which is why it failed.
	pub clashes: Vec<String>,
	/// What refers to the old snapshots or the old place was changed.
	pub followed: bool,
	pub started_at: Option<Time>,
	pub ended_at: Option<Time>,
}

/// Every one, newest first.
pub fn list( tx: &Tx ) -> Result<Vec<FolderMove>> {
	let mut all = tx.list::<FolderMove>( FOLDER_MOVES )?;
	all.sort_by( |a , b| ( b.started_at , &b.id ).cmp( &( a.started_at , &a.id ) ) );
	Ok( all )
}

pub fn get( tx: &Tx , id: &str ) -> Result<FolderMove> {
	tx.get( FOLDER_MOVES , id )?.ok_or_else( || not_found( "no such move" ).into() )
}

pub fn save( tx: &Tx , one: &FolderMove ) -> Result<()> {
	tx.put( FOLDER_MOVES , &one.id , one )
}

pub fn add( tx: &Tx , one: FolderMove ) -> Result<FolderMove> {
	check_startable( tx , &one.repo )?;
	let one = FolderMove { id: encryption::random_token::<9>() , state: State::Running , started_at: Some( Time::now() ) , ..one };
	save( tx , &one )?;
	Ok( one )
}

/// Has a stopped or failed one go on.
pub fn go_on( tx: &Tx , id: &str ) -> Result<FolderMove> {
	let mut one = get( tx , id )?;
	if one.state.is_active() || one.state == State::Done {
		return Err( conflict( "the move is running or done" ).into() );
	}
	check_startable( tx , &one.repo )?;
	( one.state , one.problem , one.ended_at ) = ( State::Running , String::new() , None );
	one.clashes.clear();
	save( tx , &one )?;
	Ok( one )
}

pub fn remove( tx: &Tx , id: &str ) -> Result<()> {
	if get( tx , id )?.state.is_active() {
		return Err( conflict( "stop the move first" ).into() );
	}
	tx.delete( FOLDER_MOVES , id )?;
	Ok( () )
}

/// Whether a folder of this repo is being moved.
pub fn is_active( tx: &Tx , repo: &str ) -> Result<bool> {
	Ok( tx.find::<FolderMove>( FOLDER_MOVES , |one| one.state.is_active() && one.repo == repo )?.is_some() )
}

/// Refuses while something else that is not done needs the repo as it is.
fn check_startable( tx: &Tx , repo: &str ) -> Result<()> {
	moves::check_free( tx , repo )?;
	check_settled( tx , repo )?;
	match tx.find::<Import>( IMPORTS , |one| one.repo == repo && one.state.is_active() )? {
		Some( one ) => Err( conflict( format!( "the import {} into {repo} is not done: wait for it or stop it first" , one.name ) ).into() ),
		None => Ok( () ),
	}
}

/// Refuses while an import, merge or copy is half way: it goes on from snapshots
/// that are to be replaced.
pub fn check_settled( tx: &Tx , repo: &str ) -> Result<()> {
	if let Some( one ) = tx.find::<Import>( IMPORTS , |one| one.repo == repo && !one.held.is_empty() )? {
		return Err( conflict( format!( "the import {} into {repo} was cut off half way: finish or remove it first" , one.name ) ).into() );
	}
	let needs = |one: &Merge| one.state != State::Done && ( one.target == repo || one.parts.iter().any( |part| part.repo == repo ) );
	match tx.find::<Merge>( MERGES , needs )? {
		Some( one ) => Err( conflict( format!( "a {0} that is not done needs this repo: finish or remove the {0} first" , one.kind.name() ) ).into() ),
		None => Ok( () ),
	}
}

/// Has imports, merges and copies refer to the new snapshots, and imports into
/// the moved folder go to its new place. `place` answers the new path of one.
/// Answers false, with nothing changed, while an import runs.
pub fn follow( tx: &Tx , one: &mut FolderMove , place: &dyn Fn( &str ) -> String ) -> Result<bool> {
	let new: HashMap<&str , &str> = one.snapshots.iter().map( |pair| ( pair.old.as_str() , pair.new.as_str() ) ).collect();
	let change = |id: &mut String| {
		if let Some( new ) = new.get( id.as_str() ) {
			*id = ( *new ).to_string();
		}
	};
	let mut imports = tx.list::<Import>( IMPORTS )?;
	imports.retain( |import| import.repo == one.repo );
	if imports.iter().any( |import| import.state == State::Running ) {
		return Ok( false );
	}
	for mut import in imports {
		change( &mut import.snapshot );
		if !one.followed {
			import.put = place( &import.put );
		}
		tx.put( IMPORTS , &import.id , &import )?;
	}
	for mut merge in tx.list::<Merge>( MERGES )? {
		let before = merge.clone();
		if merge.target == one.repo {
			change( &mut merge.combined );
			merge.parts.iter_mut().flat_map( |part| &mut part.snapshots ).for_each( |copied| change( &mut copied.made ) );
		}
		let mut is_read = false;
		for part in merge.parts.iter_mut().filter( |part| part.repo == one.repo ) {
			is_read = true;
			part.snapshots.iter_mut().for_each( |copied| change( &mut copied.id ) );
		}
		if is_read {
			merge.known.iter_mut().for_each( &change );
		}
		if merge != before {
			tx.put( MERGES , &merge.id , &merge )?;
		}
	}
	one.followed = true;
	save( tx , one )?;
	Ok( true )
}

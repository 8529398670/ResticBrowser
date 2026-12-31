//! Repos on their way to another place: what was asked, and how far each has
//! come, so one goes on after a restart. All of it is in `control.db`.

use serde::{ Deserialize , Serialize };

use super::folder_moves;
use super::merges::State;
use crate::db::{ MOVES , Tx };
use crate::encryption;
use crate::errors::{ Result , conflict , not_found };
use crate::restic::places::Place;
use crate::time::Time;

#[derive( Debug , Clone , Copy , Default , PartialEq , Eq , Serialize , Deserialize )]
#[serde( rename_all = "lowercase" )]
pub enum Step {
	/// To the new place, and reading it back there.
	#[default]
	Copying,
	/// The repo is at its new place, and the old copy goes.
	Deleting,
	/// The move was given up, and the unfinished copy goes.
	Undoing,
}

#[derive( Debug , Clone , Default , PartialEq , Serialize , Deserialize )]
#[serde( default )]
pub struct Move {
	pub id: String,
	pub repo: String,
	pub state: State,
	pub problem: String,
	/// One that waits for a remote is not tried before.
	pub retry_at: Option<Time>,
	pub step: Step,
	pub keep_old: bool,
	pub from: Place,
	pub to: Place,
	/// Every file of the new copy up to this one was read back.
	pub checked: String,
	pub bytes: u64,
	/// The folder is about to be renamed, which leaves nothing at the old place.
	pub renaming: bool,
	/// Files are being deleted, so what is left of that copy is not whole.
	pub deleting: bool,
	/// What was not restic's in the deleted copy, and stays.
	pub left: u64,
	pub started_at: Option<Time>,
	pub ended_at: Option<Time>,
}

/// Every move, newest first.
pub fn list( tx: &Tx ) -> Result<Vec<Move>> {
	let mut all = tx.list::<Move>( MOVES )?;
	all.sort_by( |a , b| ( b.started_at , &b.id ).cmp( &( a.started_at , &a.id ) ) );
	Ok( all )
}

pub fn get( tx: &Tx , id: &str ) -> Result<Move> {
	tx.get( MOVES , id )?.ok_or_else( || not_found( "no such move" ).into() )
}

pub fn add( tx: &Tx , one: Move ) -> Result<Move> {
	check_free( tx , &one.repo )?;
	let one = Move {
		id: encryption::random_token::<9>(),
		state: State::Running,
		started_at: Some( Time::now() ),
		..one
	};
	save( tx , &one )?;
	Ok( one )
}

pub fn save( tx: &Tx , one: &Move ) -> Result<()> {
	tx.put( MOVES , &one.id , one )
}

pub fn remove( tx: &Tx , id: &str ) -> Result<()> {
	tx.delete( MOVES , id )?;
	Ok( () )
}

/// Refuses while a move of this repo is not done.
pub fn check_free( tx: &Tx , repo: &str ) -> Result<()> {
	if folder_moves::is_active( tx , repo )? {
		return Err( conflict( format!( "a folder of {repo} is being moved: wait for it or stop it first" ) ).into() );
	}
	match tx.find::<Move>( MOVES , |one| one.state != State::Done && one.repo == repo )? {
		Some( _ ) => {
			let message = format!( "a move of {repo} is not done: finish it or remove it from the list first" );
			Err( conflict( message ).into() )
		}
		None => Ok( () ),
	}
}

/// Refuses while a move to or from this remote is not done.
pub fn check_remote_free( tx: &Tx , remote: &str ) -> Result<()> {
	match tx.find::<Move>( MOVES , |one| one.state != State::Done && [ &one.from , &one.to ].iter().any( |place| place.remote == remote ) )? {
		Some( one ) => Err( conflict( format!( "a move of {} uses {remote}: finish it or remove it from the list first" , one.repo ) ).into() ),
		None => Ok( () ),
	}
}

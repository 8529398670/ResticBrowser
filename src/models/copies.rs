//! Copies of repos that are kept somewhere else, made once or brought up to
//! date every day: where each is, and how far it is. All of it is in
//! `control.db`.

use serde::{ Deserialize , Serialize };

use super::imports;
use super::merges::State;
use crate::db::{ COPIES , Tx };
use crate::encryption;
use crate::errors::{ Result , conflict , not_found };
use crate::restic::places::Place;
use crate::time::Time;

pub const MOST: usize = 100;

#[derive( Debug , Clone , Default , PartialEq , Serialize , Deserialize )]
#[serde( default )]
pub struct Copy {
	pub id: String,
	pub repo: String,
	pub to: Place,
	/// `HH:MM` for every day, by the clock of `zone`.
	pub at: Option<String>,
	pub zone: String,
	pub paused: bool,
	pub state: State,
	pub problem: String,
	/// One that waits is not tried before.
	pub retry_at: Option<Time>,
	/// All of it was there once, and was read back. From then on only new files
	/// are read back.
	pub is_whole: bool,
	/// Until then, every file up to this one was.
	pub checked: String,
	/// How large the repo was at the last look.
	pub bytes: u64,
	/// What the last run sent.
	pub sent_files: u64,
	pub sent_bytes: u64,
	pub created_at: Option<Time>,
	pub started_at: Option<Time>,
	pub ended_at: Option<Time>,
	/// The copy has all the repo had then.
	pub last_success: Option<Time>,
}

impl Copy {
	/// A new run.
	pub fn begin( &mut self ) {
		( self.state , self.problem , self.retry_at ) = ( State::Running , String::new() , None );
		( self.sent_files , self.sent_bytes ) = ( 0 , 0 );
		( self.started_at , self.ended_at ) = ( Some( Time::now() ) , None );
	}

	/// When it runs next by itself.
	pub fn next( &self ) -> Option<Time> {
		if self.paused {
			return None;
		}
		imports::next_day( self.at.as_deref()? , &self.zone , self.started_at.or( self.created_at )? )
	}

	/// It is to be run now.
	pub fn is_due( &self ) -> bool {
		if self.state.is_active() {
			return self.retry_at.is_none_or( Time::is_past );
		}
		self.next().is_some_and( Time::is_past )
	}
}

/// Every copy, in the order they were added.
pub fn list( tx: &Tx ) -> Result<Vec<Copy>> {
	let mut all = tx.list::<Copy>( COPIES )?;
	all.sort_by( |a , b| ( a.created_at , &a.id ).cmp( &( b.created_at , &b.id ) ) );
	Ok( all )
}

pub fn get( tx: &Tx , id: &str ) -> Result<Copy> {
	tx.get( COPIES , id )?.ok_or_else( || not_found( "no such copy" ).into() )
}

pub fn add( tx: &Tx , one: Copy ) -> Result<Copy> {
	let all = tx.list::<Copy>( COPIES )?;
	if all.len() >= MOST {
		return Err( conflict( format!( "at most {MOST} copies can be added" ) ).into() );
	}
	if all.iter().any( |other| other.to.is( &one.to ) ) {
		return Err( conflict( "there is a copy in that folder already" ).field( "folder" ).into() );
	}
	let mut one = Copy { id: encryption::random_token::<9>() , created_at: Some( Time::now() ) , ..one };
	one.begin();
	tx.put( COPIES , &one.id , &one )?;
	Ok( one )
}

/// Changes one as it is in the database, so what a run and the owner write at
/// the same time does not undo each other.
pub fn change( tx: &Tx , id: &str , change: impl FnOnce( &mut Copy ) -> Result<()> ) -> Result<Copy> {
	let mut one = get( tx , id )?;
	change( &mut one )?;
	tx.put( COPIES , id , &one )?;
	Ok( one )
}

pub fn remove( tx: &Tx , id: &str ) -> Result<Copy> {
	let one = get( tx , id )?;
	if one.state.is_active() {
		return Err( conflict( "stop the copy first" ).into() );
	}
	tx.delete( COPIES , id )?;
	Ok( one )
}

/// Forgets the copies of a repo that is removed from this app. Their files stay.
pub fn forget_repo( tx: &Tx , repo: &str ) -> Result<()> {
	for one in list( tx )?.into_iter().filter( |one| one.repo == repo ) {
		remove( tx , &one.id )?;
	}
	Ok( () )
}

/// Refuses while there is a copy on this remote.
pub fn check_remote_free( tx: &Tx , remote: &str ) -> Result<()> {
	match tx.find::<Copy>( COPIES , |one| one.to.remote == remote )? {
		Some( one ) => Err( conflict( format!( "a copy of {} is on {remote}: remove it first" , one.repo ) ).into() ),
		None => Ok( () ),
	}
}

//! Folders that are imported into a repo, once or every day: from where, and
//! how far the last run of each came. All of it is in `control.db`.

use jiff::civil::Time as Clock;
use jiff::tz::TimeZone;
use serde::{ Deserialize , Serialize };
use std::collections::BTreeMap;

use super::merges::{ Damaged , State };
use crate::db::{ IMPORT_SIZES , IMPORTS , Tx };
use crate::encryption;
use crate::errors::{ Result , conflict , not_found };
use crate::restic::places::Place;
use crate::time::Time;

pub const MOST: usize = 100;

#[derive( Debug , Clone , Default , PartialEq , Serialize , Deserialize )]
#[serde( default )]
pub struct Import {
	pub id: String,
	pub name: String,
	/// The remote it reads. Empty for a folder on a drive in a slot.
	pub remote: String,
	/// The folder on the remote.
	pub folder: String,
	/// The folder on a drive.
	pub place: Place,
	pub repo: String,
	/// The folder the files get in the repo, such as `/gdrive/Photos`.
	pub put: String,
	pub excludes: Vec<String>,
	/// The groups of the usual junk it leaves out (restic/junk.rs).
	pub skip: Vec<String>,
	/// Of files with the same name in one folder, all but one get a new name in
	/// the repo. Otherwise they are left out.
	pub rename: bool,
	/// `HH:MM` for every day, by the clock of `zone`.
	pub at: Option<String>,
	pub zone: String,
	pub paused: bool,
	pub state: State,
	pub problem: String,
	/// One that waits is not tried before.
	pub retry_at: Option<Time>,
	/// The last step's snapshot, which is not in the repo.
	pub held: String,
	/// What this run read, and what of it the repo did not have yet.
	pub files: u64,
	pub bytes: u64,
	pub written: u64,
	/// Some of the files this run could not read, and how many there were.
	pub skipped: Vec<Damaged>,
	pub skipped_count: u64,
	/// How many got a new name in this run.
	pub renamed: u64,
	/// The newest snapshot it made.
	pub snapshot: String,
	/// The last run found nothing that the snapshot before did not have.
	pub unchanged: bool,
	pub created_at: Option<Time>,
	pub started_at: Option<Time>,
	pub ended_at: Option<Time>,
	pub last_success: Option<Time>,
}

impl Import {
	/// A new run, from the beginning.
	pub fn begin( &mut self ) {
		( self.state , self.problem , self.retry_at ) = ( State::Running , String::new() , None );
		( self.files , self.bytes , self.written , self.skipped_count ) = ( 0 , 0 , 0 , 0 );
		( self.skipped , self.renamed , self.unchanged ) = ( Vec::new() , 0 , false );
		( self.started_at , self.ended_at ) = ( Some( Time::now() ) , None );
	}

	/// When it runs next by itself.
	pub fn next( &self ) -> Option<Time> {
		if self.paused {
			return None;
		}
		next_day( self.at.as_deref()? , &self.zone , self.started_at.or( self.created_at )? )
	}

	/// It is to be run now.
	pub fn is_due( &self ) -> bool {
		if self.state.is_active() {
			return self.retry_at.is_none_or( Time::is_past );
		}
		self.next().is_some_and( Time::is_past )
	}
}

/// The first `HH:MM` after `last`, by the clock of `zone`.
pub(super) fn next_day( at: &str , zone: &str , last: Time ) -> Option<Time> {
	let ( hour , minute ) = wire::clock( at )?;
	let zone = TimeZone::get( zone ).unwrap_or( TimeZone::UTC );
	let last = last.timestamp().to_zoned_datetime( zone.clone() );
	let clock = Clock::new( hour , minute , 0 , 0 ).ok()?;
	let tomorrow = last.date().tomorrow().ok()?;
	[ last.date() , tomorrow ].into_iter().find_map( |day| {
		let at = day.to_datetime( clock ).to_zoned_datetime( zone.clone() ).ok()?;
		( at > last ).then( || Time::from_unix( at.timestamp().as_second() ) )
	})
}

/// Every import, in the order they were added.
pub fn list( tx: &Tx ) -> Result<Vec<Import>> {
	let mut all = tx.list::<Import>( IMPORTS )?;
	all.sort_by( |a , b| ( a.created_at , &a.id ).cmp( &( b.created_at , &b.id ) ) );
	Ok( all )
}

pub fn get( tx: &Tx , id: &str ) -> Result<Import> {
	tx.get( IMPORTS , id )?.ok_or_else( || not_found( "no such import" ).into() )
}

pub fn add( tx: &Tx , one: Import ) -> Result<Import> {
	if tx.list::<Import>( IMPORTS )?.len() >= MOST {
		return Err( conflict( format!( "at most {MOST} imports can be added" ) ).into() );
	}
	let mut one = Import { id: encryption::random_token::<9>() , created_at: Some( Time::now() ) , ..one };
	one.begin();
	tx.put( IMPORTS , &one.id , &one )?;
	Ok( one )
}

/// Changes one as it is in the database, so what a run and the owner write at
/// the same time does not undo each other.
pub fn change( tx: &Tx , id: &str , change: impl FnOnce( &mut Import ) -> Result<()> ) -> Result<Import> {
	let mut one = get( tx , id )?;
	change( &mut one )?;
	tx.put( IMPORTS , id , &one )?;
	Ok( one )
}

pub fn remove( tx: &Tx , id: &str ) -> Result<()> {
	if get( tx , id )?.state.is_active() {
		return Err( conflict( "stop the import first" ).into() );
	}
	tx.delete( IMPORT_SIZES , id )?;
	tx.delete( IMPORTS , id )?;
	Ok( () )
}

/// Files whose remote does not say how large they are, such as Google Docs: the
/// date each had when it was read, and its size then. Without it nothing would
/// tell that such a file did not change.
pub type Sizes = BTreeMap<String , ( i64 , u64 )>;

pub fn sizes( tx: &Tx , id: &str ) -> Result<Sizes> {
	Ok( tx.get( IMPORT_SIZES , id )?.unwrap_or_default() )
}

pub fn save_sizes( tx: &Tx , id: &str , sizes: &Sizes ) -> Result<()> {
	tx.put( IMPORT_SIZES , id , sizes )
}

/// Refuses while an import goes into this repo.
pub fn check_free( tx: &Tx , repo: &str ) -> Result<()> {
	match tx.find::<Import>( IMPORTS , |one| one.repo == repo )? {
		Some( one ) => Err( conflict( format!( "the import {} goes into {repo}: remove it first" , one.name ) ).into() ),
		None => Ok( () ),
	}
}

/// Refuses while an import reads this remote.
pub fn check_remote_free( tx: &Tx , remote: &str ) -> Result<()> {
	match tx.find::<Import>( IMPORTS , |one| one.remote == remote )? {
		Some( one ) => Err( conflict( format!( "the import {} reads {remote}: remove it first" , one.name ) ).into() ),
		None => Ok( () ),
	}
}

#[cfg( test )]
mod tests {
	use super::*;

	fn at( text: &str ) -> Option<Time> {
		Time::parse( text )
	}

	#[test]
	fn a_daily_one_is_due_by_the_clock_of_its_zone() {
		let mut one = Import {
			at: Some( "03:00".into() ) , zone: "America/New_York".into() , state: State::Done,
			started_at: at( "2026-07-01T06:00:00Z" ) , ..Import::default()
		};
		// 02:00 there, so it is due that night, an hour later.
		assert_eq!( one.next() , at( "2026-07-01T07:00:00Z" ) );
		one.started_at = one.next();
		assert_eq!( one.next() , at( "2026-07-02T07:00:00Z" ) );
		assert!( one.is_due() );
		one.paused = true;
		assert!( !one.is_due() );
		// An hour that the clocks skip.
		one.paused = false;
		( one.at , one.started_at ) = ( Some( "02:30".into() ) , at( "2026-03-08T05:00:00Z" ) );
		assert_eq!( one.next() , at( "2026-03-08T07:30:00Z" ) );
		one.at = None;
		assert!( !one.is_due() );
	}

	#[test]
	fn one_that_waits_is_not_tried_at_once() {
		let mut one = Import { state: State::Waiting , retry_at: Some( Time::now().plus_minutes( 5 ) ) , ..Import::default() };
		assert!( !one.is_due() );
		one.retry_at = None;
		assert!( one.is_due() );
	}
}

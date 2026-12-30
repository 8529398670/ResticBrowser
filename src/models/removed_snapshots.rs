//! Snapshots that were taken off a repo's list. Their files are still in the
//! repo until somebody prunes it, so with what is kept here each can be put
//! back. All of it is in `control.db`.

use serde::{ Deserialize , Serialize };

use crate::db::{ REMOVED_SNAPSHOTS , Tx };
use crate::encryption;
use crate::errors::{ Result , not_found };
use crate::time::Time;

#[derive( Debug , Clone , Default , PartialEq , Serialize , Deserialize )]
#[serde( default )]
pub struct RemovedSnapshot {
	pub id: String,
	/// Of the repo it was in, whatever that is called now.
	pub fingerprint: String,
	pub snapshot: String,
	/// The snapshot's file as the repo had it, in hex.
	pub content: String,
	/// The top of its folders, to see whether they are still there.
	pub tree: String,
	/// Milliseconds since 1970.
	pub time: i64,
	pub host: String,
	pub paths: Vec<String>,
	pub tags: Vec<String>,
	pub removed_at: Option<Time>,
}

/// Every one, the last removed first.
pub fn list( tx: &Tx ) -> Result<Vec<RemovedSnapshot>> {
	let mut all = tx.list::<RemovedSnapshot>( REMOVED_SNAPSHOTS )?;
	all.sort_by( |a , b| ( b.removed_at , &b.id ).cmp( &( a.removed_at , &a.id ) ) );
	Ok( all )
}

pub fn get( tx: &Tx , id: &str ) -> Result<RemovedSnapshot> {
	tx.get( REMOVED_SNAPSHOTS , id )?.ok_or_else( || not_found( "no such removed snapshot" ).into() )
}

/// Keeps one, in place of an older record of the same snapshot.
pub fn add( tx: &Tx , one: RemovedSnapshot ) -> Result<RemovedSnapshot> {
	for old in list( tx )?.iter().filter( |old| old.fingerprint == one.fingerprint && old.snapshot == one.snapshot ) {
		remove( tx , &old.id )?;
	}
	let one = RemovedSnapshot { id: encryption::random_token::<9>() , removed_at: Some( Time::now() ) , ..one };
	tx.put( REMOVED_SNAPSHOTS , &one.id , &one )?;
	Ok( one )
}

pub fn remove( tx: &Tx , id: &str ) -> Result<()> {
	tx.delete( REMOVED_SNAPSHOTS , id )?;
	Ok( () )
}

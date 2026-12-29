//! The remotes the owner added in the app, each as a section of an rclone
//! config. The ones in the server's own rclone config are not here.

use serde::{ Deserialize , Serialize };

use crate::db::{ REMOTES , SealedField , Tx };
use crate::errors::{ Result , conflict , not_found };
use crate::time::Time;

const PURPOSE: &str = "remotes";
pub const MOST: usize = 50;

/// The field rotation re-seals (DATA-29).
pub const SEALED_FIELD: SealedField = SealedField { bucket: REMOTES , field: "section" , purpose: PURPOSE };

#[derive( Clone , Default , Serialize , Deserialize )]
#[serde( default )]
pub struct SavedRemote {
	pub name: String,
	/// The section of the config, with its secrets. Sealed.
	pub section: String,
	/// The folder on it that everything is below. Empty is all of it.
	pub root: String,
	pub created_at: Option<Time>,
}

fn key( name: &str ) -> String {
	name.to_lowercase()
}

/// Every remote with its section, opened, in the order they were added.
pub fn list( tx: &Tx ) -> Result<Vec<SavedRemote>> {
	let seal = tx.key( PURPOSE );
	let mut all = Vec::new();
	for one in tx.list::<SavedRemote>( REMOTES )? {
		all.push( SavedRemote { section: seal.open_text( &one.section )? , ..one } );
	}
	all.sort_by( |a , b| ( a.created_at , &a.name ).cmp( &( b.created_at , &b.name ) ) );
	Ok( all )
}

/// Adds one, or changes the one of this name when `is_new` is not set.
pub fn save( tx: &Tx , name: &str , section: &str , root: &str , is_new: bool ) -> Result<()> {
	let known = tx.get::<SavedRemote>( REMOTES , key( name ) )?;
	if is_new && known.is_some() {
		return Err( conflict( "there is a remote of this name already" ).field( "name" ).into() );
	}
	if is_new && tx.list::<SavedRemote>( REMOTES )?.len() >= MOST {
		return Err( conflict( format!( "at most {MOST} remotes can be added" ) ).into() );
	}
	if !is_new && known.is_none() {
		return Err( not_found( "no such remote" ).into() );
	}
	let created_at = known.and_then( |one| one.created_at ).or_else( || Some( Time::now() ) );
	let section = tx.key( PURPOSE ).seal_text( section );
	tx.put( REMOTES , key( name ) , &SavedRemote { name: name.to_string() , section , root: root.to_string() , created_at } )
}

pub fn remove( tx: &Tx , name: &str ) -> Result<()> {
	if tx.get::<SavedRemote>( REMOTES , key( name ) )?.is_none() {
		return Err( not_found( "no such remote" ).into() );
	}
	tx.delete( REMOTES , key( name ) )?;
	Ok( () )
}

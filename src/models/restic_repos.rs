//! The restic repos the owner added on the Repos screen. The ones listed in
//! `config.yaml` are not here.

use serde::{ Deserialize , Serialize };

use crate::db::{ RESTIC_REPOS , SealedField , Tx };
use crate::errors::{ Result , conflict , not_found };
use crate::restic::places::{ Drive , Place };
use crate::time::Time;

const PURPOSE: &str = "restic-repos";

/// The field rotation re-seals (DATA-29).
pub const SEALED_FIELD: SealedField =
	SealedField { bucket: RESTIC_REPOS , field: "password" , purpose: PURPOSE };

#[derive( Clone , Default , Serialize , Deserialize )]
#[serde( default )]
pub struct SavedRepo {
	pub name: String,
	/// The remote it is on. Empty for a drive in a slot.
	pub remote: String,
	/// Where it was last, below the slots folder: `1/backups/photos`. On a
	/// remote, the folder there.
	pub path: String,
	/// The hash of the repo's config file, which no other repo shares.
	pub fingerprint: String,
	pub view: String,
	pub missing_files: String,
	/// Sealed.
	pub password: String,
	/// Linked computers may add snapshots to it.
	pub accepts_backups: bool,
	/// The drive it was on last, to say which one is missing.
	pub drive: Drive,
	/// Copies that moves left behind. They have its fingerprint and are not it.
	pub kept: Vec<Place>,
	pub created_at: Option<Time>,
}

/// Names that differ only in case are one name, as for the entries of
/// `config.yaml`.
fn key( name: &str ) -> String {
	name.to_lowercase()
}

/// Every saved repo with its password, in the order they were added.
pub fn list( tx: &Tx ) -> Result<Vec<( SavedRepo , String )>> {
	let seal = tx.key( PURPOSE );
	let mut all = Vec::new();
	for repo in tx.list::<SavedRepo>( RESTIC_REPOS )? {
		let password = seal.open_text( &repo.password )?;
		all.push( ( repo , password ) );
	}
	all.sort_by( |( a , _ ) , ( b , _ )| ( a.created_at , &a.name ).cmp( &( b.created_at , &b.name ) ) );
	Ok( all )
}

pub fn save( tx: &Tx , repo: SavedRepo , password: &str ) -> Result<()> {
	let sealed = tx.key( PURPOSE ).seal_text( password );
	tx.put( RESTIC_REPOS , key( &repo.name ) , &SavedRepo { password: sealed , ..repo } )
}

pub fn set_password( tx: &Tx , name: &str , password: &str ) -> Result<()> {
	let sealed = tx.key( PURPOSE ).seal_text( password );
	let changed = tx.update::<SavedRepo>( RESTIC_REPOS , key( name ) , |repo| {
		repo.password = sealed;
		Ok( () )
	})?;
	changed.map( |_| () ).ok_or_else( || not_found( "no such repo" ).into() )
}

pub fn set_accepts_backups( tx: &Tx , name: &str , accepts: bool ) -> Result<()> {
	let changed = tx.update::<SavedRepo>( RESTIC_REPOS , key( name ) , |repo| {
		repo.accepts_backups = accepts;
		Ok( () )
	})?;
	changed.map( |_| () ).ok_or_else( || not_found( "no such repo" ).into() )
}

pub fn set_place( tx: &Tx , name: &str , place: &Place ) -> Result<()> {
	tx.update::<SavedRepo>( RESTIC_REPOS , key( name ) , |repo| {
		repo.remote.clone_from( &place.remote );
		repo.path.clone_from( &place.path );
		repo.drive = place.drive.clone();
		Ok( () )
	})?;
	Ok( () )
}

/// Changes the copies that are known not to be the repo.
pub fn change_kept( tx: &Tx , name: &str , change: impl FnOnce( &mut Vec<Place> ) ) -> Result<()> {
	tx.update::<SavedRepo>( RESTIC_REPOS , key( name ) , |repo| {
		change( &mut repo.kept );
		Ok( () )
	})?;
	Ok( () )
}

/// Refuses while a repo, or a copy a move left, is on this remote.
pub fn check_remote_free( tx: &Tx , remote: &str ) -> Result<()> {
	match tx.find::<SavedRepo>( RESTIC_REPOS , |one| one.remote == remote || one.kept.iter().any( |copy| copy.remote == remote ) )? {
		Some( one ) => Err( conflict( format!( "the repo {} or a copy of it is on {remote}" , one.name ) ).into() ),
		None => Ok( () ),
	}
}

pub fn remove( tx: &Tx , name: &str ) -> Result<()> {
	tx.delete( RESTIC_REPOS , key( name ) )?;
	Ok( () )
}

//! Reads a repo's snapshots and folder trees with rustic_core, which gives the
//! content hashes that `restic ls` leaves out.

use std::path::{ Path , PathBuf };
use std::sync::Arc;

use anyhow::{ Context , bail };
use rustic_core::{
	Credentials , IndexedIdsStatus , OpenStatus , Repository , RepositoryBackends,
	RepositoryOptions , TreeId,
};

use super::backend::ReadOnlyFolder;
use crate::errors::Result;

/// A repo's password: in a file, or typed in by the owner.
#[derive( Clone )]
pub enum Password {
	File( PathBuf ),
	Text( String ),
}

// Never shown, whatever prints a value that holds one.
impl std::fmt::Debug for Password {
	fn fmt( &self , f: &mut std::fmt::Formatter ) -> std::fmt::Result {
		match self {
			Password::File( path ) => write!( f , "File({})" , path.display() ),
			Password::Text( _ ) => write!( f , "Text" ),
		}
	}
}

/// The password does not open the repo.
#[derive( Debug , Clone , Copy , thiserror::Error )]
#[error( "the password does not open this repo" )]
pub struct WrongPassword;

/// A repo whose folder trees can be read.
pub type Trees = Repository<IndexedIdsStatus>;

/// One snapshot, as the repo describes it.
#[derive( Debug , Clone )]
pub struct Found {
	pub id: String,
	/// Milliseconds since 1970.
	pub time: i64,
	pub host: String,
	pub user: String,
	pub tags: Vec<String>,
	pub paths: Vec<String>,
	pub tree: TreeId,
}

pub struct Opened {
	pub repo: Repository<OpenStatus>,
}

/// Whether the folder holds a repo now. A drive that is not connected leaves
/// an empty folder, or none.
pub fn is_connected( folder: &Path ) -> bool {
	folder.join( "config" ).is_file()
}

pub fn open( folder: &Path , password: &Password ) -> Result<Opened> {
	if !is_connected( folder ) {
		bail!( "the repo is not there: is the drive connected?" );
	}
	let password = match password {
		// restic itself leaves out the space around the password in such a file.
		Password::File( path ) => std::fs::read_to_string( path )
			.with_context( || format!( "reading the password file {}" , path.display() ) )?
			.trim()
			.to_string(),
		Password::Text( text ) => text.clone(),
	};
	let backends = RepositoryBackends::new( Arc::new( ReadOnlyFolder::new( folder ) ) , None );
	let options = RepositoryOptions::default().no_cache( true );
	let repo = Repository::new( &options , &backends )?
		.open( &Credentials::password( password ) )
		.map_err( |err| {
			if err.is_incorrect_password() {
				anyhow::Error::new( WrongPassword )
			} else {
				anyhow::Error::new( err )
			}
		})?;
	Ok( Opened { repo } )
}

impl Opened {
	/// Every snapshot, oldest first.
	pub fn snapshots( &self ) -> Result<Vec<Found>> {
		let mut found: Vec<Found> = self
			.repo
			.get_all_snapshots()?
			.into_iter()
			.map( |snapshot| Found {
				id: snapshot.id.to_hex().to_string(),
				time: snapshot.time.timestamp().as_millisecond(),
				host: snapshot.hostname.clone(),
				user: snapshot.username.clone(),
				tags: snapshot.tags.iter().cloned().collect(),
				paths: snapshot.paths.iter().map( |path| from_windows( path ) ).collect(),
				tree: snapshot.tree,
			})
			.collect();
		found.sort_by( |a , b| ( a.time , &a.id ).cmp( &( b.time , &b.id ) ) );
		Ok( found )
	}

	/// Loads the repo's index, which takes memory while it is kept.
	pub fn trees( self ) -> Result<Trees> {
		Ok( self.repo.to_indexed_ids()? )
	}
}

/// A Windows backup of `C:\Users` has its files under `/C/Users`.
fn from_windows( path: &str ) -> String {
	let bytes = path.as_bytes();
	if bytes.len() >= 2 && bytes[ 0 ].is_ascii_alphabetic() && bytes[ 1 ] == b':' {
		format!( "/{}{}" , &path[ ..1 ] , path[ 2.. ].replace( '\\' , "/" ) )
	} else {
		path.to_string()
	}
}

#[cfg( test )]
mod tests {
	use super::*;

	#[test]
	fn windows_paths_become_the_paths_in_the_tree() {
		assert_eq!( from_windows( "C:\\Users\\her" ) , "/C/Users/her" );
		assert_eq!( from_windows( "/home/her" ) , "/home/her" );
	}
}

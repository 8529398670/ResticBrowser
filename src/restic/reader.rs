//! Reads a repo's snapshots and folder trees with rustic_core, which gives the
//! content hashes that `restic ls` leaves out.

use std::path::{ Path , PathBuf };
use std::sync::Arc;

use anyhow::{ Context , bail };
use rustic_core::repofile::{ BlobType , Node , Tree };
use rustic_core::{
	Credentials , IndexedFullStatus , IndexedIdsStatus , OpenStatus , Repository , RepositoryBackends,
	RepositoryOptions , TreeId , WriteBackend,
};
use serde::Deserialize;

use super::backend::ReadOnly;
use super::files::Files;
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
	/// It was made on Windows, so its folder listings have creation dates.
	pub is_windows: bool,
	/// The size of all files restic went through, if it was noted.
	pub size: Option<u64>,
}

/// Folder listings, with the creation dates that rustic_core leaves out.
pub enum Listings {
	Plain( Trees ),
	/// Takes more memory, and every listing is read as it is stored.
	Dated( Repository<IndexedFullStatus> ),
}

impl Listings {
	/// What is in a folder, each with the milliseconds since 1970 it was created at.
	pub fn read( &self , id: &TreeId ) -> Result<Vec<( Node , Option<i64> )>> {
		match self {
			Listings::Plain( repo ) => Ok( repo.get_tree( id )?.nodes.into_iter().map( |node| ( node , None ) ).collect() ),
			Listings::Dated( repo ) => dated( &repo.cat_blob( BlobType::Tree , id.to_hex().as_str() )? ),
		}
	}
}

fn dated( listing: &[ u8 ] ) -> Result<Vec<( Node , Option<i64> )>> {
	#[derive( Deserialize )]
	struct Dates {
		nodes: Option<Vec<Dated>>,
	}
	#[derive( Deserialize )]
	struct Dated {
		#[serde( default )]
		generic_attributes: Option<serde_json::Map<String , serde_json::Value>>,
	}
	let tree: Tree = serde_json::from_slice( listing ).context( "a folder listing does not read" )?;
	let dates: Dates = serde_json::from_slice( listing ).context( "a folder listing does not read" )?;
	let dates = dates.nodes.unwrap_or_default();
	let created = dates.into_iter().map( |one| one.generic_attributes.as_ref().and_then( |all| created( all ) ) );
	Ok( tree.nodes.into_iter().zip( created ).collect() )
}

/// Windows counts tenths of a microsecond since 1601, in two halves.
fn created( attributes: &serde_json::Map<String , serde_json::Value> ) -> Option<i64> {
	const TO_1970: i64 = 11_644_473_600_000;
	let time = attributes.get( "windows.creation_time" )?;
	let half = |name: &str| time.get( name )?.as_u64().filter( |half| *half <= u64::from( u32::MAX ) );
	let ticks = ( half( "HighDateTime" )? << 32 ) | half( "LowDateTime" )?;
	// None was set.
	if ticks == 0 {
		return None;
	}
	Some( i64::try_from( ticks / 10_000 ).ok()? - TO_1970 )
}

pub struct Opened {
	pub repo: Repository<OpenStatus>,
}

pub fn open( files: impl Into<Files> , password: &Password ) -> Result<Opened> {
	let files = files.into();
	if !files.is_there() {
		bail!( "the repo is not there: are its drive or remote connected?" );
	}
	let cache = files.cache();
	Ok( Opened { repo: unlock( Arc::new( ReadOnly::new( files ) ) , password , cache.as_deref() )? } )
}

/// Opens a repo by whatever reads its files. `cache` is a folder to keep its
/// indexes and folder listings in.
pub fn unlock( files: Arc<dyn WriteBackend> , password: &Password , cache: Option<&Path> ) -> Result<Repository<OpenStatus>> {
	let password = match password {
		// restic itself leaves out the space around the password in such a file.
		Password::File( path ) => std::fs::read_to_string( path )
			.with_context( || format!( "reading the password file {}" , path.display() ) )?
			.trim()
			.to_string(),
		Password::Text( text ) => text.clone(),
	};
	let backends = RepositoryBackends::new( files , None );
	let options = match cache {
		Some( folder ) => RepositoryOptions::default().cache_dir( folder.to_path_buf() ),
		None => RepositoryOptions::default().no_cache( true ),
	};
	Repository::new( &options , &backends )?.open( &Credentials::password( password ) ).map_err( |err| {
		if err.is_incorrect_password() { anyhow::Error::new( WrongPassword ) } else { anyhow::Error::new( err ) }
	})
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
				is_windows: snapshot.paths.iter().any( |path| has_drive( path ) ),
				size: snapshot.summary.as_ref().map( |summary| summary.total_bytes_processed ).filter( |size| *size > 0 ),
			})
			.collect();
		found.sort_by( |a , b| ( a.time , &a.id ).cmp( &( b.time , &b.id ) ) );
		Ok( found )
	}

	/// Loads the repo's index, which takes memory while it is kept.
	pub fn trees( self ) -> Result<Trees> {
		Ok( self.repo.to_indexed_ids()? )
	}

	/// The same, with creation dates when there are any to read.
	pub fn listings( self , dated: bool ) -> Result<Listings> {
		Ok( if dated { Listings::Dated( self.repo.to_indexed()? ) } else { Listings::Plain( self.trees()? ) } )
	}
}

fn has_drive( path: &str ) -> bool {
	let bytes = path.as_bytes();
	bytes.len() >= 2 && bytes[ 0 ].is_ascii_alphabetic() && bytes[ 1 ] == b':'
}

/// A Windows backup of `C:\Users` has its files under `/C/Users`.
pub fn from_windows( path: &str ) -> String {
	if has_drive( path ) {
		format!( "/{}{}" , &path[ ..1 ] , path[ 2.. ].replace( '\\' , "/" ) )
	} else {
		path.to_string()
	}
}

#[cfg( test )]
mod tests {
	use serde_json::json;

	use super::*;

	#[test]
	fn windows_paths_become_the_paths_in_the_tree() {
		assert_eq!( from_windows( "C:\\Users\\her" ) , "/C/Users/her" );
		assert_eq!( from_windows( "/home/her" ) , "/home/her" );
	}

	#[test]
	fn a_listing_gives_the_creation_dates_it_has() {
		let listing = json!( { "nodes": [
			{ "name": "a" , "type": "file" , "content": [] , "generic_attributes": {
				"windows.creation_time": { "LowDateTime": 3_577_643_008u32 , "HighDateTime": 27_111_902 },
				"windows.file_attributes": 32,
			} },
			{ "name": "b" , "type": "file" , "content": [] },
			{ "name": "c" , "type": "file" , "content": [] , "generic_attributes": { "windows.creation_time": { "LowDateTime": 0 , "HighDateTime": 0 } } },
			{ "name": "d" , "type": "file" , "content": [] , "generic_attributes": { "windows.creation_time": "odd" } },
		] } );
		let read = dated( listing.to_string().as_bytes() ).unwrap();
		let read: Vec<_> = read.iter().map( |( node , created )| ( node.name().to_string_lossy().into_owned() , *created ) ).collect();
		// 116444736000000000 is 1970.
		let wanted = [ ( "a" , Some( 0 ) ) , ( "b" , None ) , ( "c" , None ) , ( "d" , None ) ];
		assert_eq!( read , wanted.map( |( name , created )| ( name.to_string() , created ) ) );
	}
}

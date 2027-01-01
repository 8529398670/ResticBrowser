//! The index of one repo: every path that was in any snapshot, once. It has a
//! database of its own, and can always be made again from the repo.

pub mod clean;
pub mod finish;
pub mod query;
pub mod runs;
pub mod scan;
mod tops;

#[cfg( test )]
mod tests;

use std::path::Path;

use serde::{ Deserialize , Serialize };

use crate::db::{
	Busy , InUse , Options , RESTIC_CONTENT , RESTIC_FACTS , RESTIC_FOLDERS , RESTIC_MOVES,
	RESTIC_NAMES , RESTIC_SNAPSHOTS , Store , Tx,
};
use crate::encryption::{ Key , hmac_sha256 };
use crate::errors::Result;
use runs::Runs;

/// Goes up when the records change shape: an index of another version is made
/// again.
const VERSION: u32 = 2;
/// A folder with more children than this is kept in several records.
const PART: usize = 2000;
/// restic never cuts a file smaller than this, so two different hashes of such
/// files are two different files, in any repos.
pub const NEVER_CUT: u64 = 512 * 1024;

#[derive( Debug , Clone , Copy , PartialEq , Eq , PartialOrd , Ord , Serialize , Deserialize )]
pub enum Kind {
	#[serde( rename = "d" )]
	Folder,
	#[serde( rename = "f" )]
	File,
	#[serde( rename = "l" )]
	Link,
	#[serde( rename = "o" )]
	Other,
}

/// One state a path was in, and the snapshots it was in it.
#[derive( Debug , Clone , PartialEq , Serialize , Deserialize )]
pub struct Version {
	#[serde( rename = "r" )]
	pub runs: Runs,
	#[serde( rename = "k" )]
	pub kind: Kind,
	/// A folder's is the total of its files.
	#[serde( rename = "s" )]
	pub size: u64,
	/// Milliseconds since 1970.
	#[serde( rename = "m" , default , skip_serializing_if = "Option::is_none" )]
	pub modified: Option<i64>,
	/// Milliseconds since 1970. Only backups made on Windows have it.
	#[serde( rename = "b" , default , skip_serializing_if = "Option::is_none" )]
	pub created: Option<i64>,
	/// Equal ones are equal content. A folder's covers everything below it. An
	/// empty file has none.
	#[serde( rename = "c" , default , skip_serializing_if = "Option::is_none" )]
	pub content: Option<String>,
	/// A folder's names, sizes and dates in one hash, to compare folders of two
	/// repos that cut their files differently.
	#[serde( rename = "q" , default , skip_serializing_if = "Option::is_none" )]
	pub look: Option<String>,
	/// How many files a folder holds.
	#[serde( rename = "n" , default , skip_serializing_if = "Option::is_none" )]
	pub files: Option<u64>,
	/// Where a link points.
	#[serde( rename = "t" , default , skip_serializing_if = "Option::is_none" )]
	pub target: Option<String>,
}

impl Version {
	/// Whether this is the same state seen in another snapshot.
	fn is_same( &self , other: &Version ) -> bool {
		self.kind == other.kind
			&& self.size == other.size
			&& self.content == other.content
			&& self.target == other.target
			&& ( self.kind == Kind::Folder || self.modified == other.modified )
	}
}

/// One name in a folder. A file and a folder that had one name at different
/// times are two.
#[derive( Debug , Clone , PartialEq , Serialize , Deserialize )]
pub struct Child {
	#[serde( rename = "n" )]
	pub name: String,
	#[serde( rename = "v" )]
	pub versions: Vec<Version>,
}

impl Child {
	pub fn is_folder( &self ) -> bool {
		self.versions.first().is_some_and( |version| version.kind == Kind::Folder )
	}

	fn add( &mut self , version: Version ) {
		match self.versions.iter_mut().find( |own| own.is_same( &version ) ) {
			Some( own ) => {
				own.runs.add( &version.runs );
				own.modified = own.modified.max( version.modified );
				own.created = own.created.into_iter().chain( version.created ).min();
			}
			None => self.versions.push( version ),
		}
	}
}

#[derive( Debug , Clone , Serialize , Deserialize )]
struct FolderPart {
	path: String,
	children: Vec<Child>,
}

#[derive( Debug , Clone , Default , Serialize , Deserialize )]
pub struct Snapshot {
	pub number: u32,
	pub id: String,
	pub time: i64,
	pub host: String,
	pub user: String,
	pub tags: Vec<String>,
	/// The backed-up folders as they were recorded. The tree may not have them there.
	pub paths: Vec<String>,
	/// Where they are in the tree. `None` until that is worked out.
	#[serde( default )]
	pub tops: Option<Vec<String>>,
	/// The size of all files restic went through for it, if it was noted.
	#[serde( default )]
	pub size: Option<u64>,
	/// Its scan is finished. Until then nothing shows it.
	pub ready: bool,
}

/// One place a content was, while it had it.
#[derive( Debug , Clone , Serialize , Deserialize )]
struct Place {
	path: String,
	size: u64,
	runs: Runs,
}

/// One row of the list search walks.
#[derive( Debug , Clone , Serialize , Deserialize )]
struct NameRow {
	#[serde( rename = "p" )]
	path: String,
	#[serde( rename = "d" )]
	is_folder: bool,
}

/// Where a file went, and where it had been.
#[derive( Debug , Clone , Default , Serialize , Deserialize )]
pub struct Moved {
	pub to: Option<String>,
	pub from: Vec<String>,
}

#[derive( Debug , Clone , Default , Serialize , Deserialize )]
pub struct Totals {
	pub files: u64,
	pub folders: u64,
	/// Seconds the last scan that found something took.
	pub scan_seconds: u64,
	/// Seconds since 1970.
	pub scanned_at: i64,
	/// The lists made after a scan match the snapshots.
	pub finished: bool,
}

/// Files with one content in the latest snapshots.
#[derive( Debug , Clone , Serialize , Deserialize )]
pub struct Duplicate {
	pub size: u64,
	pub count: u64,
	/// Some of the places; `count` is how many there are.
	pub paths: Vec<String>,
}

impl Duplicate {
	pub fn waste( &self ) -> u64 {
		self.size * ( self.count - 1 )
	}
}

pub struct Index {
	pub store: Store,
	/// Record keys are not sealed, so a path is never one: its keyed hash is.
	path_key: String,
}

impl Index {
	/// Opens a repo's index. One that this key or this build cannot read is
	/// replaced by an empty one, because the repo still has everything.
	pub fn open( file: &Path , root: &Key , encrypt: bool ) -> Result<Index> {
		let options = Options { root: root.clone() , encrypt , migrations: &[] };
		let opened = Store::open( file , &options ).and_then( |store| {
			let version = store.read( |tx| tx.get::<u32>( RESTIC_FACTS , "version" ) )?;
			Ok( ( store , version ) )
		});
		let store = match opened {
			Ok( ( store , Some( VERSION ) ) ) => store,
			Err( err ) if err.is::<InUse>() || err.is::<Busy>() => return Err( err ),
			other => {
				drop( other );
				if file.exists() {
					std::fs::remove_file( file )?;
				}
				let store = Store::open( file , &options )?;
				store.write( |tx| tx.put( RESTIC_FACTS , "version" , &VERSION ) )?;
				store
			}
		};
		let path_key = store.key( "index-paths" ).to_hex();
		let index = Index { store , path_key };
		if index.store.read( |tx| index.snapshots( tx ) )?.iter().any( tops::is_waiting ) {
			index.store.write( |tx| tops::fill( &index , tx ) )?;
		}
		Ok( index )
	}

	fn key( &self , path: &str ) -> Vec<u8> {
		hmac_sha256( self.path_key.as_bytes() , path.as_bytes() )[ ..16 ].to_vec()
	}

	fn part_key( &self , path: &str , part: usize ) -> Vec<u8> {
		let mut key = self.key( path );
		key.extend_from_slice( &( part as u32 ).to_be_bytes() );
		key
	}

	/// Every snapshot, oldest first, those still being scanned included.
	pub fn snapshots( &self , tx: &Tx ) -> Result<Vec<Snapshot>> {
		let mut all = tx.list::<Snapshot>( RESTIC_SNAPSHOTS )?;
		all.sort_by( |a , b| ( a.time , &a.id ).cmp( &( b.time , &b.id ) ) );
		Ok( all )
	}

	/// What a folder held in any snapshot, by name. `/` is the top.
	pub fn folder( &self , tx: &Tx , path: &str ) -> Result<Vec<Child>> {
		let parts = tx.entries_from::<FolderPart>( RESTIC_FOLDERS , &self.key( path ) )?;
		Ok( parts.into_iter().flat_map( |( _ , part )| part.children ).collect() )
	}

	fn put_folder( &self , tx: &Tx , path: &str , children: Vec<Child> ) -> Result<()> {
		let old = tx.entries_from::<serde::de::IgnoredAny>( RESTIC_FOLDERS , &self.key( path ) )?.len();
		let mut children = children;
		let mut part = 0;
		while !children.is_empty() {
			let rest = children.split_off( children.len().min( PART ) );
			let record = FolderPart { path: path.to_string() , children };
			tx.put( RESTIC_FOLDERS , self.part_key( path , part ) , &record )?;
			children = rest;
			part += 1;
		}
		for left in part..old {
			tx.delete( RESTIC_FOLDERS , self.part_key( path , left ) )?;
		}
		Ok( () )
	}

	/// The names at a path: a file, a folder, or one of each at other times.
	pub fn at( &self , tx: &Tx , path: &str ) -> Result<Vec<Child>> {
		let Some( ( folder , name ) ) = split( path ) else { return Ok( Vec::new() ) };
		Ok( self.folder( tx , folder )?.into_iter().filter( |child| child.name == name ).collect() )
	}

	pub fn moved( &self , tx: &Tx , path: &str ) -> Result<Option<Moved>> {
		tx.get( RESTIC_MOVES , self.key( path ) )
	}

	/// The places that had this content.
	fn places( &self , tx: &Tx , content: &str ) -> Result<Vec<Place>> {
		let rows = tx.entries_from::<Place>( RESTIC_CONTENT , &hex::decode( content )? )?;
		Ok( rows.into_iter().map( |( _ , place )| place ).collect() )
	}

	pub fn totals( &self , tx: &Tx ) -> Result<Totals> {
		Ok( tx.get( RESTIC_FACTS , "totals" )?.unwrap_or_default() )
	}

	/// The files that take the most room more than once, largest waste first.
	pub fn duplicates( &self , tx: &Tx ) -> Result<Vec<Duplicate>> {
		Ok( tx.get( RESTIC_FACTS , "duplicates" )?.unwrap_or_default() )
	}

	/// Search's rows, a block at a time, until `each` answers false.
	fn each_name( &self , tx: &Tx , mut each: impl FnMut( NameRow ) -> bool ) -> Result<()> {
		let blocks = tx.get::<u32>( RESTIC_FACTS , "name-blocks" )?.unwrap_or( 0 );
		for block in 0..blocks {
			let rows = tx.get::<Vec<NameRow>>( RESTIC_NAMES , u64::from( block ) )?.unwrap_or_default();
			for row in rows {
				if !each( row ) {
					return Ok( () );
				}
			}
		}
		Ok( () )
	}
}

/// The folder and the name of a path. The top has none.
pub fn split( path: &str ) -> Option<( &str , &str )> {
	let ( folder , name ) = path.rsplit_once( '/' )?;
	( !name.is_empty() ).then_some( ( if folder.is_empty() { "/" } else { folder } , name ) )
}

pub fn join( folder: &str , name: &str ) -> String {
	if folder == "/" { format!( "/{name}" ) } else { format!( "{folder}/{name}" ) }
}

/// For each host and set of folders, the last snapshot up to `until`. Two
/// backups of different folders say nothing about each other's files.
pub fn latest( snapshots: &[ Snapshot ] , until: i64 ) -> Vec<u32> {
	let mut last = std::collections::BTreeMap::new();
	for snapshot in snapshots.iter().filter( |snapshot| snapshot.ready && snapshot.time <= until ) {
		let mut paths = snapshot.paths.clone();
		paths.sort();
		last.insert( ( snapshot.host.clone() , paths ) , snapshot.number );
	}
	last.into_values().collect()
}

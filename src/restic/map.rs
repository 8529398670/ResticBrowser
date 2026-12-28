//! Reconstruction maps: a repo without the contents of its files. A map holds
//! the repo's own files, byte for byte: its config, keys, snapshots and index,
//! and of the packs only those with folder listings in them. That is the file
//! tree, the ordered chunk hashes of every file, and where each chunk is. It
//! is still sealed with the repo's password, and restic can list files from it.

use std::collections::{ BTreeSet , HashSet };
use std::fs::{ self , File };
use std::io::{ self , Read , Write };
use std::path::{ Path , PathBuf };
use std::sync::atomic::{ AtomicBool , Ordering };

use anyhow::{ Context , bail };
use rustic_core::repofile::{ BlobType , IndexFile };
use rustic_core::{ Id , TreeId };
use serde::{ Deserialize , Serialize };
use sha2::{ Digest , Sha256 };

use super::reader::{ self , Password };
use crate::backup::archive::Scratch;
use crate::db::create_private_dir;
use crate::disk;
use crate::errors::{ Result , not_found , refuse };
use crate::time::Time;

/// The folders whose files are all in a map. Snapshots go before the index and
/// the index before the packs: restic writes them the other way round, so a
/// backup that runs meanwhile cannot leave a snapshot here without its folders.
const WHOLE: [ &str; 3 ] = [ "snapshots" , "index" , "keys" ];
/// Left free on the disk the maps are on.
const HEADROOM: u64 = 256 << 20;
const PIECE: usize = 1 << 20;
const UNFINISHED: &str = ".making";

/// What a map comes to.
#[derive( Debug , Clone , Default , PartialEq , Serialize , Deserialize )]
pub struct Facts {
	pub files: u64,
	pub bytes: u64,
	pub snapshots: u64,
}

/// A kept map.
#[derive( Debug , Clone , Serialize , Deserialize )]
pub struct Kept {
	/// `<repo>-<start of its fingerprint>/<when>`.
	#[serde( skip )]
	pub id: String,
	pub repo: String,
	pub fingerprint: String,
	pub made_at: Time,
	#[serde( flatten )]
	pub facts: Facts,
}

fn names( folder: &Path ) -> Result<BTreeSet<String>> {
	let mut found = BTreeSet::new();
	for entry in fs::read_dir( folder ).with_context( || format!( "listing {}" , folder.display() ) )? {
		// Anything that is not named by an id is not the repo's.
		let name = entry?.file_name();
		if let Some( name ) = name.to_str().filter( |name| name.parse::<Id>().is_ok() ) {
			found.insert( name.to_string() );
		}
	}
	Ok( found )
}

fn pack_path( name: &str ) -> String {
	format!( "data/{}/{name}" , &name[ ..2 ] )
}

/// Reads a file to its end into `into` and answers its size and hash.
fn pass( from: &Path , into: &mut dyn Write ) -> Result<( u64 , String )> {
	let mut file = File::open( from ).with_context( || format!( "reading {}" , from.display() ) )?;
	let ( mut hash , mut size , mut piece ) = ( Sha256::new() , 0 , vec![ 0; PIECE ] );
	loop {
		let read = file.read( &mut piece ).with_context( || format!( "reading {}" , from.display() ) )?;
		if read == 0 {
			return Ok( ( size , hex::encode( hash.finalize() ) ) );
		}
		hash.update( &piece[ ..read ] );
		into.write_all( &piece[ ..read ] )?;
		size += read as u64;
	}
}

struct Copy<'a> {
	source: &'a Path,
	previous: Option<&'a Path>,
	into: &'a Path,
	stop: &'a AtomicBool,
	facts: Facts,
}

impl Copy<'_> {
	/// Puts one file named by its hash in the map. One the last map has is
	/// linked and takes no room, if it is still whole there.
	fn file( &mut self , path: &str , name: &str ) -> Result<()> {
		if self.stop.load( Ordering::Relaxed ) {
			bail!( "the map was stopped" );
		}
		let to = self.into.join( path );
		if let Some( old ) = self.previous.map( |folder| folder.join( path ) )
			&& let Ok( ( size , hash ) ) = pass( &old , &mut io::sink() )
			&& hash == name
			&& fs::hard_link( &old , &to ).is_ok()
		{
			self.count( size );
			return Ok( () );
		}
		let mut file = File::create_new( &to )?;
		let ( size , hash ) = pass( &self.source.join( path ) , &mut file )?;
		if hash != name {
			bail!( "{path} in the repo is damaged: its contents do not match its name" );
		}
		file.sync_all()?;
		self.count( size );
		Ok( () )
	}

	fn count( &mut self , size: u64 ) {
		self.facts.files += 1;
		self.facts.bytes += size;
	}
}

/// The packs with folder listings, by the index in `folder`. Old versions of
/// restic put both kinds in one pack, so every entry counts, not the first.
fn listing_packs( opened: &reader::Opened ) -> Result<BTreeSet<( String , u64 )>> {
	let mut packs = BTreeSet::new();
	for file in opened.repo.stream_files::<IndexFile>()? {
		for pack in file?.1.packs {
			if pack.blobs.iter().any( |blob| blob.tpe == BlobType::Tree ) {
				packs.insert( ( pack.id.to_hex().to_string() , u64::from( pack.pack_size() ) ) );
			}
		}
	}
	Ok( packs )
}

/// Makes a map of the repo at `source` in the empty folder `into`.
pub fn copy(
	source: &Path,
	password: &Password,
	previous: Option<&Path>,
	into: &Path,
	stop: &AtomicBool,
) -> Result<Facts> {
	let mut copy = Copy { source , previous , into , stop , facts: Facts::default() };
	create_private_dir( &into.join( "data" ) )?;
	for folder in WHOLE {
		create_private_dir( &into.join( folder ) )?;
		for name in names( &source.join( folder ) )? {
			copy.file( &format!( "{folder}/{name}" ) , &name )?;
			copy.facts.snapshots += u64::from( folder == "snapshots" );
		}
	}
	let config = fs::read( source.join( "config" ) ).context( "reading the repo's config" )?;
	fs::write( into.join( "config" ) , &config )?;
	copy.count( config.len() as u64 );

	// The copy's own index says what is needed, so the two always agree.
	let opened = reader::open( into , password )?;
	let packs = listing_packs( &opened )?;
	let is_new = |name: &str| previous.is_none_or( |old| !old.join( pack_path( name ) ).exists() );
	let needed: u64 = packs.iter().filter( |( name , _ )| is_new( name ) ).map( |( _ , size )| size ).sum();
	if disk::space( into ).is_some_and( |space| space.free_bytes < needed + HEADROOM ) {
		bail!( "there is not enough free space for the map: it needs {} MB more" , needed.div_ceil( 1_000_000 ) );
	}
	for ( name , _ ) in &packs {
		create_private_dir( &into.join( "data" ).join( &name[ ..2 ] ) )?;
		copy.file( &pack_path( name ) , name )?;
	}
	let facts = copy.facts;
	let snapshots = opened.snapshots()?;
	let trees = opened.trees()?;
	for snapshot in snapshots {
		trees
			.get_tree( &snapshot.tree )
			.with_context( || format!( "the folders of snapshot {} do not read" , &snapshot.id[ ..8 ] ) )?;
	}
	Ok( facts )
}

// ---------------------------------------------------------------------------
// The maps the server keeps

pub struct Maps {
	folder: PathBuf,
}

impl Maps {
	pub fn new( folder: PathBuf ) -> Maps {
		Maps { folder }
	}

	/// Every kept map, newest first, those of removed repos included.
	pub fn list( &self ) -> Vec<Kept> {
		let mut all: Vec<Kept> = folders( &self.folder ).iter().flat_map( |name| self.of( name ) ).collect();
		all.sort_by( |a , b| ( b.made_at , &a.id ).cmp( &( a.made_at , &b.id ) ) );
		all
	}

	/// The maps in one repo's folder, oldest first.
	fn of( &self , own: &str ) -> Vec<Kept> {
		let mut found = Vec::new();
		for stamp in folders( &self.folder.join( own ) ) {
			let facts = fs::read( self.folder.join( own ).join( format!( "{stamp}.json" ) ) );
			let Some( mut kept ) = facts.ok().and_then( |text| serde_json::from_slice::<Kept>( &text ).ok() ) else {
				continue;
			};
			kept.id = format!( "{own}/{stamp}" );
			found.push( kept );
		}
		found.sort_by( |a , b| a.id.cmp( &b.id ) );
		found
	}

	/// The newest map of a repo.
	pub fn newest( &self , name: &str , fingerprint: &str ) -> Option<Kept> {
		self.of( &own_folder( name , fingerprint ) ).pop()
	}

	/// The map's folder, for an id [`Maps::list`] gave.
	pub fn find( &self , id: &str ) -> Result<( Kept , PathBuf )> {
		let kept = self.list().into_iter().find( |kept| kept.id == id );
		let kept = kept.ok_or_else( || not_found( "no such map" ) )?;
		let folder = self.folder.join( &kept.id );
		Ok( ( kept , folder ) )
	}

	/// Makes a map and removes the repo's oldest ones past `keep`. Answers
	/// `None` when the repo has not changed since the last one. Only one may
	/// run at a time for one repo.
	pub fn make(
		&self,
		name: &str,
		source: &Path,
		password: &Password,
		keep: usize,
		stop: &AtomicBool,
	) -> Result<Option<Kept>> {
		let fingerprint =
			super::slots::fingerprint( source ).context( "the repo is not there: is the drive connected?" )?;
		let own = own_folder( name , &fingerprint );
		let folder = self.folder.join( &own );
		create_private_dir( &folder )?;
		for left in folders( &folder ).iter().filter( |name| name.starts_with( UNFINISHED ) ) {
			fs::remove_dir_all( folder.join( left ) )?;
		}
		let previous = self.of( &own ).pop().map( |kept| self.folder.join( kept.id ) );
		if let Some( previous ) = &previous
			&& is_unchanged( source , previous )?
		{
			return Ok( None );
		}
		let now = Time::now();
		let stamp = now.stamp();
		if folder.join( &stamp ).exists() {
			return Err( refuse( 409 , "a map was made just now: try again in a moment" ).into() );
		}
		let scratch = Scratch::new( &folder , UNFINISHED )?;
		let facts = copy( source , password , previous.as_deref() , scratch.path() , stop )?;
		let kept = Kept {
			id: format!( "{own}/{stamp}" ),
			repo: name.to_string(),
			fingerprint,
			made_at: now,
			facts,
		};
		// Without its folder the note is ignored, so it can go first.
		fs::write( folder.join( format!( "{stamp}.json" ) ) , serde_json::to_vec( &kept )? )?;
		fs::rename( scratch.path() , folder.join( &stamp ) )?;
		let all = self.of( &own );
		for old in &all[ ..all.len().saturating_sub( keep.max( 1 ) ) ] {
			let old = self.folder.join( &old.id );
			fs::remove_dir_all( &old )?;
			fs::remove_file( old.with_extension( "json" ) )?;
		}
		Ok( Some( kept ) )
	}
}

/// The folder of one repo's maps. The fingerprint keeps another repo that gets
/// the name later from counting these as its own old ones.
fn own_folder( name: &str , fingerprint: &str ) -> String {
	format!( "{name}-{}" , &fingerprint[ ..8 ] )
}

fn folders( folder: &Path ) -> Vec<String> {
	let entries = fs::read_dir( folder ).into_iter().flatten().flatten();
	entries
		.filter( |entry| entry.file_type().is_ok_and( |kind| kind.is_dir() ) )
		.filter_map( |entry| entry.file_name().into_string().ok() )
		.collect()
}

fn is_unchanged( source: &Path , map: &Path ) -> Result<bool> {
	for folder in WHOLE {
		if names( &source.join( folder ) )? != names( &map.join( folder ) )? {
			return Ok( false );
		}
	}
	Ok( true )
}

// ---------------------------------------------------------------------------
// As one file

/// Every file and folder of a map, below it.
fn contents( map: &Path ) -> Result<Vec<PathBuf>> {
	let mut found = vec![ PathBuf::from( "config" ) ];
	let mut waiting = vec![ "keys" , "snapshots" , "index" , "data" ].into_iter().map( PathBuf::from ).collect::<Vec<_>>();
	while let Some( folder ) = waiting.pop() {
		found.push( folder.clone() );
		for entry in fs::read_dir( map.join( &folder ) )? {
			let entry = entry?;
			let path = folder.join( entry.file_name() );
			if entry.file_type()?.is_dir() {
				waiting.push( path );
			} else {
				found.push( path );
			}
		}
	}
	found.sort();
	Ok( found )
}

/// Writes a map as a tar. Unpacked, it is a folder restic can open.
pub fn pack( map: &Path , into: &mut dyn Write ) -> Result<()> {
	let mut tar = tar::Builder::new( into );
	for path in contents( map )? {
		tar.append_path_with_name( map.join( &path ) , &path )?;
	}
	tar.finish()?;
	Ok( () )
}

/// Unpacks a map's tar. Only paths a map has are taken.
pub fn unpack( from: impl Read , into: &Path ) -> Result<()> {
	for entry in tar::Archive::new( from ).entries()? {
		let mut entry = entry?;
		let path = entry.path()?.to_str().unwrap_or_default().trim_end_matches( '/' ).to_string();
		if !is_map_path( &path ) {
			bail!( "this is not a map: it holds {path:?}" );
		}
		let to = into.join( &path );
		if entry.header().entry_type().is_dir() {
			create_private_dir( &to )?;
		} else if entry.header().entry_type().is_file() {
			create_private_dir( to.parent().unwrap_or( into ) )?;
			io::copy( &mut entry , &mut File::create_new( &to )? )?;
		} else {
			bail!( "this is not a map: {path:?} is a link" );
		}
	}
	Ok( () )
}

fn is_map_path( path: &str ) -> bool {
	let parts: Vec<&str> = path.split( '/' ).collect();
	let is_id = |name: &str| name.parse::<Id>().is_ok();
	match parts[ .. ] {
		[ "config" | "data" ] => true,
		[ folder ] => WHOLE.contains( &folder ),
		[ "data" , part ] => part.len() == 2 && part.bytes().all( |byte| byte.is_ascii_hexdigit() ),
		[ folder , name ] => WHOLE.contains( &folder ) && is_id( name ),
		[ "data" , part , name ] => is_id( name ) && name.starts_with( part ) && part.len() == 2,
		_ => false,
	}
}

// ---------------------------------------------------------------------------
// Checking one

/// What a check with the password read.
#[derive( Debug , Clone , Default , PartialEq )]
pub struct Walked {
	pub snapshots: usize,
	pub folders: usize,
	pub files: usize,
	pub chunks: usize,
}

/// Checks every file of a map against its name. Answers how many there are.
pub fn check_files( map: &Path ) -> Result<Facts> {
	let mut facts = Facts::default();
	for path in contents( map ).context( "this is not a map" )? {
		let whole = map.join( &path );
		if whole.is_dir() {
			continue;
		}
		let ( size , hash ) = pass( &whole , &mut io::sink() )?;
		if path != Path::new( "config" ) && path.file_name().is_none_or( |name| name != hash.as_str() ) {
			bail!( "{} is damaged: its contents do not match its name" , path.display() );
		}
		facts.files += 1;
		facts.bytes += size;
		facts.snapshots += u64::from( path.starts_with( "snapshots" ) );
	}
	Ok( facts )
}

/// Reads every folder of every snapshot, and looks up every chunk of every
/// file in the index.
pub fn check_contents( map: &Path , password: &Password ) -> Result<Walked> {
	let opened = reader::open( map , password )?;
	let snapshots = opened.snapshots()?;
	let mut known: HashSet<Id> = HashSet::new();
	for file in opened.repo.stream_files::<IndexFile>()? {
		for pack in file?.1.packs {
			known.extend( pack.blobs.iter().filter( |blob| blob.tpe == BlobType::Data ).map( |blob| *blob.id ) );
		}
	}
	let mut done = Walked { snapshots: snapshots.len() , ..Walked::default() };
	let trees = opened.trees()?;
	let mut waiting: Vec<TreeId> = snapshots.iter().map( |snapshot| snapshot.tree ).collect();
	let mut seen: HashSet<TreeId> = HashSet::new();
	while let Some( id ) = waiting.pop() {
		if !seen.insert( id ) {
			continue;
		}
		done.folders += 1;
		for node in trees.get_tree( &id ).context( "a folder does not read" )?.nodes {
			waiting.extend( node.subtree );
			done.files += usize::from( node.is_file() );
			for chunk in node.content.iter().flatten() {
				if !known.contains( &**chunk ) {
					bail!( "the index does not say where a chunk of {:?} is" , node.name() );
				}
				done.chunks += 1;
			}
		}
	}
	Ok( done )
}

#[cfg( test )]
#[path = "map_tests.rs"]
pub mod tests;

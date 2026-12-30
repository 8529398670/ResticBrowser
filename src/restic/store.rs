//! The only code that writes to a repo. It adds files a linked computer's
//! restic sends, and never changes or removes one, but for the lock files the
//! same run made. A file counts only once all of it is on the drive and it has
//! the hash it is named by.
//!
//! A move (`moving`) makes a whole copy of a repo with it, and is the only one
//! to delete: a copy that is not the repo, or not any more. Taking a snapshot off
//! the list (`cleanup`) is left to restic, which locks the repo for it.

use std::collections::HashSet;
use std::fs::{ self , File };
use std::io::{ self , Read , Seek , SeekFrom , Write };
use std::path::{ Path , PathBuf };
use std::sync::{ Condvar , Mutex };
use std::time::{ Duration , SystemTime };

use anyhow::Context;
use sha2::{ Digest , Sha256 };

use crate::disk;
use crate::encryption;
use crate::errors::{ Result , conflict , invalid , not_found , refuse , unavailable };

/// restic's largest pack is 128 MiB, and it can go a little over.
pub const MOST_BYTES: u64 = 144 << 20;
/// Left free on the drive: a full one could not even take a lock file.
pub const HEADROOM: u64 = 5 << 30;
const PIECE: usize = 256 << 10;
/// What an upload is called until it is whole. No reader of a repo takes it for
/// one of its files.
const UNFINISHED: &str = "-tmp-rb";
const UNFINISHED_KEPT: Duration = Duration::from_secs( 24 * 60 * 60 );

#[derive( Debug , Clone , Copy , PartialEq , Eq )]
pub enum Kind {
	Config,
	Key,
	Snapshot,
	Index,
	Data,
	Lock,
}

impl Kind {
	/// As restic's REST protocol and the repo's own folders name them.
	pub fn parse( text: &str ) -> Option<Kind> {
		Some( match text {
			"config" => Kind::Config,
			"keys" => Kind::Key,
			"snapshots" => Kind::Snapshot,
			"index" => Kind::Index,
			"data" => Kind::Data,
			"locks" => Kind::Lock,
			_ => return None,
		})
	}

	pub fn folder( self ) -> &'static str {
		match self {
			Kind::Config => "config",
			Kind::Key => "keys",
			Kind::Snapshot => "snapshots",
			Kind::Index => "index",
			Kind::Data => "data",
			Kind::Lock => "locks",
		}
	}

	/// All but the config and the locks. In this order, what a file needs is
	/// there before it is.
	pub const COPIED: [ Kind; 4 ] = [ Kind::Data , Kind::Index , Kind::Snapshot , Kind::Key ];

	/// A backup adds nothing else. A new key would be another way into the repo.
	fn may_be_added( self ) -> bool {
		matches!( self , Kind::Snapshot | Kind::Index | Kind::Data | Kind::Lock )
	}

	pub fn check_addable( self ) -> Result<()> {
		if self.may_be_added() { Ok( () ) } else { Err( invalid( "a backup does not add files of this kind" ).into() ) }
	}
}

/// One file of a repo. Its name has been checked, so it leads nowhere else.
#[derive( Debug , Clone , PartialEq , Eq )]
pub struct Name {
	pub kind: Kind,
	id: String,
}

pub(super) fn is_id( text: &str ) -> bool {
	text.len() == 64 && text.bytes().all( |byte| matches!( byte , b'0'..=b'9' | b'a'..=b'f' ) )
}

impl Name {
	pub fn new( kind: &str , id: &str ) -> Result<Name> {
		let kind = Kind::parse( kind ).ok_or_else( || not_found( "a repo has no such files" ) )?;
		let is_sound = if kind == Kind::Config { id == "config" } else { is_id( id ) };
		if !is_sound {
			return Err( invalid( "that is not the name of a file in a repo" ).into() );
		}
		Ok( Name { kind , id: id.to_string() } )
	}

	pub fn id( &self ) -> &str {
		&self.id
	}

	fn folder( &self , repo: &Path ) -> PathBuf {
		match self.kind {
			Kind::Config => repo.to_path_buf(),
			Kind::Data => repo.join( "data" ).join( &self.id[ ..2 ] ),
			kind => repo.join( kind.folder() ),
		}
	}

	fn path( &self , repo: &Path ) -> PathBuf {
		self.folder( repo ).join( &self.id )
	}

	/// Its path in a repo, as on a remote.
	pub fn below( &self ) -> String {
		match self.kind {
			Kind::Config => "config".into(),
			Kind::Data => format!( "data/{}/{}" , &self.id[ ..2 ] , self.id ),
			kind => format!( "{}/{}" , kind.folder() , self.id ),
		}
	}
}

/// The names and sizes of a repo's files of one kind.
pub fn list( repo: &Path , kind: Kind ) -> Result<Vec<( String , u64 )>> {
	let mut found = Vec::new();
	let top = repo.join( kind.folder() );
	match kind {
		Kind::Config => return Err( invalid( "a repo has one config" ).into() ),
		Kind::Data => {
			for entry in fs::read_dir( &top ).with_context( || format!( "listing {}" , top.display() ) )? {
				let entry = entry?;
				if entry.file_type()?.is_dir() {
					list_folder( &entry.path() , &mut found )?;
				}
			}
		}
		_ => list_folder( &top , &mut found )?,
	}
	Ok( found )
}

fn list_folder( folder: &Path , found: &mut Vec<( String , u64 )> ) -> Result<()> {
	for entry in fs::read_dir( folder ).with_context( || format!( "listing {}" , folder.display() ) )? {
		let entry = entry?;
		let Ok( name ) = entry.file_name().into_string() else { continue };
		if !is_id( &name ) {
			continue;
		}
		// A lock can go between the listing and the look at it.
		match entry.metadata() {
			Ok( facts ) => found.push( ( name , facts.len() ) ),
			Err( err ) if err.kind() == io::ErrorKind::NotFound => {}
			Err( err ) => return Err( err.into() ),
		}
	}
	Ok( () )
}

fn missing( err: io::Error ) -> anyhow::Error {
	if err.kind() == io::ErrorKind::NotFound {
		not_found( "the repo has no such file" ).into()
	} else {
		err.into()
	}
}

pub fn size( repo: &Path , name: &Name ) -> Result<u64> {
	Ok( fs::metadata( name.path( repo ) ).map_err( missing )?.len() )
}

/// A part of a file: from `offset`, and `length` bytes or the rest.
pub fn read( repo: &Path , name: &Name , offset: u64 , length: Option<u64> ) -> Result<io::Take<File>> {
	let mut file = File::open( name.path( repo ) ).map_err( missing )?;
	let size = file.metadata()?.len();
	let end = length.map_or( Some( size ) , |length| offset.checked_add( length ) );
	if !end.is_some_and( |end| end <= size && offset <= end ) {
		return Err( invalid( "the file is shorter than that" ).into() );
	}
	file.seek( SeekFrom::Start( offset ) )?;
	Ok( file.take( length.unwrap_or( size - offset ) ) )
}

#[derive( Debug , Clone , Copy , PartialEq , Eq )]
pub enum Added {
	New( u64 ),
	/// The repo had this very file: a sender that heard no answer sends again.
	Known,
}

/// Removes an upload that did not come to its end.
pub(super) struct Unfinished( Option<PathBuf> );

impl Drop for Unfinished {
	fn drop( &mut self ) {
		if let Some( path ) = &self.0 {
			let _ = fs::remove_file( path );
		}
	}
}

/// The files being put in place now, so two uploads of one never cross.
static PLACING: Mutex<Option<HashSet<PathBuf>>> = Mutex::new( None );
static PLACED: Condvar = Condvar::new();

pub(super) struct Placing( PathBuf );

impl Placing {
	pub(super) fn enter( path: &Path ) -> Placing {
		let guard = PLACING.lock().unwrap_or_else( |err| err.into_inner() );
		let mut guard = PLACED
			.wait_while( guard , |all| all.as_ref().is_some_and( |all| all.contains( path ) ) )
			.unwrap_or_else( |err| err.into_inner() );
		guard.get_or_insert_default().insert( path.to_path_buf() );
		Placing( path.to_path_buf() )
	}
}

impl Drop for Placing {
	fn drop( &mut self ) {
		if let Some( all ) = PLACING.lock().unwrap_or_else( |err| err.into_inner() ).as_mut() {
			all.remove( &self.0 );
		}
		PLACED.notify_all();
	}
}

/// Adds one file, whole and with the hash of its name, or nothing. A file that
/// is there is never replaced. `allow` is asked once it is all here, right
/// before it counts: an upload can take long enough for things to change.
pub fn add( repo: &Path , name: &Name , from: impl Read , allow: impl FnOnce() -> Result<()> ) -> Result<Added> {
	let free = disk::space( repo ).map( |space| space.free_bytes );
	add_with( repo , name , from , free , allow )
}

fn add_with(
	repo: &Path,
	name: &Name,
	from: impl Read,
	free: Option<u64>,
	allow: impl FnOnce() -> Result<()>,
) -> Result<Added> {
	name.kind.check_addable()?;
	// A lock is a few hundred bytes, and lets a full drive say what is wrong.
	if name.kind != Kind::Lock && free.is_some_and( |free| free < HEADROOM ) {
		return Err( refuse( 413 , "the drive with this repo is almost full" ).into() );
	}
	// restic makes all of a repo's folders at its start, but for a drive that
	// was copied without its empty ones. The repo itself has to be there.
	if !repo.join( "config" ).is_file() {
		return Err( unavailable( "the drive with this repo is not connected" ).into() );
	}
	receive( repo , name , from , MOST_BYTES , allow )
}

/// A file that is here whole, and has the hash of its name, but does not count
/// yet. It is gone when this is dropped.
pub(super) struct Held {
	unfinished: Unfinished,
	pub path: PathBuf,
	pub size: u64,
}

pub(super) fn hold( folder: &Path , name: &Name , mut from: impl Read , most: u64 ) -> Result<Held> {
	fs::create_dir_all( folder ).with_context( || format!( "making {}" , folder.display() ) )?;
	let aside = folder.join( format!( "{}{UNFINISHED}{}" , name.id , encryption::random_token::<6>() ) );
	let mut file = File::options()
		.write( true )
		.create_new( true )
		.open( &aside )
		.with_context( || format!( "writing {}" , aside.display() ) )?;
	let unfinished = Unfinished( Some( aside.clone() ) );
	let ( mut hash , mut size , mut piece ) = ( Sha256::new() , 0u64 , vec![ 0; PIECE ] );
	loop {
		// A sender that stops half way is their trouble, not a failure here.
		let read = match from.read( &mut piece ) {
			Ok( 0 ) => break,
			Ok( read ) => read,
			Err( err ) if err.kind() == io::ErrorKind::Interrupted => continue,
			Err( _ ) => return Err( invalid( "the upload was cut short" ).into() ),
		};
		size += read as u64;
		if size > most {
			return Err( refuse( 413 , "the file is larger than any in a repo" ).into() );
		}
		hash.update( &piece[ ..read ] );
		file.write_all( &piece[ ..read ] ).with_context( || format!( "writing {}" , aside.display() ) )?;
	}
	if hex::encode( hash.finalize() ) != name.id {
		return Err( invalid( "the file does not have the hash it is named by" ).into() );
	}
	file.sync_all()?;
	Ok( Held { unfinished , path: aside , size } )
}

fn receive(
	repo: &Path,
	name: &Name,
	from: impl Read,
	most: u64,
	allow: impl FnOnce() -> Result<()>,
) -> Result<Added> {
	let folder = name.folder( repo );
	let mut held = hold( &folder , name , from , most )?;
	let size = held.size;
	let path = name.path( repo );
	let _placing = Placing::enter( &path );
	match fs::symlink_metadata( &path ) {
		Ok( facts ) if facts.is_file() && facts.len() == size => return Ok( Added::Known ),
		Ok( _ ) => return Err( conflict( "the repo has another file by this name" ).into() ),
		Err( err ) if err.kind() == io::ErrorKind::NotFound => {}
		Err( err ) => return Err( err.into() ),
	}
	allow()?;
	fs::rename( &held.path , &path ).with_context( || format!( "placing {}" , path.display() ) )?;
	held.unfinished.0 = None;
	// Not every file system can sync a folder, and exFAT is one.
	#[cfg( unix )]
	let _ = File::open( &folder ).and_then( |folder| folder.sync_all() );
	Ok( Added::New( size ) )
}

// ---------------------------------------------------------------------------
// Whole copies

/// The content of a file, or `None` when it does not have the hash of its name.
pub fn whole( repo: &Path , name: &Name ) -> Result<Option<Vec<u8>>> {
	let path = name.path( repo );
	let content = fs::read( &path ).with_context( || format!( "reading {}" , path.display() ) )?;
	Ok( ( hex::encode( Sha256::digest( &content ) ) == name.id ).then_some( content ) )
}

/// Reads a file back from the drive, and says whether it has the hash of its
/// name.
pub fn is_sound( repo: &Path , name: &Name ) -> Result<bool> {
	let path = name.path( repo );
	let mut file = File::open( &path ).with_context( || format!( "reading {}" , path.display() ) )?;
	disk::forget_cached( &file );
	let ( mut hash , mut piece ) = ( Sha256::new() , vec![ 0; PIECE ] );
	loop {
		match file.read( &mut piece ).with_context( || format!( "reading {}" , path.display() ) )? {
			0 => break,
			read => hash.update( &piece[ ..read ] ),
		}
	}
	Ok( hex::encode( hash.finalize() ) == name.id )
}

/// Adds a file to a copy that has no config yet, so is no repo to anyone.
pub fn add_to_copy( copy: &Path , name: &Name , content: &[ u8 ] ) -> Result<()> {
	// Never made here: with its drive gone, it would be on whatever is below.
	if !copy.is_dir() {
		return Err( unavailable( "the new drive is not connected" ).into() );
	}
	if disk::space( copy ).is_some_and( |space| space.free_bytes < HEADROOM ) {
		return Err( refuse( 413 , "the new drive is almost full" ).into() );
	}
	receive( copy , name , content , u64::MAX , || Ok( () ) ).map( |_| () )
}

/// Makes a repo of a copy that has all of its files.
pub fn add_config( copy: &Path , content: &[ u8 ] ) -> Result<()> {
	for kind in [ Kind::Data , Kind::Index , Kind::Snapshot , Kind::Key , Kind::Lock ] {
		fs::create_dir_all( copy.join( kind.folder() ) )?;
	}
	let ( aside , path ) = ( copy.join( format!( "config{UNFINISHED}" ) ) , copy.join( "config" ) );
	let mut file = File::create( &aside ).with_context( || format!( "writing {}" , aside.display() ) )?;
	file.write_all( content )?;
	file.sync_all()?;
	disk::forget_cached( &file );
	if fs::read( &aside )? != content {
		anyhow::bail!( "the config did not read back as it was written" );
	}
	fs::rename( &aside , &path )?;
	#[cfg( unix )]
	let _ = File::open( copy ).and_then( |folder| folder.sync_all() );
	Ok( () )
}

/// Removes one file of a copy that is not the repo.
pub fn remove_from_copy( copy: &Path , name: &Name ) -> Result<()> {
	let path = name.path( copy );
	match fs::remove_file( &path ) {
		Err( err ) if err.kind() != io::ErrorKind::NotFound => {
			Err( err ).with_context( || format!( "deleting {}" , path.display() ) )
		}
		_ => Ok( () ),
	}
}

/// Removes the folders of a copy whose files are gone, and what uploads left in
/// them. A folder with anything else in it stays: answers how many such files
/// there are.
pub fn remove_folders( copy: &Path ) -> Result<u64> {
	let mut folders = vec![ copy.to_path_buf() ];
	let below = |folder: &Path| fs::read_dir( folder ).into_iter().flatten().flatten();
	folders.extend( [ "keys" , "snapshots" , "index" , "locks" , "data" ].map( |name| copy.join( name ) ) );
	for entry in below( &copy.join( "data" ) ) {
		let name = entry.file_name().into_string().unwrap_or_default();
		if name.len() == 2 && name.bytes().all( |byte| byte.is_ascii_hexdigit() ) && entry.file_type()?.is_dir() {
			folders.push( entry.path() );
		}
	}
	for folder in folders.iter().rev() {
		for entry in below( folder ) {
			let name = entry.file_name().into_string().unwrap_or_default();
			if name.split_once( UNFINISHED ).is_some_and( |( id , _ )| is_id( id ) || id == "config" ) {
				fs::remove_file( entry.path() )?;
			}
		}
		// It fails for one that is not empty.
		let _ = fs::remove_dir( folder );
	}
	Ok( count_files( copy ) )
}

fn count_files( folder: &Path ) -> u64 {
	let entries = fs::read_dir( folder ).into_iter().flatten().flatten();
	entries.map( |entry| if entry.file_type().is_ok_and( |kind| kind.is_dir() ) { count_files( &entry.path() ) } else { 1 } ).sum()
}

/// Removes a lock. The caller has checked that this run made it.
pub fn remove_lock( repo: &Path , name: &Name ) -> Result<()> {
	if name.kind != Kind::Lock {
		return Err( invalid( "only a lock can be removed" ).into() );
	}
	match fs::remove_file( name.path( repo ) ) {
		Err( err ) if err.kind() != io::ErrorKind::NotFound => Err( err.into() ),
		_ => Ok( () ),
	}
}

/// Removes what uploads left behind when this program was ended in the middle
/// of them.
pub fn sweep( repo: &Path ) {
	let below = fs::read_dir( repo.join( "data" ) ).into_iter().flatten().flatten().map( |entry| entry.path() );
	let folders = [ "snapshots" , "index" , "locks" ].map( |name| repo.join( name ) );
	for entry in folders.into_iter().chain( below ).filter_map( |folder| fs::read_dir( folder ).ok() ).flatten().flatten() {
		let name = entry.file_name().into_string().unwrap_or_default();
		let is_ours = name.split_once( UNFINISHED ).is_some_and( |( id , _ )| is_id( id ) );
		let is_old = || {
			let changed = entry.metadata().and_then( |facts| facts.modified() ).ok()?;
			Some( SystemTime::now().duration_since( changed ).ok()? > UNFINISHED_KEPT )
		};
		if is_ours && is_old() == Some( true ) {
			let _ = fs::remove_file( entry.path() );
		}
	}
}

#[cfg( test )]
mod tests {
	use super::*;
	use crate::errors::Refusal;

	fn add_with( repo: &Path , name: &Name , from: impl Read , free: Option<u64> ) -> Result<Added> {
		super::add_with( repo , name , from , free , || Ok( () ) )
	}

	fn repo() -> tempfile::TempDir {
		let folder = tempfile::tempdir().unwrap();
		for name in [ "keys" , "snapshots" , "index" , "data" , "locks" ] {
			fs::create_dir( folder.path().join( name ) ).unwrap();
		}
		fs::write( folder.path().join( "config" ) , "config" ).unwrap();
		folder
	}

	fn named( kind: &str , content: &[ u8 ] ) -> Name {
		Name::new( kind , &encryption::sha256_hex( content ) ).unwrap()
	}

	fn status<T>( result: Result<T> ) -> u16 {
		result.err().unwrap().downcast_ref::<Refusal>().unwrap().status
	}

	fn files( folder: &Path ) -> usize {
		fs::read_dir( folder ).map_or( 0 , |entries| entries.count() )
	}

	/// Half of it, and then the connection breaks.
	struct Cut( bool );

	impl Read for Cut {
		fn read( &mut self , into: &mut [ u8 ] ) -> io::Result<usize> {
			if std::mem::replace( &mut self.0 , true ) {
				return Err( io::Error::other( "gone" ) );
			}
			into[ 0 ] = b'x';
			Ok( 1 )
		}
	}

	#[test]
	fn a_file_does_not_count_once_it_is_no_longer_allowed() {
		let folder = repo();
		let name = named( "data" , b"hello" );
		let refused = super::add_with( folder.path() , &name , &b"hello"[ .. ] , None , || Err( refuse( 410 , "over" ).into() ) );
		assert_eq!( status( refused ) , 410 );
		assert_eq!( list( folder.path() , Kind::Data ).unwrap() , [] );
		assert_eq!( files( &folder.path().join( "data" ).join( &name.id()[ ..2 ] ) ) , 0 );
	}

	#[test]
	fn a_file_is_added_read_and_listed() {
		let folder = repo();
		let name = named( "data" , b"hello" );
		assert_eq!( add_with( folder.path() , &name , &b"hello"[ .. ] , None ).unwrap() , Added::New( 5 ) );
		assert!( folder.path().join( "data" ).join( &name.id()[ ..2 ] ).join( name.id() ).is_file() );
		assert_eq!( add_with( folder.path() , &name , &b"hello"[ .. ] , None ).unwrap() , Added::Known );
		assert_eq!( list( folder.path() , Kind::Data ).unwrap() , [ ( name.id().to_string() , 5 ) ] );
		let mut text = String::new();
		read( folder.path() , &name , 1 , Some( 3 ) ).unwrap().read_to_string( &mut text ).unwrap();
		assert_eq!( text , "ell" );
		for ( offset , length ) in [ ( 3 , Some( 3 ) ) , ( 6 , None ) , ( u64::MAX , Some( 2 ) ) ] {
			assert_eq!( status( read( folder.path() , &name , offset , length ) ) , 400 );
		}
		assert_eq!( size( folder.path() , &name ).unwrap() , 5 );
		assert_eq!( status( size( folder.path() , &named( "data" , b"other" ) ) ) , 404 );
	}

	#[test]
	fn a_file_that_is_not_whole_leaves_nothing() {
		let folder = repo();
		let name = named( "index" , b"hello" );
		assert_eq!( status( add_with( folder.path() , &name , &b"hellO"[ .. ] , None ) ) , 400 );
		assert_eq!( status( add_with( folder.path() , &name , Cut( false ) , None ) ) , 400 );
		assert_eq!( status( add_with( folder.path() , &name , io::repeat( 0 ).take( MOST_BYTES + 1 ) , None ) ) , 413 );
		assert_eq!( files( &folder.path().join( "index" ) ) , 0 );
	}

	#[test]
	fn a_file_that_is_there_is_never_replaced() {
		let folder = repo();
		let name = named( "snapshots" , b"hello" );
		let path = folder.path().join( "snapshots" ).join( name.id() );
		fs::write( &path , "damaged file" ).unwrap();
		assert_eq!( status( add_with( folder.path() , &name , &b"hello"[ .. ] , None ) ) , 409 );
		assert_eq!( fs::read_to_string( path ).unwrap() , "damaged file" );
		assert_eq!( files( &folder.path().join( "snapshots" ) ) , 1 );
	}

	#[test]
	fn a_backup_adds_no_key_or_config() {
		let folder = repo();
		assert_eq!( status( add_with( folder.path() , &named( "keys" , b"k" ) , &b"k"[ .. ] , None ) ) , 400 );
		let config = Name::new( "config" , "config" ).unwrap();
		assert_eq!( status( add_with( folder.path() , &config , &b"k"[ .. ] , None ) ) , 400 );
		assert_eq!( fs::read_to_string( folder.path().join( "config" ) ).unwrap() , "config" );
	}

	#[test]
	fn a_name_leads_nowhere_else() {
		let id = "a".repeat( 64 );
		for ( kind , name ) in [
			( "data" , "../../../etc/passwd" ) , ( "data" , "" ) , ( "locks" , "config" ) , ( "config" , id.as_str() ),
			( "index" , &id.to_uppercase() ) , ( "index" , &id[ 1.. ] ) , ( "../data" , &id ) , ( "" , &id ),
		] {
			assert!( Name::new( kind , name ).is_err() , "{kind}/{name}" );
		}
	}

	#[test]
	fn only_a_lock_is_removed() {
		let folder = repo();
		let ( lock , pack ) = ( named( "locks" , b"lock" ) , named( "data" , b"pack" ) );
		// A drive that is almost full still takes a lock.
		add_with( folder.path() , &lock , &b"lock"[ .. ] , Some( 10 ) ).unwrap();
		assert_eq!( status( add_with( folder.path() , &pack , &b"pack"[ .. ] , Some( HEADROOM - 1 ) ) ) , 413 );
		add_with( folder.path() , &pack , &b"pack"[ .. ] , Some( HEADROOM ) ).unwrap();
		remove_lock( folder.path() , &lock ).unwrap();
		remove_lock( folder.path() , &lock ).unwrap();
		assert_eq!( status( remove_lock( folder.path() , &pack ) ) , 400 );
		assert_eq!( list( folder.path() , Kind::Lock ).unwrap().len() , 0 );
		assert_eq!( list( folder.path() , Kind::Data ).unwrap().len() , 1 );
	}

	#[test]
	fn an_unplugged_drive_gets_nothing() {
		let folder = tempfile::tempdir().unwrap();
		let name = named( "data" , b"hello" );
		assert_eq!( status( add_with( folder.path() , &name , &b"hello"[ .. ] , None ) ) , 503 );
		assert_eq!( files( folder.path() ) , 0 );
	}

	#[test]
	fn two_uploads_of_one_file_do_not_cross() {
		let folder = repo();
		let content = vec![ 7u8; 1 << 20 ];
		let name = named( "data" , &content );
		let added: Vec<Added> = std::thread::scope( |scope| {
			let threads: Vec<_> = ( 0..8 )
				.map( |_| scope.spawn( || add_with( folder.path() , &name , &content[ .. ] , None ).unwrap() ) )
				.collect();
			threads.into_iter().map( |thread| thread.join().unwrap() ).collect()
		});
		assert_eq!( added.iter().filter( |one| matches!( one , Added::New( _ ) ) ).count() , 1 );
		assert_eq!( files( &folder.path().join( "data" ).join( &name.id()[ ..2 ] ) ) , 1 );
	}

	#[test]
	fn old_leftovers_are_swept_and_nothing_else() {
		let folder = repo();
		let id = "b".repeat( 64 );
		let index = folder.path().join( "index" );
		let old = SystemTime::now() - UNFINISHED_KEPT * 2;
		for name in [ format!( "{id}{UNFINISHED}abc" ) , id.clone() , format!( "note{UNFINISHED}x" ) ] {
			fs::write( index.join( &name ) , "x" ).unwrap();
			File::options().write( true ).open( index.join( &name ) ).unwrap().set_modified( old ).unwrap();
		}
		fs::write( index.join( format!( "{id}{UNFINISHED}new" ) ) , "x" ).unwrap();
		sweep( folder.path() );
		assert_eq!( files( &index ) , 3 );
		assert!( !index.join( format!( "{id}{UNFINISHED}abc" ) ).exists() );
	}
}

//! The slots: numbered folders that drives are mounted in, and the repos on
//! those drives.

use std::collections::VecDeque;
use std::fs;
use std::path::{ Path , PathBuf };

use crate::config::{ Config , IN_CONTAINER };
use crate::{ disk , encryption };

/// Where docker/run.sh mounts the slots folder.
pub const CONTAINER_SLOTS: &str = "/slots";
pub const COUNT: u32 = 10;
/// How far below a slot a repo is looked for.
pub const DEPTH: usize = 4;
/// How many folders one search opens. Folders near the top come first.
const MOST_FOLDERS: usize = 5000;
/// A repo's config file is a few hundred bytes.
const CONFIG_LIMIT: u64 = 64 * 1024;

/// A repo on a drive in a slot.
#[derive( Debug , Clone , PartialEq )]
pub struct OnDrive {
	pub slot: u32,
	/// Below the slots folder: `1/backups/photos`.
	pub path: String,
	pub folder: PathBuf,
	pub fingerprint: String,
}

/// A slot with something in it.
#[derive( Debug , Clone , PartialEq )]
pub struct Slot {
	pub number: u32,
	/// The drive could be written to from here.
	pub writable: bool,
	/// A repo can be made on it. Unlike `writable` it is also right outside the
	/// container.
	pub takes_repos: bool,
	pub free_bytes: Option<u64>,
}

#[derive( Debug , Clone , Default , PartialEq )]
pub struct Drives {
	pub slots: Vec<Slot>,
	pub repos: Vec<OnDrive>,
	/// There were too many folders to look in all of them.
	pub cut: bool,
}

/// `docker.slots_dir` as the config may have it.
pub fn valid_root( text: &str ) -> bool {
	text.is_empty()
		|| ( ( text.starts_with( '/' ) || text.starts_with( "~/" ) )
			&& text.trim_end_matches( '/' ).len() > 1
			&& !text.contains( [ ':' , '\n' , '\r' , '\t' ] ) )
}

/// The slots folder as this process sees it.
pub fn root( config: &Config ) -> Option<PathBuf> {
	let named = config.docker.slots_dir.as_str();
	if named.is_empty() {
		return None;
	}
	if IN_CONTAINER {
		return Some( CONTAINER_SLOTS.into() );
	}
	match named.strip_prefix( "~/" ) {
		Some( rest ) => Some( std::env::home_dir()?.join( rest ) ),
		None => Some( named.into() ),
	}
}

/// What tells one repo from another without its password: every repo's config
/// file is sealed under a key and a nonce of its own.
pub fn fingerprint( folder: &Path ) -> Option<String> {
	let file = folder.join( "config" );
	let facts = fs::symlink_metadata( &file ).ok()?;
	if !facts.is_file() || facts.len() > CONFIG_LIMIT {
		return None;
	}
	Some( encryption::sha256_hex( &fs::read( &file ).ok()? ) )
}

/// Whether docker/slots.sh mounted the drive a folder is on to be written to.
/// Outside the container a drive is the user's own.
pub fn may_write( folder: &Path ) -> bool {
	if !IN_CONTAINER {
		return true;
	}
	let number = folder.strip_prefix( CONTAINER_SLOTS ).ok().and_then( |below| below.components().next() );
	number.is_some_and( |number| {
		Path::new( CONTAINER_SLOTS ).join( format!( ".writable-{}" , number.as_os_str().display() ) ).is_file()
	})
}

fn is_real_folder( path: &Path ) -> bool {
	fs::symlink_metadata( path ).is_ok_and( |facts| facts.is_dir() )
}

fn looks_like_a_repo( folder: &Path ) -> bool {
	folder.join( "config" ).is_file()
		&& [ "keys" , "snapshots" , "index" , "data" ].iter().all( |name| is_real_folder( &folder.join( name ) ) )
}

/// An empty folder is a slot without a drive, unless docker/slots.sh mounted a
/// new one there to be written to. Only in the container is there a mark of it.
fn has_drive( is_empty: bool , takes_repos: bool , in_container: bool ) -> bool {
	!is_empty || ( in_container && takes_repos )
}

/// Looks for repos in every slot. Links are not followed, so nothing outside
/// the slots folder is ever found.
pub fn look( root: &Path ) -> Drives {
	let mut found = Drives::default();
	let mut waiting: VecDeque<( u32 , usize , PathBuf , String )> = VecDeque::new();
	for number in 1..=COUNT {
		let folder = root.join( number.to_string() );
		if !is_real_folder( &folder ) {
			continue;
		}
		let Ok( mut inside ) = fs::read_dir( &folder ) else { continue };
		let read_only = disk::is_read_only( &folder );
		let takes_repos = read_only != Some( true ) && may_write( &folder );
		if !has_drive( inside.next().is_none() , takes_repos , IN_CONTAINER ) {
			continue;
		}
		// Outside the container the drive is the user's own, writable as ever.
		let writable = IN_CONTAINER && read_only == Some( false );
		found.slots.push( Slot {
			number,
			writable,
			takes_repos,
			free_bytes: disk::space( &folder ).map( |space| space.free_bytes ),
		});
		waiting.push_back( ( number , 0 , folder , number.to_string() ) );
	}
	let mut opened = 0;
	while let Some( ( slot , depth , folder , path ) ) = waiting.pop_front() {
		if looks_like_a_repo( &folder ) {
			if let Some( fingerprint ) = fingerprint( &folder ) {
				found.repos.push( OnDrive { slot , path , folder , fingerprint } );
			}
			continue;
		}
		if depth == DEPTH {
			continue;
		}
		if opened == MOST_FOLDERS {
			found.cut = true;
			break;
		}
		opened += 1;
		for entry in fs::read_dir( &folder ).into_iter().flatten().flatten() {
			let Ok( name ) = entry.file_name().into_string() else { continue };
			// What systems keep for themselves: .Trashes, $RECYCLE.BIN.
			if name.starts_with( [ '.' , '$' ] ) || !entry.file_type().is_ok_and( |kind| kind.is_dir() ) {
				continue;
			}
			waiting.push_back( ( slot , depth + 1 , folder.join( &name ) , format!( "{path}/{name}" ) ) );
		}
	}
	found.repos.sort_by( |a , b| ( a.slot , &a.path ).cmp( &( b.slot , &b.path ) ) );
	found
}

/// Changes when a drive is mounted or unmounted. Reading it wakes no drive.
/// Empty where the system has no such list.
pub fn mounts( root: &Path ) -> String {
	let below = format!( " {}/" , root.display() );
	fs::read_to_string( "/proc/self/mountinfo" )
		.unwrap_or_default()
		.lines()
		.filter( |line| line.contains( &below ) )
		.collect::<Vec<_>>()
		.join( "\n" )
}

#[cfg( test )]
mod tests {
	use super::*;

	fn repo( folder: &Path , config: &str ) {
		for name in [ "keys" , "snapshots" , "index" , "data" ] {
			fs::create_dir_all( folder.join( name ) ).unwrap();
		}
		fs::write( folder.join( "config" ) , config ).unwrap();
	}

	fn paths( root: &Path ) -> Vec<String> {
		look( root ).repos.into_iter().map( |repo| repo.path ).collect()
	}

	#[test]
	fn finds_the_repos_of_every_slot() {
		let folder = tempfile::tempdir().unwrap();
		let root = folder.path();
		repo( &root.join( "1/RESTIC/School" ) , "a" );
		repo( &root.join( "1/RESTIC/Notes" ) , "b" );
		repo( &root.join( "10" ) , "c" );
		fs::create_dir_all( root.join( "3" ) ).unwrap();
		// Not a slot, too deep, inside another repo, and a system folder.
		repo( &root.join( "11/x" ) , "d" );
		repo( &root.join( "2/a/b/c/d/e" ) , "e" );
		repo( &root.join( "10/data/x" ) , "f" );
		repo( &root.join( "2/.Trashes/x" ) , "g" );
		assert_eq!( paths( root ) , [ "1/RESTIC/Notes" , "1/RESTIC/School" , "10" ] );
		assert_eq!( look( root ).slots.iter().map( |slot| slot.number ).collect::<Vec<_>>() , [ 1 , 2 , 10 ] );
	}

	#[test]
	fn an_empty_slot_counts_when_a_new_drive_was_mounted_to_be_written_to() {
		assert!( has_drive( true , true , true ) );
		assert!( !has_drive( true , false , true ) );
		assert!( !has_drive( true , true , false ) );
		assert!( has_drive( false , false , true ) && has_drive( false , false , false ) );
	}

	#[cfg( unix )]
	#[test]
	fn never_leaves_the_slots() {
		use std::os::unix::fs::symlink;

		let folder = tempfile::tempdir().unwrap();
		let root = folder.path().join( "slots" );
		repo( &folder.path().join( "outside/secret" ) , "a" );
		fs::create_dir_all( root.join( "1" ) ).unwrap();
		symlink( folder.path().join( "outside" ) , root.join( "1/link" ) ).unwrap();
		symlink( folder.path().join( "outside" ) , root.join( "2" ) ).unwrap();
		repo( &root.join( "3/real" ) , "b" );
		fs::remove_file( root.join( "3/real/config" ) ).unwrap();
		symlink( folder.path().join( "outside/secret/config" ) , root.join( "3/real/config" ) ).unwrap();
		assert!( paths( &root ).is_empty() );
	}

	#[test]
	fn the_folder_is_a_whole_path() {
		for good in [ "" , "/mnt/slots" , "~/restic-slots" ] {
			assert!( valid_root( good ) , "{good}" );
		}
		for bad in [ "slots" , "./slots" , "/" , "~/" , "/a:/b" , "/a\nb" , "~root/x" ] {
			assert!( !valid_root( bad ) , "{bad}" );
		}
	}
}

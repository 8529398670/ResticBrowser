//! How much room each repo takes on its drive. Counting wakes the drive, so a
//! repo is only counted again when it has changed.

use std::collections::HashMap;
use std::fs;
use std::path::{ Path , PathBuf };
use std::sync::Mutex;
use std::sync::atomic::{ AtomicBool , Ordering };
use std::time::SystemTime;

use super::library::lock;

/// The dates and lengths of two folders that every change to a repo touches. A
/// copy can keep the dates, and then the lengths tell.
type Stamp = [ ( Option<SystemTime> , usize ); 2 ];

#[derive( Default )]
pub struct Sizes {
	known: Mutex<HashMap<PathBuf , ( Stamp , u64 )>>,
}

impl Sizes {
	pub fn of( &self , repo: &Path ) -> Option<u64> {
		lock( &self.known ).get( repo ).map( |( _ , bytes )| *bytes )
	}

	/// Counts the repos that changed, and answers how many. What is gone is
	/// kept: its drive may come back.
	pub fn refresh( &self , repos: &[ PathBuf ] , stop: &AtomicBool ) -> usize {
		let mut counted = 0;
		for repo in repos {
			let Some( stamp ) = stamp( repo ) else { continue };
			if lock( &self.known ).get( repo ).is_some_and( |( old , _ )| *old == stamp ) {
				continue;
			}
			let Some( bytes ) = count( repo , stop ) else { continue };
			lock( &self.known ).insert( repo.clone() , ( stamp , bytes ) );
			counted += 1;
		}
		counted
	}
}

fn stamp( repo: &Path ) -> Option<Stamp> {
	let one = |name: &str| {
		let folder = repo.join( name );
		Some( ( fs::metadata( &folder ).ok()?.modified().ok() , fs::read_dir( &folder ).ok()?.count() ) )
	};
	Some( [ one( "index" )? , one( "snapshots" )? ] )
}

/// Nothing when it was stopped or could not read all of it.
fn count( repo: &Path , stop: &AtomicBool ) -> Option<u64> {
	let mut total = 0;
	let mut folders = vec![ repo.to_path_buf() ];
	while let Some( folder ) = folders.pop() {
		if stop.load( Ordering::Relaxed ) {
			return None;
		}
		for entry in fs::read_dir( folder ).ok()? {
			let entry = entry.ok()?;
			// A file that restic has just deleted counts for nothing.
			let Ok( facts ) = entry.metadata() else { continue };
			if facts.is_dir() {
				folders.push( entry.path() );
			} else if facts.is_file() {
				total += facts.len();
			}
		}
	}
	Some( total )
}

#[cfg( test )]
mod tests {
	use super::*;

	#[test]
	fn a_repo_is_counted_again_only_when_it_changed() {
		let folder = tempfile::tempdir().unwrap();
		let repo = folder.path().to_path_buf();
		for name in [ "index" , "snapshots" , "data/00" ] {
			fs::create_dir_all( repo.join( name ) ).unwrap();
		}
		fs::write( repo.join( "data/00/pack" ) , [ 0; 100 ] ).unwrap();
		let ( sizes , stop ) = ( Sizes::default() , AtomicBool::new( false ) );
		let repos = [ repo.clone() , folder.path().join( "gone" ) ];
		assert_eq!( sizes.of( &repo ) , None );
		assert_eq!( ( sizes.refresh( &repos , &stop ) , sizes.of( &repo ) ) , ( 1 , Some( 100 ) ) );
		assert_eq!( sizes.refresh( &repos , &stop ) , 0 );
		fs::write( repo.join( "index/one" ) , [ 0; 10 ] ).unwrap();
		assert_eq!( ( sizes.refresh( &repos , &stop ) , sizes.of( &repo ) ) , ( 1 , Some( 110 ) ) );
	}
}

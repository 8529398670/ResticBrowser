//! The repos of `config.yaml`, their indexes, and the scans that keep those
//! current.

use std::path::Path;
use std::sync::atomic::{ AtomicBool , AtomicU64 , Ordering };
use std::sync::{ Arc , Mutex , MutexGuard };

use super::runner::Runner;
use super::settings::{ self , RepoEntry };
use super::reader;
use crate::config::{ Config , IN_CONTAINER };
use crate::encryption::Key;
use crate::errors::{ Result , not_found };
use crate::index::Index;
use crate::index::scan::{ self , Outcome , Watch };

/// Told to pages when a repo or a scan changed.
pub const TOPIC: &str = "repos";
/// A folder can be thousands deep, and each level is one call.
const SCAN_STACK: usize = 256 << 20;

pub struct Repo {
	pub entry: RepoEntry,
	/// Missing when the index could not be opened; `problem` says why.
	pub index: Option<Arc<Index>>,
	problem: Mutex<Option<String>>,
	/// Held for the length of a scan.
	turn: Mutex<()>,
	scanning: AtomicBool,
	folders_read: AtomicU64,
}

impl Repo {
	pub fn is_connected( &self ) -> bool {
		reader::is_connected( &self.entry.folder() )
	}

	pub fn is_scanning( &self ) -> bool {
		self.scanning.load( Ordering::Relaxed )
	}

	pub fn folders_read( &self ) -> u64 {
		self.folders_read.load( Ordering::Relaxed )
	}

	/// Why the last scan did not work, if it did not.
	pub fn problem( &self ) -> Option<String> {
		lock( &self.problem ).clone()
	}
}

pub struct Library {
	repos: Vec<Arc<Repo>>,
	pub runner: Runner,
	stop: AtomicBool,
}

fn lock<T>( mutex: &Mutex<T> ) -> MutexGuard<'_ , T> {
	mutex.lock().unwrap_or_else( |err| err.into_inner() )
}

impl Library {
	pub fn open( config: &Config , app_dir: &Path , root: &Key ) -> Library {
		let folder = app_dir.join( "restic" );
		// Checked when the file was read, so nothing is wrong with them here.
		let entries = settings::read( &config.restic.repos ).unwrap_or_default();
		let repos = entries
			.into_iter()
			.map( |entry| {
				let file = folder.join( "index" ).join( format!( "{}.db" , entry.name ) );
				let key = root.subkey( &format!( "restic-index-{}" , entry.name ) );
				let ( index , problem ) = match Index::open( &file , &key , config.server.encrypt_at_rest ) {
					Ok( index ) => ( Some( Arc::new( index ) ) , None ),
					Err( err ) => ( None , Some( format!( "opening the index: {err:#}" ) ) ),
				};
				Arc::new( Repo {
					entry,
					index,
					problem: Mutex::new( problem ),
					turn: Mutex::default(),
					scanning: AtomicBool::new( false ),
					folders_read: AtomicU64::new( 0 ),
				})
			})
			.collect();
		let binary = if IN_CONTAINER { "/usr/local/bin/restic" } else { &config.restic.binary };
		let most = usize::try_from( config.restic.max_processes ).unwrap_or( 1 );
		Library { repos , runner: Runner::new( binary , folder.join( "cache" ) , most ) , stop: AtomicBool::new( false ) }
	}

	pub fn repos( &self ) -> &[ Arc<Repo> ] {
		&self.repos
	}

	pub fn get( &self , name: &str ) -> Result<&Arc<Repo>> {
		let found = self.repos.iter().find( |repo| repo.entry.name == name );
		found.ok_or_else( || not_found( "no such repo" ).into() )
	}

	/// Ends the running scans soon. What they wrote stays.
	pub fn stop( &self ) {
		self.stop.store( true , Ordering::Relaxed );
	}

	/// Brings one repo's index up to date. Answers `None` when a scan of it is
	/// already running.
	pub fn refresh( &self , repo: &Repo , changed: &( dyn Fn() + Sync ) ) -> Result<Option<Outcome>> {
		let Some( index ) = &repo.index else {
			anyhow::bail!( repo.problem().unwrap_or_default() );
		};
		let Ok( _turn ) = repo.turn.try_lock() else { return Ok( None ) };
		repo.folders_read.store( 0 , Ordering::Relaxed );
		repo.scanning.store( true , Ordering::Relaxed );
		changed();
		let progress = |read| {
			repo.folders_read.store( read , Ordering::Relaxed );
			changed();
		};
		let watch = Watch { stop: &self.stop , progress: &progress };
		let work = || -> Result<Outcome> {
			let opened = reader::open( &repo.entry.folder() , &repo.entry.password() )?;
			scan::refresh( index , opened , &watch )
		};
		let result = std::thread::scope( |scope| {
			let thread = std::thread::Builder::new().stack_size( SCAN_STACK ).spawn_scoped( scope , work )?;
			thread.join().unwrap_or_else( |_| Err( anyhow::anyhow!( "the scan ended in a panic" ) ) )
		});
		repo.scanning.store( false , Ordering::Relaxed );
		*lock( &repo.problem ) = result.as_ref().err().map( |err| format!( "{err:#}" ) );
		changed();
		result.map( Some )
	}

	/// Brings every index up to date, one after the other.
	pub fn refresh_all( &self , changed: &( dyn Fn() + Sync ) ) -> Result<String> {
		let ( mut notes , mut problems ) = ( Vec::new() , Vec::new() );
		for repo in &self.repos {
			let name = &repo.entry.name;
			match self.refresh( repo , changed ) {
				Ok( Some( done ) ) if done == Outcome::default() => {}
				Ok( Some( done ) ) => {
					notes.push( format!( "{name}: {} snapshots added, {} removed" , done.added , done.removed ) );
				}
				Ok( None ) => notes.push( format!( "{name}: a scan is already running" ) ),
				Err( err ) => problems.push( format!( "{name}: {err:#}" ) ),
			}
		}
		if !problems.is_empty() {
			anyhow::bail!( problems.join( "; " ) );
		}
		Ok( if notes.is_empty() { "nothing new".into() } else { notes.join( "; " ) } )
	}
}

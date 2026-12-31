//! Imports the files of a remote or a drive into a repo. Each file goes from
//! there into the repo as it is read; no copy of it is made on the way.
//!
//! Like a merge it goes in steps, whose snapshots are not put in the repo, so
//! one that was cut off goes on. The last snapshot is what a new run compares
//! with: a file of the same size and date is not read again.

mod source;

use std::path::{ Path , PathBuf };
use std::sync::atomic::{ AtomicBool , AtomicU64 , Ordering };
use std::sync::{ Arc , Mutex , MutexGuard };

use anyhow::{ Context , bail };
use rustic_core::BackupOptions;
use rustic_core::repofile::SnapshotFile;

pub use self::source::{ Kind , SAME_NAME , patterns };
use self::source::{ From , Leave , Source , Step };
use super::files::Files;
use super::junk;
use super::library::{ Library , Repo };
use super::merge::target::Target;
use super::names;
use super::pace::Pace;
use super::places::Place;
use super::reader;
use crate::errors::{ Result , conflict , invalid_field };
use crate::models::imports::{ self , Import };
use crate::models::merges::{ self , State };
use crate::remotes::Failed;
use crate::time::Time;

/// Told to pages when an import changed or went on.
pub const TOPIC: &str = "imports";
/// About how many bytes one step reads. A connection is slower than a drive, so
/// it is less than in a merge.
const STEP: u64 = 5_000_000_000;
/// A folder can be thousands deep, and each level is one call.
const STACK: usize = 256 << 20;
/// A remote that does not answer is not asked again before. Some lock an account
/// after a few wrong passwords.
const RETRY_MINUTES: i64 = 10;

fn lock<T>( mutex: &Mutex<T> ) -> MutexGuard<'_ , T> {
	mutex.lock().unwrap_or_else( |err| err.into_inner() )
}

/// The import that runs, as other threads see it.
pub struct Live {
	pub id: String,
	stop: AtomicBool,
	/// The owner stopped it, and not the end of this program.
	by_owner: AtomicBool,
	file: Mutex<String>,
	/// Since the record was last saved.
	pub files: AtomicU64,
	pub bytes: AtomicU64,
	pub written: AtomicU64,
	/// Folders that were listed.
	pub folders: AtomicU64,
	/// How far the run is through all there is, with what did not have to be read.
	pub done_files: AtomicU64,
	pub done_bytes: AtomicU64,
	/// All there is, files and bytes, once it is counted.
	total: Mutex<Option<( u64 , u64 )>>,
	pace: Pace,
	changed: Arc<dyn Fn() + Send + Sync>,
}

impl Live {
	pub fn is_stopping( &self ) -> bool {
		self.stop.load( Ordering::Relaxed )
	}

	pub fn file( &self ) -> String {
		lock( &self.file ).clone()
	}

	/// Bytes in a second.
	pub fn speed( &self ) -> Option<u64> {
		self.pace.speed()
	}

	pub fn total( &self ) -> Option<( u64 , u64 )> {
		*lock( &self.total )
	}

	fn counted( &self , files: u64 , bytes: u64 ) {
		*lock( &self.total ) = Some( ( files , bytes ) );
		( self.changed )();
	}

	fn tell( &self ) {
		if self.pace.is_due() {
			( self.changed )();
		}
	}

	fn reads( &self , path: &str ) {
		*lock( &self.file ) = path.to_string();
	}

	fn read( &self , bytes: u64 ) {
		self.bytes.fetch_add( bytes , Ordering::Relaxed );
		self.pace.add( bytes );
		self.tell();
	}
}

/// The running import, if one is.
#[derive( Default )]
pub struct Importer {
	running: Mutex<Option<Arc<Live>>>,
}

impl Importer {
	pub fn live( &self , id: &str ) -> Option<Arc<Live>> {
		lock( &self.running ).clone().filter( |live| live.id == id )
	}

	/// This program ends. The import goes on at its next start.
	pub fn stop( &self ) {
		if let Some( live ) = &*lock( &self.running ) {
			live.stop.store( true , Ordering::Relaxed );
		}
	}
}

#[derive( Debug , thiserror::Error )]
#[error( "the import was stopped" )]
struct Stopped;

/// Something it needs is not there now. `soon` is for what this app notices by
/// itself, such as a drive.
#[derive( Debug , thiserror::Error )]
#[error( "{problem}" )]
struct Away {
	problem: String,
	soon: bool,
}

/// What the owner says of a new import.
pub struct Wanted<'a> {
	pub name: &'a str,
	/// Empty for a drive.
	pub remote: &'a str,
	/// On a drive it begins with the slot: `1/Photos`.
	pub folder: &'a str,
	pub repo: &'a str,
	pub put: &'a str,
	pub excludes: Vec<String>,
	/// Groups of junk.
	pub skip: Vec<String>,
	/// Files that share their name get new ones.
	pub rename: bool,
	pub at: Option<String>,
	pub zone: &'a str,
}

/// The folder in the repo, written the one way restic has.
fn put_at( text: &str ) -> Result<String> {
	let parts: Vec<&str> = text.split( '/' ).filter( |part| !part.is_empty() ).collect();
	let is_bad = |part: &&str| matches!( *part , "." | ".." ) || part.contains( char::is_control );
	if text.len() > 1000 || parts.iter().any( is_bad ) {
		return Err( invalid_field( "put" , "that is no folder" ).into() );
	}
	Ok( format!( "/{}" , parts.join( "/" ) ) )
}

impl Library {
	/// The folder on a drive that an owner named: `1/Photos`.
	pub fn drive_folder( &self , path: &str ) -> Result<PathBuf> {
		let root = self.slots().ok_or_else( || conflict( "docker.slots_dir is not set" ) )?;
		let wrong = || invalid_field( "folder" , "that folder is not on a drive in a slot" );
		let parts: Vec<&str> = path.split( '/' ).filter( |part| !part.is_empty() ).collect();
		if parts.is_empty() || parts.iter().any( |part| matches!( *part , "." | ".." ) || part.contains( '\0' ) ) {
			return Err( wrong().into() );
		}
		let folder = root.join( names::to_os( &parts.join( "/" ) ) );
		// A link could lead anywhere on this computer.
		let real = folder.canonicalize().map_err( |_| invalid_field( "folder" , "that folder is not there" ) )?;
		let slot = root.join( parts[ 0 ] ).canonicalize()?;
		if !real.starts_with( slot ) || !real.is_dir() || !self.drives().slots.iter().any( |slot| slot.number.to_string() == parts[ 0 ] ) {
			return Err( wrong().into() );
		}
		Ok( folder )
	}

	pub fn add_import( &self , wanted: Wanted ) -> Result<Import> {
		let repo = self.get_added( wanted.repo )?;
		let target = repo.folder().ok_or_else( || crate::errors::unavailable( "the drive with this repo is not connected" ) )?;
		target.check_writable()?;
		patterns( &wanted.excludes )?;
		junk::check( &wanted.skip )?;
		let put = put_at( wanted.put )?;
		let mut one = Import {
			name: wanted.name.to_string(),
			remote: wanted.remote.to_string(),
			repo: repo.entry.name.clone(),
			put,
			excludes: wanted.excludes,
			skip: wanted.skip,
			rename: wanted.rename,
			at: wanted.at,
			zone: wanted.zone.to_string(),
			..Import::default()
		};
		if wanted.remote.is_empty() {
			let folder = self.drive_folder( wanted.folder )?;
			let real = folder.canonicalize()?;
			let target = target.folder().map( |target| target.canonicalize() ).transpose()?;
			if target.is_some_and( |target| target.starts_with( &real ) || real.starts_with( &target ) ) {
				return Err( invalid_field( "folder" , "the repo itself is in that folder" ).into() );
			}
			let root = self.slots().context( "there are no slots" )?;
			one.place = Place::at( root , wanted.folder.trim_matches( '/' ) );
		} else {
			one.folder = crate::remotes::clean( wanted.folder )?;
			self.remotes.list( wanted.remote , &one.folder ).map_err( |err| match err.downcast::<Failed>() {
				Ok( failed ) => conflict( format!( "{} does not open: {}" , wanted.remote , failed.message ) ).field( "folder" ).into(),
				Err( err ) => err,
			})?;
		}
		self.store.write( |tx| {
			merges::check_free( tx , &one.repo )?;
			imports::add( tx , one )
		})
	}

	fn import_folder( &self , id: &str ) -> PathBuf {
		self.folder.join( "import" ).join( id )
	}

	/// Removes an import from the list. Its snapshots stay in the repo.
	pub fn remove_import( &self , id: &str ) -> Result<()> {
		self.store.write( |tx| imports::remove( tx , id ) )?;
		let _ = std::fs::remove_dir_all( self.import_folder( id ) );
		Ok( () )
	}

	/// A folder an owner looks into, before it is imported. `None` is the list of
	/// slots.
	pub fn source_at( &self , remote: &str , path: &str ) -> Result<Option<From>> {
		if !remote.is_empty() {
			self.remotes.get( remote )?;
			let folder = crate::remotes::clean( path )?;
			return Ok( Some( From::remote( self.remotes.clone() , remote , &folder , PathBuf::new() ) ) );
		}
		if path.trim_matches( '/' ).is_empty() { Ok( None ) } else { Ok( Some( From::Folder( self.drive_folder( path )? ) ) ) }
	}

	/// Has an import run now. A stopped or failed one goes on.
	pub fn start_import( &self , id: &str ) -> Result<Import> {
		self.store.write( |tx| imports::change( tx , id , |one| {
			match one.state {
				State::Running => return Err( conflict( "the import runs already" ).into() ),
				State::Waiting => {}
				State::Stopped | State::Failed if !one.held.is_empty() => ( one.problem , one.ended_at ) = ( String::new() , None ),
				_ => one.begin(),
			}
			( one.state , one.retry_at ) = ( State::Running , None );
			Ok( () )
		}))
	}

	/// Has an import stop: at once when it only waits, or soon when it runs.
	pub fn stop_import( &self , id: &str ) -> Result<()> {
		let running = lock( &self.imports.running );
		if let Some( live ) = running.as_ref().filter( |live| live.id == id ) {
			live.by_owner.store( true , Ordering::Relaxed );
			live.stop.store( true , Ordering::Relaxed );
			return Ok( () );
		}
		self.store.write( |tx| imports::change( tx , id , |one| {
			if !one.state.is_active() {
				return Err( conflict( "the import is not running" ).into() );
			}
			( one.state , one.problem , one.ended_at ) = ( State::Stopped , String::new() , Some( Time::now() ) );
			Ok( () )
		}))?;
		Ok( () )
	}

	/// Does every import that is due, one after the other. Answers at once when
	/// they run already.
	pub fn run_imports( &self , changed: Arc<dyn Fn() + Send + Sync> ) -> Result<String> {
		self.run_imports_by( STEP , changed )
	}

	fn run_imports_by( &self , step: u64 , changed: Arc<dyn Fn() + Send + Sync> ) -> Result<String> {
		let ( mut seen , mut notes , mut problems ) = ( Vec::new() , Vec::new() , Vec::new() );
		loop {
			let mut running = lock( &self.imports.running );
			if running.is_some() || self.stop.load( Ordering::Relaxed ) {
				break;
			}
			let next = self.store.write( |tx| {
				let next = imports::list( tx )?.into_iter().find( |one| one.is_due() && !seen.contains( &one.id ) );
				let Some( one ) = next else { return Ok( None ) };
				Ok( Some( imports::change( tx , &one.id , |one| {
					if one.state.is_active() { one.state = State::Running } else { one.begin() }
					Ok( () )
				})? ) )
			})?;
			let Some( mut one ) = next else { break };
			let live = Arc::new( Live {
				id: one.id.clone(),
				stop: AtomicBool::new( false ),
				by_owner: AtomicBool::new( false ),
				file: Mutex::default(),
				files: AtomicU64::new( 0 ),
				bytes: AtomicU64::new( 0 ),
				written: AtomicU64::new( 0 ),
				folders: AtomicU64::new( 0 ),
				done_files: AtomicU64::new( 0 ),
				done_bytes: AtomicU64::new( 0 ),
				total: Mutex::default(),
				pace: Pace::default(),
				changed: changed.clone(),
			});
			*running = Some( live.clone() );
			drop( running );
			changed();
			seen.push( one.id.clone() );
			let result = self.run_import( &mut one , &live , step );
			*lock( &self.imports.running ) = None;
			changed();
			match result {
				Ok( note ) => notes.push( note ),
				Err( err ) => problems.push( format!( "{err:#}" ) ),
			}
		}
		if !problems.is_empty() {
			bail!( problems.join( "; " ) );
		}
		Ok( if notes.is_empty() { "nothing to import".into() } else { notes.join( "; " ) } )
	}

	fn run_import( &self , one: &mut Import , live: &Arc<Live> , step: u64 ) -> Result<String> {
		let result = std::thread::scope( |scope| {
			let work = || Work { library: self , live: live.clone() , one: &mut *one }.run( step );
			let thread = std::thread::Builder::new().stack_size( STACK ).spawn_scoped( scope , work )?;
			thread.join().unwrap_or_else( |_| Err( anyhow::anyhow!( "the import ended in a panic" ) ) )
		});
		if let Ok( repo ) = self.get( &one.repo ) {
			repo.importing.store( false , Ordering::SeqCst );
		}
		match result {
			Ok( () ) => {
				( one.state , one.ended_at , one.last_success ) = ( State::Done , Some( Time::now() ) , Some( Time::now() ) );
				let _ = std::fs::remove_dir_all( self.import_folder( &one.id ) );
			}
			// At the end of this program it stays as it is, to go on at the next start.
			Err( _ ) if live.is_stopping() => {
				if live.by_owner.load( Ordering::Relaxed ) {
					( one.state , one.ended_at ) = ( State::Stopped , Some( Time::now() ) );
				}
			}
			Err( err ) => match err.downcast_ref::<Away>() {
				Some( away ) => {
					one.state = State::Waiting;
					one.problem.clone_from( &away.problem );
					one.retry_at = ( !away.soon ).then( || Time::now().plus_minutes( RETRY_MINUTES ) );
				}
				None => ( one.state , one.problem , one.ended_at ) = ( State::Failed , format!( "{err:#}" ) , Some( Time::now() ) ),
			},
		}
		self.save_import( one , live )?;
		if one.state == State::Failed {
			bail!( "importing {}: {}" , one.name , one.problem );
		}
		Ok( format!( "{}: {}" , one.name , one.state.name() ) )
	}

	/// Writes down what a run changes, and leaves what the owner may have changed
	/// meanwhile.
	fn save_import( &self , one: &mut Import , live: &Live ) -> Result<()> {
		one.files += live.files.swap( 0 , Ordering::Relaxed );
		one.bytes += live.bytes.swap( 0 , Ordering::Relaxed );
		one.written += live.written.swap( 0 , Ordering::Relaxed );
		self.store.write( |tx| imports::change( tx , &one.id , |saved| {
			let owned = saved.clone();
			*saved = Import { name: owned.name , at: owned.at , zone: owned.zone , paused: owned.paused , excludes: owned.excludes , skip: owned.skip , rename: owned.rename , ..one.clone() };
			Ok( () )
		}))?;
		Ok( () )
	}
}

/// Has the count end with the run.
struct Ended( Arc<Step> );

impl Drop for Ended {
	fn drop( &mut self ) {
		self.0.has_ended.store( true , Ordering::SeqCst );
	}
}

struct Work<'a> {
	library: &'a Library,
	live: Arc<Live>,
	one: &'a mut Import,
}

impl Work<'_> {
	fn go_on( &self ) -> Result<()> {
		if self.live.is_stopping() { Err( Stopped.into() ) } else { Ok( () ) }
	}

	fn repo( &self ) -> Result<( Arc<Repo> , Files )> {
		let repo = self.library.get_added( &self.one.repo )?;
		let away = || Away { problem: format!( "the drive with {} is not connected" , self.one.repo ) , soon: true };
		let folder = repo.folder().ok_or_else( away )?;
		Ok( ( repo , folder ) )
	}

	fn from( &self ) -> Result<From> {
		if !self.one.remote.is_empty() {
			let aside = self.library.import_folder( &self.one.id ).join( "copies" );
			return Ok( From::remote( self.library.remotes.clone() , &self.one.remote , &self.one.folder , aside ) );
		}
		let folder = self.library.folder_of( &self.one.place ).and_then( |files| files.folder().map( Path::to_path_buf ) );
		let away = || Away { problem: "the drive to import from is not connected".into() , soon: true };
		Ok( From::Folder( folder.ok_or_else( away )? ) )
	}

	/// The place to import from answers, or it says why not.
	fn look( &self , from: &From ) -> Result<()> {
		let Err( err ) = from.list( "" ) else { return Ok( () ) };
		// The folder of a drive went with its drive.
		self.from()?;
		let is_missing = err.downcast_ref::<Failed>().is_some_and( |failed| failed.is_missing )
			|| err.downcast_ref::<std::io::Error>().is_some_and( |err| err.kind() == std::io::ErrorKind::NotFound );
		if is_missing {
			bail!( "the folder to import is not there any more" );
		}
		let named = if self.one.remote.is_empty() { "the drive" } else { &self.one.remote };
		Err( Away { problem: format!( "{named} does not open: {err:#}" ) , soon: false }.into() )
	}

	fn run( &mut self , limit: u64 ) -> Result<()> {
		( self.one.problem , self.one.retry_at ) = ( String::new() , None );
		let ( repo , folder ) = self.repo()?;
		folder.check_writable()?;
		if let Err( err ) = self.library.store.read( |tx| merges::check_free( tx , &self.one.repo ) ) {
			return Err( Away { problem: format!( "{err:#}" ) , soon: true }.into() );
		}
		// In this order, as a move looks at the two in the other.
		repo.importing.store( true , Ordering::SeqCst );
		if repo.is_closing() {
			return Err( Away { problem: format!( "{} is being moved, or a folder in it" , self.one.repo ) , soon: true }.into() );
		}

		let own = self.library.import_folder( &self.one.id );
		let ( aside , cache ) = ( own.join( "steps" ) , own.join( "cache" ) );
		std::fs::create_dir_all( &own )?;
		// Of a run that was cut off.
		let _ = std::fs::remove_dir_all( own.join( "copies" ) );
		if !self.one.held.is_empty() && !aside.join( &self.one.held ).is_file() {
			self.one.held.clear();
		}
		let from = self.from()?;
		self.look( &from )?;
		let top = if self.one.remote.is_empty() { &self.one.place.path } else { &self.one.folder };
		let leave = Leave { excludes: patterns( &self.one.excludes )? , junk: patterns( &junk::of( &self.one.skip ) )? , top: top.trim_matches( '/' ).to_string() };
		let step = Arc::new( Step::new( from , self.live.clone() , leave , self.one.rename , limit , self.library.store.read( |tx| imports::sizes( tx , &self.one.id ) )? ) );
		let counting = step.clone();
		std::thread::Builder::new().name( "import-count".into() ).spawn( move || counting.count() )?;
		let _ended = Ended( step.clone() );
		loop {
			self.go_on()?;
			step.restart();
			// The owner may have removed the last one from the repo since.
			let last = Some( self.one.snapshot.clone() ).filter( |id| !id.is_empty() && folder.has( "snapshots" , id ) );
			let mut options = BackupOptions::default().no_scan( true );
			options.parent_opts.group_by = Some( "".parse().map_err( |_| anyhow::anyhow!( "no grouping" ) )? );
			options.parent_opts.parents =
				[ Some( self.one.held.clone() ) , last.clone() ].into_iter().flatten().filter( |id| !id.is_empty() ).collect();
			options.parent_opts.force = options.parent_opts.parents.is_empty();
			let source = Source { step: step.clone() , put: PathBuf::from( names::to_os( &self.one.put ) ) };

			let live = self.live.clone();
			let wrote = move |bytes| { live.written.fetch_add( bytes , Ordering::Relaxed ); };
			let target = Arc::new( Target::new( &folder , &aside , Box::new( wrote ) ) );
			let opened = reader::unlock( target.clone() , &repo.password() , Some( &cache ) )?;
			let made = opened.to_indexed_ids()?.archive( &options , &source , self.fresh()? , &[ Path::new( &self.one.put ).into() ] );
			let mut made = match ( made , target.problem() ) {
				( Err( err ) , problem ) => {
					self.repo()?;
					match problem { Some( problem ) => bail!( problem ) , None => return Err( err.into() ) }
				}
				( Ok( made ) , _ ) => made,
			};
			let before = std::mem::replace( &mut self.one.held , target.last_snapshot() );
			if !before.is_empty() && before != self.one.held {
				let _ = std::fs::remove_file( aside.join( before ) );
			}
			self.library.save_import( self.one , &self.live )?;
			let sizes = lock( &step.sizes ).clone();
			if !sizes.is_empty() {
				self.library.store.write( |tx| imports::save_sizes( tx , &self.one.id , &sizes ) )?;
			}
			self.go_on()?;
			let count = step.skipped_count.load( Ordering::SeqCst );
			if count > 0 {
				self.look( &step.from )?;
			}
			if step.is_broken() {
				let first = lock( &step.skipped ).last().map( |one| one.problem.clone() ).unwrap_or_default();
				return Err( Away { problem: format!( "too many files in a row did not read: {first}" ) , soon: false }.into() );
			}
			if !step.is_whole.load( Ordering::SeqCst ) {
				continue;
			}

			( self.one.skipped , self.one.skipped_count ) = step.left_out();
			self.one.renamed = step.renamed_count();
			let known = match &last {
				Some( id ) => reader::unlock( target.clone() , &repo.password() , Some( &cache ) )?.get_snapshots( &[ id ] )?.pop(),
				None => None,
			};
			self.one.unchanged = known.is_some_and( |known| known.tree == made.tree );
			if !self.one.unchanged {
				made.parent = last.as_deref().and_then( |id| id.parse().ok() );
				made.parents = made.parent.into_iter().collect();
				made.id = Default::default();
				target.make_final();
				reader::unlock( target.clone() , &repo.password() , Some( &cache ) )?.save_snapshots( vec![ made ] )?;
				self.one.snapshot = target.last_snapshot();
			}
			self.one.held.clear();
			self.library.save_import( self.one , &self.live )?;
			let _ = self.library.refresh( &repo , &*self.live.changed );
			return Ok( () );
		}
	}

	fn fresh( &self ) -> Result<SnapshotFile> {
		let ( host , place ) = if self.one.remote.is_empty() {
			let drive = &self.one.place.drive;
			let host = if drive.label.is_empty() { format!( "slot-{}" , self.one.place.path.split( '/' ).next().unwrap_or_default() ) } else { drive.label.clone() };
			( host , self.one.place.path.clone() )
		} else {
			( self.one.remote.clone() , format!( "{}:{}" , self.one.remote , self.one.folder ) )
		};
		Ok( SnapshotFile {
			hostname: host,
			tags: "import".parse().unwrap_or_default(),
			description: Some( format!( "Imported from {place}" ) ),
			..SnapshotFile::default()
		})
	}
}

#[cfg( test )]
mod tests;

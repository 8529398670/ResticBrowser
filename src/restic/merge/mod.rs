//! Merges several repos into a new one. Every file is read out of its old repo
//! and cut again for the new one, so what two repos share is stored once. The
//! old repos are only read.
//!
//! A snapshot is copied in steps. The snapshot of a step is not put in the
//! repo, only kept beside it, and is where the next step goes on from: a file
//! it has is not read again. So a merge that was cut off loses one step at
//! most. The real snapshot is made when all of its files are in.
//!
//! A copy of one repo's snapshots into another repo is the same work: the paths
//! stay, the target has snapshots of its own, and nothing is combined.

mod check;
pub mod hashes;
pub mod layout;
mod source;
pub( in crate::restic ) mod target;

use std::collections::HashMap;
use std::path::{ Path , PathBuf };
use std::sync::atomic::{ AtomicBool , AtomicU64 , Ordering };
use std::sync::{ Arc , Mutex , MutexGuard };

use anyhow::{ Context , bail };
use rustic_core::repofile::{ Node , SnapshotFile , SnapshotId };
use rustic_core::{ BackupOptions , IndexedFullStatus , Repository , TreeId , last_modified_node };

use self::hashes::Hashes;
use self::source::{ Source , Step };
use self::target::Target;
use super::files::Files;
use super::library::{ Library , Repo };
use super::names;
use super::pace::Pace;
use super::reader;
use crate::db::Store;
use crate::errors::{ Result , conflict };
use crate::models::merges::{ self , Copied , Kind , Merge , State };
use crate::time::Time;

/// Told to pages when a merge changed or went on.
pub const TOPIC: &str = "merges";
/// About how many bytes of files one step copies.
const STEP: u64 = 25_000_000_000;
/// A folder can be thousands deep, and each level is one call.
const STACK: usize = 256 << 20;

type Full = Repository<IndexedFullStatus>;

fn lock<T>( mutex: &Mutex<T> ) -> MutexGuard<'_ , T> {
	mutex.lock().unwrap_or_else( |err| err.into_inner() )
}

#[derive( Debug , Clone , Copy , Default , PartialEq , Eq )]
pub enum Phase {
	/// Counting what there is to copy.
	#[default]
	Reading,
	Copying,
	Checking,
	Combining,
	/// `restic check` runs over the new repo.
	Closing,
}

impl Phase {
	pub fn name( self ) -> &'static str {
		match self {
			Phase::Reading => "reading",
			Phase::Copying => "copying",
			Phase::Checking => "checking",
			Phase::Combining => "combining",
			Phase::Closing => "closing",
		}
	}
}

/// What it does right now.
#[derive( Debug , Clone , Default )]
pub struct Now {
	pub phase: Phase,
	pub part: usize,
	pub snapshot: usize,
	pub file: String,
}

/// The merge that runs, as other threads see it.
pub struct Live {
	pub id: String,
	stop: AtomicBool,
	/// The owner stopped it, and not the end of this program.
	by_owner: AtomicBool,
	now: Mutex<Now>,
	/// Bytes of files since the record was last saved.
	read: AtomicU64,
	written: AtomicU64,
	folders: AtomicU64,
	pace: Pace,
	changed: Box<dyn Fn() + Send + Sync>,
}

impl Live {
	fn new( id: &str , changed: Box<dyn Fn() + Send + Sync> ) -> Live {
		Live {
			id: id.to_string(),
			stop: AtomicBool::new( false ),
			by_owner: AtomicBool::new( false ),
			now: Mutex::default(),
			read: AtomicU64::new( 0 ),
			written: AtomicU64::new( 0 ),
			folders: AtomicU64::new( 0 ),
			pace: Pace::default(),
			changed,
		}
	}

	pub fn is_stopping( &self ) -> bool {
		self.stop.load( Ordering::Relaxed )
	}

	/// Tells the pages, but not at every file.
	fn tell( &self ) {
		if self.pace.is_due() {
			( self.changed )();
		}
	}

	fn enter( &self , phase: Phase , part: usize , snapshot: usize ) {
		let before = std::mem::replace( &mut *lock( &self.now ) , Now { phase , part , snapshot , file: String::new() } );
		self.read.store( 0 , Ordering::Relaxed );
		if before.phase != phase {
			self.pace.restart();
		}
		( self.changed )();
	}

	fn reads( &self , path: &Path ) {
		lock( &self.now ).file = names::to_text( path.as_os_str() );
	}

	fn read( &self , bytes: u64 ) {
		self.read.fetch_add( bytes , Ordering::Relaxed );
		self.pace.add( bytes );
		self.tell();
	}

	fn wrote( &self , bytes: u64 ) {
		self.written.fetch_add( bytes , Ordering::Relaxed );
	}

	pub fn now( &self ) -> Now {
		lock( &self.now ).clone()
	}

	/// Bytes of files that the record does not have yet.
	pub fn just_read( &self ) -> u64 {
		self.read.load( Ordering::Relaxed )
	}

	pub fn just_written( &self ) -> u64 {
		self.written.load( Ordering::Relaxed )
	}

	pub fn folders( &self ) -> u64 {
		self.folders.load( Ordering::Relaxed )
	}

	/// Bytes of files in a second.
	pub fn speed( &self ) -> Option<u64> {
		self.pace.speed()
	}
}

/// The running merge, if one is.
#[derive( Default )]
pub struct Merger {
	running: Mutex<Option<Arc<Live>>>,
	/// How large repos are, by their folder and their number of snapshots.
	sizes: Mutex<HashMap<( String , usize ) , u64>>,
}

impl Merger {
	pub fn live( &self , id: &str ) -> Option<Arc<Live>> {
		lock( &self.running ).clone().filter( |live| live.id == id )
	}

	/// This program ends. The merge goes on at its next start.
	pub fn stop( &self ) {
		if let Some( live ) = &*lock( &self.running ) {
			live.stop.store( true , Ordering::Relaxed );
		}
	}

	/// Takes the active merge, if there is one that nothing runs yet.
	fn begin( &self , store: &Store , changed: Box<dyn Fn() + Send + Sync> ) -> Result<Option<( Merge , Arc<Live> )>> {
		let mut running = lock( &self.running );
		if running.is_some() {
			return Ok( None );
		}
		let Some( merge ) = store.read( merges::active )? else { return Ok( None ) };
		let live = Arc::new( Live::new( &merge.id , changed ) );
		*running = Some( live.clone() );
		Ok( Some( ( merge , live ) ) )
	}

	/// How large a repo is on its drive.
	pub fn size_of( &self , files: &Files , snapshots: usize ) -> Result<u64> {
		let key = ( files.to_string() , snapshots );
		if let Some( size ) = lock( &self.sizes ).get( &key ) {
			return Ok( *size );
		}
		let size = files.list( super::store::Kind::Data )?.iter().map( |( _ , size )| size ).sum();
		lock( &self.sizes ).insert( key , size );
		Ok( size )
	}
}

/// It ended before it was done, and not because something is wrong.
#[derive( Debug , thiserror::Error )]
#[error( "the merge was stopped" )]
struct Stopped;

impl Library {
	fn merge_folder( &self , id: &str ) -> PathBuf {
		self.folder.join( "merge" ).join( id )
	}

	/// Removes what is kept for a merge that will not go on.
	pub fn forget_merge( &self , id: &str ) {
		let _ = std::fs::remove_dir_all( self.merge_folder( id ) );
	}

	/// Has a merge stop: at once when it only waits, or soon when it runs.
	pub fn stop_merge( &self , id: &str ) -> Result<()> {
		let running = lock( &self.merges.running );
		if let Some( live ) = running.as_ref().filter( |live| live.id == id ) {
			live.by_owner.store( true , Ordering::Relaxed );
			live.stop.store( true , Ordering::Relaxed );
			return Ok( () );
		}
		self.store.write( |tx| {
			let mut merge = merges::get( tx , id )?;
			if !merge.state.is_active() {
				return Err( conflict( format!( "the {} is not running" , merge.kind.name() ) ).into() );
			}
			merge.state = State::Stopped;
			merge.problem.clear();
			merges::save( tx , &merge )
		})
	}

	/// Runs the active merge to its end. Answers at once when there is none, or
	/// when it is running already.
	pub fn run_merge( &self , changed: Box<dyn Fn() + Send + Sync> ) -> Result<State> {
		self.run_merge_by( STEP , changed )
	}

	fn run_merge_by( &self , step: u64 , changed: Box<dyn Fn() + Send + Sync> ) -> Result<State> {
		if lock( &self.merges.running ).is_none() {
			self.start_due_copy()?;
		}
		let Some( ( mut merge , live ) ) = self.merges.begin( &self.store , changed )? else { return Ok( State::Done ) };
		let needs = |merge: &Merge| self.missing( merge );
		if let Some( name ) = needs( &merge ) {
			let problem = format!( "{name} is not connected" );
			let is_new = merge.state != State::Waiting || merge.problem != problem;
			( merge.state , merge.problem , merge.retry_at ) = away( &merge , problem );
			// The owner may have stopped it just now.
			if live.by_owner.load( Ordering::Relaxed ) {
				( merge.state , merge.problem ) = ( State::Stopped , String::new() );
			}
			let saved = self.store.write( |tx| merges::save( tx , &merge ) );
			*lock( &self.merges.running ) = None;
			if is_new {
				( live.changed )();
			}
			return saved.map( |()| merge.state );
		}
		( merge.state , merge.problem ) = ( State::Running , String::new() );
		let result = std::thread::scope( |scope| {
			let work = || {
				let mut work = Work { library: self , live: live.clone() , step , merge: &mut merge };
				work.run()
			};
			let thread = std::thread::Builder::new().stack_size( STACK ).spawn_scoped( scope , work )?;
			thread.join().unwrap_or_else( |_| Err( anyhow::anyhow!( "the merge ended in a panic" ) ) )
		});
		merge.written += live.written.swap( 0 , Ordering::Relaxed );
		match result {
			Ok( () ) => {
				merge.state = State::Done;
				merge.ended_at = Some( Time::now() );
				merge.last_success = merge.ended_at;
				self.forget_merge( &merge.id );
			}
			Err( _ ) if live.is_stopping() => {
				// At the end of this program it stays as it is, to go on at the next start.
				if live.by_owner.load( Ordering::Relaxed ) {
					merge.state = State::Stopped;
				}
			}
			Err( err ) => match self.gone( &merge ) {
				Some( name ) => {
					( merge.state , merge.problem , merge.retry_at ) = away( &merge , format!( "{name} is not connected" ) );
				}
				None => ( merge.state , merge.problem ) = ( State::Failed , format!( "{err:#}" ) ),
			},
		}
		let saved = self.store.write( |tx| merges::save( tx , &merge ) );
		*lock( &self.merges.running ) = None;
		( live.changed )();
		saved?;
		if merge.state == State::Failed && merge.retry_at.is_none() { bail!( "{} into {}: {}" , merge.kind.name() , merge.target , merge.problem ) }
		Ok( merge.state )
	}

	/// The same after a failure, which can be because one just went away.
	fn gone( &self , merge: &Merge ) -> Option<String> {
		for name in merge.parts.iter().map( |part| &part.repo ).chain( [ &merge.target ] ) {
			self.is_there_now( name );
		}
		self.missing( merge )
	}

	/// A repo this merge still needs that is not there now.
	fn missing( &self , merge: &Merge ) -> Option<String> {
		let open = merge.parts.iter().filter( |part| !part.is_done() ).map( |part| &part.repo );
		let mut needed = std::iter::once( &merge.target ).chain( open );
		needed.find( |name| !self.get( name ).is_ok_and( |repo| repo.is_connected() ) ).cloned()
	}
}

/// What becomes of a merge whose repo is not there. It waits, and nothing else
/// runs. A daily copy lets others go first and tries again later.
fn away( merge: &Merge , problem: String ) -> ( State , String , Option<Time> ) {
	if merge.at.is_some() { ( State::Failed , problem , super::copying::retry_at() ) } else { ( State::Waiting , problem , None ) }
}

struct Work<'a> {
	library: &'a Library,
	live: Arc<Live>,
	step: u64,
	merge: &'a mut Merge,
}

struct Old {
	repo: Arc<Full>,
	snapshots: HashMap<String , SnapshotFile>,
}

impl Work<'_> {
	fn folder( &self ) -> PathBuf {
		self.library.merge_folder( &self.merge.id )
	}

	fn cache( &self ) -> PathBuf {
		self.folder().join( "cache" )
	}

	fn save( &mut self ) -> Result<()> {
		self.merge.written += self.live.written.swap( 0 , Ordering::Relaxed );
		self.library.store.write( |tx| merges::save( tx , self.merge ) )
	}

	fn go_on( &self ) -> Result<()> {
		if self.live.is_stopping() { Err( Stopped.into() ) } else { Ok( () ) }
	}

	fn repo( &self , name: &str ) -> Result<( Arc<Repo> , Files )> {
		let repo = self.library.get( name )?;
		let folder = repo.folder().with_context( || format!( "the drive with {name} is not connected" ) )?;
		Ok( ( repo , folder ) )
	}

	fn open_old( &self , name: &str ) -> Result<Old> {
		let ( repo , folder ) = self.repo( name )?;
		let backend = Arc::new( super::backend::ReadOnly::new( folder ) );
		let opened = reader::unlock( backend , &repo.password() , Some( &self.cache() ) )?;
		let snapshots = opened.get_all_snapshots()?;
		Ok( Old {
			snapshots: snapshots.into_iter().map( |one| ( one.id.to_hex().to_string() , one ) ).collect(),
			repo: Arc::new( opened.to_indexed()? ),
		})
	}

	fn target( &self ) -> Result<( Arc<Target> , Arc<Repo> )> {
		let ( repo , folder ) = self.repo( &self.merge.target )?;
		let live = self.live.clone();
		let target = Target::new( &folder , &self.folder().join( "steps" ) , Box::new( move |bytes| live.wrote( bytes ) ) );
		Ok( ( Arc::new( target ) , repo ) )
	}

	fn run( &mut self ) -> Result<()> {
		std::fs::create_dir_all( self.folder() )?;
		self.count()?;
		let hashes = self.folder().join( "hashes.db" );
		let key = self.library.root.subkey( &format!( "restic-merge-{}" , self.merge.id ) );
		let hashes = Arc::new( Hashes::open( &hashes , &key , self.library.encrypt )? );
		for part in 0..self.merge.parts.len() {
			if self.merge.parts[ part ].is_done() {
				continue;
			}
			// Loading its index can take a while.
			self.live.enter( Phase::Copying , part , 0 );
			let old = self.open_old( &self.merge.parts[ part ].repo )?;
			for at in 0..self.merge.parts[ part ].snapshots.len() {
				if self.merge.parts[ part ].snapshots[ at ].made.is_empty() {
					let was_there = self.copy( &old , &hashes , part , at )?;
					if was_there && self.merge.kind == Kind::Copy {
						self.look_again( &old , &hashes , part , at )?;
					}
				}
			}
			for at in 0..self.merge.parts[ part ].snapshots.len() {
				if !self.merge.parts[ part ].snapshots[ at ].checked {
					self.check( &old , &hashes , part , at )?;
				}
			}
		}
		if self.merge.kind == Kind::Merge && self.merge.combined.is_empty() {
			self.combine()?;
		}
		self.go_on()?;
		self.live.enter( Phase::Closing , 0 , 0 );
		let ( repo , folder ) = self.repo( &self.merge.target )?;
		self.library.runner.check( &folder , &repo.password() , &self.live.stop )?;
		let _ = self.library.refresh( &repo , &*self.live.changed );
		Ok( () )
	}

	// -----------------------------------------------------------------------
	// Counting

	/// Counts what each snapshot adds to the one before it.
	fn count( &mut self ) -> Result<()> {
		for part in 0..self.merge.parts.len() {
			if self.merge.parts[ part ].snapshots.iter().all( |one| one.counted ) {
				continue;
			}
			self.live.enter( Phase::Reading , part , 0 );
			let old = self.open_old( &self.merge.parts[ part ].repo )?;
			let mut before = None;
			for at in 0..self.merge.parts[ part ].snapshots.len() {
				let one = &self.merge.parts[ part ].snapshots[ at ];
				let ( tree , _ ) = top_of( &old , one )?;
				let mut count = Count { repo: &old.repo , live: &self.live , files: 0 , bytes: 0 , alone: false };
				count.folder( before , tree )?;
				if count.alone {
					count = Count { files: 0 , bytes: 0 , ..count };
					count.folder( None , tree )?;
				}
				let ( files , bytes , alone ) = ( count.files , count.bytes , count.alone );
				let one = &mut self.merge.parts[ part ].snapshots[ at ];
				( one.files , one.bytes , one.alone , one.counted ) = ( files , bytes , alone , true );
				before = Some( tree );
			}
			self.save()?;
		}
		Ok( () )
	}

	// -----------------------------------------------------------------------
	// Copying

	/// Answers whether it was there already.
	fn copy( &mut self , old: &Old , hashes: &Arc<Hashes> , part: usize , at: usize ) -> Result<bool> {
		let one = &self.merge.parts[ part ].snapshots[ at ];
		let from = found( old , one )?.clone();
		let ( tree , node ) = top_of( old , one )?;
		if let Some( made ) = self.made_before( one , &from )? {
			let one = &mut self.merge.parts[ part ].snapshots[ at ];
			one.made = made;
			self.save()?;
			return Ok( true );
		}
		// A new try, now that files are left out or the drive was looked at.
		self.merge.parts[ part ].snapshots[ at ].damaged.clear();
		loop {
			self.go_on()?;
			self.live.enter( Phase::Copying , part , at );
			let one = &self.merge.parts[ part ].snapshots[ at ];
			let before = ( at > 0 && !one.alone ).then( || self.merge.parts[ part ].snapshots[ at - 1 ].made.clone() );
			let step = Arc::new( Step {
				repo: old.repo.clone(),
				live: self.live.clone(),
				hashes: hashes.clone(),
				damaged: Mutex::default(),
				left_out: one.left_out.iter().map( |file| file.path.clone() ).collect(),
				is_whole: AtomicBool::new( false ),
			});
			let limit = one.reached.saturating_add( self.step );
			let source = Source {
				step: step.clone(),
				tree,
				node: node.clone(),
				put: PathBuf::from( names::to_os( &one.put ) ),
				limit,
			};
			let mut options = BackupOptions::default().no_scan( true );
			options.parent_opts.group_by = Some( "".parse().map_err( |_| anyhow::anyhow!( "no grouping" ) )? );
			options.parent_opts.parents =
				[ Some( one.held.clone() ) , before.clone() ].into_iter().flatten().filter( |id| !id.is_empty() ).collect();
			options.parent_opts.force = options.parent_opts.parents.is_empty();
			let paths: Vec<PathBuf> = one.paths.iter().map( |path| names::to_os( path ).into() ).collect();
			let new = match self.merge.kind {
				Kind::Merge => fresh( &from , &self.merge.parts[ part ].repo ),
				Kind::Copy => same( &from ),
			};

			let ( target , repo ) = self.target()?;
			let opened = reader::unlock( target.clone() , &repo.password() , Some( &self.cache() ) )?;
			let made = opened.to_indexed_ids()?.archive( &options , &source , new , &paths );
			hashes.flush()?;
			let made = match ( made , target.problem() ) {
				( Err( _ ) , Some( problem ) ) => bail!( problem ),
				( made , _ ) => made?,
			};
			let is_whole = step.is_whole.load( Ordering::SeqCst );
			let damaged = std::mem::take( &mut *lock( &step.damaged ) );
			let summary = made.summary.clone().unwrap_or_default();
			// With its drive gone, every file is one that did not read.
			self.repo( &self.merge.parts[ part ].repo )?;
			if summary.error_count > 0 && damaged.is_empty() && !self.live.is_stopping() {
				bail!( "{} files could not be copied" , summary.error_count );
			}

			let read = self.live.read.load( Ordering::Relaxed );
			let one = &mut self.merge.parts[ part ].snapshots[ at ];
			one.read += read;
			one.added += summary.data_added_files;
			let last = std::mem::replace( &mut one.held , target.last_snapshot() );
			one.damaged.extend( damaged );
			if !self.live.is_stopping() {
				one.reached = if is_whole { 0 } else { limit };
			}
			let count = one.damaged.len();
			let held = one.held.clone();
			if is_whole && count == 0 && !self.live.is_stopping() {
				let mut made = made;
				made.parent = before.as_deref().and_then( |id| id.parse().ok() );
				made.parents = made.parent.into_iter().collect();
				made.id = Default::default();
				if self.merge.kind == Kind::Copy {
					made.paths = from.paths.clone();
				}
				target.make_final();
				reader::unlock( target.clone() , &repo.password() , Some( &self.cache() ) )?.save_snapshots( vec![ made ] )?;
				let one = &mut self.merge.parts[ part ].snapshots[ at ];
				( one.made , one.held ) = ( target.last_snapshot() , String::new() );
			}
			self.save()?;
			// Only now, or the page would show less than before for a moment.
			self.live.read.store( 0 , Ordering::Relaxed );
			for id in [ last , if is_whole && count == 0 { held } else { String::new() } ] {
				if !id.is_empty() && id != self.merge.parts[ part ].snapshots[ at ].held {
					let _ = std::fs::remove_file( self.folder().join( "steps" ).join( id ) );
				}
			}
			self.go_on()?;
			if is_whole {
				if count > 0 {
					let files = if count == 1 { "1 file".to_string() } else { format!( "{count} files" ) };
					bail!( "{files} of {} could not be read" , self.merge.parts[ part ].repo );
				}
				return Ok( false );
			}
		}
	}

	/// The new snapshot of an old one, if it was made and this program ended
	/// before it could note so. For a copy it is also one that was there already.
	fn made_before( &self , one: &Copied , from: &SnapshotFile ) -> Result<Option<String>> {
		if one.anew {
			return Ok( None );
		}
		let is_it = |new: &SnapshotFile| match self.merge.kind {
			Kind::Merge => new.original.is_some_and( |from| from.to_hex().as_str() == one.id ),
			// A merge puts the files in other folders, and names those.
			Kind::Copy => {
				first( new ) == first( from ) && new.time == from.time && new.hostname == from.hostname && new.paths == from.paths
			}
		};
		let ( target , repo ) = self.target()?;
		let known: Vec<&str> = self.merge.parts.iter().flat_map( |part| &part.snapshots ).map( |one| one.made.as_str() ).collect();
		let all = reader::unlock( target , &repo.password() , None )?.get_all_snapshots()?;
		let own = all.into_iter().find( |new| {
			let id = new.id.to_hex();
			is_it( new )
				&& !known.contains( &id.as_str() )
				&& !self.folder().join( "steps" ).join( id.as_str() ).exists()
		});
		Ok( own.map( |new| new.id.to_hex().to_string() ) )
	}

	// -----------------------------------------------------------------------
	// Checking and combining

	/// Checks a snapshot that was in the repo already before anything is built on
	/// it. One that is not the same, as files were left out of it, is made anew.
	fn look_again( &mut self , old: &Old , hashes: &Arc<Hashes> , part: usize , at: usize ) -> Result<()> {
		let Err( err ) = self.check( old , hashes , part , at ) else { return Ok( () ) };
		self.go_on()?;
		// With a drive gone nothing is the same.
		if !self.repo( &self.merge.target )?.1.is_there() || !self.repo( &self.merge.parts[ part ].repo )?.1.is_there() {
			return Err( err );
		}
		let one = &mut self.merge.parts[ part ].snapshots[ at ];
		( one.made , one.anew ) = ( String::new() , true );
		self.save()?;
		self.copy( old , hashes , part , at )?;
		Ok( () )
	}

	fn check( &mut self , old: &Old , hashes: &Arc<Hashes> , part: usize , at: usize ) -> Result<()> {
		self.go_on()?;
		self.live.enter( Phase::Checking , part , at );
		let one = &self.merge.parts[ part ].snapshots[ at ];
		let ( tree , _ ) = top_of( old , one )?;
		let ( target , repo ) = self.target()?;
		let opened = reader::unlock( target , &repo.password() , Some( &self.cache() ) )?;
		let made = opened.get_snapshots( &[ &one.made ] )?.pop().context( "the new snapshot is gone" )?;
		let new = opened.to_indexed()?;
		let ( new_tree , _ ) = source::top( &new , made.tree , &one.put )?;
		let check = check::Check {
			old: &old.repo,
			new: &new,
			live: &self.live,
			hashes,
			left_out: one.left_out.iter().map( |file| file.path.clone() ).collect(),
			every_byte: self.merge.check,
		};
		let result = if check.left_out.contains( &one.put ) {
			Ok( () )
		} else {
			check.folder( Path::new( &names::to_os( &one.put ) ) , tree , new_tree )
		};
		hashes.flush()?;
		result?;
		self.merge.parts[ part ].snapshots[ at ].checked = true;
		self.save()
	}

	/// Makes the snapshot that holds the newest state of everything.
	fn combine( &mut self ) -> Result<()> {
		self.go_on()?;
		self.live.enter( Phase::Combining , 0 , 0 );
		let ids: Vec<String> = layout::newest( &self.merge.parts ).iter().map( |one| one.made.clone() ).collect();
		if let [ only ] = &ids[ .. ] {
			self.merge.combined = only.clone();
			return self.save();
		}
		let ( target , repo ) = self.target()?;
		target.make_final();
		let opened = reader::unlock( target.clone() , &repo.password() , Some( &self.cache() ) )?;
		let parts = opened.get_snapshots( &ids )?;
		let there = opened.get_all_snapshots()?;
		let opened = opened.to_indexed_ids()?;
		let trees: Vec<TreeId> = parts.iter().map( |one| one.tree ).collect();
		let mut summary = rustic_core::repofile::SnapshotSummary::default();
		let mut all = SnapshotFile::default();
		all.tree = opened.merge_trees( &trees , &last_modified_node , &mut summary )?;
		// This program ended before it could note that it was made.
		if let Some( made ) = there.iter().find( |one| one.original.is_none_or( |from| from == one.id ) && one.tree == all.tree ) {
			self.merge.combined = made.id.to_hex().to_string();
			return self.save();
		}
		// A little later than the newest, so that it is the latest.
		let newest = there.iter().map( |one| &one.time ).max().context( "there is nothing to combine" )?;
		all.time = newest.checked_add( rustic_core::jiff::Span::new().seconds( 1 ) )?;
		all.hostname = "merged".into();
		// Everything there is, so that the volumes are what Browse starts with.
		all.paths.add( "/".into() );
		all.tags = "combined".parse().unwrap_or_default();
		all.description = Some( "The newest state of everything that was merged".into() );
		opened.save_snapshots( vec![ all ] )?;
		self.merge.combined = target.last_snapshot();
		self.save()
	}
}

fn found<'a>( old: &'a Old , one: &Copied ) -> Result<&'a SnapshotFile> {
	old.snapshots.get( &one.id ).with_context( || format!( "the old repo no longer has the snapshot {}" , &one.id[ ..8 ] ) )
}

fn top_of( old: &Old , one: &Copied ) -> Result<( TreeId , Option<Node> )> {
	Ok( source::top( &old.repo , found( old , one )?.tree , &one.strip )? )
}

/// The old snapshot's own facts, for the new one.
fn fresh( from: &SnapshotFile , repo: &str ) -> SnapshotFile {
	let was = format!( "From {repo}, where it was {}" , from.paths );
	let mut new = from.clone();
	new.program_version = SnapshotFile::default().program_version;
	new.parent = None;
	new.parents = Vec::new();
	new.summary = None;
	new.original = Some( from.id );
	new.id = Default::default();
	new.description = Some( match &from.description {
		Some( own ) => format!( "{own}\n{was}" ),
		None => was,
	});
	new
}

/// The snapshot this one is a copy of, as restic has it: the first of them all.
pub(super) fn first( one: &SnapshotFile ) -> SnapshotId {
	one.original.unwrap_or( one.id )
}

/// A snapshot as it was, for another repo.
fn same( from: &SnapshotFile ) -> SnapshotFile {
	let mut new = from.clone();
	new.parent = None;
	new.parents = Vec::new();
	new.summary = None;
	new.original = Some( first( from ) );
	new.id = Default::default();
	new
}

struct Count<'a> {
	repo: &'a Full,
	live: &'a Live,
	files: u64,
	bytes: u64,
	/// A file changed and nothing but its content tells.
	alone: bool,
}

impl Count<'_> {
	fn folder( &mut self , before: Option<TreeId> , now: TreeId ) -> Result<()> {
		if self.live.is_stopping() {
			return Err( Stopped.into() );
		}
		if before == Some( now ) {
			return Ok( () );
		}
		self.live.folders.fetch_add( 1 , Ordering::Relaxed );
		self.live.tell();
		// One that does not read is told of when it is copied.
		let Ok( tree ) = self.repo.get_tree( &now ) else { return Ok( () ) };
		let old = before.and_then( |id| self.repo.get_tree( &id ).ok() ).unwrap_or_default();
		let old: HashMap<&str , &Node> = old.nodes.iter().map( |node| ( node.name.as_str() , node ) ).collect();
		for node in &tree.nodes {
			let before = old.get( node.name.as_str() ).filter( |old| old.node_type == node.node_type );
			if let Some( subtree ) = node.subtree {
				self.folder( before.and_then( |old| old.subtree ) , subtree )?;
			} else if node.is_file() {
				let ( is_alike , is_same ) = before.map_or( ( false , false ) , |old| ( alike( old , node ) , old.content == node.content ) );
				self.alone |= is_alike && !is_same;
				if !is_alike {
					self.files += 1;
					self.bytes += node.meta.size;
				}
			}
		}
		Ok( () )
	}
}

/// What rustic_core takes for an unchanged file.
fn alike( a: &Node , b: &Node ) -> bool {
	let ( a , b ) = ( &a.meta , &b.meta );
	a.size == b.size
		&& a.mtime == b.mtime
		&& a.ctime.zip( b.ctime ).is_none_or( |( a , b )| a == b )
		&& ( a.inode == 0 || b.inode == 0 || a.inode == b.inode )
}

#[cfg( test )]
mod tests;

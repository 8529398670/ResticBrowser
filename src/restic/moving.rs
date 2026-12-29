//! Moves a repo to another folder or drive. The files are copied, each is read
//! back from the new place, and only then does the app use that. The old copy is
//! deleted last, if it is to go at all.
//!
//! A copy has no config until everything else in it was checked, so a half of
//! one is never taken for a repo. Backups go on meanwhile: only for the last
//! look at what came in since do they wait.

use std::collections::HashMap;
use std::path::{ Path , PathBuf };
use std::sync::atomic::{ AtomicBool , AtomicU64 , Ordering };
use std::sync::{ Arc , Mutex , MutexGuard };
use std::time::{ Duration , Instant };

use anyhow::{ Context , bail };

use super::library::{ self , Library , Repo };
use super::pace::Pace;
use super::places::Place;
use super::slots;
use super::store::{ self , HEADROOM , Kind , Name };
use crate::disk;
use crate::errors::{ Result , conflict , invalid_field , not_found , refuse , unavailable };
use crate::models::merges::{ self , State };
use crate::models::moves::{ self , Move , Step };
use crate::models::{ clients , restic_repos };
use crate::time::Time;

/// Told to pages when a move changed or went on.
pub const TOPIC: &str = "moves";
/// How often it is written down which files were read back.
const SAVE_EVERY: Duration = Duration::from_secs( 20 );
/// How many damaged files are looked for before it gives up.
const MOST_DAMAGED: usize = 20;

fn lock<T>( mutex: &Mutex<T> ) -> MutexGuard<'_ , T> {
	mutex.lock().unwrap_or_else( |err| err.into_inner() )
}

#[derive( Debug , Clone , Copy , Default , PartialEq , Eq )]
pub enum Phase {
	#[default]
	Copying,
	Checking,
	/// A backup to the repo runs, and it has to end first.
	Waiting,
	/// The last look, with backups held up.
	Switching,
	Deleting,
}

impl Phase {
	pub fn name( self ) -> &'static str {
		match self {
			Phase::Copying => "copying",
			Phase::Checking => "checking",
			Phase::Waiting => "waiting",
			Phase::Switching => "switching",
			Phase::Deleting => "deleting",
		}
	}
}

/// The move that runs, as other threads see it.
pub struct Live {
	pub id: String,
	stop: AtomicBool,
	/// The owner stopped it, and not the end of this program.
	by_owner: AtomicBool,
	phase: Mutex<Phase>,
	pub done: AtomicU64,
	pub total: AtomicU64,
	pace: Pace,
	changed: Arc<dyn Fn() + Send + Sync>,
}

impl Live {
	pub fn phase( &self ) -> Phase {
		*lock( &self.phase )
	}

	pub fn is_stopping( &self ) -> bool {
		self.stop.load( Ordering::Relaxed )
	}

	/// Bytes in a second.
	pub fn speed( &self ) -> Option<u64> {
		self.pace.speed()
	}

	fn enter( &self , phase: Phase , done: u64 , total: u64 ) {
		*lock( &self.phase ) = phase;
		self.done.store( done , Ordering::Relaxed );
		self.total.store( total , Ordering::Relaxed );
		self.pace.restart();
		( self.changed )();
	}

	fn did( &self , bytes: u64 ) {
		self.done.fetch_add( bytes , Ordering::Relaxed );
		self.pace.add( bytes );
		if self.pace.is_due() {
			( self.changed )();
		}
	}

	fn go_on( &self ) -> Result<()> {
		if self.is_stopping() { Err( Stopped.into() ) } else { Ok( () ) }
	}
}

/// The running move, if one is.
#[derive( Default )]
pub struct Mover {
	running: Mutex<Option<Arc<Live>>>,
}

impl Mover {
	pub fn live( &self , id: &str ) -> Option<Arc<Live>> {
		lock( &self.running ).clone().filter( |live| live.id == id )
	}

	/// This program ends. The move goes on at its next start.
	pub fn stop( &self ) {
		if let Some( live ) = &*lock( &self.running ) {
			live.stop.store( true , Ordering::Relaxed );
		}
	}
}

/// It ended before it was done, and not because something is wrong.
#[derive( Debug , thiserror::Error )]
#[error( "the move was stopped" )]
struct Stopped;

/// A drive it needs is not there. It goes on once it is.
#[derive( Debug , thiserror::Error )]
#[error( "{0}" )]
struct Away( String );

/// What the owner says of a repo to move.
pub struct Wanted<'a> {
	pub repo: &'a str,
	pub slot: u32,
	/// The whole folder on the drive: `backups/photos`.
	pub folder: &'a str,
	pub keep_old: bool,
}

impl Library {
	/// Puts a move on the list. [`Library::run_moves`] does it.
	pub fn move_repo( &self , wanted: &Wanted ) -> Result<Move> {
		let repo = self.get_added( wanted.repo )?;
		let away = || unavailable( "the drive with this repo is not connected" );
		let folder = repo.folder().ok_or_else( away )?;
		let root = self.slots().ok_or_else( || conflict( "docker.slots_dir is not set" ) )?;
		let ( above , name ) = wanted.folder.trim_end_matches( '/' ).rsplit_once( '/' ).unwrap_or( ( "" , wanted.folder.trim_end_matches( '/' ) ) );
		let ( above , name ) = ( library::folder_below( above )? , library::folder_below( name )? );
		let [ name ] = name[ .. ] else {
			return Err( invalid_field( "folder" , "say which folder the repo is to be in" ).into() );
		};
		let ( path , target ) = self.free_place( wanted.slot , &above , name ).map_err( |err| at_field( err , "folder" ) )?;
		if self.repos().iter().filter_map( |repo| repo.folder() ).any( |own| target.starts_with( own ) ) {
			return Err( invalid_field( "folder" , "that folder is inside a repo" ).into() );
		}
		if !wanted.keep_old && library::writable( &folder ).is_err() {
			let message = "the drive it is on is mounted read-only, so the old copy cannot be deleted: keep it, or mount the drive with --writable first";
			return Err( conflict( message ).field( "keep_old" ).into() );
		}
		let from = Place::at( root , &folder.strip_prefix( root )?.to_string_lossy() );
		let to = Place::at( root , &path );
		let bytes = size_of( &folder )?;
		let slot = |place: &Place| place.path.split( '/' ).next().unwrap_or_default().to_string();
		let is_rename = !wanted.keep_old && slot( &from ) == slot( &to );
		self.store.write( |tx| {
			merges::check_free( tx , wanted.repo )?;
			let queued: Vec<Move> = moves::list( tx )?.into_iter().filter( |one| one.state != State::Done ).collect();
			if queued.iter().any( |one| one.step == Step::Copying && one.to.is( &to ) ) {
				return Err( conflict( "another repo is on its way there" ).field( "folder" ).into() );
			}
			if !is_rename {
				// What those before it still take is not known to the drive yet.
				let others = queued.iter().filter( |one| one.step == Step::Copying && slot( &one.to ) == slot( &to ) );
				check_room( &root.join( slot( &to ) ) , bytes + others.map( |one| one.bytes ).sum::<u64>() )?;
			}
			let one = Move { repo: repo.entry.name.clone() , keep_old: wanted.keep_old , from , to , bytes , ..Move::default() };
			moves::add( tx , one )
		})
	}

	/// Has a copy that a move left behind deleted.
	pub fn delete_kept( &self , name: &str , path: &str ) -> Result<Move> {
		let repo = self.get_added( name )?;
		let root = self.slots().ok_or_else( || conflict( "docker.slots_dir is not set" ) )?;
		let wanted = Place::at( root , path );
		let from = repo.kept().into_iter().find( |copy| copy.is( &wanted ) );
		let from = from.ok_or_else( || not_found( "there is no old copy there" ) )?;
		library::writable( &root.join( path ) )?;
		let from = Place { path: path.to_string() , ..from };
		let one = Move { repo: repo.entry.name.clone() , step: Step::Deleting , from , ..Move::default() };
		self.store.write( |tx| {
			merges::check_free( tx , name )?;
			moves::add( tx , one )
		})
	}

	/// Has a move stop: at once when it only waits, or soon when it runs.
	pub fn stop_move( &self , id: &str ) -> Result<()> {
		let running = lock( &self.moves.running );
		if let Some( live ) = running.as_ref().filter( |live| live.id == id ) {
			live.by_owner.store( true , Ordering::Relaxed );
			live.stop.store( true , Ordering::Relaxed );
			return Ok( () );
		}
		self.store.write( |tx| {
			let mut one = moves::get( tx , id )?;
			if !one.state.is_active() {
				return Err( conflict( "the move is not running" ).into() );
			}
			( one.state , one.problem ) = ( State::Stopped , String::new() );
			moves::save( tx , &one )
		})
	}

	pub fn continue_move( &self , id: &str ) -> Result<()> {
		self.store.write( |tx| {
			let mut one = moves::get( tx , id )?;
			if one.state.is_active() || one.state == State::Done {
				return Err( conflict( "the move is running or done" ).into() );
			}
			merges::check_free( tx , &one.repo )?;
			( one.state , one.problem , one.ended_at ) = ( State::Running , String::new() , None );
			moves::save( tx , &one )
		})
	}

	/// Takes a move off the list. Answers whether an unfinished copy is there,
	/// which [`Library::run_moves`] then deletes first.
	pub fn forget_move( &self , id: &str ) -> Result<bool> {
		self.store.write( |tx| {
			let mut one = moves::get( tx , id )?;
			if one.state.is_active() {
				return Err( conflict( "stop the move first" ).into() );
			}
			let is_there = || self.folder_of( &one.to ).is_some_and( |folder| folder.is_dir() );
			if one.state == State::Done || one.step == Step::Deleting || !is_there() {
				moves::remove( tx , id )?;
				return Ok( false );
			}
			( one.state , one.step , one.problem ) = ( State::Running , Step::Undoing , String::new() );
			moves::save( tx , &one )?;
			Ok( true )
		})
	}

	/// Where a place is now: its drive can be in another slot, or in none. The
	/// folder itself does not have to be there.
	pub(super) fn folder_of( &self , place: &Place ) -> Option<PathBuf> {
		let root = self.slots()?;
		let ( slot , below ) = place.path.split_once( '/' ).unwrap_or( ( &place.path , "" ) );
		let mut numbers = vec![ slot.to_string() ];
		if place.is_known() {
			numbers.extend( ( 1..=slots::COUNT ).map( |number| number.to_string() ) );
		} else if !slots::look( root ).slots.iter().any( |one| one.number.to_string() == slot ) {
			// Without the drive's id, at least there has to be one.
			return None;
		}
		numbers.into_iter().filter( |number| root.join( number ).is_dir() ).find_map( |number| {
			let path = if below.is_empty() { number } else { format!( "{number}/{below}" ) };
			let now = Place::at( root , &path );
			// A slot whose drive is out is a folder of another drive.
			( now.is_known() == place.is_known() && now.is( place ) ).then( || root.join( path ) )
		})
	}

	/// Does every move that is to be done, the oldest first. Answers at once
	/// when they run already.
	pub fn run_moves( &self , changed: Arc<dyn Fn() + Send + Sync> ) -> Result<String> {
		let ( mut seen , mut notes , mut problems ) = ( Vec::new() , Vec::new() , Vec::new() );
		loop {
			let mut running = lock( &self.moves.running );
			if running.is_some() || self.stop.load( Ordering::Relaxed ) {
				break;
			}
			let all = self.store.read( moves::list )?;
			let next = all.into_iter().rev().find( |one| one.state.is_active() && !seen.contains( &one.id ) );
			let Some( one ) = next else { break };
			let live = Arc::new( Live {
				id: one.id.clone(),
				stop: AtomicBool::new( false ),
				by_owner: AtomicBool::new( false ),
				phase: Mutex::default(),
				done: AtomicU64::new( 0 ),
				total: AtomicU64::new( 0 ),
				pace: Pace::default(),
				changed: changed.clone(),
			});
			*running = Some( live.clone() );
			drop( running );
			seen.push( one.id.clone() );
			let result = self.run_move( one , &live );
			*lock( &self.moves.running ) = None;
			changed();
			match result {
				Ok( note ) => notes.push( note ),
				Err( err ) => problems.push( format!( "{err:#}" ) ),
			}
		}
		if !problems.is_empty() {
			bail!( problems.join( "; " ) );
		}
		Ok( if notes.is_empty() { "nothing to move".into() } else { notes.join( "; " ) } )
	}

	fn run_move( &self , mut one: Move , live: &Live ) -> Result<String> {
		self.drives();
		let undoes = one.step == Step::Undoing;
		// A panic must not leave the repo closed or the move running for ever.
		let result = std::panic::catch_unwind( std::panic::AssertUnwindSafe( || {
			Work { library: self , live , one: &mut one }.run()
		}));
		let result = result.unwrap_or_else( |_| Err( anyhow::anyhow!( "the move ended in a panic" ) ) );
		if let Ok( repo ) = self.get( &one.repo ) {
			repo.moving.store( false , Ordering::SeqCst );
			repo.closing.store( false , Ordering::SeqCst );
		}
		match result {
			Ok( () ) if undoes => {
				self.store.write( |tx| moves::remove( tx , &one.id ) )?;
				return Ok( format!( "{}: the unfinished copy was deleted" , one.repo ) );
			}
			Ok( () ) => ( one.state , one.problem , one.ended_at ) = ( State::Done , String::new() , Some( Time::now() ) ),
			// At the end of this program it stays as it is, to go on at the next start.
			Err( _ ) if live.is_stopping() => {
				if live.by_owner.load( Ordering::Relaxed ) {
					( one.state , one.problem ) = ( State::Stopped , String::new() );
				}
			}
			Err( err ) => {
				// With a drive gone, whatever was being read or written failed.
				let away = err.downcast_ref::<Away>().map( |away| away.0.clone() ).or_else( || self.away( &one ) );
				( one.state , one.problem ) = match away {
					Some( problem ) => ( State::Waiting , problem ),
					None => ( State::Failed , format!( "{err:#}" ) ),
				};
			}
		}
		self.store.write( |tx| moves::save( tx , &one ) )?;
		if one.state == State::Failed {
			bail!( "moving {}: {}" , one.repo , one.problem );
		}
		Ok( format!( "{}: {}" , one.repo , one.state.name() ) )
	}

	/// The drive that a move needs and that is not there.
	fn away( &self , one: &Move ) -> Option<String> {
		if !self.get( &one.repo ).is_ok_and( |repo| repo.is_connected() ) {
			return Some( format!( "the drive with {} is not connected" , one.repo ) );
		}
		let ( place , which ) = if one.step == Step::Deleting { ( &one.from , "old" ) } else { ( &one.to , "new" ) };
		self.folder_of( place ).is_none().then( || format!( "the {which} drive is not connected" ) )
	}
}

fn at_field( err: anyhow::Error , field: &'static str ) -> anyhow::Error {
	match err.downcast::<crate::errors::Refusal>() {
		Ok( refusal ) => refusal.field( field ).into(),
		Err( err ) => err,
	}
}

fn check_room( folder: &Path , bytes: u64 ) -> Result<()> {
	let free = disk::space( folder ).map( |space| space.free_bytes );
	let Some( free ) = free.filter( |free| *free < bytes + HEADROOM ) else { return Ok( () ) };
	let message = format!(
		"it needs {} GB, with 5 GB to spare, and the drive has {} GB free",
		( bytes + HEADROOM ).div_ceil( 1 << 30 ),
		free >> 30
	);
	Err( refuse( 413 , message ).field( "slot" ).into() )
}

/// Every file of a repo but its config and locks, in the order they are copied.
fn files( folder: &Path ) -> Result<Vec<( Name , u64 )>> {
	let mut all = Vec::new();
	for kind in Kind::COPIED {
		// A copy that was just begun does not have all of its folders.
		if !folder.join( kind.folder() ).is_dir() {
			continue;
		}
		let mut found = store::list( folder , kind )?;
		found.sort();
		for ( id , size ) in found {
			all.push( ( Name::new( kind.folder() , &id )? , size ) );
		}
	}
	Ok( all )
}

fn size_of( folder: &Path ) -> Result<u64> {
	Ok( files( folder )?.iter().map( |( _ , size )| size ).sum() )
}

fn label( name: &Name ) -> String {
	format!( "{}/{}" , name.kind.folder() , name.id() )
}

/// One folder by two names, as when a drive is in two slots.
fn is_same_folder( a: &Path , b: &Path ) -> bool {
	#[cfg( unix )]
	{
		use std::os::unix::fs::MetadataExt;

		let id = |path: &Path| std::fs::metadata( path ).map( |facts| ( facts.dev() , facts.ino() ) ).ok();
		if id( a ).is_some() && id( a ) == id( b ) {
			return true;
		}
	}
	let real = |path: &Path| std::fs::canonicalize( path ).unwrap_or_else( |_| path.to_path_buf() );
	real( a ) == real( b )
}

struct Work<'a> {
	library: &'a Library,
	live: &'a Live,
	one: &'a mut Move,
}

impl Work<'_> {
	fn save( &self ) -> Result<()> {
		self.library.store.write( |tx| moves::save( tx , self.one ) )
	}

	fn repo( &self ) -> Result<( Arc<Repo> , PathBuf )> {
		let repo = self.library.get_added( &self.one.repo )?;
		let folder = repo.folder().ok_or_else( || Away( format!( "the drive with {} is not connected" , self.one.repo ) ) )?;
		Ok( ( repo , folder ) )
	}

	fn run( &mut self ) -> Result<()> {
		( self.one.state , self.one.problem ) = ( State::Running , String::new() );
		if self.one.step == Step::Copying {
			self.bring()?;
			if self.one.keep_old || self.one.from == Place::default() {
				return Ok( () );
			}
			self.one.step = Step::Deleting;
			self.save()?;
		}
		let undoes = self.one.step == Step::Undoing;
		let place = if undoes { self.one.to.clone() } else { self.one.from.clone() };
		self.delete( &place , undoes )
	}

	// -----------------------------------------------------------------------
	// To the new place

	fn bring( &mut self ) -> Result<()> {
		let ( repo , source ) = self.repo()?;
		let target = self.library.folder_of( &self.one.to ).ok_or_else( || Away( "the new drive is not connected".into() ) )?;
		// This program ended right before it could note that the repo is there. It
		// was found by itself since.
		if is_same_folder( &source , &target ) {
			if self.one.renaming {
				self.one.from = Place::default();
			} else {
				self.library.runner.check( &target , &repo.password() , &self.live.stop )?;
			}
			return self.switch( &repo , &target );
		}
		library::writable( &target )?;
		if !self.one.keep_old && !target.exists() && self.rename( &repo , &source , &target )? {
			return Ok( () );
		}
		let there = if target.exists() { size_of( &target )? } else { 0 };
		check_room( target.ancestors().find( |folder| folder.is_dir() ).unwrap_or( &target ) , self.one.bytes.saturating_sub( there ) )?;
		std::fs::create_dir_all( &target ).with_context( || format!( "making {}" , target.display() ) )?;
		// From a try that was cut off right before its end. Until all is checked
		// again it is no repo.
		if target.join( "config" ).exists() {
			std::fs::remove_file( target.join( "config" ) )?;
		}

		self.copy( &source , &target , false )?;
		self.check( &source , &target )?;
		self.close( &repo )?;
		self.copy( &source , &target , true )?;
		self.compare( &source , &target )?;
		let config = std::fs::read( source.join( "config" ) )?;
		store::add_config( &target , &config )?;
		let checked = self.library.runner.check( &target , &repo.password() , &self.live.stop );
		if checked.is_err() {
			let _ = std::fs::remove_file( target.join( "config" ) );
		}
		checked?;
		self.live.go_on()?;
		self.switch( &repo , &target )
	}

	/// Within one drive nothing has to be copied. Answers whether that worked.
	fn rename( &mut self , repo: &Arc<Repo> , source: &Path , target: &Path ) -> Result<bool> {
		let slot = |place: &Place| place.path.split( '/' ).next().unwrap_or_default().to_string();
		if slot( &self.one.from ) != slot( &self.one.to ) || target.starts_with( source ) {
			return Ok( false );
		}
		self.close( repo )?;
		if let Some( above ) = target.parent() {
			std::fs::create_dir_all( above )?;
		}
		let quiet = repo.quiet();
		self.library.runner.wait_idle( &self.live.stop );
		self.live.go_on()?;
		self.one.renaming = true;
		self.save()?;
		let renamed = std::fs::rename( source , target );
		drop( quiet );
		if renamed.is_err() {
			self.one.renaming = false;
			repo.moving.store( false , Ordering::SeqCst );
			repo.closing.store( false , Ordering::SeqCst );
			return Ok( false );
		}
		self.one.from = Place::default();
		self.switch( repo , target )?;
		Ok( true )
	}

	/// Copies what the new place does not have yet. `closely` reads each file back
	/// at once.
	fn copy( &mut self , source: &Path , target: &Path , closely: bool ) -> Result<()> {
		let all = files( source )?;
		let there: HashMap<String , u64> = files( target )?.iter().map( |( name , size )| ( label( name ) , *size ) ).collect();
		let is_there = |name: &Name , size: u64| there.get( &label( name ) ) == Some( &size );
		self.one.bytes = all.iter().map( |( _ , size )| size ).sum();
		let done = all.iter().filter( |( name , size )| is_there( name , *size ) ).map( |( _ , size )| size ).sum();
		if !closely {
			self.live.enter( Phase::Copying , done , self.one.bytes );
		}
		let mut damaged = Vec::new();
		for ( name , size ) in all.iter().filter( |( name , size )| !is_there( name , *size ) ) {
			self.live.go_on()?;
			let Some( content ) = store::whole( source , name )? else {
				damaged.push( label( name ) );
				if damaged.len() == MOST_DAMAGED { break } else { continue }
			};
			// One of another length is a leftover of an earlier try.
			store::remove_from_copy( target , name )?;
			store::add_to_copy( target , name , &content )?;
			if ( closely || !self.one.checked.is_empty() ) && !store::is_sound( target , name )? {
				bail!( "{} does not read back from the new drive as it was written" , label( name ) );
			}
			self.live.did( *size );
		}
		if !damaged.is_empty() {
			let least = if damaged.len() == MOST_DAMAGED { "at least " } else { "" };
			bail!(
				"{least}{} files of the repo are damaged, so it was not moved and nothing was deleted: {}",
				damaged.len(),
				damaged.join( ", " )
			);
		}
		self.save()
	}

	/// Reads every file back from the new place.
	fn check( &mut self , source: &Path , target: &Path ) -> Result<()> {
		let mut all = files( target )?;
		all.sort_by_key( |( name , _ )| label( name ) );
		let total = all.iter().map( |( _ , size )| size ).sum();
		let done = all.iter().filter( |( name , _ )| label( name ) <= self.one.checked ).map( |( _ , size )| size ).sum();
		self.live.enter( Phase::Checking , done , total );
		let mut saved = Instant::now();
		for ( name , size ) in all {
			let label = label( &name );
			if label <= self.one.checked {
				continue;
			}
			self.live.go_on()?;
			if !store::is_sound( target , &name )? {
				// Once more, as a single bad write is no reason to begin again.
				store::remove_from_copy( target , &name )?;
				let content = store::whole( source , &name )?.with_context( || format!( "{label} of the repo is damaged" ) )?;
				store::add_to_copy( target , &name , &content )?;
				if !store::is_sound( target , &name )? {
					bail!( "{label} does not read back from the new drive as it was written" );
				}
			}
			self.one.checked = label;
			self.live.did( size );
			if saved.elapsed() > SAVE_EVERY {
				self.save()?;
				saved = Instant::now();
			}
		}
		self.save()
	}

	/// Holds up new backups, and waits for the ones that run.
	fn close( &self , repo: &Repo ) -> Result<()> {
		repo.closing.store( true , Ordering::SeqCst );
		// In a turn with those that start one, so none slips through.
		let is_busy = || -> Result<bool> {
			let runs = self.library.store.write( |tx| clients::open_runs( tx ) )?;
			Ok( repo.importing.load( Ordering::SeqCst ) || runs.iter().any( |run| run.repo == self.one.repo ) )
		};
		if is_busy()? {
			self.live.enter( Phase::Waiting , 0 , 0 );
			while is_busy()? {
				self.live.go_on()?;
				std::thread::sleep( Duration::from_secs( 1 ) );
			}
		}
		repo.moving.store( true , Ordering::SeqCst );
		self.live.enter( Phase::Switching , 0 , 0 );
		self.live.go_on()
	}

	/// Everything that is in the old place is in the new one.
	fn compare( &self , source: &Path , target: &Path ) -> Result<()> {
		let there: HashMap<String , u64> = files( target )?.iter().map( |( name , size )| ( label( name ) , *size ) ).collect();
		for ( name , size ) in files( source )? {
			if there.get( &label( &name ) ) != Some( &size ) {
				bail!( "{} is not at the new place as it is at the old one" , label( &name ) );
			}
		}
		Ok( () )
	}

	/// From here on the repo is at its new place.
	fn switch( &mut self , repo: &Arc<Repo> , target: &Path ) -> Result<()> {
		let root = self.library.slots().context( "there are no slots" )?;
		let place = Place::at( root , &target.strip_prefix( root )?.to_string_lossy() );
		let mut kept: Vec<Place> = repo.kept().into_iter().filter( |copy| !copy.is( &place ) && !copy.is( &self.one.from ) ).collect();
		if self.one.from != Place::default() {
			kept.push( self.one.from.clone() );
		}
		let _quiet = repo.quiet();
		self.one.to = place.clone();
		self.library.store.write( |tx| {
			restic_repos::set_place( tx , &self.one.repo , &place.path , &place.drive )?;
			restic_repos::change_kept( tx , &self.one.repo , |own| own.clone_from( &kept ) )?;
			if !self.one.keep_old && self.one.from != Place::default() {
				self.one.step = Step::Deleting;
			}
			moves::save( tx , self.one )
		})?;
		repo.now_at( target.to_path_buf() , &place , kept );
		repo.moving.store( false , Ordering::SeqCst );
		repo.closing.store( false , Ordering::SeqCst );
		Ok( () )
	}

	// -----------------------------------------------------------------------
	// The copy that is to go

	/// Deletes a copy of the repo that is not the repo: only the files restic
	/// names, and only while the repo itself has every one of them.
	fn delete( &mut self , place: &Place , undoes: bool ) -> Result<()> {
		let ( repo , current ) = self.repo()?;
		let which = if undoes { "new" } else { "old" };
		let folder = self.library.folder_of( place ).ok_or_else( || Away( format!( "the {which} drive is not connected" ) ) )?;
		if folder.is_dir() {
			// A link in the copy could lead to the repo itself.
			let is_linked = |kind: &Kind| {
				let below = folder.join( kind.folder() );
				below.exists() && is_same_folder( &below , &current.join( kind.folder() ) )
			};
			if Kind::COPIED.iter().any( is_linked ) || is_same_folder( &folder , &current ) || current.starts_with( &folder ) || folder.starts_with( &current ) {
				bail!( "that is where the repo is now, so nothing was deleted" );
			}
			if !undoes && !repo.is_kept_copy( &folder ) {
				bail!( "that is not an old copy of the repo, so nothing was deleted" );
			}
			let own = slots::fingerprint( &folder );
			if own.is_some() && own != repo.fingerprint() || own.is_none() && !undoes && !self.one.deleting {
				bail!( "there is another repo or none at the {which} place, so nothing was deleted" );
			}
			library::writable( &folder )?;
			self.live.enter( Phase::Deleting , 0 , 0 );
			let there: HashMap<String , u64> = files( &current )?.iter().map( |( name , size )| ( label( name ) , *size ) ).collect();
			let all = files( &folder )?;
			if let Some( ( name , _ ) ) = all.iter().find( |( name , size )| there.get( &label( name ) ) != Some( size ) ) {
				bail!( "{} is only in the {which} copy, so nothing was deleted" , label( name ) );
			}
			// What reads the old copy now may finish.
			drop( repo.quiet() );
			self.library.runner.wait_idle( &self.live.stop );
			self.live.go_on()?;
			self.one.deleting = true;
			self.save()?;
			self.live.enter( Phase::Deleting , 0 , all.iter().map( |( _ , size )| size ).sum() );
			// The config first: without it nobody takes the rest for a repo.
			store::remove_from_copy( &folder , &Name::new( "config" , "config" )? )?;
			for ( name , size ) in all.iter().rev() {
				self.live.go_on()?;
				store::remove_from_copy( &folder , name )?;
				self.live.did( *size );
			}
			if folder.join( "locks" ).is_dir() {
				for ( id , _ ) in store::list( &folder , Kind::Lock )? {
					store::remove_from_copy( &folder , &Name::new( "locks" , &id )? )?;
				}
			}
			self.one.left = store::remove_folders( &folder )?;
		}
		if undoes {
			return Ok( () );
		}
		let kept: Vec<Place> = repo.kept().into_iter().filter( |copy| !copy.is( place ) ).collect();
		self.library.store.write( |tx| restic_repos::change_kept( tx , &self.one.repo , |own| own.clone_from( &kept ) ) )?;
		repo.set_kept( kept );
		Ok( () )
	}
}

#[cfg( test )]
#[path = "moving_tests.rs"]
mod tests;

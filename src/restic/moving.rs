//! Moves a repo to another folder or drive. The files are copied, each is read
//! back from the new place, and only then does the app use that. The old copy is
//! deleted last, if it is to go at all.
//!
//! A copy has no config until everything else in it was checked, so a half of
//! one is never taken for a repo. Backups go on meanwhile: only for the last
//! look at what came in since do they wait.

use std::collections::HashMap;
use std::sync::atomic::{ AtomicBool , AtomicU64 , Ordering };
use std::sync::{ Arc , Mutex , MutexGuard };
use std::time::{ Duration , Instant };

use anyhow::{ Context , bail };

use super::files::Files;
use super::library::{ self , Library , Repo };
use super::pace::Pace;
use super::places::Place;
use super::slots;
use super::store::{ HEADROOM , Kind , Name };
use crate::errors::{ Result , conflict , invalid_field , not_found , refuse , unavailable };
use crate::models::merges::{ self , State };
use crate::models::moves::{ self , Move , Step };
use crate::models::{ clients , clones , restic_repos };
use crate::time::Time;

/// Told to pages when a move changed or went on.
pub const TOPIC: &str = "moves";
/// A remote that does not answer is not asked again before.
const RETRY_MINUTES: i64 = 10;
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

	pub(super) fn new( id: &str , changed: Arc<dyn Fn() + Send + Sync> ) -> Live {
		Live {
			id: id.to_string(),
			stop: AtomicBool::new( false ),
			by_owner: AtomicBool::new( false ),
			phase: Mutex::default(),
			done: AtomicU64::new( 0 ),
			total: AtomicU64::new( 0 ),
			pace: Pace::default(),
			changed,
		}
	}

	pub(super) fn stop( &self , by_owner: bool ) {
		if by_owner {
			self.by_owner.store( true , Ordering::Relaxed );
		}
		self.stop.store( true , Ordering::Relaxed );
	}

	pub(super) fn stopping( &self ) -> &AtomicBool {
		&self.stop
	}

	pub(super) fn is_by_owner( &self ) -> bool {
		self.by_owner.load( Ordering::Relaxed )
	}

	pub(super) fn enter( &self , phase: Phase , done: u64 , total: u64 ) {
		*lock( &self.phase ) = phase;
		self.done.store( done , Ordering::Relaxed );
		self.total.store( total , Ordering::Relaxed );
		self.pace.restart();
		( self.changed )();
	}

	pub(super) fn did( &self , bytes: u64 ) {
		self.done.fetch_add( bytes , Ordering::Relaxed );
		self.pace.add( bytes );
		if self.pace.is_due() {
			( self.changed )();
		}
	}

	pub(super) fn go_on( &self ) -> Result<()> {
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
	/// Empty for a drive in a slot.
	pub remote: &'a str,
	pub slot: u32,
	/// The whole folder on the drive or remote: `backups/photos`.
	pub folder: &'a str,
	pub keep_old: bool,
}

impl Library {
	/// Puts a move on the list. [`Library::run_moves`] does it.
	pub fn move_repo( &self , wanted: &Wanted ) -> Result<Move> {
		let repo = self.get_added( wanted.repo )?;
		if repo.is_linked() {
			return Err( conflict( "this repo is on a linked server: move it there" ).into() );
		}
		let away = || unavailable( "the drive with this repo is not connected" );
		let folder = repo.folder().ok_or_else( away )?;
		let ( above , name ) = library::whole_folder( wanted.folder )?;
		let ( to , target ) = self.new_place( wanted.remote , wanted.slot , &above , name )?;
		if let Files::Folder( target ) = &target
			&& self.repos().iter().filter_map( |repo| repo.folder() ).any( |own| own.folder().is_some_and( |own| target.starts_with( own ) ) )
		{
			return Err( invalid_field( "folder" , "that folder is inside a repo" ).into() );
		}
		if !wanted.keep_old && folder.check_writable().is_err() {
			let message = "the drive it is on is mounted read-only, so the old copy cannot be deleted: keep it, or mount the drive with --writable first";
			return Err( conflict( message ).field( "keep_old" ).into() );
		}
		let from = self.place_at( &folder )?;
		let bytes = size_of( &folder )?;
		let is_rename = !wanted.keep_old && from.remote.is_empty() && storage( &from ) == storage( &to );
		self.store.write( |tx| {
			merges::check_free( tx , wanted.repo )?;
			let queued: Vec<Move> = moves::list( tx )?.into_iter().filter( |one| one.state != State::Done ).collect();
			if queued.iter().any( |one| one.step == Step::Copying && one.to.is( &to ) ) {
				return Err( conflict( "another repo is on its way there" ).field( "folder" ).into() );
			}
			if !is_rename {
				// What those before it still take is not known to the drive yet.
				let others = queued.iter().filter( |one| one.step == Step::Copying && storage( &one.to ) == storage( &to ) );
				check_room( &target , bytes + others.map( |one| one.bytes ).sum::<u64>() )?;
			}
			let one = Move { repo: repo.entry.name.clone() , keep_old: wanted.keep_old , from , to , bytes , ..Move::default() };
			moves::add( tx , one )
		})
	}

	/// Where a new copy of a repo can go, checked to be free.
	pub(super) fn new_place( &self , remote: &str , slot: u32 , above: &[ &str ] , name: &str ) -> Result<( Place , Files )> {
		if !remote.is_empty() {
			let ( path , files ) = self.free_far_place( remote , above , name ).map_err( |err| at_field( err , "folder" ) )?;
			return Ok( ( Place::far( remote , &path ) , files ) );
		}
		let root = self.slots().ok_or_else( || conflict( "docker.slots_dir is not set" ) )?;
		let ( path , folder ) = self.free_place( slot , above , name ).map_err( |err| at_field( err , "folder" ) )?;
		Ok( ( Place::at( root , &path ) , folder.into() ) )
	}

	/// Has a copy that a move left behind deleted.
	pub fn delete_kept( &self , name: &str , remote: &str , path: &str ) -> Result<Move> {
		let repo = self.get_added( name )?;
		let root = self.slots().ok_or_else( || conflict( "docker.slots_dir is not set" ) )?;
		let wanted = if remote.is_empty() { Place::at( root , path ) } else { Place::far( remote , path ) };
		let from = repo.kept().into_iter().find( |copy| copy.is( &wanted ) );
		let from = from.ok_or_else( || not_found( "there is no old copy there" ) )?;
		if self.store.read( clones::list )?.iter().any( |one| one.to.is( &from ) ) {
			return Err( conflict( "that clone is kept up to date: remove it from the clones" ).into() );
		}
		if remote.is_empty() {
			library::writable( &root.join( path ) )?;
		}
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
			( one.state , one.problem , one.ended_at , one.retry_at ) = ( State::Running , String::new() , None , None );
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
			// A remote is not asked here, in the middle of the database's turn.
			let is_there = || match self.folder_of( &one.to ) {
				Some( Files::Folder( folder ) ) => folder.exists(),
				Some( Files::Far( _ ) ) => true,
				None => false,
			};
			if one.state == State::Done || one.step == Step::Deleting || !is_there() {
				moves::remove( tx , id )?;
				return Ok( false );
			}
			( one.state , one.step , one.problem ) = ( State::Running , Step::Undoing , String::new() );
			moves::save( tx , &one )?;
			Ok( true )
		})
	}

	fn place_at( &self , files: &Files ) -> Result<Place> {
		match files {
			Files::Far( far ) => Ok( Place::far( &far.remote , &far.folder ) ),
			Files::Folder( folder ) => {
				let root = self.slots().context( "there are no slots" )?;
				Ok( Place::at( root , &folder.strip_prefix( root )?.to_string_lossy() ) )
			}
		}
	}

	/// Where a place is now: its drive can be in another slot, or in none. The
	/// folder itself does not have to be there.
	pub(super) fn folder_of( &self , place: &Place ) -> Option<Files> {
		if !place.remote.is_empty() {
			return Some( Files::Far( self.far( &place.remote , &place.path ) ) );
		}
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
			( now.is_known() == place.is_known() && now.is( place ) ).then( || root.join( path ).into() )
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
			let next = all.into_iter().rev().find( |one| one.state.is_active() && one.retry_at.is_none_or( Time::is_past ) && !seen.contains( &one.id ) );
			let Some( one ) = next else { break };
			let live = Arc::new( Live::new( &one.id , changed.clone() ) );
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
				// A connection that breaks is nothing the owner has to see to.
				let is_far = [ &one.from , &one.to ].iter().any( |place| !place.remote.is_empty() ) || self.get( &one.repo ).is_ok_and( |repo| repo.far().is_some() );
				let is_broken = is_far && crate::errors::as_refusal( &err ).is_some_and( |refusal| refusal.status == 503 );
				let away = away.or_else( || is_broken.then( || format!( "{err:#}" ) ) );
				one.retry_at = ( is_far && away.is_some() ).then( || Time::now().plus_minutes( RETRY_MINUTES ) );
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
		let far = self.get( &one.repo ).ok().and_then( |repo| repo.far() );
		if let Some( far ) = &far && far.look().is_err() {
			return Some( format!( "{} does not answer: {}" , far.remote , far.problem() ) );
		}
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

pub(super) fn check_room( files: &Files , bytes: u64 ) -> Result<()> {
	let Some( free ) = files.free_bytes().filter( |free| *free < bytes + HEADROOM ) else { return Ok( () ) };
	let message = format!(
		"it needs {} GB, with 5 GB to spare, and the drive has {} GB free",
		( bytes + HEADROOM ).div_ceil( 1 << 30 ),
		free >> 30
	);
	Err( refuse( 413 , message ).field( "slot" ).into() )
}

/// The slot or remote a place is on.
fn storage( place: &Place ) -> ( &str , &str ) {
	( &place.remote , if place.remote.is_empty() { place.path.split( '/' ).next().unwrap_or_default() } else { "" } )
}

fn size_of( files: &Files ) -> Result<u64> {
	Ok( files.all()?.iter().map( |( _ , size )| size ).sum() )
}

pub(super) fn config() -> Result<Name> {
	Name::new( "config" , "config" )
}

pub(super) fn label( name: &Name ) -> String {
	format!( "{}/{}" , name.kind.folder() , name.id() )
}

/// Reads every file of a copy back, but for those up to `checked`, and says now
/// and then how far it is.
pub(super) fn check_copy(
	live: &Live,
	source: &Files,
	target: &Files,
	checked: &mut String,
	save: &mut dyn FnMut( &str ) -> Result<()>,
) -> Result<()> {
	let mut all = target.all()?;
	all.sort_by_key( |( name , _ )| label( name ) );
	let total = all.iter().map( |( _ , size )| size ).sum();
	let done = all.iter().filter( |( name , _ )| label( name ) <= *checked ).map( |( _ , size )| size ).sum();
	live.enter( Phase::Checking , done , total );
	let mut saved = Instant::now();
	for ( name , size ) in all {
		let label = label( &name );
		if label <= *checked {
			continue;
		}
		live.go_on()?;
		if !target.is_sound( &name )? {
			// Once more, as a single bad write is no reason to begin again.
			target.remove_from_copy( &name )?;
			let content = source.whole( &name )?.with_context( || format!( "{label} of the repo is damaged" ) )?;
			target.add_to_copy( &name , &content )?;
			if !target.is_sound( &name )? {
				bail!( "{label} does not read back from the new place as it was written" );
			}
		}
		*checked = label;
		live.did( size );
		if saved.elapsed() > SAVE_EVERY {
			save( checked )?;
			saved = Instant::now();
		}
	}
	Ok( () )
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

	fn repo( &self ) -> Result<( Arc<Repo> , Files )> {
		let repo = self.library.get_added( &self.one.repo )?;
		let folder = repo.folder().ok_or_else( || Away( format!( "the drive with {} is not connected" , self.one.repo ) ) )?;
		Ok( ( repo , folder ) )
	}

	fn run( &mut self ) -> Result<()> {
		( self.one.state , self.one.problem , self.one.retry_at ) = ( State::Running , String::new() , None );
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
		if source.is( &target ) {
			if self.one.renaming {
				self.one.from = Place::default();
			} else {
				self.library.runner.check( &target , &repo.password() , &self.live.stop )?;
			}
			return self.switch( &repo , &target );
		}
		target.check_writable()?;
		if !self.one.keep_old && target.folder().is_some() && !target.exists()? && self.rename( &repo , &source , &target )? {
			return Ok( () );
		}
		let there = if target.exists()? { size_of( &target )? } else { 0 };
		check_room( &target , self.one.bytes.saturating_sub( there ) )?;
		target.begin_copy()?;
		// From a try that was cut off right before its end. Until all is checked
		// again it is no repo.
		target.remove_from_copy( &config()? )?;

		self.copy( &source , &target , false )?;
		self.check( &source , &target )?;
		self.close( &repo )?;
		self.copy( &source , &target , true )?;
		self.compare( &source , &target )?;
		target.add_config( &source.read_all( &config()? )? )?;
		let checked = self.library.runner.check( &target , &repo.password() , &self.live.stop );
		if checked.is_err() {
			let _ = target.remove_from_copy( &config()? );
		}
		checked?;
		self.live.go_on()?;
		self.switch( &repo , &target )
	}

	/// Within one drive nothing has to be copied. Answers whether that worked.
	fn rename( &mut self , repo: &Arc<Repo> , source: &Files , target: &Files ) -> Result<bool> {
		let ( Files::Folder( from ) , Files::Folder( to ) ) = ( source , target ) else { return Ok( false ) };
		if storage( &self.one.from ) != storage( &self.one.to ) || to.starts_with( from ) {
			return Ok( false );
		}
		self.close( repo )?;
		if let Some( above ) = to.parent() {
			std::fs::create_dir_all( above )?;
		}
		let quiet = repo.quiet();
		self.library.runner.wait_idle( &self.live.stop );
		self.live.go_on()?;
		self.one.renaming = true;
		self.save()?;
		let renamed = std::fs::rename( from , to );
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
	fn copy( &mut self , source: &Files , target: &Files , closely: bool ) -> Result<()> {
		let all = source.all()?;
		let there: HashMap<String , u64> = target.all()?.iter().map( |( name , size )| ( label( name ) , *size ) ).collect();
		let is_there = |name: &Name , size: u64| there.get( &label( name ) ) == Some( &size );
		self.one.bytes = all.iter().map( |( _ , size )| size ).sum();
		let done = all.iter().filter( |( name , size )| is_there( name , *size ) ).map( |( _ , size )| size ).sum();
		if !closely {
			self.live.enter( Phase::Copying , done , self.one.bytes );
		}
		let mut damaged = Vec::new();
		for ( name , size ) in all.iter().filter( |( name , size )| !is_there( name , *size ) ) {
			self.live.go_on()?;
			let Some( content ) = source.whole( name )? else {
				damaged.push( label( name ) );
				if damaged.len() == MOST_DAMAGED { break } else { continue }
			};
			// One of another length is a leftover of an earlier try.
			target.remove_from_copy( name )?;
			target.add_to_copy( name , &content )?;
			if ( closely || !self.one.checked.is_empty() ) && !target.is_sound( name )? {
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
	fn check( &mut self , source: &Files , target: &Files ) -> Result<()> {
		let mut checked = std::mem::take( &mut self.one.checked );
		let result = check_copy( self.live , source , target , &mut checked , &mut |checked| {
			self.one.checked = checked.to_string();
			self.save()
		});
		self.one.checked = checked;
		result?;
		self.save()
	}

	/// Holds up new backups, and waits for the ones that run.
	fn close( &self , repo: &Repo ) -> Result<()> {
		repo.closing.store( true , Ordering::SeqCst );
		// In a turn with those that start one, so none slips through.
		let is_busy = || -> Result<bool> {
			let runs = self.library.store.write( |tx| clients::open_runs( tx ) )?;
			Ok( repo.importing.load( Ordering::SeqCst ) || repo.cloning.load( Ordering::SeqCst ) || repo.is_added_to() || runs.iter().any( |run| run.repo == self.one.repo ) )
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
	fn compare( &self , source: &Files , target: &Files ) -> Result<()> {
		let there: HashMap<String , u64> = target.all()?.iter().map( |( name , size )| ( label( name ) , *size ) ).collect();
		for ( name , size ) in source.all()? {
			if there.get( &label( &name ) ) != Some( &size ) {
				bail!( "{} is not at the new place as it is at the old one" , label( &name ) );
			}
		}
		Ok( () )
	}

	/// From here on the repo is at its new place.
	fn switch( &mut self , repo: &Arc<Repo> , target: &Files ) -> Result<()> {
		let place = self.library.place_at( target )?;
		let mut kept: Vec<Place> = repo.kept().into_iter().filter( |copy| !copy.is( &place ) && !copy.is( &self.one.from ) ).collect();
		if self.one.from != Place::default() {
			kept.push( self.one.from.clone() );
		}
		let _quiet = repo.quiet();
		self.one.to = place.clone();
		self.library.store.write( |tx| {
			restic_repos::set_place( tx , &self.one.repo , &place )?;
			restic_repos::change_kept( tx , &self.one.repo , |own| own.clone_from( &kept ) )?;
			if !self.one.keep_old && self.one.from != Place::default() {
				self.one.step = Step::Deleting;
			}
			moves::save( tx , self.one )
		})?;
		if let Files::Far( far ) = target {
			let _ = far.look();
		}
		repo.now_at( target.clone() , &place , kept );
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
		if folder.exists()? {
			if folder.overlaps( &current ) {
				bail!( "that is where the repo is now, so nothing was deleted" );
			}
			if !undoes && !repo.kept().iter().any( |copy| copy.is( place ) ) {
				bail!( "that is not an old copy of the repo, so nothing was deleted" );
			}
			folder.look()?;
			let own = folder.fingerprint();
			if own.is_some() && own != repo.fingerprint() || own.is_none() && !undoes && !self.one.deleting {
				bail!( "there is another repo or none at the {which} place, so nothing was deleted" );
			}
			folder.check_writable()?;
			self.live.enter( Phase::Deleting , 0 , 0 );
			let there: HashMap<String , u64> = current.all()?.iter().map( |( name , size )| ( label( name ) , *size ) ).collect();
			let all = folder.all()?;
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
			folder.remove_from_copy( &config()? )?;
			for ( name , size ) in all.iter().rev() {
				self.live.go_on()?;
				folder.remove_from_copy( name )?;
				self.live.did( *size );
			}
			for ( id , _ ) in folder.list( Kind::Lock ).unwrap_or_default() {
				folder.remove_from_copy( &Name::new( "locks" , &id )? )?;
			}
			self.one.left = folder.remove_folders()?;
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

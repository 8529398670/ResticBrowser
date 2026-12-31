//! Moves a folder to another place inside its repo, in every snapshot that has
//! it. A snapshot cannot be changed, so each gets one that takes its place: with
//! the same date, computer and tags, and new listings of the folders on the way.
//! Those point at the files that are there, so no contents are read or written.
//!
//! All new snapshots are made and checked before an old one goes, and `cleanup`
//! keeps the old ones to be put back.

mod trees;

use std::cell::RefCell;
use std::collections::{ HashMap , HashSet };
use std::sync::atomic::{ AtomicBool , AtomicU64 , Ordering };
use std::sync::{ Arc , Mutex , MutexGuard };

use anyhow::{ Context , bail };
use rustic_core::TreeId;
use rustic_core::repofile::{ SnapshotFile , Tree };

use self::trees::{ Check , Trees , is_inside };
use super::cleanup::problem;
use super::files::Files;
use super::library::{ Library , Repo };
use super::merge::{ first , target::Target };
use super::reader::{ self , Found , from_windows };
use crate::errors::{ Result , conflict , invalid_field , not_found , unavailable };
use crate::index::Kind;
use crate::models::folder_moves::{ self , FolderMove , Pair };
use crate::models::merges::{ self , State };
use crate::models::{ clients , clones , imports };
use crate::time::Time;

/// Told to pages when a move of a folder changed or went on.
pub const TOPIC: &str = "folder_moves";
/// A folder can be thousands deep, and each level is one call.
const STACK: usize = 256 << 20;
/// Listings kept in memory, as every snapshot has mostly the same.
const KEPT: usize = 4000;

fn lock<T>( mutex: &Mutex<T> ) -> MutexGuard<'_ , T> {
	mutex.lock().unwrap_or_else( |err| err.into_inner() )
}

/// The move that runs, as other threads see it. It counts snapshots.
pub struct Live {
	pub id: String,
	stop: AtomicBool,
	/// The owner stopped it, and not the end of this program.
	by_owner: AtomicBool,
	phase: Mutex<&'static str>,
	pub done: AtomicU64,
	pub total: AtomicU64,
	changed: Arc<dyn Fn() + Send + Sync>,
}

impl Live {
	pub fn phase( &self ) -> &'static str {
		*lock( &self.phase )
	}

	pub fn is_stopping( &self ) -> bool {
		self.stop.load( Ordering::Relaxed )
	}

	fn enter( &self , phase: &'static str , total: usize ) {
		*lock( &self.phase ) = phase;
		self.done.store( 0 , Ordering::Relaxed );
		self.total.store( total as u64 , Ordering::Relaxed );
		( self.changed )();
	}

	/// One more snapshot is done. Ends the run if it was asked to stop.
	fn did_one( &self ) -> Result<()> {
		self.done.fetch_add( 1 , Ordering::Relaxed );
		( self.changed )();
		self.go_on()
	}

	fn go_on( &self ) -> Result<()> {
		if self.is_stopping() { Err( Stopped.into() ) } else { Ok( () ) }
	}
}

/// The running move of a folder, if one is.
#[derive( Default )]
pub struct Rearranger {
	running: Mutex<Option<Arc<Live>>>,
}

impl Rearranger {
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

#[derive( Debug , thiserror::Error )]
#[error( "the move was stopped" )]
struct Stopped;

/// Something it needs is not there now, or is used. It is tried again soon.
#[derive( Debug , thiserror::Error )]
#[error( "{0}" )]
struct Away( String );

#[derive( Debug , thiserror::Error )]
#[error( "two different files would have the same path" )]
struct Clash( Vec<String> );

/// What brings the old folder back when it runs next, as it saves to its own path.
#[derive( Debug , PartialEq , Eq )]
pub struct ComesBack {
	/// backup, import or copy.
	pub kind: &'static str,
	pub name: String,
}

/// What a move would do.
pub struct Preview {
	/// How many have the folder.
	pub snapshots: usize,
	/// How many of those have something at the new place already.
	pub joined: usize,
	/// What the newest state of the folder holds.
	pub files: u64,
	pub bytes: u64,
	pub clashes: Vec<String>,
	pub comes_back: Vec<ComesBack>,
	/// Imports that go to the new place from then on.
	pub follows: Vec<String>,
	pub clones: usize,
}

fn cleaned( field: &str , text: &str ) -> Result<String> {
	let parts: Vec<&str> = text.split( '/' ).filter( |part| !part.is_empty() ).collect();
	if parts.is_empty() || text.len() > 4000 || parts.iter().any( |part| matches!( *part , "." | ".." ) || part.contains( '\0' ) ) {
		return Err( invalid_field( field , "that is no folder in the repo" ).into() );
	}
	Ok( format!( "/{}" , parts.join( "/" ) ) )
}

/// The two paths of a move, once they make sense.
fn places( from: &str , to: &str ) -> Result<( String , String )> {
	let ( from , to ) = ( cleaned( "from" , from )? , cleaned( "to" , to )? );
	if from == to {
		return Err( invalid_field( "to" , "the folder is there already" ).into() );
	}
	if is_inside( &to , &from ) {
		return Err( invalid_field( "to" , "a folder cannot go into itself" ).into() );
	}
	Ok( ( from , to ) )
}

/// The path that something has after the move.
fn now_at( path: &str , from: &str , to: &str ) -> String {
	if is_inside( path , from ) { format!( "{to}{}" , &path[ from.len().. ] ) } else { path.to_string() }
}

/// A backed-up folder as the tree has it.
fn in_tree( path: &str ) -> String {
	let path = from_windows( path );
	let path = path.trim_start_matches( "./" ).trim_matches( '/' );
	format!( "/{path}" )
}

/// The snapshot that takes the place of another.
fn successor( old: &SnapshotFile , tree: TreeId , from: &str , to: &str ) -> SnapshotFile {
	let mut new = old.clone();
	new.tree = tree;
	new.original = Some( first( old ) );
	( new.parent , new.parents ) = ( None , Vec::new() );
	new.id = Default::default();
	let own: Vec<String> = old.paths.iter().map( |path| in_tree( path ) ).collect();
	let moves = |path: &str| is_inside( path , from );
	let paths = old.paths.iter().zip( &own ).map( |( path , own )| if moves( own ) { now_at( own , from , to ) } else { path.clone() } );
	let paths: Vec<String> = paths.collect();
	// It went out of a folder that was backed up whole, so that one no longer says
	// that it is there.
	let has_all = own.iter().any( |path| moves( path ) ) && !own.iter().any( |path| !moves( path ) && is_inside( from , path ) );
	let is_covered = has_all || paths.iter().any( |path| is_inside( to , &in_tree( path ) ) );
	new.paths = Default::default();
	paths.into_iter().chain( ( !is_covered ).then( || to.to_string() ) ).for_each( |path| new.paths.add( path ) );
	new
}

/// It was made by an earlier run that was cut off.
fn is_same( a: &SnapshotFile , b: &SnapshotFile ) -> bool {
	a.tree == b.tree && a.time == b.time && a.original == b.original && a.hostname == b.hostname
		&& a.username == b.username && a.paths == b.paths && a.tags == b.tags
}

/// Reads listings, and keeps some.
struct Reader {
	repo: reader::Trees,
	kept: RefCell<HashMap<TreeId , Tree>>,
}

impl Reader {
	fn new( repo: reader::Trees ) -> Reader {
		Reader { repo , kept: RefCell::default() }
	}

	fn read( &self , id: &TreeId ) -> Result<Tree> {
		if let Some( tree ) = self.kept.borrow().get( id ) {
			return Ok( tree.clone() );
		}
		let tree = self.repo.get_tree( id )?;
		let mut kept = self.kept.borrow_mut();
		if kept.len() >= KEPT {
			kept.clear();
		}
		kept.insert( *id , tree.clone() );
		Ok( tree )
	}
}

/// Runs something that can go as deep as the folders do.
fn with_stack<T: Send>( work: impl FnOnce() -> Result<T> + Send ) -> Result<T> {
	std::thread::scope( |scope| {
		let thread = std::thread::Builder::new().stack_size( STACK ).spawn_scoped( scope , work )?;
		thread.join().unwrap_or_else( |_| Err( anyhow::anyhow!( "the move ended in a panic" ) ) )
	})
}

impl Library {
	/// The repo, if a folder in it can be moved at all.
	fn to_rearrange( &self , name: &str ) -> Result<Arc<Repo>> {
		let repo = self.get_added( name )?;
		match problem( &repo ) {
			// These pass by themselves.
			None | Some( "in_use" ) => Ok( repo ),
			Some( "remote" ) => Err( conflict( "this works only for repos on a drive in a slot" ).into() ),
			Some( "not_connected" ) => Err( unavailable( "the drive with this repo is not connected" ).into() ),
			Some( _ ) => Err( conflict( "this drive is mounted read-only: docker/slots.sh mounts it with --writable" ).into() ),
		}
	}

	/// What a move of a folder would do. Nothing is changed.
	pub fn preview_folder_move( &self , repo: &str , from: &str , to: &str ) -> Result<Preview> {
		let ( from , to ) = places( from , to )?;
		let repo = self.to_rearrange( repo )?;
		let name = repo.entry.name.as_str();
		let folder = repo.folder().ok_or_else( || unavailable( "the drive with this repo is not connected" ) )?;
		let ( snapshots , joined , clashes ) = with_stack( || {
			let opened = reader::open( folder , &repo.password() )?;
			let all = opened.repo.get_all_snapshots()?;
			let reader = Reader::new( opened.trees()? );
			let read = |id: &TreeId| reader.read( id );
			let mut trees = Trees::new( &read , &from , &to );
			let ( mut count , mut joined ) = ( 0 , 0 );
			for one in &all {
				if trees.rearranged( one.tree )?.is_some() {
					count += 1;
					joined += usize::from( trees.at( one.tree , &to )?.is_some() );
				}
			}
			Ok( ( count , joined , trees.clashes ) )
		})?;
		if snapshots == 0 {
			return Err( not_found( "no snapshot of this repo has that folder" ).into() );
		}
		let ( mut files , mut bytes ) = ( 0 , 0 );
		if let Some( index ) = &repo.index {
			let found = index.store.read( |tx| index.at( tx , &from ) )?;
			let newest = found.iter().flat_map( |child| &child.versions ).max_by_key( |version| version.runs.iter().max() );
			if let Some( newest ) = newest {
				( files , bytes ) = ( newest.files.unwrap_or( u64::from( newest.kind == Kind::File ) ) , newest.size );
			}
		}
		let ( mut comes_back , mut follows ) = ( Vec::new() , Vec::new() );
		let clones = self.store.read( |tx| {
			for task in clients::tasks( tx )?.into_iter().filter( |task| task.repo == name ) {
				let path = in_tree( &task.path );
				if is_inside( &path , &from ) || is_inside( &from , &path ) {
					comes_back.push( ComesBack { kind: "backup" , name: task.name } );
				}
			}
			for one in imports::list( tx )?.into_iter().filter( |one| one.repo == name ) {
				if is_inside( &one.put , &from ) {
					follows.push( one.name );
				} else if is_inside( &from , &one.put ) {
					comes_back.push( ComesBack { kind: "import" , name: one.name } );
				}
			}
			for one in merges::list( tx )?.into_iter().filter( |one| one.target == name && one.at.is_some() ) {
				comes_back.push( ComesBack { kind: "copy" , name: super::copying::source_of( &one ) } );
			}
			Ok( clones::list( tx )?.iter().filter( |one| one.repo == name ).count() )
		})?;
		Ok( Preview { snapshots , joined , files , bytes , clashes , comes_back , follows , clones } )
	}

	/// Puts a move of a folder on the list. [`Library::run_folder_moves`] does it.
	pub fn move_folder( &self , repo: &str , from: &str , to: &str ) -> Result<FolderMove> {
		let ( from , to ) = places( from , to )?;
		let repo = self.to_rearrange( repo )?;
		self.store.write( |tx| folder_moves::add( tx , FolderMove { repo: repo.entry.name.clone() , from , to , ..FolderMove::default() } ) )
	}

	pub fn continue_folder_move( &self , id: &str ) -> Result<FolderMove> {
		self.store.write( |tx| folder_moves::go_on( tx , id ) )
	}

	/// Has one stop: at once when it only waits, or soon when it runs.
	pub fn stop_folder_move( &self , id: &str ) -> Result<()> {
		let running = lock( &self.rearranges.running );
		if let Some( live ) = running.as_ref().filter( |live| live.id == id ) {
			live.by_owner.store( true , Ordering::Relaxed );
			live.stop.store( true , Ordering::Relaxed );
			return Ok( () );
		}
		self.store.write( |tx| {
			let mut one = folder_moves::get( tx , id )?;
			if !one.state.is_active() {
				return Err( conflict( "the move is not running" ).into() );
			}
			( one.state , one.problem , one.ended_at ) = ( State::Stopped , String::new() , Some( Time::now() ) );
			folder_moves::save( tx , &one )
		})
	}

	/// Does every move of a folder that is to be done, the oldest first. Answers
	/// at once when they run already.
	pub fn run_folder_moves( &self , changed: Arc<dyn Fn() + Send + Sync> ) -> Result<String> {
		let ( mut seen , mut notes , mut problems ) = ( Vec::new() , Vec::new() , Vec::new() );
		loop {
			let mut running = lock( &self.rearranges.running );
			if running.is_some() || self.stop.load( Ordering::Relaxed ) {
				break;
			}
			let all = self.store.read( folder_moves::list )?;
			let Some( one ) = all.into_iter().rev().find( |one| one.state.is_active() && !seen.contains( &one.id ) ) else { break };
			let live = Arc::new( Live {
				id: one.id.clone(),
				stop: AtomicBool::new( false ),
				by_owner: AtomicBool::new( false ),
				phase: Mutex::new( "reading" ),
				done: AtomicU64::new( 0 ),
				total: AtomicU64::new( 0 ),
				changed: changed.clone(),
			});
			*running = Some( live.clone() );
			drop( running );
			changed();
			seen.push( one.id.clone() );
			let result = self.run_folder_move( one , &live );
			*lock( &self.rearranges.running ) = None;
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

	fn run_folder_move( &self , mut one: FolderMove , live: &Live ) -> Result<String> {
		self.drives();
		let result = self.get_added( &one.repo ).and_then( |repo| {
			// No backup, import or move of the whole repo starts from here on.
			if repo.closing.swap( true , Ordering::SeqCst ) {
				return Err( Away( format!( "{} is being moved" , one.repo ) ).into() );
			}
			let result = with_stack( || Work { library: self , live , repo: &repo , one: &mut one }.run() );
			repo.closing.store( false , Ordering::SeqCst );
			if result.is_ok() {
				let _ = self.refresh( &repo , &*live.changed );
			}
			result
		});
		match result {
			Ok( () ) => ( one.state , one.problem , one.ended_at ) = ( State::Done , String::new() , Some( Time::now() ) ),
			// At the end of this program it stays as it is, to go on at the next start.
			Err( _ ) if live.is_stopping() => {
				if live.by_owner.load( Ordering::Relaxed ) {
					( one.state , one.problem , one.ended_at ) = ( State::Stopped , String::new() , Some( Time::now() ) );
				}
			}
			Err( err ) => {
				// With its drive gone, whatever was being read or written failed.
				let is_there = self.get( &one.repo ).is_ok_and( |repo| repo.is_connected() );
				if let Some( away ) = err.downcast_ref::<Away>() {
					( one.state , one.problem ) = ( State::Waiting , away.0.clone() );
				} else if !is_there {
					( one.state , one.problem ) = ( State::Waiting , format!( "the drive with {} is not connected" , one.repo ) );
				} else {
					if let Some( clash ) = err.downcast_ref::<Clash>() {
						one.clashes.clone_from( &clash.0 );
					}
					( one.state , one.problem , one.ended_at ) = ( State::Failed , format!( "{err:#}" ) , Some( Time::now() ) );
				}
			}
		}
		self.store.write( |tx| folder_moves::save( tx , &one ) )?;
		if one.state == State::Failed {
			bail!( "moving {} in {}: {}" , one.from , one.repo , one.problem );
		}
		Ok( format!( "{} in {}: {}" , one.from , one.repo , one.state.name() ) )
	}
}

struct Work<'a> {
	library: &'a Library,
	live: &'a Live,
	repo: &'a Repo,
	one: &'a mut FolderMove,
}

impl Work<'_> {
	fn save( &self ) -> Result<()> {
		self.library.store.write( |tx| folder_moves::save( tx , self.one ) )
	}

	/// The repo's folder, once nothing else is at work on it.
	fn free( &self ) -> Result<Files> {
		let name = &self.one.repo;
		match problem( self.repo ) {
			None => {}
			Some( "not_connected" ) => return Err( Away( format!( "the drive with {name} is not connected" ) ).into() ),
			Some( "in_use" ) => return Err( Away( format!( "something else is using {name}" ) ).into() ),
			Some( "remote" ) => bail!( "this works only for repos on a drive in a slot" ),
			Some( _ ) => bail!( "the drive with {name} is mounted read-only" ),
		}
		let ( runs , imports ) = self.library.store.read( |tx| Ok( ( clients::open_runs( tx )? , imports::list( tx )? ) ) )?;
		let flags = [ &self.repo.importing , &self.repo.cloning , &self.repo.moving ];
		let is_importing = imports.iter().any( |one| one.repo == *name && one.state == State::Running );
		if is_importing || runs.iter().any( |run| run.repo == *name ) || flags.iter().any( |flag| flag.load( Ordering::SeqCst ) ) || self.repo.is_added_to() {
			return Err( Away( format!( "a backup, import or clone of {name} is running" ) ).into() );
		}
		self.repo.folder().ok_or_else( || Away( format!( "the drive with {name} is not connected" ) ).into() )
	}

	fn run( &mut self ) -> Result<()> {
		let folder = self.free()?;
		self.library.store.read( |tx| folder_moves::check_settled( tx , &self.one.repo ) )?;
		self.make( &folder )?;
		self.check( &folder )?;
		self.replace( &folder )
	}

	/// Makes the new snapshots that are not there yet.
	fn make( &mut self , folder: &Files ) -> Result<()> {
		let ( from , to ) = ( self.one.from.clone() , self.one.to.clone() );
		let target = Arc::new( Target::new( folder , &self.library.folder.join( "rearrange" ) , Box::new( |_| {} ) ) );
		target.make_final();
		let opened = reader::unlock( target.clone() , &self.repo.password() , None )?;
		let mut all = opened.get_all_snapshots()?;
		all.sort_by( |a , b| ( &a.time , a.id ).cmp( &( &b.time , b.id ) ) );
		let key = opened.key();
		let reader = Reader::new( opened.to_indexed_ids()? );
		let read = |id: &TreeId| reader.read( id );

		// Ones that came since an earlier run have the folder at its old place, too.
		// What that run made can have one there as well, when a folder went up a level.
		let known: HashSet<String> = self.one.snapshots.iter().flat_map( |pair| [ pair.old.clone() , pair.new.clone() ] ).collect();
		for one in all.iter().filter( |one| !known.contains( &id_of( one ) ) ) {
			if trees::at( &read , one.tree , &from )?.is_some() {
				self.one.snapshots.push( Pair { old: id_of( one ) , new: String::new() } );
			}
		}
		let old: HashMap<String , &SnapshotFile> = all.iter().map( |one| ( id_of( one ) , one ) ).collect();
		self.live.enter( "reading" , self.one.snapshots.len() );
		let mut trees = Trees::new( &read , &from , &to );
		let mut wanted: HashMap<String , SnapshotFile> = HashMap::new();
		for pair in &self.one.snapshots {
			if !old.contains_key( &pair.new )
				&& let Some( one ) = old.get( &pair.old )
				&& let Some( tree ) = trees.rearranged( one.tree )?
			{
				wanted.insert( pair.old.clone() , successor( one , tree , &from , &to ) );
			}
			self.live.did_one()?;
		}
		// One that was made, and could not be noted before the end of that run.
		self.one.snapshots.retain( |pair| {
			let is_made = |one: &SnapshotFile| wanted.iter().any( |( id , new )| *id != pair.old && is_same( one , new ) );
			!pair.new.is_empty() || !old.get( &pair.old ).is_some_and( |one| is_made( one ) )
		});
		if self.one.snapshots.is_empty() {
			bail!( "no snapshot of this repo has that folder" );
		}
		let mut made: Vec<( usize , SnapshotFile )> = Vec::new();
		for ( at , pair ) in self.one.snapshots.iter_mut().enumerate() {
			if let Some( new ) = wanted.remove( &pair.old ) {
				match all.iter().find( |there| is_same( there , &new ) ) {
					Some( there ) => pair.new = id_of( there ),
					None => made.push( ( at , new ) ),
				}
			}
		}
		self.save()?;
		if !trees.clashes.is_empty() {
			return Err( Clash( trees.clashes ).into() );
		}
		self.free()?;
		self.live.enter( "writing" , made.len() );
		let mut new: Vec<( TreeId , Vec<u8> )> = std::mem::take( &mut trees.made ).into_iter().collect();
		new.retain( |( id , _ )| reader.repo.get_tree( id ).is_err() );
		new.sort_by_key( |( id , _ )| *id );
		trees::write( folder , &key , &new )?;
		for ( at , new ) in made {
			let saved = reader.repo.save_snapshots( vec![ new ] );
			if let Some( problem ) = target.problem() {
				bail!( problem );
			}
			saved?;
			self.one.snapshots[ at ].new = target.last_snapshot();
			self.save()?;
			self.live.did_one()?;
		}
		self.save()
	}

	/// Reads the new snapshots back and compares each with its old one.
	fn check( &mut self , folder: &Files ) -> Result<()> {
		let opened = reader::open( folder.clone() , &self.repo.password() )?;
		let trees: HashMap<String , TreeId> = opened.snapshots()?.into_iter().map( |one| ( one.id , one.tree ) ).collect();
		let reader = Reader::new( opened.trees()? );
		let read = |id: &TreeId| reader.read( id );
		let mut check = Check { read: &read , from: &self.one.from , to: &self.one.to , seen: HashSet::new() };
		self.live.enter( "checking" , self.one.snapshots.len() );
		for pair in &self.one.snapshots {
			// One that is gone was replaced before this run was cut off.
			if let Some( old ) = trees.get( &pair.old ) {
				let new = trees.get( &pair.new ).with_context( || format!( "the new snapshot of {} is not there" , &pair.old[ ..8 ] ) )?;
				check.run( *old , *new ).with_context( || format!( "the new snapshot of {} is not right, so nothing was replaced" , &pair.old[ ..8 ] ) )?;
			}
			self.live.did_one()?;
		}
		self.library.runner.check( folder , &self.repo.password() , &self.live.stop )?;
		self.live.go_on()
	}

	/// Takes the old snapshots off the list.
	fn replace( &mut self , folder: &Files ) -> Result<()> {
		let ( from , to ) = ( self.one.from.clone() , self.one.to.clone() );
		let library = self.library;
		let _turn = lock( &library.cleaning );
		let has_followed = library.store.write( |tx| folder_moves::follow( tx , self.one , &|put| now_at( put , &from , &to ) ) )?;
		if !has_followed {
			return Err( Away( format!( "an import into {} is running" , self.one.repo ) ).into() );
		}
		self.live.enter( "replacing" , self.one.snapshots.len() );
		let password = self.repo.password();
		let mut found: HashMap<String , Found> =
			reader::open( folder.clone() , &password )?.snapshots()?.into_iter().map( |one| ( one.id.clone() , one ) ).collect();
		for pair in &self.one.snapshots {
			if let Some( old ) = found.remove( &pair.old ) {
				let folder = self.free()?;
				if pair.new.is_empty() || !folder.has( "snapshots" , &pair.new ) {
					bail!( "a new snapshot is not there any more, so its old one stays" );
				}
				library.take_off( &folder , &password , old )?;
			}
			self.live.did_one()?;
		}
		Ok( () )
	}
}

fn id_of( one: &SnapshotFile ) -> String {
	one.id.to_hex().to_string()
}

#[cfg( test )]
mod tests;

//! The repos of `config.yaml` and those added on the Repos screen, their
//! indexes and maps, and the scans that keep the indexes current.

use std::path::{ Path , PathBuf };
use std::sync::atomic::{ AtomicBool , AtomicU64 , AtomicUsize , Ordering };
use std::sync::{ Arc , Mutex , MutexGuard };

use arc_swap::ArcSwap;

use super::bays::{ self , Bays };
use super::cloning::Cloner;
use super::far::Far;
use super::files::Files;
use super::map::{ Kept , Maps };
use super::importing::Importer;
use super::merge::Merger;
use super::moving::Mover;
use super::rearrange::Rearranger;
use super::places::{ self , Drive , Place };
use super::reader::{ self , Password , WrongPassword };
use super::runner::Runner;
use super::settings::{ self , RepoEntry };
use super::sizes::Sizes;
use super::slots::{ self , Drives };
use crate::config::{ Config , IN_CONTAINER };
use crate::db::Store;
use crate::disk;
use crate::encryption::Key;
use crate::errors::{ Result , conflict , invalid_field , not_found , unavailable };
use crate::index::Index;
use crate::index::scan::{ self , Outcome , Watch };
use crate::links::messages::Shared;
use crate::links::{ self , Links };
use crate::models::links::Share;
use crate::models::{ clones , imports , merges , moves };
use crate::remotes::Remotes;
use crate::models::restic_repos::{ self , SavedRepo };
use crate::time::Time;

/// Told to pages when a repo or a scan changed.
pub const TOPIC: &str = "repos";
/// A folder can be thousands deep, and each level is one call.
const SCAN_STACK: usize = 256 << 20;

/// Where a repo is.
enum Spot {
	/// Where its entry in config.yaml says.
	Fixed( Files ),
	/// On whatever slot its drive is in now, if it is in one.
	Slot {
		fingerprint: String,
		slots: PathBuf,
		now: Mutex<Option<Files>>,
		drive: Mutex<Drive>,
		/// Copies that are not the repo, though they look it.
		kept: Mutex<Vec<Place>>,
	},
}

/// A file on its way into a repo from a linked server.
pub struct Adding( Arc<Repo> );

impl Drop for Adding {
	fn drop( &mut self ) {
		self.0.adding.fetch_sub( 1 , Ordering::SeqCst );
	}
}

pub struct Repo {
	pub entry: RepoEntry,
	/// Missing when the index could not be opened; `problem` says why.
	pub index: Option<Arc<Index>>,
	spot: Spot,
	password: Mutex<Password>,
	accepts_backups: AtomicBool,
	/// It is about to change places: no backup to it may start.
	pub(super) closing: AtomicBool,
	/// An import adds to it now.
	pub(super) importing: AtomicBool,
	/// A clone is made of it now.
	pub(super) cloning: AtomicBool,
	/// How many files linked servers add to it now.
	adding: AtomicUsize,
	/// It changes places now: nothing may be added.
	pub(super) moving: AtomicBool,
	problem: Mutex<Option<String>>,
	map_problem: Mutex<Option<String>>,
	/// Held for the length of a scan.
	turn: Mutex<()>,
	/// Held while a map is made.
	map_turn: Mutex<()>,
	stop: AtomicBool,
	scanning: AtomicBool,
	mapping: AtomicBool,
	folders_read: AtomicU64,
}

impl Repo {
	/// The repo's folder, if the repo is there now.
	pub fn folder( &self ) -> Option<Files> {
		match &self.spot {
			Spot::Fixed( folder ) => folder.is_there().then( || folder.clone() ),
			// Another drive can be in the slot by now.
			Spot::Slot { fingerprint , now , .. } => lock( now ).clone().filter( |files| {
				files.fingerprint().as_ref() == Some( fingerprint ) && !files.folder().is_some_and( |folder| self.is_kept_copy( folder ) )
			}),
		}
	}

	/// The copies that moves left behind.
	pub fn kept( &self ) -> Vec<Place> {
		match &self.spot {
			Spot::Fixed( _ ) => Vec::new(),
			Spot::Slot { kept , .. } => lock( kept ).clone(),
		}
	}

	/// A copy that a move left behind, which is not the repo.
	pub fn is_kept_copy( &self , folder: &Path ) -> bool {
		let Spot::Slot { slots , kept , .. } = &self.spot else { return false };
		let kept = lock( kept );
		if kept.is_empty() {
			return false;
		}
		let Some( path ) = folder.strip_prefix( slots ).ok() else { return false };
		let place = Place::at( slots , &path.to_string_lossy() );
		kept.iter().any( |copy| copy.is( &place ) )
	}

	/// Its new place, once it is there whole.
	pub(super) fn now_at( &self , folder: Files , place: &Place , all_kept: Vec<Place> ) {
		if let Spot::Slot { now , drive , kept , .. } = &self.spot {
			// In this order, or the new place could count as a kept copy.
			*lock( kept ) = all_kept;
			*lock( now ) = Some( folder );
			*lock( drive ) = place.drive.clone();
		}
	}

	pub(super) fn set_kept( &self , all: Vec<Place> ) {
		if let Spot::Slot { kept , .. } = &self.spot {
			*lock( kept ) = all;
		}
	}

	/// Waits for the scan and the map that run. None starts while these are held.
	pub(super) fn quiet( &self ) -> ( MutexGuard<'_ , ()> , MutexGuard<'_ , ()> ) {
		( lock( &self.turn ) , lock( &self.map_turn ) )
	}

	/// No backup to it may start now. One that is refused is tried again later.
	pub fn is_closing( &self ) -> bool {
		self.closing.load( Ordering::SeqCst )
	}

	/// Held while a linked server adds a file, from before it is asked whether the
	/// repo is closing: a move waits for it.
	pub fn adding( self: &Arc<Self> ) -> Adding {
		self.adding.fetch_add( 1 , Ordering::SeqCst );
		Adding( self.clone() )
	}

	pub(super) fn is_added_to( &self ) -> bool {
		self.adding.load( Ordering::SeqCst ) > 0
	}

	/// This app adds to it, reads all of it or changes its place now.
	pub(super) fn is_worked_on( &self ) -> bool {
		[ &self.closing , &self.importing , &self.cloning , &self.moving ].iter().any( |flag| flag.load( Ordering::SeqCst ) ) || self.is_added_to()
	}

	pub fn is_connected( &self ) -> bool {
		self.folder().is_some()
	}

	/// The remote it is on, whether or not that answers.
	pub fn far( &self ) -> Option<Arc<Far>> {
		match self.last_folder() {
			Some( Files::Far( far ) ) => Some( far ),
			_ => None,
		}
	}

	/// It is on a linked server.
	pub fn is_linked( &self ) -> bool {
		self.far().is_some_and( |far| far.is_linked() )
	}

	/// Where it is, or was last: the folder as this process sees it.
	pub fn last_folder( &self ) -> Option<Files> {
		match &self.spot {
			Spot::Fixed( folder ) => Some( folder.clone() ),
			Spot::Slot { now , .. } => lock( now ).clone(),
		}
	}

	/// The drive it is on, or was on last.
	pub fn drive( &self ) -> Drive {
		let now = self.folder().and_then( |folder| places::drive_of( folder.folder()? ) );
		now.unwrap_or_else( || match &self.spot {
			Spot::Fixed( _ ) => Drive::default(),
			Spot::Slot { drive , .. } => lock( drive ).clone(),
		})
	}

	/// Its drive is mounted so that this app could write to it. Outside the
	/// container it always is: the files are the user's own.
	pub fn is_writable( &self ) -> bool {
		IN_CONTAINER
			&& self.is_added()
			&& self.folder().is_some_and( |folder| folder.is_mounted_writable() )
	}

	/// It does not have as many snapshots as were read: `ready` of them.
	pub fn is_behind( &self , ready: usize ) -> bool {
		let there = self.folder().and_then( |folder| folder.list( super::store::Kind::Snapshot ).ok() );
		there.is_some_and( |there| there.len() != ready )
	}

	/// The owner lets linked computers add snapshots to it.
	pub fn accepts_backups( &self ) -> bool {
		self.accepts_backups.load( Ordering::Relaxed )
	}

	/// The folder to add files in, while the repo accepts them.
	pub fn folder_to_add_to( &self ) -> Result<Files> {
		if !self.accepts_backups() {
			return Err( conflict( format!( "{} does not accept backups" , self.entry.name ) ).into() );
		}
		self.folder_for_additions()
	}

	/// The same for a linked server, whose share says that it may add.
	pub fn folder_for_additions( &self ) -> Result<Files> {
		if self.moving.load( Ordering::SeqCst ) {
			return Err( unavailable( format!( "{} is on its way to another drive" , self.entry.name ) ).into() );
		}
		let folder =
			self.folder().ok_or_else( || unavailable( "the drive with this repo is not connected" ) )?;
		folder.check_writable()?;
		Ok( folder )
	}

	/// Added on the Repos screen, not listed in config.yaml.
	pub fn is_added( &self ) -> bool {
		matches!( self.spot , Spot::Slot { .. } )
	}

	pub fn fingerprint( &self ) -> Option<String> {
		match &self.spot {
			Spot::Fixed( folder ) => folder.fingerprint(),
			Spot::Slot { fingerprint , .. } => Some( fingerprint.clone() ),
		}
	}

	pub fn password( &self ) -> Password {
		lock( &self.password ).clone()
	}

	pub fn is_scanning( &self ) -> bool {
		self.scanning.load( Ordering::Relaxed )
	}

	pub fn is_mapping( &self ) -> bool {
		self.mapping.load( Ordering::Relaxed )
	}

	pub fn folders_read( &self ) -> u64 {
		self.folders_read.load( Ordering::Relaxed )
	}

	/// Why the last scan did not work, if it did not.
	pub fn problem( &self ) -> Option<String> {
		lock( &self.problem ).clone()
	}

	/// Why the last map was not made, if it was not.
	pub fn map_problem( &self ) -> Option<String> {
		lock( &self.map_problem ).clone()
	}

	fn here( &self ) -> Result<Files> {
		self.folder().ok_or_else( || anyhow::anyhow!( "the repo is not there: is the drive connected?" ) )
	}
}

/// What the owner says of a repo to add.
pub struct NewRepo<'a> {
	pub name: &'a str,
	/// Empty for a drive in a slot.
	pub remote: &'a str,
	/// Below the slots folder, as [`Library::drives`] gave it. On a remote, the
	/// repo's folder there.
	pub path: &'a str,
	pub password: &'a str,
	pub view: &'a str,
	pub missing_files: &'a str,
}

/// What the owner says of a repo to make.
pub struct FreshRepo<'a> {
	pub name: &'a str,
	/// Empty for a drive in a slot.
	pub remote: &'a str,
	pub slot: u32,
	/// The folder on the drive or remote to make the repo's own folder in. Empty
	/// for the top of it.
	pub folder: &'a str,
	pub password: &'a str,
	/// Linked computers may back up to it at once.
	pub accepts_backups: bool,
}

pub struct Library {
	repos: ArcSwap<Vec<Arc<Repo>>>,
	/// Held while the list of repos changes.
	changing: Mutex<()>,
	pub(super) store: Arc<Store>,
	pub(super) folder: PathBuf,
	pub(super) root: Key,
	pub(super) encrypt: bool,
	slots: Option<PathBuf>,
	/// The same folder as the host names it.
	slots_on_host: String,
	/// The mounts at the last look in the slots.
	mounts: Mutex<Option<String>>,
	pub maps: Maps,
	pub runner: Runner,
	pub merges: Merger,
	pub moves: Mover,
	pub rearranges: Rearranger,
	/// Held while a snapshot is taken off a list or put back.
	pub(super) cleaning: Mutex<()>,
	pub imports: Importer,
	pub clones: Cloner,
	pub remotes: Arc<Remotes>,
	pub sizes: Sizes,
	pub bays: Bays,
	pub(super) stop: AtomicBool,
}

pub(super) fn lock<T>( mutex: &Mutex<T> ) -> MutexGuard<'_ , T> {
	mutex.lock().unwrap_or_else( |err| err.into_inner() )
}

/// Sets a flag until it is dropped.
struct While<'a>( &'a AtomicBool );

impl<'a> While<'a> {
	fn new( flag: &'a AtomicBool ) -> While<'a> {
		flag.store( true , Ordering::Relaxed );
		While( flag )
	}
}

impl Drop for While<'_> {
	fn drop( &mut self ) {
		self.0.store( false , Ordering::Relaxed );
	}
}

impl Library {
	/// `store` is `control.db`.
	pub fn open( config: &Config , app_dir: &Path , root: &Key , store: Arc<Store> ) -> Library {
		let folder = app_dir.join( "restic" );
		Far::sweep( &folder.join( "remote" ) );
		let binary = if IN_CONTAINER { "/usr/local/bin/restic" } else { &config.restic.binary };
		let most = usize::try_from( config.restic.max_processes ).unwrap_or( 1 );
		let library = Library {
			repos: ArcSwap::default(),
			changing: Mutex::default(),
			root: root.clone(),
			encrypt: config.server.encrypt_at_rest,
			slots: slots::root( config ),
			slots_on_host: config.docker.slots_dir.clone(),
			mounts: Mutex::default(),
			maps: Maps::new( folder.join( "maps" ) ),
			runner: Runner::new( binary , folder.join( "cache" ) , most ),
			merges: Merger::default(),
			moves: Mover::default(),
			rearranges: Rearranger::default(),
			cleaning: Mutex::new( () ),
			imports: Importer::default(),
			clones: Cloner::default(),
			remotes: Arc::new( Remotes::new( config , store.clone() , Arc::new( Links::new( config , app_dir , store.clone() ) ) ) ),
			sizes: Sizes::default(),
			// Checked when the file was read, like the repos below.
			bays: Bays::new( bays::read( &config.restic.bays ).unwrap_or_default() , folder.join( "bays.json" ) ),
			stop: AtomicBool::new( false ),
			folder,
			store,
		};
		// Checked when the file was read, so nothing is wrong with them here.
		let mut repos: Vec<Arc<Repo>> = settings::read( &config.restic.repos )
			.unwrap_or_default()
			.into_iter()
			.map( |entry| {
				let ( folder , password ) = ( entry.folder() , Password::File( entry.password() ) );
				library.repo( entry , Spot::Fixed( folder.into() ) , password )
			})
			.collect();
		let saved = library.store.read( restic_repos::list ).unwrap_or_else( |err| {
			eprintln!( "[restic] the added repos do not read: {err:#}" );
			Vec::new()
		});
		for ( saved , password ) in saved {
			if is_taken( &repos , &saved.name ) {
				eprintln!( "[restic] config.yaml has a repo named {} too: the added one is left out" , saved.name );
				continue;
			}
			repos.push( library.added( saved , password ) );
		}
		library.repos.store( Arc::new( repos ) );
		library
	}

	fn index_file( &self , name: &str ) -> PathBuf {
		self.folder.join( "index" ).join( format!( "{name}.db" ) )
	}

	fn repo( &self , entry: RepoEntry , spot: Spot , password: Password ) -> Arc<Repo> {
		let key = self.root.subkey( &format!( "restic-index-{}" , entry.name ) );
		let ( index , problem ) = match Index::open( &self.index_file( &entry.name ) , &key , self.encrypt ) {
			Ok( index ) => ( Some( Arc::new( index ) ) , None ),
			Err( err ) => ( None , Some( format!( "opening the index: {err:#}" ) ) ),
		};
		Arc::new( Repo {
			entry,
			index,
			spot,
			password: Mutex::new( password ),
			accepts_backups: AtomicBool::new( false ),
			closing: AtomicBool::new( false ),
			importing: AtomicBool::new( false ),
			cloning: AtomicBool::new( false ),
			adding: AtomicUsize::new( 0 ),
			moving: AtomicBool::new( false ),
			problem: Mutex::new( problem ),
			map_problem: Mutex::default(),
			turn: Mutex::default(),
			map_turn: Mutex::default(),
			stop: AtomicBool::new( false ),
			scanning: AtomicBool::new( false ),
			mapping: AtomicBool::new( false ),
			folders_read: AtomicU64::new( 0 ),
		})
	}

	fn added( &self , saved: SavedRepo , password: String ) -> Arc<Repo> {
		let now = match saved.remote.as_str() {
			"" => self.slots.as_ref().map( |slots| Files::from( slots.join( &saved.path ) ) ),
			remote => Some( Files::Far( self.far( remote , &saved.path ) ) ),
		};
		let spot = Spot::Slot {
			fingerprint: saved.fingerprint,
			slots: self.slots.clone().unwrap_or_default(),
			now: Mutex::new( now ),
			drive: Mutex::new( saved.drive ),
			kept: Mutex::new( saved.kept ),
		};
		let entry = RepoEntry {
			name: saved.name,
			path: saved.path,
			password_file: String::new(),
			view: saved.view,
			missing_files: saved.missing_files,
		};
		let repo = self.repo( entry , spot , Password::Text( password ) );
		repo.accepts_backups.store( saved.accepts_backups , Ordering::Relaxed );
		repo
	}

	/// A folder on a remote. What it says of itself is not known yet.
	pub fn far( &self , remote: &str , folder: &str ) -> Arc<Far> {
		Arc::new( Far::new( self.remotes.clone() , remote , folder , &self.folder.join( "remote" ) ) )
	}

	/// Asks the remotes whether the repos on them are there. Answers what
	/// changed, and scans those that are back.
	pub fn look_at_remotes( &self , changed: &( dyn Fn() + Sync ) ) -> Result<String> {
		let mut back = Vec::new();
		let ( mut notes , mut is_new ) = ( Vec::new() , false );
		// Those of other servers last, so a slow one holds up no remote.
		let mut repos = self.repos().to_vec();
		repos.sort_by_key( |repo| repo.is_linked() );
		for repo in &repos {
			let Some( far ) = repo.far() else { continue };
			let before = ( repo.is_connected() , far.problem() );
			far.look_if_due();
			let now = ( repo.is_connected() , far.problem() );
			is_new |= before != now;
			if before.0 != now.0 {
				notes.push( format!( "{}: {}" , repo.entry.name , if now.0 { "connected" } else { &now.1 } ) );
				if now.0 { back.push( repo.entry.name.clone() ) }
			}
		}
		if is_new {
			changed();
		}
		// Other servers added to these.
		for name in self.remotes.links.take_touched() {
			if !back.contains( &name ) {
				back.push( name );
			}
		}
		if !back.is_empty() {
			self.refresh_some( |repo| back.contains( &repo.entry.name ) , changed )?;
		}
		Ok( notes.join( "; " ) )
	}

	pub fn repos( &self ) -> Arc<Vec<Arc<Repo>>> {
		self.repos.load_full()
	}

	pub fn get( &self , name: &str ) -> Result<Arc<Repo>> {
		let found = self.repos().iter().find( |repo| repo.entry.name == name ).cloned();
		found.ok_or_else( || not_found( "no such repo" ).into() )
	}

	/// What a linked server is told of the repos that are shared with it. One that
	/// was replaced by another is left out.
	pub fn offers( &self , shares: &[ Share ] ) -> Vec<Shared> {
		let of = |share: &Share| {
			let repo = self.get( &share.repo ).ok()?;
			if repo.fingerprint().is_some_and( |own| own != share.fingerprint ) {
				return None;
			}
			let folder = repo.folder();
			let ( total_bytes , free_bytes ) = match &folder {
				Some( Files::Folder( folder ) ) => disk::space( folder ).map( |space| ( space.total_bytes , space.free_bytes ) ).unzip(),
				Some( Files::Far( far ) ) => far.space(),
				None => ( None , None ),
			};
			Some( Shared {
				repo: share.repo.clone(),
				// Its drive can be mounted read-only by now.
				can_add: share.can_add && folder.as_ref().is_some_and( |folder| folder.check_writable().is_ok() ),
				is_there: folder.is_some(),
				total_bytes,
				free_bytes,
			})
		};
		shares.iter().filter_map( of ).collect()
	}

	/// A share of a repo with a linked server.
	pub fn share( &self , name: &str , can_add: bool ) -> Result<Share> {
		let repo = self.get( name )?;
		if repo.is_linked() {
			return Err( conflict( format!( "{name} is on a linked server itself: share it from there" ) ).into() );
		}
		if can_add {
			self.get_added( name )?;
			self.store.read( |tx| merges::check_free( tx , name ) )?;
		}
		let fingerprint = repo.fingerprint().ok_or_else( || unavailable( format!( "the drive with {name} is not connected" ) ) )?;
		Ok( Share { repo: name.to_string() , fingerprint , can_add } )
	}

	pub(super) fn get_added( &self , name: &str ) -> Result<Arc<Repo>> {
		let repo = self.get( name )?;
		if !repo.is_added() {
			return Err( conflict( "this repo is listed in config.yaml: change it there" ).into() );
		}
		Ok( repo )
	}

	/// Ends the running scans, maps and merge soon. What they wrote stays.
	pub fn stop( &self ) {
		self.stop.store( true , Ordering::Relaxed );
		self.merges.stop();
		self.moves.stop();
		self.rearranges.stop();
		self.imports.stop();
		self.clones.stop();
		self.repos().iter().for_each( |repo| repo.stop.store( true , Ordering::Relaxed ) );
	}

	// -----------------------------------------------------------------------
	// Slots

	/// The folder of the slots, if there is one.
	pub fn slots( &self ) -> Option<&Path> {
		self.slots.as_deref()
	}

	pub fn has_slots( &self ) -> bool {
		self.slots.is_some()
	}

	/// The path on the host of a folder in a slot, given as `1/backups/photos`.
	pub fn on_host( &self , path: &str ) -> String {
		let ( slot , below ) = path.split_once( '/' ).unwrap_or( ( path , "" ) );
		let Some( slots ) = &self.slots else { return path.to_string() };
		let top = places::on_host( &self.slots_on_host , slots , slot );
		if below.is_empty() { top } else { format!( "{top}/{below}" ) }
	}

	/// Where a repo is on the host, or was last, and in which slot.
	pub fn place_of( &self , repo: &Repo ) -> ( Option<u32> , String ) {
		if !repo.is_added() {
			return ( None , repo.entry.path.clone() );
		}
		let folder = repo.last_folder();
		let path = self.slots.as_ref().and_then( |slots| folder.as_ref()?.folder()?.strip_prefix( slots ).ok() );
		let path = path.map_or_else( || repo.entry.path.clone() , |path| path.to_string_lossy().into_owned() );
		( path.split( '/' ).next().and_then( |slot| slot.parse().ok() ) , self.on_host( &path ) )
	}

	/// Looks what is in the slots now, and where the added repos are.
	pub fn drives( &self ) -> Drives {
		let Some( root ) = &self.slots else { return Drives::default() };
		*lock( &self.mounts ) = Some( slots::mounts( root ) );
		let drives = slots::look( root );
		for repo in self.repos().iter() {
			let Spot::Slot { fingerprint , now , drive , .. } = &repo.spot else { continue };
			// Where it was, unless it is only somewhere else: a drive and its
			// copy can both be in.
			let old = lock( now ).clone();
			if let Some( Files::Far( _ ) ) = old {
				continue;
			}
			let mut places =
				drives.repos.iter().filter( |found| found.fingerprint == *fingerprint && !repo.is_kept_copy( &found.folder ) );
			let there = places.clone().find( |found| old.as_ref().is_some_and( |old| *old == found.folder ) );
			let Some( found ) = there.or_else( || places.next() ) else { continue };
			let found_on = places::drive_of( &found.folder ).unwrap_or_default();
			if there.is_none() || *lock( drive ) != found_on {
				*lock( now ) = Some( found.folder.clone().into() );
				*lock( drive ) = found_on.clone();
				let place = Place { path: found.path.clone() , drive: found_on , ..Place::default() };
				let saved = self.store.write( |tx| restic_repos::set_place( tx , &repo.entry.name , &place ) );
				if let Err( err ) = saved {
					eprintln!( "[restic] {}: its new place was not kept: {err:#}" , repo.entry.name );
				}
			}
		}
		drives
	}

	/// Counts how much room the repos in the slots take, those that changed.
	pub fn count_sizes( &self ) -> String {
		let mut folders: Vec<PathBuf> = self.slots.as_deref().map( slots::look ).unwrap_or_default().repos.into_iter().map( |repo| repo.folder ).collect();
		folders.extend( self.repos().iter().filter( |repo| !repo.is_added() ).filter_map( |repo| Some( repo.folder()?.folder()?.to_path_buf() ) ) );
		format!( "{} repos counted" , self.sizes.refresh( &folders , &self.stop ) )
	}

	/// After a drive was mounted or unmounted, scans the added repos that are
	/// there again.
	pub fn follow_mounts( &self , changed: &( dyn Fn() + Sync ) ) -> Result<String> {
		let Some( root ) = &self.slots else { return Ok( "off".into() ) };
		if lock( &self.mounts ).as_ref() == Some( &slots::mounts( root ) ) {
			return Ok( "nothing new".into() );
		}
		let drives = self.drives();
		changed();
		self.refresh_some( |repo| repo.is_added() , changed )?;
		Ok( format!( "{} drives, {} repos" , drives.slots.len() , drives.repos.len() ) )
	}

	/// Adds a repo that is on a drive in a slot, once its password has opened
	/// it.
	pub fn add( &self , new: &NewRepo ) -> Result<Arc<Repo>> {
		check_name( new.name )?;
		check_password( new.password )?;
		let _turn = lock( &self.changing );
		self.add_in_turn( new , false )
	}

	/// Makes a new, empty repo on a drive in a slot.
	pub fn create( &self , fresh: &FreshRepo ) -> Result<Arc<Repo>> {
		check_name( fresh.name )?;
		check_password( fresh.password )?;
		let below = folder_below( fresh.folder )?;
		let _turn = lock( &self.changing );
		if is_taken( &self.repos() , fresh.name ) {
			return Err( name_taken() );
		}
		let ( path , files ) = if fresh.remote.is_empty() {
			let ( path , folder ) = self.free_place( fresh.slot , &below , fresh.name )?;
			( path , folder.into() )
		} else {
			self.free_far_place( fresh.remote , &below , fresh.name )?
		};
		self.runner.init( &files , fresh.password )?;
		let new = NewRepo {
			name: fresh.name,
			remote: fresh.remote,
			path: &path,
			password: fresh.password,
			view: "merged",
			missing_files: "grey",
		};
		self.add_in_turn( &new , fresh.accepts_backups )
	}

	/// A folder on a drive in a slot that a repo can be put in: not there yet,
	/// and with no link on the way to it.
	pub(super) fn free_place( &self , slot: u32 , below: &[ &str ] , name: &str ) -> Result<( String , PathBuf )> {
		let root = self.slots.as_ref().ok_or_else( || conflict( "docker.slots_dir is not set" ) )?;
		let slot = slots::look( root ).slots.into_iter().find( |one| one.number == slot );
		let slot = slot.ok_or_else( || unavailable( "there is no drive in this slot" ) )?.number.to_string();
		let mut path = vec![ slot.as_str() ];
		path.extend( below.iter().copied() );
		// Down one folder at a time, so no link leads off the drive.
		let mut folder = root.clone();
		for part in &path {
			folder.push( part );
			match std::fs::symlink_metadata( &folder ) {
				Ok( facts ) if facts.is_dir() => {}
				Ok( _ ) => return Err( invalid_field( "folder" , "folder has to be a folder on the drive" ).into() ),
				Err( err ) if err.kind() == std::io::ErrorKind::NotFound => break,
				Err( err ) => return Err( err.into() ),
			}
		}
		writable( &root.join( &slot ) )?;
		path.push( name );
		let ( path , folder ) = ( path.join( "/" ) , path.iter().fold( root.clone() , |folder , part| folder.join( part ) ) );
		if folder.symlink_metadata().is_ok() {
			return Err( conflict( format!( "there is a folder {path} already" ) ).field( "name" ).into() );
		}
		Ok( ( path , folder ) )
	}

	/// A folder on a remote that a repo can be put in: not there yet, and not in
	/// another repo.
	pub(super) fn free_far_place( &self , remote: &str , below: &[ &str ] , name: &str ) -> Result<( String , Files )> {
		self.remotes.get( remote )?;
		let path = below.iter().copied().chain( [ name ] ).collect::<Vec<_>>().join( "/" );
		let far = self.far( remote , &path );
		if self.repos().iter().filter_map( |repo| repo.far() ).any( |own| own.overlaps( &far ) ) {
			return Err( conflict( "that folder has a repo, or is inside one" ).field( "folder" ).into() );
		}
		if far.exists()? {
			return Err( conflict( format!( "there is a folder {path} on {remote} already" ) ).field( "name" ).into() );
		}
		Ok( ( path , Files::Far( far ) ) )
	}

	/// Lets linked computers add to a repo, or no longer.
	pub fn set_accepts_backups( &self , name: &str , accepts: bool ) -> Result<()> {
		let _turn = lock( &self.changing );
		let repo = self.get_added( name )?;
		if accepts && repo.is_linked() {
			return Err( conflict( "this repo is on a linked server: have the computers back up to that server" ).into() );
		}
		if accepts {
			self.store.read( |tx| merges::check_free( tx , name ) )?;
			let folder =
				repo.folder().ok_or_else( || unavailable( "the drive with this repo is not connected" ) )?;
			folder.check_writable()?;
		}
		self.store.write( |tx| restic_repos::set_accepts_backups( tx , name , accepts ) )?;
		repo.accepts_backups.store( accepts , Ordering::Relaxed );
		Ok( () )
	}

	fn add_in_turn( &self , new: &NewRepo , accepts_backups: bool ) -> Result<Arc<Repo>> {
		let repos = self.repos();
		if is_taken( &repos , new.name ) {
			return Err( name_taken() );
		}
		let ( place , fingerprint , files ) = if new.remote.is_empty() {
			// Only a path that was found is ever opened.
			let found = self.drives().repos.into_iter().find( |found| found.path == new.path );
			let found = found.ok_or_else( || not_found( "that repo is not on a drive in a slot now" ) )?;
			let drive = places::drive_of( &found.folder ).unwrap_or_default();
			( Place { path: found.path , drive , ..Place::default() } , found.fingerprint , Files::from( found.folder ) )
		} else {
			if !new.remote.starts_with( links::PREFIX ) {
				self.remotes.get( new.remote )?;
			}
			let far = self.far( new.remote , &crate::remotes::clean( new.path )? );
			if let Err( err ) = far.look() {
				let problem = if far.problem().is_empty() { format!( "{err:#}" ) } else { far.problem() };
				return Err( conflict( format!( "{}: {problem}" , far.remote_name() ) ).field( "path" ).into() );
			}
			( Place::far( new.remote , &far.folder ) , far.fingerprint().unwrap_or_default() , Files::Far( far ) )
		};
		if let Some( own ) =
			repos.iter().find( |repo| repo.is_added() && repo.fingerprint().as_ref() == Some( &fingerprint ) )
		{
			return Err( conflict( format!( "this repo is here already, as {}" , own.entry.name ) ).into() );
		}
		opens( &files , new.password )?;
		let saved = SavedRepo {
			name: new.name.to_string(),
			remote: place.remote,
			path: place.path,
			fingerprint,
			view: new.view.to_string(),
			missing_files: new.missing_files.to_string(),
			password: String::new(),
			accepts_backups,
			drive: place.drive,
			kept: Vec::new(),
			created_at: Some( Time::now() ),
		};
		self.store.write( |tx| restic_repos::save( tx , saved.clone() , new.password ) )?;
		let repo = self.added( saved , new.password.to_string() );
		if let Some( far ) = repo.far() {
			let _ = far.look();
		}
		let mut all = repos.to_vec();
		all.push( repo.clone() );
		self.repos.store( Arc::new( all ) );
		Ok( repo )
	}

	pub fn set_password( &self , name: &str , password: &str ) -> Result<Arc<Repo>> {
		check_password( password )?;
		let _turn = lock( &self.changing );
		let repo = self.get_added( name )?;
		let folder =
			repo.folder().ok_or_else( || unavailable( "the drive with this repo is not connected" ) )?;
		opens( &folder , password )?;
		self.store.write( |tx| restic_repos::set_password( tx , name , password ) )?;
		*lock( &repo.password ) = Password::Text( password.to_string() );
		Ok( repo )
	}

	/// Forgets an added repo: its password and its index. Its maps stay, and
	/// nothing in the repo is touched.
	pub fn remove( &self , name: &str ) -> Result<()> {
		let _turn = lock( &self.changing );
		let repo = self.get_added( name )?;
		self.store.write( |tx| {
			merges::check_free( tx , name )?;
			moves::check_free( tx , name )?;
			imports::check_free( tx , name )?;
			clones::forget_repo( tx , name )?;
			crate::models::links::forget_repo( tx , name )?;
			merges::forget_repo( tx , name )?;
			restic_repos::remove( tx , name )
		})?;
		let rest = self.repos().iter().filter( |own| !Arc::ptr_eq( own , &repo ) ).cloned().collect();
		self.repos.store( Arc::new( rest ) );
		repo.stop.store( true , Ordering::Relaxed );
		let _scan = lock( &repo.turn );
		let _map = lock( &repo.map_turn );
		match std::fs::remove_file( self.index_file( name ) ) {
			Err( err ) if err.kind() != std::io::ErrorKind::NotFound => Err( err.into() ),
			_ => Ok( () ),
		}
	}

	// -----------------------------------------------------------------------
	// Scans

	/// Brings one repo's index up to date. Answers `None` when a scan of it is
	/// already running.
	pub fn refresh( &self , repo: &Repo , changed: &( dyn Fn() + Sync ) ) -> Result<Option<Outcome>> {
		let Some( index ) = &repo.index else {
			anyhow::bail!( repo.problem().unwrap_or_default() );
		};
		let Ok( _turn ) = repo.turn.try_lock() else { return Ok( None ) };
		repo.folders_read.store( 0 , Ordering::Relaxed );
		let scanning = While::new( &repo.scanning );
		changed();
		let progress = |read| {
			repo.folders_read.store( read , Ordering::Relaxed );
			changed();
		};
		let watch = Watch { stop: &repo.stop , progress: &progress };
		let work = || -> Result<Outcome> {
			let opened = reader::open( &repo.here()? , &repo.password() )?;
			scan::refresh( index , opened , &watch )
		};
		let result = std::thread::scope( |scope| {
			let thread = std::thread::Builder::new().stack_size( SCAN_STACK ).spawn_scoped( scope , work )?;
			thread.join().unwrap_or_else( |_| Err( anyhow::anyhow!( "the scan ended in a panic" ) ) )
		});
		drop( scanning );
		*lock( &repo.problem ) = result.as_ref().err().map( |err| format!( "{err:#}" ) );
		changed();
		result.map( Some )
	}

	/// Brings every index up to date, one after the other.
	pub fn refresh_all( &self , changed: &( dyn Fn() + Sync ) ) -> Result<String> {
		self.drives();
		self.refresh_some( |_| true , changed )
	}

	fn refresh_some( &self , wanted: impl Fn( &Repo ) -> bool , changed: &( dyn Fn() + Sync ) ) -> Result<String> {
		let ( mut notes , mut problems ) = ( Vec::new() , Vec::new() );
		for repo in self.repos().iter().filter( |repo| wanted( repo ) ) {
			// A drive that is not in its slot is nothing out of the ordinary.
			if self.stop.load( Ordering::Relaxed ) || ( repo.is_added() && !repo.is_connected() ) {
				continue;
			}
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
		summed( notes , problems )
	}

	// -----------------------------------------------------------------------
	// Maps

	/// The newest map of a repo. One that is not connected and has no known
	/// fingerprint goes by its name.
	pub fn newest_map( &self , repo: &Repo ) -> Option<Kept> {
		let name = &repo.entry.name;
		match repo.fingerprint() {
			Some( fingerprint ) => self.maps.newest( name , &fingerprint ),
			None => self.maps.list().into_iter().find( |kept| kept.repo == *name ),
		}
	}

	/// Makes a map of a repo, or answers `None` when the last one is still
	/// right.
	pub fn make_map( &self , repo: &Repo , keep: i64 , changed: &( dyn Fn() + Sync ) ) -> Result<Option<Kept>> {
		let Ok( _turn ) = repo.map_turn.try_lock() else {
			return Err( conflict( "a map of this repo is being made now" ).into() );
		};
		let mapping = While::new( &repo.mapping );
		changed();
		let keep = usize::try_from( keep ).unwrap_or( 1 );
		let result = repo
			.here()
			.and_then( |folder| self.maps.make( &repo.entry.name , &folder , &repo.password() , keep , &repo.stop ) );
		drop( mapping );
		*lock( &repo.map_problem ) = result.as_ref().err().map( |err| format!( "{err:#}" ) );
		changed();
		result
	}

	/// Makes a map of every connected repo whose last one is `hours` old.
	pub fn make_due_maps( &self , hours: i64 , keep: i64 , changed: &( dyn Fn() + Sync ) ) -> Result<String> {
		if hours <= 0 {
			return Ok( "off".into() );
		}
		let ( mut notes , mut problems ) = ( Vec::new() , Vec::new() );
		for repo in self.repos().iter() {
			// That of a linked server is made there.
			if self.stop.load( Ordering::Relaxed ) || !repo.is_connected() || repo.is_linked() {
				continue;
			}
			let name = &repo.entry.name;
			let last = repo.fingerprint().and_then( |print| self.maps.newest( name , &print ) );
			// A little early, so an hourly look does not skip a day.
			if last.is_some_and( |last| Time::now().seconds_since( last.made_at ) < hours * 3600 - 300 ) {
				continue;
			}
			match self.make_map( repo , keep , changed ) {
				Ok( Some( made ) ) => {
					notes.push( format!( "{name}: {:.1} MB" , made.facts.bytes as f64 / 1_000_000.0 ) );
				}
				Ok( None ) => {}
				Err( err ) => problems.push( format!( "{name}: {err:#}" ) ),
			}
		}
		summed( notes , problems )
	}
}

fn summed( notes: Vec<String> , problems: Vec<String> ) -> Result<String> {
	if !problems.is_empty() {
		anyhow::bail!( problems.join( "; " ) );
	}
	Ok( if notes.is_empty() { "nothing new".into() } else { notes.join( "; " ) } )
}

/// A name is a file on disk, and some disks do not tell case apart.
fn is_taken( repos: &[ Arc<Repo> ] , name: &str ) -> bool {
	repos.iter().any( |repo| repo.entry.name.eq_ignore_ascii_case( name ) )
}

fn name_taken() -> anyhow::Error {
	conflict( "there is a repo with this name already" ).field( "name" ).into()
}

fn check_name( name: &str ) -> Result<()> {
	if settings::valid_name( name ) {
		return Ok( () );
	}
	let message = "name must be 1 to 40 letters, digits, - or _, starting with a letter or digit";
	Err( invalid_field( "name" , message ).into() )
}

/// A repo's own folder, given as `backups/photos`: those above it, and its name.
pub(super) fn whole_folder( text: &str ) -> Result<( Vec<&str> , &str )> {
	let ( above , name ) = text.trim_end_matches( '/' ).rsplit_once( '/' ).unwrap_or( ( "" , text.trim_end_matches( '/' ) ) );
	match folder_below( name )?[ .. ] {
		[ name ] => Ok( ( folder_below( above )? , name ) ),
		_ => Err( invalid_field( "folder" , "say which folder the repo is to be in" ).into() ),
	}
}

/// The parts of a folder on a drive. Only as deep as a repo is looked for.
pub(super) fn folder_below( text: &str ) -> Result<Vec<&str>> {
	let parts: Vec<&str> = text.split( '/' ).map( str::trim ).filter( |part| !part.is_empty() ).collect();
	let is_sound = |part: &&str| {
		part.len() <= 100 && !part.starts_with( [ '.' , '$' ] ) && !part.contains( |c: char| c.is_control() || "\\:*?\"<>|".contains( c ) )
	};
	if parts.len() >= slots::DEPTH || !parts.iter().all( is_sound ) {
		return Err( invalid_field( "folder" , "folder has to be a plain folder at most 3 deep" ).into() );
	}
	Ok( parts )
}

pub(super) fn writable( folder: &Path ) -> Result<()> {
	if disk::is_read_only( folder ) == Some( true ) || !slots::may_write( folder ) {
		return Err( conflict( "this drive is mounted read-only: docker/slots.sh mounts it with --writable" ).into() );
	}
	Ok( () )
}

/// restic reads one line, so a password with a break in it could not work.
fn check_password( password: &str ) -> Result<()> {
	if password.is_empty() || password.contains( [ '\n' , '\r' , '\0' ] ) {
		return Err( invalid_field( "password" , "password must be one line and not empty" ).into() );
	}
	Ok( () )
}

fn opens( folder: impl Into<Files> , password: &str ) -> Result<()> {
	match reader::open( folder , &Password::Text( password.to_string() ) ) {
		Ok( _ ) => Ok( () ),
		Err( err ) if err.is::<WrongPassword>() => {
			Err( invalid_field( "password" , "the password does not open this repo" ).into() )
		}
		Err( err ) => Err( err ),
	}
}

#[cfg( test )]
#[path = "library_tests.rs"]
mod tests;

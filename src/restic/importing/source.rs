//! A folder on a remote or a drive, as something to back up.

use std::collections::{ BTreeMap , BTreeSet , HashMap , HashSet };
use std::fs;
use std::io::{ self , Read };
use std::path::{ Path , PathBuf };
use std::sync::atomic::{ AtomicBool , AtomicU64 , Ordering };
use std::sync::{ Arc , Condvar , Mutex };
use std::time::Duration;

use anyhow::Context;
use globset::{ GlobBuilder , GlobSet , GlobSetBuilder };
use jiff::Timestamp;
use rustic_core::repofile::{ Metadata , Node , NodeType };
use rustic_core::{ ErrorKind , ReadSource , ReadSourceEntry , ReadSourceOpen , RusticError , RusticResult };

use super::{ Live , lock };
use crate::errors::{ Result , invalid_field };
use crate::models::imports::Sizes;
use crate::models::merges::Damaged;
use crate::remotes::{ Failed , Remotes };
use crate::restic::names;

/// How many files that did not read are named.
const MOST_NAMED: usize = 200;
/// So many failures one after the other are not the files' fault.
const MOST_IN_A_ROW: u64 = 30;
const TRIES: u32 = 3;
/// How many sizes are remembered.
const MOST_SIZES: usize = 50_000;
/// How many files' names are kept from one step to the next.
const MOST_KEPT: usize = 500_000;
/// So many folders that do not open, and how much there is stays unknown.
const MOST_UNCOUNTED: u32 = 3;
/// Why one of two files with the same name is left out.
pub const SAME_NAME: &str = "there is another one of this name in the folder";
/// What systems leave on every drive.
const JUNK: &[ &str ] = &[
	"$RECYCLE.BIN" , ".DocumentRevisions-V100" , ".Spotlight-V100" , ".TemporaryItems" , ".Trashes" , ".fseventsd",
	"System Volume Information",
];
// Go's marks for a folder and a link, which is how restic writes a mode.
const FOLDER: u32 = 1 << 31;
const LINK: u32 = 1 << 27;

#[derive( Debug , Clone , PartialEq )]
pub enum Kind {
	Folder,
	File,
	Link( PathBuf ),
}

#[derive( Debug , Clone , PartialEq )]
pub struct Item {
	pub name: String,
	pub kind: Kind,
	/// Not known for some files of remotes.
	pub size: Option<u64>,
	pub modified: Option<Timestamp>,
	pub mode: u32,
	/// What the remote knows it by.
	pub id: Option<String>,
}

/// One of several of the same name, which only its id tells from the others.
#[derive( Clone )]
pub struct Twin {
	id: String,
	is_folder: bool,
}

/// Where the files are.
pub enum From {
	Remote {
		remotes: Arc<Remotes>,
		name: String,
		folder: String,
		/// Those that share their name with others, by the path they get.
		twins: Mutex<HashMap<String , Twin>>,
		/// Where a file is that can be read only as a copy.
		aside: PathBuf,
	},
	Folder( PathBuf ),
}

fn below( folder: &str , name: &str ) -> String {
	if folder.is_empty() { name.to_string() } else { format!( "{folder}/{name}" ) }
}

/// `Essay (2).docx`
fn numbered( name: &str , number: usize , is_folder: bool ) -> String {
	let is_end = |end: &str| ( 1 ..= 10 ).contains( &end.len() ) && end.chars().all( char::is_alphanumeric );
	match name.rsplit_once( '.' ) {
		Some( ( stem , end ) ) if !is_folder && !stem.is_empty() && is_end( end ) => format!( "{stem} ({number}).{end}" ),
		_ => format!( "{name} ({number})" ),
	}
}

/// Gives all but one of each name a name of its own. It is the same at every
/// run as long as the same files are there. Answers where those are that shared
/// a name, and whether each has a new one. Without ids they stay as they are.
fn tell_apart( all: &mut [ Item ] ) -> Vec<( usize , bool )> {
	let mut places: BTreeMap<String , Vec<usize>> = BTreeMap::new();
	for ( at , one ) in all.iter().enumerate() {
		places.entry( one.name.clone() ).or_default().push( at );
	}
	let mut taken: HashSet<String> = places.keys().cloned().collect();
	let mut twins = Vec::new();
	for ( name , mut group ) in places {
		if group.len() < 2 || group.iter().any( |at| all[ *at ].id.is_none() ) {
			continue;
		}
		// The size of a Google Doc is not known. The file it was made from, or
		// that was made from it, keeps the name.
		group.sort_by_key( |at| ( all[ *at ].size.is_none() , all[ *at ].id.clone() ) );
		let mut number = 2;
		for ( index , at ) in group.into_iter().enumerate() {
			if index > 0 {
				let is_folder = all[ at ].kind == Kind::Folder;
				while !taken.insert( numbered( &name , number , is_folder ) ) {
					number += 1;
				}
				all[ at ].name = numbered( &name , number , is_folder );
			}
			twins.push( ( at , index > 0 ) );
		}
	}
	twins
}

impl From {
	pub fn remote( remotes: Arc<Remotes> , name: &str , folder: &str , aside: PathBuf ) -> From {
		From::Remote { remotes , name: name.to_string() , folder: folder.to_string() , twins: Mutex::default() , aside }
	}

	/// Names those of a folder that share one, and remembers their ids: a path
	/// alone could open any of them. Answers those with a new name, each with
	/// the one it had.
	fn name_twins( &self , folder: &str , all: &mut [ Item ] ) -> BTreeMap<String , String> {
		let From::Remote { remotes , name , twins , .. } = self else { return BTreeMap::new() };
		let before: Vec<String> = all.iter().map( |one| one.name.clone() ).collect();
		if before.iter().collect::<HashSet<_>>().len() == before.len() || !remotes.tells_apart( name ) {
			return BTreeMap::new();
		}
		let mut twins = lock( twins );
		let mut renamed = BTreeMap::new();
		for ( at , is_new ) in tell_apart( all ) {
			let one = &all[ at ];
			let id = one.id.clone().unwrap_or_default();
			twins.insert( below( folder , &one.name ) , Twin { id , is_folder: one.kind == Kind::Folder } );
			if is_new {
				renamed.insert( one.name.clone() , before[ at ].clone() );
			}
		}
		renamed
	}
	/// What is in a folder below the one that is imported.
	pub fn list( &self , path: &str ) -> Result<Vec<Item>> {
		match self {
			From::Remote { remotes , name , folder , twins , .. } => {
				let above = above( &lock( twins ) , path );
				let listed = match above {
					Some( ( id , rest ) ) => remotes.list_below( name , Some( &id ) , &rest )?,
					None => remotes.list( name , &join( folder , path ) )?,
				};
				Ok( listed.into_iter().map( |one| Item {
					kind: if one.is_folder { Kind::Folder } else { Kind::File },
					mode: if one.is_folder { 0o755 } else { 0o644 },
					name: one.name,
					size: one.size,
					modified: one.modified,
					id: one.id,
				}).collect() )
			}
			From::Folder( folder ) => {
				let mut all = Vec::new();
				for entry in fs::read_dir( folder.join( names::to_os( path ) ) )? {
					let entry = entry?;
					let facts = entry.metadata()?;
					let kind = if facts.is_dir() {
						Kind::Folder
					} else if facts.is_symlink() {
						Kind::Link( fs::read_link( entry.path() )? )
					} else if facts.is_file() {
						Kind::File
					} else {
						continue;
					};
					#[cfg( unix )]
					let mode = std::os::unix::fs::MetadataExt::mode( &facts ) & 0o777;
					#[cfg( not( unix ) )]
					let mode = 0o755;
					all.push( Item {
						name: names::to_text( &entry.file_name() ),
						kind,
						size: Some( facts.len() ),
						modified: facts.modified().ok().and_then( |at| Timestamp::try_from( at ).ok() ),
						mode,
						id: None,
					});
				}
				Ok( all )
			}
		}
	}

	fn open( &self , path: &str , id: Option<&str> , from: u64 , live: &Live ) -> Result<Box<dyn Read + Send>> {
		match self {
			From::Remote { remotes , name , folder , twins , aside } => {
				let is_shared = {
					let twins = lock( twins );
					twins.contains_key( path ) || above( &twins , path ).is_some()
				};
				if is_shared {
					return fetched( remotes , name , id.context( "the remote gave no id for it" )? , aside , from , live );
				}
				Ok( Box::new( remotes.open( name , &join( folder , path ) , from )? ) )
			}
			From::Folder( folder ) => {
				let mut file = fs::File::open( folder.join( names::to_os( path ) ) )?;
				io::Seek::seek( &mut file , io::SeekFrom::Start( from ) )?;
				Ok( Box::new( file ) )
			}
		}
	}
}

/// The nearest folder at or above a path that shares its name with others: its
/// id, and the path from there.
fn above( twins: &HashMap<String , Twin> , path: &str ) -> Option<( String , String )> {
	if twins.is_empty() {
		return None;
	}
	let mut at = path;
	loop {
		if let Some( twin ) = twins.get( at ).filter( |twin| twin.is_folder ) {
			return Some( ( twin.id.clone() , path[ at.len() .. ].trim_start_matches( '/' ).to_string() ) );
		}
		at = at.rsplit_once( '/' )?.0;
	}
}

/// Reads the file with that id from a copy, which is gone once it was read.
fn fetched( remotes: &Remotes , name: &str , id: &str , aside: &Path , from: u64 , live: &Live ) -> Result<Box<dyn Read + Send>> {
	fs::create_dir_all( aside )?;
	let copy = std::path::absolute( aside )?.join( crate::encryption::random_token::<9>() );
	let opened = remotes.fetch( name , id , &copy , &|| live.is_stopping() ).and_then( |()| Ok( fs::File::open( &copy )? ) );
	// An open file can still be read.
	let _ = fs::remove_file( &copy );
	let mut file = opened?;
	io::Seek::seek( &mut file , io::SeekFrom::Start( from ) )?;
	Ok( Box::new( file ) )
}

fn join( folder: &str , path: &str ) -> String {
	if path.is_empty() { folder.to_string() } else { below( folder , path ) }
}

/// Patterns as restic takes them: one without a / is for a name at any depth,
/// one that begins with / counts from the top.
pub fn patterns( lines: &[ String ] ) -> Result<GlobSet> {
	let mut set = GlobSetBuilder::new();
	for line in lines {
		let line = line.trim_end_matches( '/' );
		let pattern = match line.strip_prefix( '/' ) {
			Some( rest ) => rest.to_string(),
			None => format!( "**/{line}" ),
		};
		let made = GlobBuilder::new( &pattern ).literal_separator( true ).build();
		set.add( made.map_err( |_| invalid_field( "excludes" , format!( "{line} is not a pattern that can be read" ) ) )? );
	}
	Ok( set.build()? )
}

/// What is not imported.
pub struct Leave {
	/// The owner's own patterns, which count from the folder that is imported.
	pub excludes: GlobSet,
	/// The usual junk. It goes by the whole path: what is in Android/data is
	/// known as that when only this folder is imported.
	pub junk: GlobSet,
	/// The folder that is imported.
	pub top: String,
}

impl Leave {
	fn has( &self , path: &str ) -> bool {
		self.excludes.is_match( path ) || self.junk.is_match( join( &self.top , path ).trim_start_matches( '/' ) )
	}
}

/// The folders that were listed.
#[derive( Default )]
struct Listed {
	known: HashMap<String , Arc<Vec<Item>>>,
	/// Those that are listed right now. Nobody else asks for them meanwhile.
	busy: HashSet<String>,
}

/// A folder is listed as long as this is there.
struct Busy<'a> {
	step: &'a Step,
	folder: &'a str,
}

impl Drop for Busy<'_> {
	fn drop( &mut self ) {
		lock( &self.step.listed ).busy.remove( self.folder );
		self.step.listed_one.notify_all();
	}
}

/// What the parts of one step share.
pub struct Step {
	pub from: From,
	pub live: Arc<Live>,
	pub leave: Leave,
	/// Files that share their name are renamed, and not left out.
	rename: bool,
	/// For the count and for the steps after the first.
	listed: Mutex<Listed>,
	listed_one: Condvar,
	listed_count: AtomicU64,
	/// What files turned out to be whose size is not known before.
	pub sizes: Mutex<Sizes>,
	pub skipped: Mutex<Vec<Damaged>>,
	pub skipped_count: AtomicU64,
	/// Left out as another has the name, and how many of each. A folder that is
	/// known is not looked at again, so these stay from step to step.
	same_names: Mutex<BTreeMap<String , u64>>,
	/// The paths that have a new name.
	renamed: Mutex<BTreeSet<String>>,
	in_a_row: AtomicU64,
	/// The walk came to the end of everything.
	pub is_whole: AtomicBool,
	/// The bytes this step reads at most, or about that.
	pub limit: u64,
	read: AtomicU64,
	/// What this step is done with, whether it had to be read or not.
	passed_files: AtomicU64,
	passed_bytes: AtomicU64,
	/// The run is over, so nothing is counted any more.
	pub has_ended: AtomicBool,
}

impl Step {
	pub fn new( from: From , live: Arc<Live> , leave: Leave , rename: bool , limit: u64 , sizes: Sizes ) -> Step {
		Step {
			from,
			live,
			leave,
			rename,
			listed: Mutex::default(),
			listed_one: Condvar::new(),
			listed_count: AtomicU64::new( 0 ),
			sizes: Mutex::new( sizes ),
			skipped: Mutex::default(),
			skipped_count: AtomicU64::new( 0 ),
			same_names: Mutex::default(),
			renamed: Mutex::default(),
			in_a_row: AtomicU64::new( 0 ),
			is_whole: AtomicBool::new( false ),
			limit,
			read: AtomicU64::new( 0 ),
			passed_files: AtomicU64::new( 0 ),
			passed_bytes: AtomicU64::new( 0 ),
			has_ended: AtomicBool::new( false ),
		}
	}

	/// The next step begins at the top again.
	pub fn restart( &self ) {
		lock( &self.skipped ).clear();
		self.skipped_count.store( 0 , Ordering::SeqCst );
		self.in_a_row.store( 0 , Ordering::SeqCst );
		self.read.store( 0 , Ordering::SeqCst );
		self.passed_files.store( 0 , Ordering::SeqCst );
		self.passed_bytes.store( 0 , Ordering::SeqCst );
		self.is_whole.store( false , Ordering::SeqCst );
	}

	/// The files that are not in the repo, as many as are named, and how many
	/// there are.
	pub fn left_out( &self ) -> ( Vec<Damaged> , u64 ) {
		let ( mut named , mut count ) = ( lock( &self.skipped ).clone() , self.skipped_count.load( Ordering::SeqCst ) );
		for ( path , times ) in lock( &self.same_names ).iter() {
			count += times;
			let more = ( 0 .. *times ).map( |_| Damaged { path: path.clone() , problem: SAME_NAME.into() } );
			named.extend( more.take( MOST_NAMED.saturating_sub( named.len() ) ) );
		}
		( named , count )
	}

	pub fn renamed_count( &self ) -> u64 {
		lock( &self.renamed ).len() as u64
	}

	/// Goes through all folders ahead of the walk, which then finds them listed,
	/// and says how much there is.
	pub fn count( &self ) {
		let ( mut files , mut bytes , mut failed ) = ( 0 , 0 , 0 );
		let mut left = vec![ String::new() ];
		while let Some( folder ) = left.pop() {
			// What is not kept would be listed twice.
			let is_too_much = self.listed_count.load( Ordering::Relaxed ) >= MOST_KEPT as u64;
			if is_too_much || self.has_ended.load( Ordering::SeqCst ) || self.live.is_stopping() || self.is_broken() {
				return;
			}
			let Ok( items ) = self.items( &folder ) else {
				failed += 1;
				if failed > MOST_UNCOUNTED {
					return;
				}
				continue;
			};
			for item in items.iter().rev() {
				let path = below( &folder , &item.name );
				match item.kind {
					Kind::Folder => left.push( path ),
					Kind::File => ( files , bytes ) = ( files + 1 , bytes + self.size( &path , item ) ),
					Kind::Link( _ ) => {}
				}
			}
		}
		self.live.counted( files , bytes );
	}

	/// Too much failed for it to be about single files.
	pub fn is_broken( &self ) -> bool {
		self.in_a_row.load( Ordering::SeqCst ) >= MOST_IN_A_ROW
	}

	fn skip( &self , path: &str , problem: &str ) {
		self.skipped_count.fetch_add( 1 , Ordering::SeqCst );
		let mut skipped = lock( &self.skipped );
		if skipped.len() < MOST_NAMED {
			let problem = problem.lines().next().unwrap_or_default().chars().take( 300 ).collect();
			skipped.push( Damaged { path: path.to_string() , problem } );
		}
	}

	fn fail( &self , path: &str , problem: &str ) {
		if !self.live.is_stopping() {
			self.in_a_row.fetch_add( 1 , Ordering::SeqCst );
			self.skip( path , problem );
		}
	}

	/// The size to go by: the one the remote says, or the one that was read when
	/// the file had the date it has now.
	fn size( &self , path: &str , item: &Item ) -> u64 {
		let known = || {
			let sizes = lock( &self.sizes );
			let ( date , size ) = sizes.get( path )?;
			( item.modified?.as_millisecond() == *date ).then_some( *size )
		};
		item.size.or_else( known ).unwrap_or( 0 )
	}

	/// Does something a few times over, unless what it wants is not there.
	fn patiently<T>( &self , mut work: impl FnMut() -> Result<T> ) -> Result<T> {
		let mut tried = 0;
		loop {
			let err = match work() {
				Ok( done ) => return Ok( done ),
				Err( err ) => err,
			};
			tried += 1;
			let is_missing = err.downcast_ref::<Failed>().is_some_and( |failed| failed.is_missing )
				|| err.downcast_ref::<io::Error>().is_some_and( |err| err.kind() == io::ErrorKind::NotFound );
			if is_missing || tried == TRIES || self.live.is_stopping() {
				return Err( err );
			}
			std::thread::sleep( Duration::from_secs( u64::from( tried * tried ) ) );
		}
	}

	/// What is in a folder, in the order a repo wants it.
	fn items( &self , folder: &str ) -> Result<Arc<Vec<Item>>> {
		let mut listed = lock( &self.listed );
		loop {
			if let Some( known ) = listed.known.get( folder ) {
				return Ok( known.clone() );
			}
			if listed.busy.insert( folder.to_string() ) {
				break;
			}
			listed = self.listed_one.wait( listed ).unwrap_or_else( |err| err.into_inner() );
		}
		drop( listed );
		let _busy = Busy { step: self , folder };
		let mut all = self.patiently( || self.from.list( folder ) )?;
		all.retain( |one| {
			let is_name = !one.name.is_empty() && !matches!( one.name.as_str() , "." | ".." ) && !one.name.contains( [ '/' , '\0' ] );
			is_name && !JUNK.contains( &one.name.as_str() ) && !self.leave.has( &below( folder , &one.name ) )
		});
		// Google Drive can have two of one name. A folder in a repo cannot.
		let mut same = BTreeMap::new();
		let renamed = self.from.name_twins( folder , &mut all );
		if self.rename {
			lock( &self.renamed ).extend( renamed.keys().map( |name| below( folder , name ) ) );
		} else {
			for name in renamed.values() {
				*same.entry( below( folder , name ) ).or_default() += 1;
			}
			all.retain( |one| !renamed.contains_key( &one.name ) );
		}
		all.sort_by( |a , b| names::to_os( &a.name ).as_encoded_bytes().cmp( names::to_os( &b.name ).as_encoded_bytes() ) );
		let mut before = String::new();
		all.retain( |one| {
			let is_new = one.name != before;
			if !is_new {
				*same.entry( below( folder , &one.name ) ).or_default() += 1;
			}
			before.clone_from( &one.name );
			is_new
		});
		lock( &self.same_names ).extend( same );
		let all = Arc::new( all );
		self.live.folders.fetch_add( 1 , Ordering::Relaxed );
		self.live.tell();
		if self.listed_count.fetch_add( all.len() as u64 , Ordering::Relaxed ) < MOST_KEPT as u64 {
			lock( &self.listed ).known.insert( folder.to_string() , all.clone() );
		}
		Ok( all )
	}
}

fn node( name: &str , item: Option<&Item> ) -> Node {
	let kind = item.map_or( &Kind::Folder , |item| &item.kind );
	let mode = item.map_or( 0o755 , |item| item.mode );
	let ( kind , mode , size ) = match kind {
		Kind::Folder => ( NodeType::Dir , FOLDER | mode , 0 ),
		Kind::File => ( NodeType::File , mode , item.and_then( |item| item.size ).unwrap_or( 0 ) ),
		Kind::Link( to ) => ( NodeType::from_link( to ) , LINK | mode , 0 ),
	};
	let modified = item.and_then( |item| item.modified );
	let facts = Metadata { mode: Some( mode ) , mtime: modified , atime: modified , size , ..Metadata::default() };
	Node::new_node( &names::to_os( name ) , kind , facts )
}

pub struct Source {
	pub step: Arc<Step>,
	/// The folder the files get in the repo.
	pub put: PathBuf,
}

impl ReadSource for Source {
	type Open = ToRead;
	type Iter = Walk;

	fn size( &self ) -> RusticResult<Option<u64>> {
		Ok( None )
	}

	fn entries( &self ) -> Walk {
		let first = ( self.put != Path::new( "/" ) ).then( || ReadSourceEntry {
			path: self.put.clone(),
			node: node( &names::to_text( self.put.file_name().unwrap_or_default() ) , None ),
			open: None,
		});
		Walk { step: self.step.clone() , put: self.put.clone() , first , next: Some( String::new() ) , stack: Vec::new() }
	}
}

pub struct Walk {
	step: Arc<Step>,
	put: PathBuf,
	first: Option<ReadSourceEntry<ToRead>>,
	/// A folder to go into.
	next: Option<String>,
	stack: Vec<( String , Arc<Vec<Item>> , usize )>,
}

impl Iterator for Walk {
	type Item = RusticResult<ReadSourceEntry<ToRead>>;

	fn next( &mut self ) -> Option<Self::Item> {
		if let Some( first ) = self.first.take() {
			return Some( Ok( first ) );
		}
		loop {
			if self.step.read.load( Ordering::SeqCst ) >= self.step.limit || self.step.live.is_stopping() || self.step.is_broken() {
				return None;
			}
			if let Some( folder ) = self.next.take() {
				match self.step.items( &folder ) {
					Ok( items ) => self.stack.push( ( folder , items , 0 ) ),
					Err( err ) => self.step.fail( &folder , &format!( "the folder does not open: {err:#}" ) ),
				}
				continue;
			}
			let Some( ( folder , items , at ) ) = self.stack.last_mut() else {
				self.step.is_whole.store( true , Ordering::SeqCst );
				return None;
			};
			let Some( item ) = items.get( *at ) else {
				self.stack.pop();
				continue;
			};
			*at += 1;
			let path = below( folder , &item.name );
			let open = ( item.kind == Kind::File ).then( || ToRead {
				pass: Pass { step: self.step.clone() , left: self.step.size( &path , item ) },
				step: self.step.clone(),
				path: path.clone(),
				id: item.id.clone(),
				size: item.size,
				modified: item.modified,
			});
			let mut node = node( &item.name , Some( item ) );
			if item.kind == Kind::File {
				node.meta.size = self.step.size( &path , item );
			}
			if item.kind == Kind::Folder {
				self.next = Some( path.clone() );
			}
			return Some( Ok( ReadSourceEntry { path: self.put.join( names::to_os( &path ) ) , node , open } ) );
		}
	}
}

/// A file the step comes to. When this goes, it is done with it: it was read, or
/// did not have to be, or failed.
struct Pass {
	step: Arc<Step>,
	/// The bytes of it that are not counted yet.
	left: u64,
}

impl Pass {
	fn add( &mut self , bytes: u64 ) {
		let bytes = bytes.min( self.left );
		self.left -= bytes;
		let passed = self.step.passed_bytes.fetch_add( bytes , Ordering::SeqCst ) + bytes;
		self.step.live.done_bytes.fetch_max( passed , Ordering::SeqCst );
	}
}

impl Drop for Pass {
	fn drop( &mut self ) {
		// What is dropped at a stop was not done.
		if self.step.live.is_stopping() || self.step.is_broken() {
			return;
		}
		self.add( self.left );
		let passed = self.step.passed_files.fetch_add( 1 , Ordering::SeqCst ) + 1;
		self.step.live.done_files.fetch_max( passed , Ordering::SeqCst );
		self.step.live.tell();
	}
}

pub struct ToRead {
	pass: Pass,
	step: Arc<Step>,
	path: String,
	id: Option<String>,
	size: Option<u64>,
	modified: Option<Timestamp>,
}

impl ReadSourceOpen for ToRead {
	type Reader = Reading;

	fn open( self ) -> RusticResult<Reading> {
		let refused = |problem: String| RusticError::new( ErrorKind::InputOutput , problem );
		if self.step.live.is_stopping() || self.step.is_broken() {
			return Err( refused( "the import was stopped".into() ) );
		}
		self.step.live.reads( &self.path );
		let opened = self.step.patiently( || self.step.from.open( &self.path , self.id.as_deref() , 0 , &self.step.live ) );
		match opened {
			Ok( from ) => Ok( Reading { pass: self.pass , step: self.step , path: self.path , id: self.id , size: self.size , modified: self.modified , from , at: 0 , tried: 0 , ended: false } ),
			Err( err ) => {
				let problem = format!( "{err:#}" );
				self.step.fail( &self.path , &problem );
				Err( refused( problem ) )
			}
		}
	}
}

pub struct Reading {
	pass: Pass,
	step: Arc<Step>,
	path: String,
	id: Option<String>,
	size: Option<u64>,
	modified: Option<Timestamp>,
	from: Box<dyn Read + Send>,
	at: u64,
	tried: u32,
	ended: bool,
}

impl Reading {
	fn failed( &self , problem: &str ) -> io::Error {
		self.step.fail( &self.path , problem );
		io::Error::other( problem.to_string() )
	}
}

impl Read for Reading {
	fn read( &mut self , into: &mut [ u8 ] ) -> io::Result<usize> {
		if into.is_empty() || self.ended {
			return Ok( 0 );
		}
		loop {
			if self.step.live.is_stopping() {
				return Err( io::Error::other( "the import was stopped" ) );
			}
			match self.from.read( into ) {
				Ok( 0 ) => {
					if self.size.is_some_and( |size| size != self.at ) {
						return Err( self.failed( "it changed while it was read" ) );
					}
					self.ended = true;
					// A remote without dates can say the beginning of 1970.
					if let ( None , Some( date ) ) = ( self.size , self.modified.map( Timestamp::as_millisecond ).filter( |date| *date > 0 ) ) {
						let mut sizes = lock( &self.step.sizes );
						if sizes.len() < MOST_SIZES || sizes.contains_key( &self.path ) {
							sizes.insert( self.path.clone() , ( date , self.at ) );
						}
					}
					self.step.in_a_row.store( 0 , Ordering::SeqCst );
					self.step.live.files.fetch_add( 1 , Ordering::Relaxed );
					return Ok( 0 );
				}
				Ok( read ) => {
					self.at += read as u64;
					self.pass.add( read as u64 );
					self.step.read.fetch_add( read as u64 , Ordering::SeqCst );
					self.step.live.read( read as u64 );
					return Ok( read );
				}
				Err( err ) if err.kind() == io::ErrorKind::Interrupted => {}
				Err( err ) => {
					self.tried += 1;
					// Where the size is not known, the file is made anew each time.
					if self.tried == TRIES || ( self.size.is_none() && self.at > 0 ) {
						return Err( self.failed( &err.to_string() ) );
					}
					std::thread::sleep( Duration::from_secs( u64::from( self.tried ) ) );
					match self.step.from.open( &self.path , self.id.as_deref() , self.at , &self.step.live ) {
						Ok( again ) => self.from = again,
						Err( err ) => return Err( self.failed( &format!( "{err:#}" ) ) ),
					}
				}
			}
		}
	}
}

#[cfg( test )]
mod tests {
	use super::*;

	#[test]
	fn those_of_one_name_get_names_of_their_own() {
		let item = |name: &str , id: &str , size: Option<u64> , kind: Kind| Item {
			name: name.into() , kind , size , modified: None , mode: 0 , id: Some( id.to_string() ).filter( |id| !id.is_empty() ),
		};
		let mut all = [
			item( "a.docx" , "1" , None , Kind::File ) , item( "a.docx" , "3" , Some( 5 ) , Kind::File ) , item( "a.docx" , "2" , Some( 5 ) , Kind::File ),
			item( "a (2).docx" , "4" , Some( 5 ) , Kind::File ) , item( "v1.0" , "5" , None , Kind::Folder ) , item( "v1.0" , "6" , None , Kind::Folder ),
			item( "x" , "" , None , Kind::File ) , item( "x" , "" , None , Kind::File ) , item( "one" , "7" , None , Kind::File ),
		];
		let twins = tell_apart( &mut all );
		let names = all.each_ref().map( |one| one.name.as_str() );
		assert_eq!( names , [ "a (4).docx" , "a (3).docx" , "a.docx" , "a (2).docx" , "v1.0" , "v1.0 (2)" , "x" , "x" , "one" ] );
		assert_eq!( twins , [ ( 2 , false ) , ( 1 , true ) , ( 0 , true ) , ( 4 , false ) , ( 5 , true ) ] );
		for ( name , expected ) in [ ( ".profile" , ".profile (2)" ) , ( "Dr. Who" , "Dr. Who (2)" ) , ( "a.tar.gz" , "a.tar (2).gz" ) ] {
			assert_eq!( numbered( name , 2 , false ) , expected );
		}
	}

	#[test]
	fn patterns_are_those_of_restic() {
		let set = patterns( &[ "*.tmp" , "/Cache" , "node_modules/" , "a/*/c" ].map( str::to_string ) ).unwrap();
		for path in [ "x.tmp" , "a/b/x.tmp" , "Cache" , "x/node_modules" , "a/b/c" , "x/a/b/c" ] {
			assert!( set.is_match( path ) , "{path}" );
		}
		for path in [ "tmp" , "x/Cache" , "a/b/d/c" , "node_modules2" ] {
			assert!( !set.is_match( path ) , "{path}" );
		}
		assert!( patterns( &[ "a[".into() ] ).is_err() );
	}
}

//! A folder on a remote or a drive, as something to back up.

use std::collections::HashMap;
use std::fs;
use std::io::{ self , Read };
use std::path::{ Path , PathBuf };
use std::sync::atomic::{ AtomicBool , AtomicU64 , Ordering };
use std::sync::{ Arc , Mutex };
use std::time::Duration;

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
}

/// Where the files are.
pub enum From {
	Remote { remotes: Arc<Remotes> , name: String , folder: String },
	Folder( PathBuf ),
}

fn below( folder: &str , name: &str ) -> String {
	if folder.is_empty() { name.to_string() } else { format!( "{folder}/{name}" ) }
}

impl From {
	/// What is in a folder below the one that is imported.
	pub fn list( &self , path: &str ) -> Result<Vec<Item>> {
		match self {
			From::Remote { remotes , name , folder } => {
				let listed = remotes.list( name , &join( folder , path ) )?;
				Ok( listed.into_iter().map( |one| Item {
					kind: if one.is_folder { Kind::Folder } else { Kind::File },
					mode: if one.is_folder { 0o755 } else { 0o644 },
					name: one.name,
					size: one.size,
					modified: one.modified,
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
					});
				}
				Ok( all )
			}
		}
	}

	fn open( &self , path: &str , from: u64 ) -> Result<Box<dyn Read + Send>> {
		match self {
			From::Remote { remotes , name , folder } => Ok( Box::new( remotes.open( name , &join( folder , path ) , from )? ) ),
			From::Folder( folder ) => {
				let mut file = fs::File::open( folder.join( names::to_os( path ) ) )?;
				io::Seek::seek( &mut file , io::SeekFrom::Start( from ) )?;
				Ok( Box::new( file ) )
			}
		}
	}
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

/// What the parts of one step share.
pub struct Step {
	pub from: From,
	pub live: Arc<Live>,
	pub leave: Leave,
	/// Folders that were listed, for the steps after the first.
	listed: Mutex<HashMap<String , Arc<Vec<Item>>>>,
	listed_count: AtomicU64,
	/// What files turned out to be whose size is not known before.
	pub sizes: Mutex<Sizes>,
	pub skipped: Mutex<Vec<Damaged>>,
	pub skipped_count: AtomicU64,
	in_a_row: AtomicU64,
	/// The walk came to the end of everything.
	pub is_whole: AtomicBool,
	/// The bytes this step reads at most, or about that.
	pub limit: u64,
	read: AtomicU64,
}

impl Step {
	pub fn new( from: From , live: Arc<Live> , leave: Leave , limit: u64 , sizes: Sizes ) -> Step {
		Step {
			from,
			live,
			leave,
			listed: Mutex::default(),
			listed_count: AtomicU64::new( 0 ),
			sizes: Mutex::new( sizes ),
			skipped: Mutex::default(),
			skipped_count: AtomicU64::new( 0 ),
			in_a_row: AtomicU64::new( 0 ),
			is_whole: AtomicBool::new( false ),
			limit,
			read: AtomicU64::new( 0 ),
		}
	}

	/// The next step begins at the top again.
	pub fn restart( &self ) {
		lock( &self.skipped ).clear();
		self.skipped_count.store( 0 , Ordering::SeqCst );
		self.in_a_row.store( 0 , Ordering::SeqCst );
		self.read.store( 0 , Ordering::SeqCst );
		self.is_whole.store( false , Ordering::SeqCst );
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
		if let Some( known ) = lock( &self.listed ).get( folder ) {
			return Ok( known.clone() );
		}
		let mut all = self.patiently( || self.from.list( folder ) )?;
		all.retain( |one| {
			let is_name = !one.name.is_empty() && !matches!( one.name.as_str() , "." | ".." ) && !one.name.contains( [ '/' , '\0' ] );
			is_name && !JUNK.contains( &one.name.as_str() ) && !self.leave.has( &below( folder , &one.name ) )
		});
		all.sort_by( |a , b| names::to_os( &a.name ).as_encoded_bytes().cmp( names::to_os( &b.name ).as_encoded_bytes() ) );
		// Google Drive can have two of one name. A folder in a repo cannot.
		let mut before = String::new();
		all.retain( |one| {
			let is_new = one.name != before;
			if !is_new {
				self.skip( &below( folder , &one.name ) , "there is another one of this name in the folder" );
			}
			before.clone_from( &one.name );
			is_new
		});
		let all = Arc::new( all );
		self.live.folders.fetch_add( 1 , Ordering::Relaxed );
		self.live.tell();
		if self.listed_count.fetch_add( all.len() as u64 , Ordering::Relaxed ) < MOST_KEPT as u64 {
			lock( &self.listed ).insert( folder.to_string() , all.clone() );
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
			let open = ( item.kind == Kind::File ).then( || ToRead { step: self.step.clone() , path: path.clone() , size: item.size , modified: item.modified } );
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

pub struct ToRead {
	step: Arc<Step>,
	path: String,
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
		let opened = self.step.patiently( || self.step.from.open( &self.path , 0 ) );
		match opened {
			Ok( from ) => Ok( Reading { step: self.step , path: self.path , size: self.size , modified: self.modified , from , at: 0 , tried: 0 , ended: false } ),
			Err( err ) => {
				let problem = format!( "{err:#}" );
				self.step.fail( &self.path , &problem );
				Err( refused( problem ) )
			}
		}
	}
}

pub struct Reading {
	step: Arc<Step>,
	path: String,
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
					match self.step.from.open( &self.path , self.at ) {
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

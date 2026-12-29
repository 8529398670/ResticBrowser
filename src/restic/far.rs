//! A repo on a remote. What is added goes through this app's own folder first:
//! only a file that is whole and has the hash of its name is sent on. What the
//! remote said last is kept, so a page never waits for it.

use std::io::Read;
use std::path::{ Path , PathBuf };
use std::process::Command;
use std::sync::{ Arc , Mutex , MutexGuard };
use std::time::{ Duration , Instant };

use sha2::{ Digest , Sha256 };

use super::files::Part;
use super::store::{ self , Added , Kind , MOST_BYTES , Name , Placing };
use crate::disk;
use crate::encryption;
use crate::errors::{ Result , conflict , invalid , refuse , unavailable };
use crate::remotes::{ Failed , Remotes };

/// Left free on this computer, and on the remote if it says how much is.
const HEADROOM: u64 = 1 << 30;
/// How often a remote is asked for its free space.
const SPACE_EVERY: Duration = Duration::from_secs( 10 * 60 );
/// A repo's config is about 155 bytes.
const CONFIG_LIMIT: u64 = 64 << 10;
/// How often one call is tried, and the seconds before the next time.
const TRIES: [ u64; 3 ] = [ 2 , 8 , 0 ];
/// This often it may not answer before it counts as away.
const PATIENCE: u32 = 2;

pub struct Far {
	remotes: Arc<Remotes>,
	pub remote: String,
	pub folder: String,
	/// This app's folder for what is on its way there, and for the cache.
	own: PathBuf,
	seen: Mutex<Seen>,
}

/// What the remote said last.
#[derive( Default )]
struct Seen {
	/// Of the repo that is there.
	fingerprint: Option<String>,
	problem: String,
	failures: u32,
	looked: Option<Instant>,
	space: ( Option<u64> , Option<u64> ),
	space_at: Option<Instant>,
}

impl std::fmt::Debug for Far {
	fn fmt( &self , f: &mut std::fmt::Formatter ) -> std::fmt::Result {
		write!( f , "Far({self})" )
	}
}

impl std::fmt::Display for Far {
	fn fmt( &self , f: &mut std::fmt::Formatter ) -> std::fmt::Result {
		write!( f , "{}:{}" , self.remote , self.folder )
	}
}

/// It is not there, though the remote answers.
fn is_missing( err: &anyhow::Error ) -> bool {
	err.downcast_ref::<Failed>().is_some_and( |failed| failed.is_missing )
}

/// In words a linked computer gets too, and as something to try again.
pub fn worded( err: anyhow::Error ) -> anyhow::Error {
	match err.downcast::<Failed>() {
		Ok( failed ) if failed.is_missing => crate::errors::not_found( "the repo has no such file" ).into(),
		Ok( failed ) => unavailable( format!( "the remote failed: {}" , failed.message ) ).into(),
		Err( err ) => err,
	}
}

/// A connection can break for a moment.
fn again<T>( work: impl Fn() -> Result<T> ) -> Result<T> {
	let mut tries = TRIES.into_iter();
	loop {
		let pause = tries.next().unwrap_or( 0 );
		match work() {
			Err( err ) if pause > 0 && err.downcast_ref::<Failed>().is_some_and( |failed| !failed.is_missing ) => {
				std::thread::sleep( Duration::from_secs( pause ) );
			}
			result => return result.map_err( worded ),
		}
	}
}

impl Far {
	pub fn new( remotes: Arc<Remotes> , remote: &str , folder: &str , own: &Path ) -> Far {
		Far { remotes , remote: remote.to_string() , folder: folder.to_string() , own: own.to_path_buf() , seen: Mutex::default() }
	}

	fn seen( &self ) -> MutexGuard<'_ , Seen> {
		self.seen.lock().unwrap_or_else( |err| err.into_inner() )
	}

	fn at( &self , below: &str ) -> String {
		[ self.folder.as_str() , below ].into_iter().filter( |part| !part.is_empty() ).collect::<Vec<_>>().join( "/" )
	}

	/// Removes what this program left on its way when it was ended.
	pub fn sweep( own: &Path ) {
		let _ = std::fs::remove_dir_all( own.join( "sending" ) );
	}

	/// Where rustic keeps the indexes and folder listings of such repos.
	pub fn cache( &self ) -> PathBuf {
		self.own.join( "cache" )
	}

	// -----------------------------------------------------------------------
	// What is known of it

	pub fn fingerprint( &self ) -> Option<String> {
		self.seen().fingerprint.clone()
	}

	/// Why it is not there, when it is not.
	pub fn problem( &self ) -> String {
		self.seen().problem.clone()
	}

	/// How large the remote is, and how much of it is free, as far as it says.
	pub fn space( &self ) -> ( Option<u64> , Option<u64> ) {
		self.seen().space
	}

	/// It is on a linked server, which decides what may be done with it.
	pub fn is_linked( &self ) -> bool {
		self.remote.starts_with( crate::links::PREFIX )
	}

	/// The remote as the owner knows it.
	pub fn remote_name( &self ) -> String {
		self.remotes.links.name_of( &self.remote ).unwrap_or_else( || self.remote.clone() )
	}

	pub fn is( &self , other: &Far ) -> bool {
		self.remote == other.remote && self.folder == other.folder
	}

	/// One is the other, or a folder in it.
	pub fn overlaps( &self , other: &Far ) -> bool {
		let ( own , other_folder ) = ( format!( "{}/" , self.folder ) , format!( "{}/" , other.folder ) );
		self.remote == other.remote && ( own.starts_with( &other_folder ) || other_folder.starts_with( &own ) )
	}

	/// Asks the remote whether the repo is there. One that does not answer is
	/// asked less often: some lock an account after a few wrong passwords.
	pub fn look_if_due( &self ) {
		let ( failures , looked ) = { let seen = self.seen(); ( seen.failures , seen.looked ) };
		let pause = Duration::from_secs( 60 * u64::from( failures.saturating_sub( 1 ).min( 10 ) ) );
		if looked.is_none_or( |at| at.elapsed() >= pause ) {
			let _ = self.look();
		}
	}

	/// Asks the remote now.
	pub fn look( &self ) -> Result<()> {
		let found = self.read_config();
		let is_due = self.seen().space_at.is_none_or( |at| at.elapsed() > SPACE_EVERY );
		// Not every remote says.
		let space = ( found.is_ok() && is_due ).then( || self.remotes.space( &self.remote , &self.folder ).unwrap_or_default() );
		let mut seen = self.seen();
		seen.looked = Some( Instant::now() );
		if let Some( space ) = space {
			( seen.space , seen.space_at ) = ( space , Some( Instant::now() ) );
		}
		match found {
			Ok( config ) => {
				( seen.fingerprint , seen.problem , seen.failures ) = ( Some( encryption::sha256_hex( &config ) ) , String::new() , 0 );
				Ok( () )
			}
			Err( err ) => {
				seen.failures += 1;
				let gone = is_missing( &err );
				seen.problem = if gone { "there is no repo in that folder".into() } else { format!( "{err:#}" ) };
				if gone || seen.failures >= PATIENCE {
					seen.fingerprint = None;
				}
				Err( err )
			}
		}
	}

	/// The same, where no repo being there is an answer too.
	pub fn look_for_repo( &self ) -> Result<()> {
		again( || match self.look() {
			Err( err ) if is_missing( &err ) => Ok( () ),
			result => result,
		})
	}

	fn read_config( &self ) -> Result<Vec<u8>> {
		let mut content = Vec::new();
		let cut = |err: std::io::Error| Failed { message: err.to_string() , is_missing: false };
		self.remotes.open( &self.remote , &self.at( "config" ) , 0 )?.take( CONFIG_LIMIT + 1 ).read_to_end( &mut content ).map_err( cut )?;
		if content.is_empty() || content.len() as u64 > CONFIG_LIMIT {
			return Err( Failed { message: "there is no repo in that folder".into() , is_missing: true }.into() );
		}
		Ok( content )
	}

	/// Something is in its folder.
	pub fn exists( &self ) -> Result<bool> {
		again( || match self.remotes.list( &self.remote , &self.folder ) {
			// Some remotes have no folders, and list nothing where there is none.
			Ok( found ) => Ok( !found.is_empty() ),
			Err( err ) if is_missing( &err ) => Ok( false ),
			Err( err ) => Err( err ),
		})
	}

	pub fn tell_restic( &self , command: &mut Command ) -> Result<()> {
		self.remotes.tell_restic( command , &self.remote , &self.folder )
	}

	// -----------------------------------------------------------------------
	// Its files

	fn walk( &self , below: &str ) -> Result<Vec<( String , u64 )>> {
		again( || self.remotes.walk( &self.remote , &self.at( below ) ) )
	}

	pub fn list( &self , kind: Kind ) -> Result<Vec<( String , u64 )>> {
		if kind == Kind::Config {
			return Err( invalid( "a repo has one config" ).into() );
		}
		let found = match again( || match self.remotes.walk( &self.remote , &self.at( kind.folder() ) ) {
			Err( err ) if is_missing( &err ) => Ok( None ),
			found => found.map( Some ),
		})? {
			Some( found ) => found,
			None => Vec::new(),
		};
		let mut files: Vec<( String , u64 )> = found
			.into_iter()
			.filter_map( |( path , size )| {
				let name = path.rsplit( '/' ).next().unwrap_or_default();
				store::is_id( name ).then( || ( name.to_string() , size ) )
			})
			.collect();
		// Google Drive can have two files of one name.
		files.sort();
		files.dedup_by( |a , b| a.0 == b.0 );
		Ok( files )
	}

	pub fn size( &self , name: &Name ) -> Result<u64> {
		let found = again( || self.remotes.stat( &self.remote , &self.at( &name.below() ) ) )?;
		found.ok_or_else( || crate::errors::not_found( "the repo has no such file" ).into() )
	}

	pub fn read( &self , name: &Name , offset: u64 , length: Option<u64> ) -> Result<Part> {
		let path = self.at( &name.below() );
		let size = match length {
			Some( length ) => length,
			None => self.size( name )?.checked_sub( offset ).ok_or_else( || invalid( "the file is shorter than that" ) )?,
		};
		if size == 0 {
			return Ok( Part { size , from: Box::new( std::io::empty() ) } );
		}
		let from = again( || self.remotes.open_part( &self.remote , &path , offset , length ) )?;
		Ok( Part { size , from: Box::new( from.take( size ) ) } )
	}

	/// All of a file, tried again when it is cut off.
	pub fn read_all( &self , name: &Name ) -> Result<Vec<u8>> {
		let path = self.at( &name.below() );
		again( || {
			let mut content = Vec::new();
			let read = self.remotes.open( &self.remote , &path , 0 )?.take( MOST_BYTES + 1 ).read_to_end( &mut content );
			read.map_err( |err| Failed { message: err.to_string() , is_missing: false } )?;
			Ok( content )
		})
	}

	pub fn whole( &self , name: &Name ) -> Result<Option<Vec<u8>>> {
		let content = self.read_all( name )?;
		Ok( ( hex::encode( Sha256::digest( &content ) ) == name.id() ).then_some( content ) )
	}

	/// Refuses when nothing can be added there.
	pub fn check_writable( &self ) -> Result<()> {
		if self.is_linked() && !self.remotes.links.shared( &self.remote , &self.folder ).is_some_and( |shared| shared.can_add ) {
			return Err( conflict( format!( "{} shares this repo to read only" , self.remote_name() ) ).into() );
		}
		self.check_room()
	}

	pub fn check_room( &self ) -> Result<()> {
		if self.space().1.is_some_and( |free| free < HEADROOM ) {
			return Err( refuse( 413 , format!( "{} is almost full" , self.remote_name() ) ).into() );
		}
		Ok( () )
	}

	pub fn add( &self , name: &Name , from: impl Read , allow: impl FnOnce() -> Result<()> ) -> Result<Added> {
		name.kind.check_addable()?;
		if name.kind != Kind::Lock {
			self.check_room()?;
		}
		if self.fingerprint().is_none() {
			return Err( unavailable( "the remote with this repo is not connected" ).into() );
		}
		self.receive( name , from , MOST_BYTES , allow )
	}

	fn receive( &self , name: &Name , from: impl Read , most: u64 , allow: impl FnOnce() -> Result<()> ) -> Result<Added> {
		let sending = self.own.join( "sending" );
		std::fs::create_dir_all( &sending )?;
		if disk::space( &sending ).is_some_and( |space| space.free_bytes < HEADROOM ) {
			return Err( unavailable( "the server has no room for what is on its way to the remote" ).into() );
		}
		let held = store::hold( &sending , name , from , most )?;
		let path = self.at( &name.below() );
		let _placing = Placing::enter( Path::new( &format!( "{}:{path}" , self.remote ) ) );
		let there = || self.remotes.stat( &self.remote , &path );
		match again( there )? {
			Some( size ) if size == held.size => return Ok( Added::Known ),
			Some( _ ) => return Err( conflict( "the repo has another file by this name" ).into() ),
			None => {}
		}
		allow()?;
		again( || self.remotes.send( &held.path , &self.remote , &path ) )?;
		Ok( Added::New( held.size ) )
	}

	fn delete( &self , below: &str ) -> Result<()> {
		again( || self.remotes.delete( &self.remote , &self.at( below ) ) )
	}

	pub fn remove_lock( &self , name: &Name ) -> Result<()> {
		if name.kind != Kind::Lock {
			return Err( invalid( "only a lock can be removed" ).into() );
		}
		self.delete( &name.below() )
	}

	// -----------------------------------------------------------------------
	// Whole copies

	/// Reads a file back from the remote.
	pub fn is_sound( &self , name: &Name ) -> Result<bool> {
		Ok( self.whole( name )?.is_some() )
	}

	pub fn add_to_copy( &self , name: &Name , content: &[ u8 ] ) -> Result<()> {
		self.check_room()?;
		self.receive( name , content , u64::MAX , || Ok( () ) ).map( |_| () )
	}

	pub fn add_config( &self , content: &[ u8 ] ) -> Result<()> {
		let sending = self.own.join( "sending" );
		std::fs::create_dir_all( &sending )?;
		let held = sending.join( format!( "config-{}" , encryption::random_token::<6>() ) );
		std::fs::write( &held , content )?;
		let sent = again( || self.remotes.send( &held , &self.remote , &self.at( "config" ) ) );
		let _ = std::fs::remove_file( &held );
		sent?;
		if self.read_all( &Name::new( "config" , "config" )? )? != content {
			anyhow::bail!( "the config did not read back as it was written" );
		}
		self.look()
	}

	pub fn remove_from_copy( &self , name: &Name ) -> Result<()> {
		self.delete( &name.below() )
	}

	pub fn remove_folders( &self ) -> Result<u64> {
		let mut left = 0;
		let found = match self.walk( "" ) {
			Ok( found ) => found,
			// Without its files, the folder is gone on many remotes.
			Err( err ) if crate::errors::as_refusal( &err ).is_some_and( |refusal| refusal.status == 404 ) => return Ok( 0 ),
			Err( err ) => return Err( err ),
		};
		for ( path , _ ) in found {
			// What rclone calls a file until it is whole.
			let name = path.rsplit( '/' ).next().unwrap_or_default();
			let is_part = name.ends_with( ".partial" ) && name.split( '.' ).next().is_some_and( |id| store::is_id( id ) || id == "config" );
			if is_part { self.delete( &path )? } else { left += 1 }
		}
		again( || self.remotes.delete_empty_folders( &self.remote , &self.folder ) )?;
		Ok( left )
	}
}

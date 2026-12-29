//! Where the files of one repo are, and all that is ever done with them there.
//! Whatever reads a repo or adds to it goes through this.

use std::io::Read;
use std::path::{ Path , PathBuf };
use std::process::Command;
use std::sync::Arc;

use anyhow::Context;

use super::far::Far;
use super::store::{ self , Added , Kind , Name };
use super::{ library , slots };
use crate::disk;
use crate::errors::Result;

#[derive( Debug , Clone )]
pub enum Files {
	/// A folder this process can open.
	Folder( PathBuf ),
	Far( Arc<Far> ),
}

/// A part of a file on its way.
pub struct Part {
	pub size: u64,
	pub from: Box<dyn Read + Send>,
}

impl Read for Part {
	fn read( &mut self , into: &mut [ u8 ] ) -> std::io::Result<usize> {
		self.from.read( into )
	}
}

impl From<&Path> for Files {
	fn from( folder: &Path ) -> Files {
		Files::Folder( folder.to_path_buf() )
	}
}

impl From<PathBuf> for Files {
	fn from( folder: PathBuf ) -> Files {
		Files::Folder( folder )
	}
}

impl From<&PathBuf> for Files {
	fn from( folder: &PathBuf ) -> Files {
		Files::Folder( folder.clone() )
	}
}

impl From<&Files> for Files {
	fn from( files: &Files ) -> Files {
		files.clone()
	}
}

impl PartialEq<PathBuf> for Files {
	fn eq( &self , other: &PathBuf ) -> bool {
		self.folder() == Some( other )
	}
}

impl std::fmt::Display for Files {
	fn fmt( &self , f: &mut std::fmt::Formatter ) -> std::fmt::Result {
		match self {
			Files::Folder( folder ) => write!( f , "{}" , folder.display() ),
			Files::Far( far ) => write!( f , "{far}" ),
		}
	}
}

impl Files {
	pub fn folder( &self ) -> Option<&Path> {
		match self {
			Files::Folder( folder ) => Some( folder ),
			Files::Far( _ ) => None,
		}
	}

	/// Whether a repo is there now. A drive that is not connected leaves an
	/// empty folder, or none.
	pub fn is_there( &self ) -> bool {
		match self {
			Files::Folder( folder ) => folder.join( "config" ).is_file(),
			Files::Far( far ) => far.fingerprint().is_some(),
		}
	}

	/// Asks now whether a repo is there. Only a remote has to be asked; that there
	/// is none is no failure.
	pub fn look( &self ) -> Result<()> {
		match self {
			Files::Folder( _ ) => Ok( () ),
			Files::Far( far ) => far.look_for_repo(),
		}
	}

	/// Something is at this place, whole or not.
	pub fn exists( &self ) -> Result<bool> {
		match self {
			Files::Folder( folder ) => Ok( folder.exists() ),
			Files::Far( far ) => far.exists(),
		}
	}

	/// One place by two names, as when a drive is in two slots, or one inside
	/// the other.
	pub fn overlaps( &self , other: &Files ) -> bool {
		match ( self , other ) {
			( Files::Folder( own ) , Files::Folder( other ) ) => {
				// A link in one could lead to the other.
				let is_linked = |kind: &Kind| {
					let below = own.join( kind.folder() );
					below.exists() && is_same_folder( &below , &other.join( kind.folder() ) )
				};
				self.is( &other.into() ) || own.starts_with( other ) || other.starts_with( own ) || Kind::COPIED.iter().any( is_linked )
			}
			( Files::Far( own ) , Files::Far( other ) ) => own.overlaps( other ),
			_ => false,
		}
	}

	pub fn is( &self , other: &Files ) -> bool {
		match ( self , other ) {
			( Files::Folder( own ) , Files::Folder( other ) ) => is_same_folder( own , other ),
			( Files::Far( own ) , Files::Far( other ) ) => own.is( other ),
			_ => false,
		}
	}

	/// What tells the repo from any other.
	pub fn fingerprint( &self ) -> Option<String> {
		match self {
			Files::Folder( folder ) => slots::fingerprint( folder ),
			Files::Far( far ) => far.fingerprint(),
		}
	}

	pub fn free_bytes( &self ) -> Option<u64> {
		match self {
			Files::Folder( folder ) => {
				let there = folder.ancestors().find( |folder| folder.is_dir() )?;
				disk::space( there ).map( |space| space.free_bytes )
			}
			Files::Far( far ) => far.space().1,
		}
	}

	/// Refuses when nothing can be added there.
	pub fn check_writable( &self ) -> Result<()> {
		match self {
			Files::Folder( folder ) => library::writable( folder ),
			Files::Far( far ) => far.check_writable(),
		}
	}

	/// Its drive is mounted to be written to, whether or not that is for repos.
	pub fn is_mounted_writable( &self ) -> bool {
		match self {
			Files::Folder( folder ) => disk::is_read_only( folder ) == Some( false ),
			// A remote has no mount.
			Files::Far( _ ) => false,
		}
	}

	/// Has restic use this repo.
	pub fn tell_restic( &self , command: &mut Command ) -> Result<()> {
		match self {
			Files::Folder( folder ) => {
				command.arg( "--repo" ).arg( folder );
				Ok( () )
			}
			Files::Far( far ) => far.tell_restic( command ),
		}
	}

	/// Where to keep what is read of it over and over, if it is slow to read.
	pub fn cache( &self ) -> Option<PathBuf> {
		match self {
			Files::Folder( _ ) => None,
			Files::Far( far ) => Some( far.cache() ),
		}
	}

	// -----------------------------------------------------------------------
	// Reading

	pub fn list( &self , kind: Kind ) -> Result<Vec<( String , u64 )>> {
		match self {
			Files::Folder( folder ) => store::list( folder , kind ),
			Files::Far( far ) => far.list( kind ),
		}
	}

	pub fn size( &self , name: &Name ) -> Result<u64> {
		match self {
			Files::Folder( folder ) => store::size( folder , name ),
			Files::Far( far ) => far.size( name ),
		}
	}

	pub fn has( &self , kind: &str , id: &str ) -> bool {
		Name::new( kind , id ).and_then( |name| self.size( &name ) ).is_ok()
	}

	/// From `offset`, and `length` bytes or the rest.
	pub fn read( &self , name: &Name , offset: u64 , length: Option<u64> ) -> Result<Part> {
		match self {
			Files::Folder( folder ) => {
				let part = store::read( folder , name , offset , length )?;
				Ok( Part { size: part.limit() , from: Box::new( part ) } )
			}
			Files::Far( far ) => far.read( name , offset , length ),
		}
	}

	/// All of a file, as it is there.
	pub fn read_all( &self , name: &Name ) -> Result<Vec<u8>> {
		if let Files::Far( far ) = self {
			return far.read_all( name );
		}
		let mut content = Vec::new();
		self.read( name , 0 , None )?.read_to_end( &mut content )?;
		Ok( content )
	}

	/// The content of a file, or `None` when it does not have the hash of its
	/// name.
	pub fn whole( &self , name: &Name ) -> Result<Option<Vec<u8>>> {
		match self {
			Files::Folder( folder ) => store::whole( folder , name ),
			Files::Far( far ) => far.whole( name ),
		}
	}

	// -----------------------------------------------------------------------
	// Adding

	/// Adds one file, whole and with the hash of its name, or nothing. `allow`
	/// is asked right before it counts.
	pub fn add( &self , name: &Name , from: impl Read , allow: impl FnOnce() -> Result<()> ) -> Result<Added> {
		match self {
			Files::Folder( folder ) => store::add( folder , name , from , allow ),
			Files::Far( far ) => far.add( name , from , allow ),
		}
	}

	pub fn remove_lock( &self , name: &Name ) -> Result<()> {
		match self {
			Files::Folder( folder ) => store::remove_lock( folder , name ),
			Files::Far( far ) => far.remove_lock( name ),
		}
	}

	/// Removes what uploads left behind.
	pub fn sweep( &self ) {
		match self {
			Files::Folder( folder ) => store::sweep( folder ),
			Files::Far( _ ) => {}
		}
	}

	// -----------------------------------------------------------------------
	// Whole copies

	/// Every file but the config and the locks, in the order they are copied. It
	/// is looked for in the other order, so what a file needs is here too when a
	/// backup adds some meanwhile.
	pub fn all( &self ) -> Result<Vec<( Name , u64 )>> {
		let mut kinds = Vec::new();
		for kind in Kind::COPIED.into_iter().rev() {
			// A copy that was just begun does not have all of its folders.
			let is_there = match self {
				Files::Folder( folder ) => folder.join( kind.folder() ).is_dir(),
				Files::Far( _ ) => true,
			};
			let mut found = if is_there { self.list( kind )? } else { Vec::new() };
			found.sort();
			kinds.push( found.into_iter().map( |( id , size )| Ok( ( Name::new( kind.folder() , &id )? , size ) ) ).collect::<Result<Vec<_>>>()? );
		}
		Ok( kinds.into_iter().rev().flatten().collect() )
	}

	/// Reads a file back from where it is, and says whether it has the hash of
	/// its name.
	pub fn is_sound( &self , name: &Name ) -> Result<bool> {
		match self {
			Files::Folder( folder ) => store::is_sound( folder , name ),
			Files::Far( far ) => far.is_sound( name ),
		}
	}

	/// Makes room for a copy.
	pub fn begin_copy( &self ) -> Result<()> {
		match self {
			Files::Folder( folder ) => std::fs::create_dir_all( folder ).with_context( || format!( "making {}" , folder.display() ) ),
			Files::Far( _ ) => Ok( () ),
		}
	}

	pub fn add_to_copy( &self , name: &Name , content: &[ u8 ] ) -> Result<()> {
		match self {
			Files::Folder( folder ) => store::add_to_copy( folder , name , content ),
			Files::Far( far ) => far.add_to_copy( name , content ),
		}
	}

	/// Makes a repo of a copy that has all of its files.
	pub fn add_config( &self , content: &[ u8 ] ) -> Result<()> {
		match self {
			Files::Folder( folder ) => store::add_config( folder , content ),
			Files::Far( far ) => far.add_config( content ),
		}
	}

	pub fn remove_from_copy( &self , name: &Name ) -> Result<()> {
		match self {
			Files::Folder( folder ) => store::remove_from_copy( folder , name ),
			Files::Far( far ) => far.remove_from_copy( name ),
		}
	}

	/// Removes the folders of a copy whose files are gone. Answers how many files
	/// that are not restic's are left in it.
	pub fn remove_folders( &self ) -> Result<u64> {
		match self {
			Files::Folder( folder ) => store::remove_folders( folder ),
			Files::Far( far ) => far.remove_folders(),
		}
	}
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

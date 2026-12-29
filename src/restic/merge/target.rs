//! The new repo as rustic_core sees it: files are added through `store`, and
//! the snapshots of unfinished steps are kept in this app's own folder.

use std::io::Read;
use std::path::{ Path , PathBuf };
use std::sync::atomic::{ AtomicBool , Ordering };
use std::sync::Mutex;

use bytes::Bytes;
use rustic_core::{ BytesList , ErrorKind , FileType , Id , ReadBackend , RusticError , RusticResult , WriteBackend };

use crate::restic::backend::ReadOnlyFolder;
use crate::restic::store::{ self , Added , Name };

pub struct Target {
	folder: PathBuf,
	inside: ReadOnlyFolder,
	/// Where the snapshots of steps are.
	aside: PathBuf,
	/// Snapshots go into the repo.
	is_final: AtomicBool,
	last_snapshot: Mutex<String>,
	/// Why a file was not added, in words for the owner.
	problem: Mutex<Option<String>>,
	/// Told how much was added.
	wrote: Box<dyn Fn( u64 ) + Send + Sync>,
}

impl std::fmt::Debug for Target {
	fn fmt( &self , f: &mut std::fmt::Formatter ) -> std::fmt::Result {
		write!( f , "Target({})" , self.folder.display() )
	}
}

fn refused( message: String ) -> Box<RusticError> {
	RusticError::new( ErrorKind::Backend , message )
}

impl Target {
	pub fn new( folder: &Path , aside: &Path , wrote: Box<dyn Fn( u64 ) + Send + Sync> ) -> Target {
		Target {
			folder: folder.to_path_buf(),
			inside: ReadOnlyFolder::new( folder ),
			aside: aside.to_path_buf(),
			is_final: AtomicBool::new( false ),
			last_snapshot: Mutex::default(),
			problem: Mutex::default(),
			wrote,
		}
	}

	/// From here on snapshots are really made.
	pub fn make_final( &self ) {
		self.is_final.store( true , Ordering::SeqCst );
	}

	/// The snapshot written last.
	pub fn last_snapshot( &self ) -> String {
		super::lock( &self.last_snapshot ).clone()
	}

	pub fn problem( &self ) -> Option<String> {
		super::lock( &self.problem ).clone()
	}

	fn held( &self , id: &Id ) -> PathBuf {
		self.aside.join( id.to_hex().as_str() )
	}

	fn hold( &self , id: &Id , content: &[ u8 ] ) -> std::io::Result<()> {
		std::fs::create_dir_all( &self.aside )?;
		let part = self.aside.join( "part" );
		std::fs::write( &part , content )?;
		std::fs::File::open( &part )?.sync_all()?;
		std::fs::rename( part , self.held( id ) )
	}
}

impl ReadBackend for Target {
	fn location( &self ) -> String {
		self.inside.location()
	}

	fn list_with_size( &self , kind: FileType ) -> RusticResult<Vec<( Id , u32 )>> {
		let mut all = self.inside.list_with_size( kind )?;
		if kind == FileType::Snapshot {
			for entry in std::fs::read_dir( &self.aside ).into_iter().flatten().flatten() {
				let id = entry.file_name().to_str().and_then( |name| name.parse::<Id>().ok() );
				if let ( Some( id ) , Ok( facts ) ) = ( id , entry.metadata() ) {
					all.push( ( id , u32::try_from( facts.len() ).unwrap_or( u32::MAX ) ) );
				}
			}
		}
		Ok( all )
	}

	fn read_full( &self , kind: FileType , id: &Id ) -> RusticResult<Bytes> {
		if kind == FileType::Snapshot
			&& let Ok( content ) = std::fs::read( self.held( id ) )
		{
			return Ok( content.into() );
		}
		self.inside.read_full( kind , id )
	}

	fn read_partial( &self , kind: FileType , id: &Id , cacheable: bool , offset: u32 , length: u32 ) -> RusticResult<Bytes> {
		self.inside.read_partial( kind , id , cacheable , offset , length )
	}

	fn warmup_path( &self , kind: FileType , id: &Id ) -> String {
		self.inside.warmup_path( kind , id )
	}
}

impl WriteBackend for Target {
	fn create( &self ) -> RusticResult<()> {
		Err( refused( "no repo is made here".into() ) )
	}

	fn write_bytes( &self , kind: FileType , id: &Id , _: bool , content: BytesList ) -> RusticResult<()> {
		let name = id.to_hex().to_string();
		if kind == FileType::Snapshot {
			*super::lock( &self.last_snapshot ) = name.clone();
			if !self.is_final.load( Ordering::SeqCst ) {
				let mut whole = Vec::new();
				let held = content.reader().read_to_end( &mut whole ).and_then( |_| self.hold( id , &whole ) );
				return held.map_err( |err| refused( format!( "keeping a step: {err}" ) ) );
			}
		}
		let folder = match kind {
			FileType::Pack => "data",
			FileType::Index => "index",
			FileType::Snapshot => "snapshots",
			FileType::Config | FileType::Key => return Err( refused( "no such file is added here".into() ) ),
		};
		let added = Name::new( folder , &name ).and_then( |name| store::add( &self.folder , &name , content.reader() , || Ok( () ) ) );
		match added {
			Ok( Added::New( size ) ) => {
				( self.wrote )( size );
				Ok( () )
			}
			Ok( Added::Known ) => Ok( () ),
			Err( err ) => {
				let message = format!( "{err:#}" );
				super::lock( &self.problem ).get_or_insert_with( || message.clone() );
				Err( refused( message ) )
			}
		}
	}

	fn remove( &self , _: FileType , _: &Id , _: bool ) -> RusticResult<()> {
		Err( refused( "nothing is removed from a repo here".into() ) )
	}
}

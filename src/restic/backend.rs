//! A restic repo in a local folder, for reading only. rustic_core asks for a
//! backend that can write as well, and this one refuses. The repo a merge makes
//! is the only one opened by a backend that adds files.

use std::fs::{ self , File };
use std::io::{ self , Read , Seek , SeekFrom };
use std::path::{ Path , PathBuf };

use bytes::Bytes;
use rustic_core::{
	BytesList , ErrorKind , FileType , Id , ReadBackend , RusticError , RusticResult , WriteBackend,
};

#[derive( Debug )]
pub struct ReadOnlyFolder {
	root: PathBuf,
}

impl ReadOnlyFolder {
	pub fn new( root: &Path ) -> ReadOnlyFolder {
		ReadOnlyFolder { root: root.to_path_buf() }
	}

	fn path( &self , kind: FileType , id: &Id ) -> PathBuf {
		if kind == FileType::Config {
			return self.root.join( "config" );
		}
		let name = id.to_hex().to_string();
		let folder = self.root.join( kind.dirname() );
		if kind == FileType::Pack { folder.join( &name[ ..2 ] ).join( name ) } else { folder.join( name ) }
	}

	fn list_folder( &self , folder: &Path , found: &mut Vec<( Id , u32 )> ) -> io::Result<()> {
		for entry in fs::read_dir( folder )? {
			let entry = entry?;
			// Anything that is not named by an id is not the repo's.
			let name = entry.file_name();
			let Some( id ) = name.to_str().and_then( |name| name.parse::<Id>().ok() ) else { continue };
			found.push( ( id , u32::try_from( entry.metadata()?.len() ).unwrap_or( u32::MAX ) ) );
		}
		Ok( () )
	}
}

fn failed( what: &str , path: &Path , err: io::Error ) -> Box<RusticError> {
	RusticError::with_source( ErrorKind::Backend , format!( "{what} {}" , path.display() ) , err )
}

fn refused() -> Box<RusticError> {
	RusticError::new( ErrorKind::Unsupported , "this repo is only read" )
}

impl ReadBackend for ReadOnlyFolder {
	fn location( &self ) -> String {
		format!( "local:{}" , self.root.display() )
	}

	fn list_with_size( &self , kind: FileType ) -> RusticResult<Vec<( Id , u32 )>> {
		let folder = self.root.join( kind.dirname() );
		if kind == FileType::Config {
			return match fs::metadata( &folder ) {
				Ok( facts ) => Ok( vec![ ( Id::default() , u32::try_from( facts.len() ).unwrap_or( 0 ) ) ] ),
				Err( err ) if err.kind() == io::ErrorKind::NotFound => Ok( Vec::new() ),
				Err( err ) => Err( failed( "reading" , &folder , err ) ),
			};
		}
		let mut found = Vec::new();
		let listed = if kind == FileType::Pack {
			fs::read_dir( &folder ).and_then( |entries| {
				entries.into_iter().try_for_each( |entry| self.list_folder( &entry?.path() , &mut found ) )
			})
		} else {
			self.list_folder( &folder , &mut found )
		};
		listed.map_err( |err| failed( "listing" , &folder , err ) )?;
		Ok( found )
	}

	fn read_full( &self , kind: FileType , id: &Id ) -> RusticResult<Bytes> {
		let path = self.path( kind , id );
		fs::read( &path ).map( Bytes::from ).map_err( |err| failed( "reading" , &path , err ) )
	}

	fn read_partial(
		&self,
		kind: FileType,
		id: &Id,
		_cacheable: bool,
		offset: u32,
		length: u32,
	) -> RusticResult<Bytes> {
		let path = self.path( kind , id );
		let read = || {
			let mut file = File::open( &path )?;
			file.seek( SeekFrom::Start( offset.into() ) )?;
			let mut piece = vec![ 0; length as usize ];
			file.read_exact( &mut piece )?;
			Ok( Bytes::from( piece ) )
		};
		read().map_err( |err| failed( "reading" , &path , err ) )
	}

	fn warmup_path( &self , kind: FileType , id: &Id ) -> String {
		self.path( kind , id ).display().to_string()
	}
}

impl WriteBackend for ReadOnlyFolder {
	fn create( &self ) -> RusticResult<()> {
		Err( refused() )
	}

	fn write_bytes( &self , _: FileType , _: &Id , _: bool , _: BytesList ) -> RusticResult<()> {
		Err( refused() )
	}

	fn remove( &self , _: FileType , _: &Id , _: bool ) -> RusticResult<()> {
		Err( refused() )
	}
}

//! A restic repo wherever it is, for reading only. rustic_core asks for a
//! backend that can write as well, and this one refuses. The repo a merge makes
//! is the only one opened by a backend that adds files.

use std::io::{ self , Read };

use anyhow::Context;
use bytes::Bytes;
use rustic_core::{
	BytesList , ErrorKind , FileType , Id , ReadBackend , RusticError , RusticResult , WriteBackend,
};

use super::files::Files;
use super::store::{ Kind , Name };
use crate::errors::Result;

#[derive( Debug )]
pub struct ReadOnly {
	files: Files,
}

impl ReadOnly {
	pub fn new( files: Files ) -> ReadOnly {
		ReadOnly { files }
	}
}

fn name( kind: FileType , id: &Id ) -> Result<Name> {
	match kind {
		FileType::Config => Name::new( "config" , "config" ),
		FileType::Pack => Name::new( "data" , id.to_hex().as_str() ),
		kind => Name::new( kind.dirname() , id.to_hex().as_str() ),
	}
}

fn failed( what: &str , files: &Files , kind: FileType , err: anyhow::Error ) -> Box<RusticError> {
	RusticError::with_source( ErrorKind::Backend , format!( "{what} {} of {files}: {err:#}" , kind.dirname() ) , io::Error::other( format!( "{err:#}" ) ) )
}

fn refused() -> Box<RusticError> {
	RusticError::new( ErrorKind::Unsupported , "this repo is only read" )
}

impl ReadBackend for ReadOnly {
	fn location( &self ) -> String {
		self.files.to_string()
	}

	fn list_with_size( &self , kind: FileType ) -> RusticResult<Vec<( Id , u32 )>> {
		if kind == FileType::Config {
			if !self.files.is_there() {
				return Ok( Vec::new() );
			}
			let size = name( kind , &Id::default() ).and_then( |name| self.files.size( &name ) );
			let size = size.map_err( |err| failed( "reading" , &self.files , kind , err ) )?;
			return Ok( vec![ ( Id::default() , u32::try_from( size ).unwrap_or( 0 ) ) ] );
		}
		let kept = Kind::parse( if kind == FileType::Pack { "data" } else { kind.dirname() } );
		let listed = kept.context( "no such files" ).and_then( |kind| self.files.list( kind ) );
		let listed = listed.map_err( |err| failed( "listing" , &self.files , kind , err ) )?;
		Ok( listed.iter().filter_map( |( name , size )| Some( ( name.parse().ok()? , u32::try_from( *size ).unwrap_or( u32::MAX ) ) ) ).collect() )
	}

	fn read_full( &self , kind: FileType , id: &Id ) -> RusticResult<Bytes> {
		let read = name( kind , id ).and_then( |name| self.files.read_all( &name ) );
		read.map( Bytes::from ).map_err( |err| failed( "reading" , &self.files , kind , err ) )
	}

	fn read_partial(
		&self,
		kind: FileType,
		id: &Id,
		_cacheable: bool,
		offset: u32,
		length: u32,
	) -> RusticResult<Bytes> {
		let read = || {
			let mut piece = vec![ 0; length as usize ];
			self.files.read( &name( kind , id )? , offset.into() , Some( length.into() ) )?.read_exact( &mut piece )?;
			Ok( Bytes::from( piece ) )
		};
		read().map_err( |err| failed( "reading" , &self.files , kind , err ) )
	}

	fn warmup_path( &self , kind: FileType , id: &Id ) -> String {
		format!( "{}/{}" , kind.dirname() , id.to_hex().as_str() )
	}
}

impl WriteBackend for ReadOnly {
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

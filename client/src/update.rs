//! The programs from the server: this one and restic. Each is checked against
//! the hash the server gave, and tried, before it takes the old one's place.

use std::fs;
use std::io::Read;
use std::path::Path;

use anyhow::{ Context , Result , ensure };
use sha2::{ Digest , Sha256 };

use crate::link::{ self , Link };
use crate::place::{ Place , SYSTEM };
use crate::ssh::quiet;

fn hash( bytes: &[ u8 ] ) -> String {
	hex::encode( Sha256::digest( bytes ) )
}

pub fn hash_of( file: &Path ) -> Option<String> {
	fs::read( file ).ok().map( |bytes| hash( &bytes ) )
}

fn download( link: &Link , what: &str , wanted: &str ) -> Result<Vec<u8>> {
	let bytes = link::read( link.get( &format!( "/api/client/programs/{SYSTEM}?what={what}" ) )? )?;
	ensure!( hash( &bytes ) == wanted , "the {what} that came is not the one the server has" );
	Ok( bytes )
}

/// Writes a program beside the one it replaces and sees that it runs.
pub fn put( bytes: &[ u8 ] , to: &Path , try_with: &str ) -> Result<()> {
	let aside = to.with_extension( "new.exe" );
	fs::write( &aside , bytes ).with_context( || format!( "writing {}" , aside.display() ) )?;
	#[cfg( unix )]
	fs::set_permissions( &aside , std::os::unix::fs::PermissionsExt::from_mode( 0o700 ) )?;
	let tried = quiet( &aside ).arg( try_with ).output();
	if !tried.as_ref().is_ok_and( |done| done.status.success() ) {
		let _ = fs::remove_file( &aside );
		anyhow::bail!( "the new {} does not run here" , to.file_name().unwrap_or_default().display() );
	}
	// Windows does not replace a program that runs, but lets it be renamed.
	let old = to.with_extension( "old.exe" );
	if cfg!( windows ) && to.exists() {
		let _ = fs::remove_file( &old );
		fs::rename( to , &old )?;
	}
	fs::rename( &aside , to ).with_context( || format!( "writing {}" , to.display() ) )
}

/// Has the restic the server has.
pub fn restic( link: &Link , place: &Place , wanted: &str ) -> Result<()> {
	let known = fs::read_to_string( place.restic_mark() ).unwrap_or_default();
	if place.restic().is_file() && ( wanted.is_empty() || known == wanted ) {
		return Ok( () );
	}
	ensure!( !wanted.is_empty() , "this server has no restic for this computer" );
	let packed = download( link , "restic" , wanted )?;
	let mut bytes = Vec::new();
	flate2::read::GzDecoder::new( packed.as_slice() ).read_to_end( &mut bytes ).context( "unpacking restic" )?;
	put( &bytes , &place.restic() , "version" )?;
	place.write( &place.restic_mark() , wanted.as_bytes() )?;
	place.log( "restic is up to date" );
	Ok( () )
}

/// Has the client the server has. Answers whether it is another one now.
pub fn program( link: &Link , place: &Place , own: &str , wanted: &str ) -> Result<bool> {
	if wanted.is_empty() || wanted == own {
		return Ok( false );
	}
	put( &download( link , "client" , wanted )? , &place.program() , "--version" )?;
	place.log( "updated, starting again" );
	Ok( true )
}

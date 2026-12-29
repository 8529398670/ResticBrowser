//! `server map ...`: makes and checks a reconstruction map by itself. It needs
//! no server, config or database, only the repo and its password.

use std::fs::{ self , File };
use std::io::{ BufReader , BufWriter , Write };
use std::path::{ Path , PathBuf };
use std::sync::atomic::AtomicBool;

use anyhow::{ Context , bail };

use super::map;
use super::reader::Password;
use crate::backup::archive::Scratch;
use crate::errors::Result;
use crate::manage::args::{ self , Flags , value };

const USAGE: &str = "usage: server map <command>

A reconstruction map is a copy of everything in a restic repo but the contents
of the files: the file tree, the ordered chunk hashes, and where each chunk is.
It stays sealed with the repo's password.

  create --repo <folder> --password-file <file> --out <map.tar>
      makes a map of the repo
  check --map <map.tar or folder> [--password-file <file>]
      checks every file in a map; with the password, that every folder reads
      and the place of every chunk is known

--password-file - reads the password from the input.";

pub fn run( arguments: &[ String ] ) -> Result<()> {
	let Some( ( command , rest ) ) = arguments.split_first() else { bail!( "{USAGE}" ) };
	match command.as_str() {
		"create" => create( &args::parse(
			"map create",
			rest,
			&[ value( "repo" ) , value( "password-file" ) , value( "out" ) ],
		)? ),
		"check" => check( &args::parse( "map check" , rest , &[ value( "map" ) , value( "password-file" ) ] )? ),
		"help" | "-h" | "--help" => {
			println!( "{USAGE}" );
			Ok( () )
		}
		other => bail!( "unknown command `{other}`\n\n{USAGE}" ),
	}
}

fn password( named: &str ) -> Result<Password> {
	if named != "-" {
		return Ok( Password::File( named.into() ) );
	}
	let mut line = String::new();
	std::io::stdin().read_line( &mut line )?;
	Ok( Password::Text( line.trim_end_matches( [ '\n' , '\r' ] ).to_string() ) )
}

fn folder_of( file: &Path ) -> &Path {
	file.parent().filter( |folder| !folder.as_os_str().is_empty() ).unwrap_or( Path::new( "." ) )
}

fn megabytes( bytes: u64 ) -> String {
	format!( "{:.1} MB" , bytes as f64 / 1_000_000.0 )
}

fn create( flags: &Flags ) -> Result<()> {
	let repo = Path::new( flags.required( "repo" )? );
	let password = password( flags.required( "password-file" )? )?;
	let out = PathBuf::from( flags.required( "out" )? );
	if out.exists() {
		bail!( "{} already exists" , out.display() );
	}
	let scratch = Scratch::new( folder_of( &out ) , ".map" )?;
	let whole = scratch.path().join( "map" );
	let facts = map::copy( &repo.into() , &password , None , &whole , &AtomicBool::new( false ) )?;
	// Under its own name only once it is all there.
	let part = scratch.path().join( "map.tar" );
	let mut file = BufWriter::new( File::create_new( &part )? );
	map::pack( &whole , &mut file )?;
	file.flush()?;
	file.get_ref().sync_all()?;
	fs::rename( &part , &out )?;
	println!( "wrote {}: {} snapshots, {}" , out.display() , facts.snapshots , megabytes( facts.bytes ) );
	Ok( () )
}

fn check( flags: &Flags ) -> Result<()> {
	let named = Path::new( flags.required( "map" )? );
	let scratch;
	let folder = if named.is_dir() {
		named
	} else {
		let file = File::open( named ).with_context( || format!( "opening {}" , named.display() ) )?;
		scratch = Scratch::new( folder_of( named ) , ".map" )?;
		map::unpack( BufReader::new( file ) , scratch.path() )?;
		scratch.path()
	};
	let facts = map::check_files( folder )?;
	println!( "ok: {} files, {}, {} snapshots" , facts.files , megabytes( facts.bytes ) , facts.snapshots );
	match flags.text( "password-file" ) {
		Some( named ) => {
			let done = map::check_contents( folder , &password( named )? )?;
			println!(
				"ok: {} folders read, and the places of {} chunks in {} files known",
				done.folders , done.chunks , done.files
			);
		}
		None => println!( "not checked, for want of --password-file: that every folder reads" ),
	}
	Ok( () )
}

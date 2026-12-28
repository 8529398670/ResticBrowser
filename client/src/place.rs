//! The client's own folder, and what it keeps there.

use std::fs::{ self , File };
use std::io::Write;
use std::path::{ Path , PathBuf };

use anyhow::{ Context , Result };
use serde::{ Deserialize , Serialize };

const LOG_BYTES: u64 = 1 << 20;

#[derive( Clone , Default , Serialize , Deserialize )]
#[serde( default )]
pub struct Settings {
	/// Such as `https://backups.example.com`.
	pub server: String,
	pub token: String,
	pub name: String,
	/// As the server said last, to reach it by SSH when HTTPS does not work.
	pub ssh_host: String,
	pub port: u16,
}

#[derive( Clone )]
pub struct Place {
	pub folder: PathBuf,
	pub home: PathBuf,
}

/// Which of the server's clients this one is.
pub const SYSTEM: &str = if cfg!( target_os = "macos" ) {
	if cfg!( target_arch = "aarch64" ) { "macos-arm64" } else { "macos-intel" }
} else if cfg!( windows ) {
	"windows"
} else if cfg!( target_arch = "aarch64" ) {
	"linux-arm64"
} else {
	"linux"
};

fn exe( name: &str ) -> String {
	format!( "{name}{}" , std::env::consts::EXE_SUFFIX )
}

impl Place {
	pub fn find() -> Result<Place> {
		let home = std::env::home_dir().context( "this user has no home folder" )?;
		// For tests, and for more than one server on one computer.
		if let Some( folder ) = std::env::var_os( "RESTIC_CLIENT_DIR" ) {
			return Ok( Place { folder: folder.into() , home } );
		}
		let folder = if cfg!( target_os = "macos" ) {
			home.join( "Library/Application Support/restic-client" )
		} else if cfg!( windows ) {
			std::env::var_os( "LOCALAPPDATA" ).map_or_else( || home.join( "AppData/Local" ) , PathBuf::from ).join( "restic-client" )
		} else {
			home.join( ".local/share/restic-client" )
		};
		Ok( Place { folder , home } )
	}

	pub fn make( &self ) -> Result<()> {
		fs::create_dir_all( &self.folder ).with_context( || format!( "making {}" , self.folder.display() ) )?;
		#[cfg( unix )]
		fs::set_permissions( &self.folder , std::os::unix::fs::PermissionsExt::from_mode( 0o700 ) )?;
		Ok( () )
	}

	pub fn program( &self ) -> PathBuf {
		self.folder.join( exe( "restic-client" ) )
	}

	pub fn restic( &self ) -> PathBuf {
		self.folder.join( exe( "restic" ) )
	}

	/// The SHA-256 of the download the restic here came from.
	pub fn restic_mark( &self ) -> PathBuf {
		self.folder.join( "restic.sha256" )
	}

	pub fn cache( &self ) -> PathBuf {
		self.folder.join( "cache" )
	}

	pub fn known_hosts( &self ) -> PathBuf {
		self.folder.join( "known_hosts" )
	}

	pub fn status( &self ) -> PathBuf {
		self.folder.join( "status.json" )
	}

	pub fn log_file( &self ) -> PathBuf {
		self.folder.join( "log.txt" )
	}

	pub fn settings( &self ) -> Result<Settings> {
		let text = fs::read( self.folder.join( "config.json" ) )
			.context( "this computer is not linked: use the install command of the Clients screen" )?;
		Ok( serde_json::from_slice( &text )? )
	}

	pub fn save( &self , settings: &Settings ) -> Result<()> {
		self.write( &self.folder.join( "config.json" ) , &serde_json::to_vec_pretty( settings )? )
	}

	/// Replaces a file at once, for this user's eyes only.
	pub fn write( &self , file: &Path , bytes: &[ u8 ] ) -> Result<()> {
		let aside = file.with_extension( "new" );
		let mut options = File::options();
		options.write( true ).create( true ).truncate( true );
		#[cfg( unix )]
		std::os::unix::fs::OpenOptionsExt::mode( &mut options , 0o600 );
		let mut open = options.open( &aside ).with_context( || format!( "writing {}" , aside.display() ) )?;
		open.write_all( bytes )?;
		open.sync_all()?;
		drop( open );
		fs::rename( &aside , file ).with_context( || format!( "writing {}" , file.display() ) )
	}

	/// Held by the copy that serves, so there is one. None when another has it.
	pub fn lock( &self ) -> Result<Option<File>> {
		let file = File::options().create( true ).truncate( false ).write( true ).open( self.folder.join( "lock" ) )?;
		match file.try_lock() {
			Ok( () ) => Ok( Some( file ) ),
			Err( fs::TryLockError::WouldBlock ) => Ok( None ),
			Err( fs::TryLockError::Error( err ) ) => Err( err.into() ),
		}
	}

	pub fn log( &self , text: &str ) {
		let file = self.log_file();
		if file.metadata().is_ok_and( |facts| facts.len() > LOG_BYTES ) {
			let _ = fs::rename( &file , file.with_extension( "old.txt" ) );
		}
		if let Ok( mut open ) = File::options().create( true ).append( true ).open( &file ) {
			let _ = writeln!( open , "{} {text}" , jiff::Timestamp::now() );
		}
	}
}

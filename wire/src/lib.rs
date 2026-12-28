//! What a linked computer and the server say to each other, as JSON. Both are
//! built from this, and an older client can meet a newer server for a while
//! after an update: a new field needs a default.

use serde::{ Deserialize , Serialize };

/// Carries a client's token, or its install token when it registers.
pub const TOKEN_HEADER: &str = "x-restic-client";
/// The size of a file, in the reply to a HEAD request for it.
pub const SIZE_HEADER: &str = "x-file-size";

/// Every kind of computer there is a client for.
pub const SYSTEMS: [ &str; 5 ] = [ "macos-arm64" , "macos-intel" , "windows" , "linux" , "linux-arm64" ];

/// What a client's program is called where the server keeps them.
pub fn program_file( system: &str ) -> String {
	format!( "restic-client-{system}{}" , if system == "windows" { ".exe" } else { "" } )
}

/// restic for that computer, compressed with gzip.
pub fn restic_file( system: &str ) -> String {
	format!( "restic-{system}.gz" )
}

/// Sent with the install token.
#[derive( Debug , Clone , Default , Serialize , Deserialize )]
#[serde( default )]
pub struct Register {
	pub hostname: String,
	pub system: String,
	/// The token of the copy this install takes over from.
	pub replaces: String,
}

#[derive( Debug , Clone , Default , Serialize , Deserialize )]
#[serde( default )]
pub struct Registered {
	pub token: String,
	pub name: String,
}

/// A mounted drive.
#[derive( Debug , Clone , Default , PartialEq , Serialize , Deserialize )]
#[serde( default )]
pub struct Drive {
	/// What stays the same wherever it is mounted. Empty when the system does
	/// not say, as for a network folder.
	pub id: String,
	pub name: String,
	/// Where it is mounted now.
	pub path: String,
	pub free_bytes: u64,
	pub total_bytes: u64,
}

#[derive( Debug , Clone , Copy , Default , PartialEq , Eq , Serialize , Deserialize )]
#[serde( rename_all = "lowercase" )]
pub enum Via {
	#[default]
	Https,
	Ssh,
}

/// How a task stands on its computer.
#[derive( Debug , Clone , Default , PartialEq , Serialize , Deserialize )]
#[serde( default )]
pub struct Standing {
	pub task: String,
	/// When it runs next, in seconds since 1970.
	pub next: Option<i64>,
	/// It is due, and its drive or folder is not there.
	pub missing: bool,
}

/// What a client says of itself each time it asks for work.
#[derive( Debug , Clone , Default , PartialEq , Serialize , Deserialize )]
#[serde( default )]
pub struct About {
	pub hostname: String,
	pub system: String,
	pub via: Via,
	/// The hosts in its ssh config.
	pub ssh_hosts: Vec<String>,
	/// Why the chosen host does not work.
	pub ssh_problem: String,
	pub home: String,
	pub drives: Vec<Drive>,
	pub tasks: Vec<Standing>,
}

#[derive( Debug , Clone , Default , Serialize , Deserialize )]
#[serde( default )]
pub struct Poll {
	/// The `seen` of the last answer. The server waits a while with an answer
	/// that would say nothing new.
	pub seen: u64,
	pub about: About,
}

/// A folder to back up.
#[derive( Debug , Clone , Default , PartialEq , Serialize , Deserialize )]
#[serde( default )]
pub struct Task {
	pub id: String,
	pub name: String,
	/// The drive it is on. Empty when only the path is known.
	pub drive: String,
	/// The folder below where the drive is mounted.
	pub below: String,
	/// The whole path when the task was made.
	pub path: String,
	pub excludes: Vec<String>,
	/// `HH:MM` by the computer's own clock, for a daily one.
	pub at: Option<String>,
	/// Someone asked for it now.
	pub wanted: bool,
	/// These are seconds since 1970.
	pub made_at: i64,
	pub last_start: Option<i64>,
	pub last_success: Option<i64>,
}

/// Someone looks at a folder of the computer to pick one.
#[derive( Debug , Clone , Default , PartialEq , Serialize , Deserialize )]
#[serde( default )]
pub struct Look {
	pub id: String,
	/// Empty for the drives themselves.
	pub path: String,
}

#[derive( Debug , Clone , Default , Serialize , Deserialize )]
#[serde( default )]
pub struct Orders {
	/// The server's clock, which the times of its tasks are by.
	pub now: i64,
	pub seen: u64,
	/// The host to go through, from its ssh config. Empty for HTTPS.
	pub ssh_host: String,
	/// Where the server listens on its own computer.
	pub port: u16,
	pub tasks: Vec<Task>,
	pub looks: Vec<Look>,
	/// Runs to end now.
	pub cancel: Vec<String>,
	/// The SHA-256 of the client the server has for this computer.
	pub program: String,
	pub restic: String,
}

#[derive( Debug , Clone , Default , PartialEq , Serialize , Deserialize )]
#[serde( default )]
pub struct Listing {
	/// The folders in the one looked at, by name.
	pub folders: Vec<String>,
	/// There are more than the ones listed.
	pub cut: bool,
	/// Why there is no list.
	pub problem: String,
}

#[derive( Debug , Clone , Default , Serialize , Deserialize )]
#[serde( default )]
pub struct Start {
	pub task: String,
}

/// What a backup needs to begin.
#[derive( Clone , Default , Serialize , Deserialize )]
#[serde( default )]
pub struct Started {
	pub run: String,
	/// The repo's password. A client never writes it down.
	pub password: String,
	/// The computer's name in the snapshot.
	pub host: String,
	pub tags: Vec<String>,
}

// Never shown, whatever prints it.
impl std::fmt::Debug for Started {
	fn fmt( &self , f: &mut std::fmt::Formatter ) -> std::fmt::Result {
		write!( f , "Started({})" , self.run )
	}
}

#[derive( Debug , Clone , Copy , Default , PartialEq , Eq , Serialize , Deserialize )]
#[serde( rename_all = "lowercase" )]
pub enum State {
	#[default]
	Running,
	Done,
	/// There is a snapshot, but some files could not be read.
	Partial,
	Failed,
	Cancelled,
}

impl State {
	pub fn has_ended( self ) -> bool {
		self != State::Running
	}
}

/// How a backup is going, or how it went.
#[derive( Debug , Clone , Default , PartialEq , Serialize , Deserialize )]
#[serde( default )]
pub struct Progress {
	pub state: State,
	pub files_done: u64,
	pub files_total: u64,
	pub bytes_done: u64,
	pub bytes_total: u64,
	pub files_new: u64,
	pub files_changed: u64,
	/// What the repo grew by.
	pub bytes_added: u64,
	/// The new snapshot. Empty when nothing had changed.
	pub snapshot: String,
	pub problem: String,
}

/// One file of a repo, as restic's REST protocol lists it.
#[derive( Debug , Clone , PartialEq , Serialize , Deserialize )]
pub struct RepoFile {
	pub name: String,
	pub size: u64,
}

/// The drive a path is on, and the rest of the path below it.
pub fn place<'a>( drives: &'a [ Drive ] , path: &str ) -> Option<( &'a Drive , String )> {
	let is_break = |c: char| matches!( c , '/' | '\\' );
	drives
		.iter()
		.filter_map( |drive| {
			let top = drive.path.trim_end_matches( is_break );
			let rest = path.strip_prefix( top )?;
			( rest.is_empty() || rest.starts_with( is_break ) )
				.then( || ( drive , rest.trim_matches( is_break ).to_string() , top.len() ) )
		})
		.max_by_key( |( _ , _ , length )| *length )
		.map( |( drive , below , _ )| ( drive , below ) )
}

/// `HH:MM` on a 24-hour clock, as hours and minutes.
pub fn clock( text: &str ) -> Option<( i8 , i8 )> {
	let ( hours , minutes ) = text.split_once( ':' )?;
	let two = |part: &str| ( part.len() == 2 && part.bytes().all( |b| b.is_ascii_digit() ) ).then( || part.parse().ok() )?;
	let ( hours , minutes ): ( i8 , i8 ) = ( two( hours )? , two( minutes )? );
	( hours < 24 && minutes < 60 ).then_some( ( hours , minutes ) )
}

#[cfg( test )]
mod tests {
	use super::*;

	fn drive( id: &str , path: &str ) -> Drive {
		Drive { id: id.into() , path: path.into() , ..Drive::default() }
	}

	#[test]
	fn a_path_is_on_the_drive_mounted_closest_above_it() {
		let drives = [ drive( "root" , "/" ) , drive( "usb" , "/Volumes/USB" ) , drive( "c" , "C:\\" ) ];
		let found = |path| place( &drives , path ).map( |( drive , below )| ( drive.id.as_str() , below ) );
		assert_eq!( found( "/Volumes/USB/a/b" ) , Some( ( "usb" , "a/b".into() ) ) );
		assert_eq!( found( "/Volumes/USB" ) , Some( ( "usb" , "".into() ) ) );
		assert_eq!( found( "/Volumes/USB2/a" ) , Some( ( "root" , "Volumes/USB2/a".into() ) ) );
		assert_eq!( found( "C:\\Users\\her" ) , Some( ( "c" , "Users\\her".into() ) ) );
		assert_eq!( found( "D:\\x" ) , None );
	}

	#[test]
	fn a_clock_time_is_two_digits_and_two_digits() {
		assert_eq!( clock( "03:30" ) , Some( ( 3 , 30 ) ) );
		assert_eq!( clock( "23:59" ) , Some( ( 23 , 59 ) ) );
		for wrong in [ "24:00" , "12:60" , "3:30" , "+3:30" , "0330" , "" , "03:30:00" ] {
			assert_eq!( clock( wrong ) , None , "{wrong}" );
		}
	}
}

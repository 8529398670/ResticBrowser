//! Runs `restic dump` for downloads and previews, `restic init` for a new repo,
//! `restic check` for a merged one, and `restic diff` and `restic forget` to take
//! a snapshot off the list.

use std::io::{ self , BufRead , BufReader , Read , Write };
use std::path::PathBuf;
use std::process::{ Child , ChildStdout , Command , Stdio };
use std::sync::{ Arc , Condvar , Mutex };
use std::sync::atomic::{ AtomicBool , Ordering };
use std::thread::JoinHandle;
use std::time::Duration;

use anyhow::Context;

use super::files::Files;
use super::names;
use super::reader::Password;
use crate::errors::{ Result , conflict , refuse };

/// How much of what restic complains about is kept.
const COMPLAINT: u64 = 4096;
/// How long a download waits for one of the others to end.
const PATIENCE: Duration = Duration::from_secs( 20 );
/// What restic ends with when somebody else has locked the repo.
const LOCKED: i32 = 11;

#[derive( Debug , Clone , Copy , PartialEq , Eq )]
pub enum Archive {
	Zip,
	Tar,
}

impl Archive {
	pub fn extension( self ) -> &'static str {
		match self {
			Archive::Zip => "zip",
			Archive::Tar => "tar",
		}
	}
}

/// What to take out of a repo.
pub struct Wanted<'a> {
	pub repo: &'a Files,
	pub password: &'a Password,
	pub snapshot: &'a str,
	pub path: &'a str,
	/// Set for a folder.
	pub archive: Option<Archive>,
}

pub struct Runner {
	binary: String,
	cache: PathBuf,
	running: Arc<Running>,
	most: usize,
}

impl Runner {
	pub fn new( binary: &str , cache: PathBuf , most: usize ) -> Runner {
		Runner { binary: binary.to_string() , cache , running: Arc::default() , most }
	}

	/// Starts restic and answers a reader of the bytes. Dropping the reader
	/// ends restic.
	pub fn dump( &self , wanted: &Wanted ) -> Result<Dump> {
		let seat = self.sit()?;
		let mut command = Command::new( &self.binary );
		command
			.env_clear()
			.args( [ "--quiet" , "--no-lock" , "--cache-dir" ] )
			.arg( &self.cache );
		wanted.repo.tell_restic( &mut command )?;
		if let Password::File( path ) = wanted.password {
			command.arg( "--password-file" ).arg( path );
		}
		command.arg( "dump" );
		// The PATH is only for finding restic itself.
		if let Some( path ) = std::env::var_os( "PATH" ) {
			command.env( "PATH" , path );
		}
		match wanted.archive {
			// snapshot:folder makes the archive hold the folder's own files, and
			// not every folder above it.
			Some( archive ) => {
				let mut subject = std::ffi::OsString::from( format!( "{}:" , wanted.snapshot ) );
				subject.push( names::to_os( wanted.path ) );
				command.args( [ "--archive" , archive.extension() , "--" ] ).arg( subject ).arg( "/" );
			}
			None => {
				command.arg( "--" ).arg( wanted.snapshot ).arg( names::to_os( wanted.path ) );
			}
		}
		// With no other source for it, restic reads the password from its input:
		// not in the arguments, the environment or a file, where others can look.
		let typed = match wanted.password {
			Password::Text( text ) => Some( text ),
			Password::File( _ ) => None,
		};
		let mut child = command
			.stdin( if typed.is_some() { Stdio::piped() } else { Stdio::null() } )
			.stdout( Stdio::piped() )
			.stderr( Stdio::piped() )
			.spawn()
			.with_context( || format!( "starting {}: is restic installed?" , self.binary ) )?;
		if let ( Some( text ) , Some( mut input ) ) = ( typed , child.stdin.take() ) {
			// If restic is already gone, what it said is the better answer.
			let _ = writeln!( input , "{text}" );
		}
		let output = child.stdout.take().context( "restic has no output" )?;
		let errors = child.stderr.take().context( "restic has no error output" )?;
		let complaint = std::thread::spawn( move || {
			let mut text = Vec::new();
			let mut errors = errors;
			let _ = ( &mut errors ).take( COMPLAINT ).read_to_end( &mut text );
			// The rest is read and dropped, or restic would wait for room.
			let _ = io::copy( &mut errors , &mut io::sink() );
			String::from_utf8_lossy( &text ).trim().to_string()
		});
		Ok( Dump { child , output , complaint: Some( complaint ) , ended: false , _seat: seat } )
	}

	/// Makes a new, empty repo in a folder that is not there yet.
	pub fn init( &self , folder: &Files , password: &str ) -> Result<()> {
		let mut command = Command::new( &self.binary );
		command.env_clear().args( [ "--quiet" , "--no-cache" ] );
		folder.tell_restic( &mut command )?;
		command.arg( "init" );
		if let Some( path ) = std::env::var_os( "PATH" ) {
			command.env( "PATH" , path );
		}
		let mut child = command
			.stdin( Stdio::piped() )
			.stdout( Stdio::null() )
			.stderr( Stdio::piped() )
			.spawn()
			.with_context( || format!( "starting {}: is restic installed?" , self.binary ) )?;
		if let Some( mut input ) = child.stdin.take() {
			let _ = writeln!( input , "{password}" );
		}
		let done = child.wait_with_output()?;
		if !done.status.success() {
			let complaint = String::from_utf8_lossy( &done.stderr ).trim().to_string();
			anyhow::bail!( "restic init failed ({}): {complaint}" , done.status );
		}
		Ok( () )
	}

	/// Has restic look for anything wrong with how a repo fits together. It
	/// does not read the contents of files.
	pub fn check( &self , folder: &Files , password: &Password , stop: &AtomicBool ) -> Result<()> {
		let mut command = Command::new( &self.binary );
		command.env_clear().args( [ "--quiet" , "--no-lock" ] );
		folder.tell_restic( &mut command )?;
		command.arg( "--cache-dir" ).arg( &self.cache );
		if let Password::File( path ) = password {
			command.arg( "--password-file" ).arg( path );
		}
		command.arg( "check" );
		if let Some( path ) = std::env::var_os( "PATH" ) {
			command.env( "PATH" , path );
		}
		let mut child = command
			.stdin( Stdio::piped() )
			.stdout( Stdio::null() )
			.stderr( Stdio::piped() )
			.spawn()
			.with_context( || format!( "starting {}: is restic installed?" , self.binary ) )?;
		if let ( Password::Text( text ) , Some( mut input ) ) = ( password , child.stdin.take() ) {
			let _ = writeln!( input , "{text}" );
		}
		let mut errors = child.stderr.take().context( "restic has no error output" )?;
		let complaint = std::thread::spawn( move || {
			let mut text = Vec::new();
			let _ = ( &mut errors ).take( COMPLAINT ).read_to_end( &mut text );
			let _ = io::copy( &mut errors , &mut io::sink() );
			String::from_utf8_lossy( &text ).trim().to_string()
		});
		let status = loop {
			if let Some( status ) = child.try_wait()? {
				break status;
			}
			if stop.load( Ordering::Relaxed ) {
				let _ = child.kill();
				let _ = child.wait();
				anyhow::bail!( "restic check was stopped" );
			}
			std::thread::sleep( Duration::from_millis( 200 ) );
		};
		let complaint = complaint.join().unwrap_or_default();
		if !status.success() {
			anyhow::bail!( "restic check found something wrong ({status}): {complaint}" );
		}
		Ok( () )
	}

	/// Starts a restic that reads `folder` or changes its list of snapshots.
	fn start( &self , folder: &Files , password: &Password , arguments: &[ &str ] ) -> Result<Child> {
		let mut command = Command::new( &self.binary );
		command.env_clear().arg( "--cache-dir" ).arg( &self.cache );
		folder.tell_restic( &mut command )?;
		if let Password::File( path ) = password {
			command.arg( "--password-file" ).arg( path );
		}
		command.args( arguments );
		if let Some( path ) = std::env::var_os( "PATH" ) {
			command.env( "PATH" , path );
		}
		let mut child = command
			.stdin( Stdio::piped() )
			.stdout( Stdio::piped() )
			.stderr( Stdio::piped() )
			.spawn()
			.with_context( || format!( "starting {}: is restic installed?" , self.binary ) )?;
		if let ( Some( mut input ) , Password::Text( text ) ) = ( child.stdin.take() , password ) {
			let _ = writeln!( input , "{text}" );
		}
		Ok( child )
	}

	/// Asks restic for the first thing snapshot `one` has that `other` does not,
	/// or has in another version.
	pub fn first_lost( &self , folder: &Files , password: &Password , one: &str , other: &str ) -> Result<Option<String>> {
		let mut child = self.start( folder , password , &[ "--no-lock" , "--json" , "diff" , "--" , one , other ] )?;
		let output = child.stdout.take().context( "restic has no output" )?;
		let complaint = complaint_of( &mut child )?;
		let ( mut lost , mut is_whole ) = ( None , false );
		for line in BufReader::new( output ).lines() {
			let said: serde_json::Value = serde_json::from_str( &line? ).context( "restic diff said something else" )?;
			if said[ "message_type" ] == "statistics" {
				let count = |of: &serde_json::Value| [ "files" , "dirs" , "others" ].iter().map( |kind| of[ kind ].as_u64() ).sum::<Option<u64>>();
				let gone = count( &said[ "removed" ] ).zip( said[ "changed_files" ].as_u64() ).context( "restic diff gave no totals" )?;
				if gone != ( 0 , 0 ) && lost.is_none() {
					lost = Some( String::new() );
				}
				is_whole = true;
			} else if said[ "message_type" ] == "change" && said[ "modifier" ] != "+" && lost.is_none() {
				lost = Some( said[ "path" ].as_str().unwrap_or_default().to_string() );
			}
		}
		let status = child.wait()?;
		let complaint = complaint.join().unwrap_or_default();
		if !status.success() || !is_whole {
			anyhow::bail!( "restic diff failed ({status}): {complaint}" );
		}
		Ok( lost )
	}

	/// Takes one snapshot, by its whole id, off a repo's list. Its files stay in
	/// the repo. restic locks the repo for it, and nothing breaks another's lock.
	pub fn forget( &self , folder: &Files , password: &Password , id: &str ) -> Result<()> {
		if !super::store::is_id( id ) {
			anyhow::bail!( "not the whole id of a snapshot" );
		}
		let mut child = self.start( folder , password , &[ "--quiet" , "forget" , "--" , id ] )?;
		let complaint = complaint_of( &mut child )?;
		if let Some( mut output ) = child.stdout.take() {
			let _ = io::copy( &mut output , &mut io::sink() );
		}
		let status = child.wait()?;
		let complaint = complaint.join().unwrap_or_default();
		if status.code() == Some( LOCKED ) {
			return Err( conflict( "something else is using this repo now, so nothing was removed: try again when it is done" ).into() );
		}
		if !status.success() {
			anyhow::bail!( "restic forget failed ({status}): {complaint}" );
		}
		Ok( () )
	}

	/// Waits until no download runs, or it is told to stop.
	pub fn wait_idle( &self , stop: &AtomicBool ) {
		let mut running = self.running.count.lock().unwrap_or_else( |err| err.into_inner() );
		while *running > 0 && !stop.load( Ordering::Relaxed ) {
			let waited = self.running.left.wait_timeout( running , Duration::from_secs( 1 ) );
			running = waited.unwrap_or_else( |err| err.into_inner() ).0;
		}
	}

	fn sit( &self ) -> Result<Seat> {
		let running = self.running.count.lock().unwrap_or_else( |err| err.into_inner() );
		let ( mut running , waited ) = self
			.running
			.left
			.wait_timeout_while( running , PATIENCE , |running| *running >= self.most )
			.unwrap_or_else( |err| err.into_inner() );
		if waited.timed_out() {
			return Err( refuse( 429 , "too many downloads are running: try again in a moment" )
				.retry_after( 5 )
				.into() );
		}
		*running += 1;
		Ok( Seat( self.running.clone() ) )
	}
}

/// Reads what restic complains about, so it never waits for room to say it.
fn complaint_of( child: &mut Child ) -> Result<JoinHandle<String>> {
	let mut errors = child.stderr.take().context( "restic has no error output" )?;
	Ok( std::thread::spawn( move || {
		let mut text = Vec::new();
		let _ = ( &mut errors ).take( COMPLAINT ).read_to_end( &mut text );
		let _ = io::copy( &mut errors , &mut io::sink() );
		String::from_utf8_lossy( &text ).trim().to_string()
	} ) )
}

#[derive( Default )]
struct Running {
	count: Mutex<usize>,
	/// Told each time one ends.
	left: Condvar,
}

/// One of the places for a running restic, given back when dropped.
struct Seat( Arc<Running> );

impl Drop for Seat {
	fn drop( &mut self ) {
		*self.0.count.lock().unwrap_or_else( |err| err.into_inner() ) -= 1;
		self.0.left.notify_one();
	}
}

pub struct Dump {
	child: Child,
	output: ChildStdout,
	complaint: Option<JoinHandle<String>>,
	ended: bool,
	_seat: Seat,
}

impl Dump {
	/// The end of the output is only the end of the file if restic says so.
	fn finish( &mut self ) -> io::Result<()> {
		if self.ended {
			return Ok( () );
		}
		let status = self.child.wait()?;
		self.ended = true;
		let complaint = self.complaint.take().and_then( |thread| thread.join().ok() ).unwrap_or_default();
		if status.success() {
			return Ok( () );
		}
		eprintln!( "[restic] dump failed ({status}): {complaint}" );
		Err( io::Error::other( format!( "restic dump failed ({status}): {complaint}" ) ) )
	}
}

impl Read for Dump {
	fn read( &mut self , into: &mut [ u8 ] ) -> io::Result<usize> {
		let read = self.output.read( into )?;
		if read == 0 && !into.is_empty() {
			self.finish()?;
		}
		Ok( read )
	}
}

impl Drop for Dump {
	fn drop( &mut self ) {
		if !self.ended {
			let _ = self.child.kill();
			let _ = self.child.wait();
		}
	}
}

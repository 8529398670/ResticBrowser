//! The computer's own ssh: the hosts its config names, and a tunnel through
//! one of them to where the server listens on its own computer.

use std::fs;
use std::io::Read;
use std::net::{ Ipv4Addr , TcpListener , TcpStream };
use std::path::{ Path , PathBuf };
use std::process::{ Child , Command , Stdio };
use std::sync::Mutex;
use std::time::{ Duration , Instant };

use crate::place::Place;

const PATIENCE: Duration = Duration::from_secs( 25 );
/// How deep an Include may include others: as deep as ssh goes.
const DEPTH: usize = 16;

/// The hosts `~/.ssh/config` names, without patterns, in its order.
pub fn hosts( home: &Path ) -> Vec<String> {
	let mut found = Vec::new();
	read_config( &home.join( ".ssh/config" ) , home , 0 , &mut found );
	found
}

fn read_config( file: &Path , home: &Path , depth: usize , found: &mut Vec<String> ) {
	let Ok( text ) = fs::read_to_string( file ) else { return };
	for line in text.lines() {
		let line = line.trim();
		// `Host a b`, `Host=a` and `Host = a` are all the same.
		let Some( at ) = line.find( |c: char| c.is_whitespace() || c == '=' ) else { continue };
		let ( word , rest ) = line.split_at( at );
		let rest = rest.trim_start_matches( |c: char| c.is_whitespace() || c == '=' );
		if word.eq_ignore_ascii_case( "host" ) {
			for name in words( rest ) {
				if is_host( &name ) && !found.contains( &name ) {
					found.push( name );
				}
			}
		} else if word.eq_ignore_ascii_case( "include" ) && depth < DEPTH {
			for pattern in words( rest ) {
				let pattern = match pattern.strip_prefix( "~/" ) {
					Some( below ) => home.join( below ),
					None => home.join( ".ssh" ).join( &pattern ),
				};
				for file in matching( &pattern ) {
					read_config( &file , home , depth + 1 , found );
				}
			}
		}
	}
}

/// The words of a line, up to a comment. Quotes keep spaces in one.
fn words( text: &str ) -> Vec<String> {
	let ( mut all , mut word , mut quoted ) = ( Vec::new() , String::new() , false );
	for c in text.chars() {
		match c {
			'"' => quoted = !quoted,
			'#' if !quoted && word.is_empty() => break,
			c if c.is_whitespace() && !quoted => {
				if !word.is_empty() {
					all.push( std::mem::take( &mut word ) );
				}
			}
			c => word.push( c ),
		}
	}
	if !word.is_empty() {
		all.push( word );
	}
	all
}

/// A name that can be given to ssh, and never be taken for an option.
pub fn is_host( name: &str ) -> bool {
	!name.is_empty()
		&& name.len() <= 255
		&& !name.starts_with( [ '-' , '!' ] )
		&& name.chars().all( |c| c.is_alphanumeric() || "._-@:%+".contains( c ) )
}

/// The files a pattern names, with `*` and `?` in its last part.
fn matching( pattern: &Path ) -> Vec<PathBuf> {
	let name = pattern.file_name().unwrap_or_default().to_string_lossy().into_owned();
	if !name.contains( [ '*' , '?' ] ) {
		return vec![ pattern.to_path_buf() ];
	}
	let folder = pattern.parent().unwrap_or( Path::new( "/" ) );
	let mut files: Vec<PathBuf> = fs::read_dir( folder )
		.into_iter()
		.flatten()
		.flatten()
		.filter( |entry| {
			let own = entry.file_name().to_string_lossy().into_owned();
			own.starts_with( '.' ) == name.starts_with( '.' ) && fits( name.as_bytes() , own.as_bytes() )
		})
		.map( |entry| entry.path() )
		.collect();
	files.sort();
	files
}

fn fits( pattern: &[ u8 ] , name: &[ u8 ] ) -> bool {
	match ( pattern.split_first() , name.split_first() ) {
		( None , None ) => true,
		( Some( ( b'*' , rest ) ) , _ ) => {
			fits( rest , name ) || name.split_first().is_some_and( |( _ , after )| fits( pattern , after ) )
		}
		( Some( ( b'?' , rest ) ) , Some( ( _ , after ) ) ) => fits( rest , after ),
		( Some( ( a , rest ) ) , Some( ( b , after ) ) ) => a == b && fits( rest , after ),
		_ => false,
	}
}

/// Makes a command that opens no window of its own on Windows.
pub fn quiet( program: impl AsRef<std::ffi::OsStr> ) -> Command {
	#[allow( unused_mut )]
	let mut command = Command::new( program );
	#[cfg( windows )]
	std::os::windows::process::CommandExt::creation_flags( &mut command , 0x0800_0000 );
	command
}

/// A running ssh that carries one port. Dropping it ends it.
pub struct Tunnel {
	pub host: String,
	/// On this computer.
	pub port: u16,
	child: Mutex<Child>,
}

impl Tunnel {
	pub fn open( host: &str , port: u16 , place: &Place ) -> Result<Tunnel , String> {
		if !is_host( host ) {
			return Err( format!( "{host} is not a host for ssh" ) );
		}
		let local = TcpListener::bind( ( Ipv4Addr::LOCALHOST , 0 ) )
			.and_then( |listener| listener.local_addr() )
			.map_err( |err| err.to_string() )?
			.port();
		let mut child = quiet( "ssh" )
			.args( [ "-N" , "-T" , "-a" , "-x" ] )
			.args( [ "-L" , &format!( "127.0.0.1:{local}:127.0.0.1:{port}" ) ] )
			.args( options( place ) )
			.args( [ "--" , host ] )
			.stdin( Stdio::null() )
			.stdout( Stdio::null() )
			.stderr( Stdio::piped() )
			.spawn()
			.map_err( |err| format!( "ssh did not start: {err}" ) )?;
		let errors = child.stderr.take();
		let said = std::thread::spawn( move || {
			let mut text = Vec::new();
			if let Some( mut errors ) = errors {
				let _ = ( &mut errors ).take( 4096 ).read_to_end( &mut text );
				let _ = std::io::copy( &mut errors , &mut std::io::sink() );
			}
			String::from_utf8_lossy( &text ).trim().to_string()
		});
		let tunnel = Tunnel { host: host.to_string() , port: local , child: Mutex::new( child ) };
		let started = Instant::now();
		// ssh only opens the port once it is let in.
		while TcpStream::connect( ( Ipv4Addr::LOCALHOST , local ) ).is_err() {
			if !tunnel.is_up() {
				let said = said.join().unwrap_or_default();
				return Err( format!( "ssh {host} did not connect: {}" , last_line( &said ) ) );
			}
			if started.elapsed() > PATIENCE {
				return Err( format!( "ssh {host} took too long" ) );
			}
			std::thread::sleep( Duration::from_millis( 100 ) );
		}
		// Only a server like this has it. The token is not sent before that.
		let known = format!( "http://127.0.0.1:{local}/api/client/install.sh" );
		let agent: ureq::Agent = ureq::Agent::config_builder().timeout_global( Some( PATIENCE ) ).build().into();
		let answer = agent.get( &known ).call().and_then( |mut answer| answer.body_mut().read_to_string() );
		match answer {
			Ok( text ) if text.contains( "restic-client" ) => Ok( tunnel ),
			_ => Err( format!( "ssh {host} works, but this server does not run on it (port {port})" ) ),
		}
	}

	pub fn is_up( &self ) -> bool {
		let mut child = self.child.lock().unwrap_or_else( |err| err.into_inner() );
		matches!( child.try_wait() , Ok( None ) )
	}
}

impl Drop for Tunnel {
	fn drop( &mut self ) {
		let mut child = self.child.lock().unwrap_or_else( |err| err.into_inner() );
		let _ = child.kill();
		let _ = child.wait();
	}
}

fn last_line( text: &str ) -> &str {
	text.lines().rfind( |line| !line.trim().is_empty() ).unwrap_or( "it said nothing" )
}

fn options( place: &Place ) -> Vec<String> {
	// A file of its own: many configs turn the check of a host's key off. The
	// first key seen is kept, and another one later is refused.
	let known = place.known_hosts().display().to_string().replace( '\\' , "/" );
	[
		"BatchMode=yes",
		"ExitOnForwardFailure=yes",
		"ConnectTimeout=15",
		"ServerAliveInterval=15",
		"ServerAliveCountMax=3",
		"StrictHostKeyChecking=accept-new",
		&format!( "UserKnownHostsFile=\"{known}\"" ),
		"ControlMaster=no",
		"ControlPath=none",
		"PermitLocalCommand=no",
		"RemoteCommand=none",
		"RequestTTY=no",
	]
	.iter()
	.flat_map( |option| [ "-o".to_string() , option.to_string() ] )
	.collect()
}

#[cfg( test )]
mod tests {
	use super::*;

	#[test]
	fn hosts_are_read_with_what_is_included_and_without_patterns() {
		let home = tempfile::tempdir().unwrap();
		let ssh = home.path().join( ".ssh" );
		fs::create_dir_all( ssh.join( "more" ) ).unwrap();
		fs::write(
			ssh.join( "config" ),
			"Include more/*.conf ~/other\nHost desk  lab # home\n  HostName 10.0.0.2\nhost=equals\nHost * !no web-*\n\
			 Host -oProxyCommand=x \"a;b\" desk\nMatch host x\nInclude config\n",
		)
		.unwrap();
		fs::write( ssh.join( "more/one.conf" ) , "HOST one\n" ).unwrap();
		fs::write( ssh.join( "more/two.txt" ) , "Host two\n" ).unwrap();
		fs::write( home.path().join( "other" ) , "Host other\n" ).unwrap();
		assert_eq!( hosts( home.path() ) , [ "one" , "other" , "desk" , "lab" , "equals" ] );
		assert!( hosts( Path::new( "/nowhere" ) ).is_empty() );
	}
}

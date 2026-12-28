//! Runs the client whenever this user is signed in: launchd on a Mac, systemd
//! on Linux, the Run key of the registry on Windows. None of them needs an
//! administrator.

use std::process::Command;
use std::time::{ Duration , Instant };

use anyhow::{ Result , bail };

use crate::place::Place;

/// How long the running copy gets to end.
const PATIENCE: Duration = Duration::from_secs( 15 );

/// Waits until no copy serves.
fn wait_until_gone( place: &Place ) -> bool {
	let started = Instant::now();
	while started.elapsed() < PATIENCE {
		if matches!( place.lock() , Ok( Some( _ ) ) ) {
			return true;
		}
		std::thread::sleep( Duration::from_millis( 200 ) );
	}
	false
}

/// Whether a command worked. What it says is not shown.
fn worked( command: &mut Command ) -> bool {
	command.output().is_ok_and( |done| done.status.success() )
}

#[cfg( unix )]
fn write( file: &std::path::Path , text: &str ) -> Result<()> {
	if let Some( folder ) = file.parent() {
		std::fs::create_dir_all( folder )?;
	}
	Ok( std::fs::write( file , text )? )
}

/// Starts the updated program in place of this one.
#[cfg( unix )]
pub fn again( place: &Place ) -> Result<()> {
	use std::os::unix::process::CommandExt;

	// The lock file closes with this program, and the next one takes it.
	Err( Command::new( place.program() ).arg( "serve" ).exec().into() )
}

#[cfg( windows )]
pub fn again( place: &Place ) -> Result<()> {
	start( place )
}

/// Starts serving in the background.
#[cfg( unix )]
pub fn start( place: &Place ) -> Result<()> {
	enable( place )
}

#[cfg( target_os = "macos" )]
mod system {
	use super::*;

	const LABEL: &str = "org.restic-browser.client";

	fn agent( place: &Place ) -> std::path::PathBuf {
		place.home.join( format!( "Library/LaunchAgents/{LABEL}.plist" ) )
	}

	fn domain() -> String {
		// SAFETY: the call takes nothing and cannot fail.
		format!( "gui/{}" , unsafe { libc::getuid() } )
	}

	pub fn enable( place: &Place ) -> Result<()> {
		let escape = |text: String| text.replace( '&' , "&amp;" ).replace( '<' , "&lt;" ).replace( '>' , "&gt;" );
		let program = escape( place.program().display().to_string() );
		let text = format!( r#"<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>{LABEL}</string>
	<key>ProgramArguments</key><array><string>{program}</string><string>serve</string></array>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><true/>
	<key>ThrottleInterval</key><integer>30</integer>
	<key>ProcessType</key><string>Background</string>
	<key>LowPriorityIO</key><true/>
</dict>
</plist>
"# );
		let file = agent( place );
		write( &file , &text )?;
		if !worked( Command::new( "/bin/launchctl" ).args( [ "bootstrap" , &domain() ] ).arg( &file ) ) {
			bail!( "launchd did not start it. It starts the next time you sign in on this Mac's own screen." );
		}
		Ok( () )
	}

	pub fn disable( place: &Place ) {
		let _ = worked( Command::new( "/bin/launchctl" ).args( [ "bootout" , &format!( "{}/{LABEL}" , domain() ) ] ) );
		let _ = std::fs::remove_file( agent( place ) );
		wait_until_gone( place );
	}
}

#[cfg( all( unix , not( target_os = "macos" ) ) )]
mod system {
	use super::*;

	const UNIT: &str = "restic-client.service";

	fn unit( place: &Place ) -> std::path::PathBuf {
		place.home.join( ".config/systemd/user" ).join( UNIT )
	}

	fn systemctl( arguments: &[ &str ] ) -> bool {
		worked( Command::new( "systemctl" ).arg( "--user" ).args( arguments ) )
	}

	pub fn enable( place: &Place ) -> Result<()> {
		// systemd reads % and \ in a path as its own.
		let program = place.program().display().to_string().replace( '\\' , "\\\\" ).replace( '%' , "%%" );
		let text = format!( "\
[Unit]
Description=Backs up folders to a Restic Browser server

[Service]
ExecStart=\"{program}\" serve
Restart=always
RestartSec=30
Nice=10

[Install]
WantedBy=default.target
" );
		write( &unit( place ) , &text )?;
		if !( systemctl( &[ "daemon-reload" ] ) && systemctl( &[ "enable" , "--now" , UNIT ] ) ) {
			bail!( "systemd did not start it. Have this run when the computer starts: \"{program}\" serve" );
		}
		// Without it, it only runs while this user is signed in.
		if !worked( Command::new( "loginctl" ).arg( "enable-linger" ) ) {
			println!( "It runs while you are signed in. For always: sudo loginctl enable-linger \"$USER\"" );
		}
		Ok( () )
	}

	pub fn disable( place: &Place ) {
		systemctl( &[ "disable" , "--now" , UNIT ] );
		let _ = std::fs::remove_file( unit( place ) );
		systemctl( &[ "daemon-reload" ] );
		wait_until_gone( place );
	}
}

#[cfg( windows )]
mod system {
	use super::*;
	use crate::ssh::quiet;

	const KEY: &str = r"HKCU\Software\Microsoft\Windows\CurrentVersion\Run";
	const NAME: &str = "ResticClient";

	pub fn enable( place: &Place ) -> Result<()> {
		let command = format!( "\"{}\" start" , place.program().display() );
		if !worked( quiet( "reg" ).args( [ "add" , KEY , "/v" , NAME , "/t" , "REG_SZ" , "/d" , &command , "/f" ] ) ) {
			bail!( "it could not be set to start when you sign in" );
		}
		start( place )
	}

	/// Serves without a window: a program of the terminal would have one.
	pub fn start( place: &Place ) -> Result<()> {
		use std::process::Stdio;

		quiet( place.program() ).arg( "serve" ).stdin( Stdio::null() ).stdout( Stdio::null() ).stderr( Stdio::null() ).spawn()?;
		Ok( () )
	}

	pub fn disable( place: &Place ) {
		let _ = worked( quiet( "reg" ).args( [ "delete" , KEY , "/v" , NAME , "/f" ] ) );
		// Every copy but this one.
		let own = format!( "PID ne {}" , std::process::id() );
		let _ = worked( quiet( "taskkill" ).args( [ "/F" , "/T" , "/IM" , "restic-client.exe" , "/FI" , &own ] ) );
		wait_until_gone( place );
	}
}

pub use system::*;

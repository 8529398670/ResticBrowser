//! The commands someone types: linking this computer, and looking after it.

use std::fs;

use anyhow::{ Context , Result , bail };
use wire::{ About , Orders , Poll , Register , Registered , Via };

use crate::link::{ Link , check_server };
use crate::place::{ Place , SYSTEM , Settings };
use crate::serve::Status;
use crate::{ autostart , ssh , update };

pub fn hostname() -> String {
	#[cfg( unix )]
	{
		let mut name = [ 0u8; 256 ];
		// SAFETY: the buffer is as long as said, and one byte more stays 0.
		if unsafe { libc::gethostname( name.as_mut_ptr().cast() , name.len() - 1 ) } == 0 {
			let end = name.iter().position( |byte| *byte == 0 ).unwrap_or( 0 );
			return String::from_utf8_lossy( &name[ ..end ] ).into_owned();
		}
		String::new()
	}
	#[cfg( not( unix ) )]
	std::env::var( "COMPUTERNAME" ).unwrap_or_default()
}

pub fn install( place: &Place , server: &str , token: &str ) -> Result<()> {
	let server = check_server( server )?;
	place.make()?;
	// Linked to this server before: its backups go on under the new token.
	let before = place.settings().unwrap_or_default();
	let mut settings = Settings { server: server.clone() , token: token.to_string() , ..Settings::default() };
	let replaces = if before.server == server { before.token } else { String::new() };
	let register = Register { hostname: hostname() , system: SYSTEM.into() , replaces };
	let linked: Registered = Link::new( &settings ).ask( "/api/client/register" , &register )?;
	settings.token = linked.token;
	settings.name = linked.name;
	place.save( &settings )?;

	autostart::disable( place );
	let own = std::env::current_exe()?;
	if own.canonicalize().ok() != place.program().canonicalize().ok() {
		update::put( &fs::read( &own )? , &place.program() , "--version" )?;
	}
	println!( "Downloading restic..." );
	let link = Link::new( &settings );
	let about = About { hostname: hostname() , system: SYSTEM.into() , ..About::default() };
	let orders: Orders = link.ask( "/api/client/poll" , &Poll { seen: 0 , about } )?;
	update::restic( &link , place , &orders.restic )?;
	autostart::enable( place )?;
	println!( "\nThis computer is linked to {server} as \"{}\".", settings.name );
	println!( "Next, pick what to back up on its Clients screen." );
	println!( "The program is in {}" , place.folder.display() );
	Ok( () )
}

pub fn uninstall( place: &Place ) -> Result<()> {
	autostart::disable( place );
	if let Ok( settings ) = place.settings() {
		match Link::new( &settings ).post( "/api/client/leave" , &serde_json::json!( {} ) ) {
			Ok( _ ) => println!( "Unlinked from {}." , settings.server ),
			Err( err ) if err.status() == Some( 401 ) => {}
			Err( err ) => println!( "The server was not told: {err}. Unlink this computer on its Clients screen." ),
		}
	}
	// Only what this program put there.
	let own = [ "config.json" , "config.new" , "status.json" , "status.new" , "lock" , "log.txt" , "log.old.txt" , "known_hosts" , "restic.sha256" , "restic.new" ];
	let programs = [ place.restic() , place.program() , place.program().with_extension( "old.exe" ) , place.restic().with_extension( "old.exe" ) ];
	for file in own.iter().map( |name| place.folder.join( name ) ).chain( programs ) {
		let _ = fs::remove_file( file );
	}
	let _ = fs::remove_dir_all( place.cache() );
	match fs::remove_dir( &place.folder ) {
		Ok( () ) => println!( "Removed. The backups on the server stay." ),
		// Windows does not remove a program while it runs.
		Err( _ ) => println!( "Removed, but for {}. The backups on the server stay." , place.folder.display() ),
	}
	Ok( () )
}

fn known( place: &Place ) -> Result<Status> {
	let text = fs::read( place.status() ).context( "restic-client has not run yet" )?;
	Ok( serde_json::from_slice( &text )? )
}

fn time( at: Option<i64> ) -> String {
	let at = at.and_then( |at| jiff::Timestamp::from_second( at ).ok() );
	at.map_or_else( || "never".into() , |at| at.to_zoned_datetime( jiff::tz::TimeZone::system() ).strftime( "%Y-%m-%d %H:%M" ).to_string() )
}

pub fn status( place: &Place ) -> Result<()> {
	let settings = place.settings()?;
	println!( "Linked to {} as \"{}\"." , settings.server , settings.name );
	if place.lock()?.is_some() {
		println!( "It is not running. Its log: {}" , place.log_file().display() );
	}
	let status = known( place )?;
	match ( status.problem.as_str() , status.via ) {
		( "" , Via::Ssh ) => println!( "Reaches the server over SSH, through {}." , settings.ssh_host ),
		( "" , Via::Https ) => println!( "Reaches the server over HTTPS." ),
		( problem , _ ) => println!( "{problem}" ),
	}
	if !status.ssh_problem.is_empty() {
		println!( "{}" , status.ssh_problem );
	}
	if !status.running.is_empty() {
		println!( "Backing up {} now." , status.running );
	}
	for task in &status.tasks {
		let standing = status.standing.iter().find( |standing| standing.task == task.id );
		let next = match standing {
			Some( standing ) if standing.missing => "waits for its drive".to_string(),
			Some( standing ) if standing.next.is_some() => format!( "next {}" , time( standing.next ) ),
			_ => "runs when asked".to_string(),
		};
		println!( "  {}  {}  last backup {}, {next}" , task.name , task.path , time( task.last_success ) );
	}
	Ok( () )
}

pub fn run_now( place: &Place , name: &str ) -> Result<()> {
	let status = known( place )?;
	let Some( task ) = status.tasks.iter().find( |task| task.name == name || task.id == name ) else {
		let names: Vec<&str> = status.tasks.iter().map( |task| task.name.as_str() ).collect();
		bail!( "there is no backup {name} here. There are: {}" , names.join( ", " ) );
	};
	Link::new( &place.settings()? ).post( &format!( "/api/client/tasks/{}/run" , task.id ) , &serde_json::json!( {} ) )?;
	println!( "{} starts in a moment. \"restic-client status\" shows how it goes." , task.name );
	Ok( () )
}

pub fn choose_ssh( place: &Place , host: &str ) -> Result<()> {
	let hosts = ssh::hosts( &place.home );
	if !host.is_empty() && !hosts.iter().any( |known| known == host ) {
		bail!( "~/.ssh/config has no host {host}. It has: {}" , hosts.join( ", " ) );
	}
	Link::new( &place.settings()? ).post( "/api/client/ssh" , &serde_json::json!( { "host": host } ) )?;
	println!( "{}" , if host.is_empty() { "It goes over HTTPS from now on.".into() } else { format!( "It tries SSH through {host} now." ) } );
	Ok( () )
}

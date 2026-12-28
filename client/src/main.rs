//! The program on a linked computer. It backs folders up to a Restic Browser
//! server: the official restic cuts and encrypts here, and this carries the
//! pieces there, over SSH or HTTPS.

mod autostart;
mod backup;
mod drives;
mod install;
mod link;
mod place;
mod proxy;
mod schedule;
mod serve;
mod ssh;
mod update;

use anyhow::{ Result , bail };

use place::Place;

const USAGE: &str = "\
restic-client: backs up folders of this computer to a Restic Browser server.

  restic-client status          what it does, and how the last backups went
  restic-client run <backup>    run a backup now
  restic-client ssh <host>      reach the server through a host of ~/.ssh/config
  restic-client ssh off         reach it over HTTPS
  restic-client uninstall       unlink this computer and remove the program

What is backed up, where to and when is set on the server's Clients screen.";

fn main() {
	// ring builds for every system without its SDK, which the newer default
	// does not.
	#[expect( deprecated )]
	let provider = rustls::crypto::ring::default_provider();
	let _ = provider.install_default();
	if let Err( err ) = run() {
		eprintln!( "{err:#}" );
		std::process::exit( 1 );
	}
}

fn run() -> Result<()> {
	let arguments: Vec<String> = std::env::args().skip( 1 ).collect();
	let arguments: Vec<&str> = arguments.iter().map( String::as_str ).collect();
	let place = Place::find()?;
	match arguments[ .. ] {
		[ "install" , server , token ] => install::install( &place , server , token ),
		[ "uninstall" ] => install::uninstall( &place ),
		[ "status" ] => install::status( &place ),
		[ "run" , task ] => install::run_now( &place , task ),
		[ "ssh" , host ] => install::choose_ssh( &place , if host == "off" { "" } else { host } ),
		[ "serve" ] => serve::serve( place ),
		[ "start" ] => autostart::start( &place ),
		[ "--version" ] => {
			println!( "restic-client {}" , env!( "CARGO_PKG_VERSION" ) );
			Ok( () )
		}
		[] | [ "help" | "--help" | "-h" ] => {
			println!( "{USAGE}" );
			Ok( () )
		}
		_ => bail!( "{USAGE}" ),
	}
}

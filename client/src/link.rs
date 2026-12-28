//! Talking to the server: over the SSH tunnel while there is one, else HTTPS.
//! Both lead to the same routes.

use std::io::Read;
use std::sync::{ Arc , Mutex };
use std::time::Duration;

use serde::Serialize;
use serde::de::DeserializeOwned;
use ureq::Agent;
use ureq::http::Response;
use wire::Via;

use crate::place::{ Place , Settings };
use crate::ssh::Tunnel;

/// The server holds an answer back for up to 25 seconds.
const PATIENCE: Duration = Duration::from_secs( 70 );
/// A large file on a slow line.
const TRANSFER: Duration = Duration::from_secs( 60 * 60 );
/// The largest file of a repo is 144 MiB, and so is no program.
const MOST_BYTES: u64 = 200 << 20;

/// Why a request came to nothing.
#[derive( Debug , thiserror::Error )]
pub enum Fault {
	/// The server said no.
	#[error( "{1}" )]
	Refused( u16 , String ),
	#[error( "the server cannot be reached: {0}" )]
	Away( String ),
}

impl Fault {
	pub fn status( &self ) -> Option<u16> {
		match self {
			Fault::Refused( status , _ ) => Some( *status ),
			Fault::Away( _ ) => None,
		}
	}
}

impl From<ureq::Error> for Fault {
	fn from( err: ureq::Error ) -> Fault {
		Fault::Away( err.to_string() )
	}
}

type Answer = Result<Response<ureq::Body> , Fault>;

pub struct Link {
	server: String,
	token: String,
	agent: Agent,
	pub tunnel: Mutex<Option<Arc<Tunnel>>>,
}

/// An address the token may be sent to: HTTPS, or this very computer.
pub fn check_server( server: &str ) -> anyhow::Result<String> {
	let server = server.trim().trim_end_matches( '/' );
	let uri: ureq::http::Uri = server.parse()?;
	let host = uri.host().unwrap_or_default();
	let is_local = matches!( host , "localhost" | "127.0.0.1" | "[::1]" );
	let is_plain = uri.path().trim_end_matches( '/' ).is_empty() && uri.query().is_none();
	match uri.scheme_str() {
		Some( "https" ) if is_plain && !host.is_empty() => Ok( server.to_string() ),
		Some( "http" ) if is_plain && is_local => Ok( server.to_string() ),
		Some( "http" ) => anyhow::bail!( "{server} is not HTTPS: anyone on the way could read this computer's token" ),
		_ => anyhow::bail!( "{server} is not the address of a server" ),
	}
}

impl Link {
	pub fn new( settings: &Settings ) -> Link {
		let config = Agent::config_builder()
			.http_status_as_error( false )
			.max_redirects( 0 )
			.max_redirects_will_error( false )
			.user_agent( "restic-client" )
			.timeout_connect( Some( Duration::from_secs( 20 ) ) )
			.timeout_per_read( Some( PATIENCE ) )
			.timeout_per_write( Some( PATIENCE ) )
			.timeout_global( Some( TRANSFER ) )
			.build();
		Link {
			server: settings.server.clone(),
			token: settings.token.clone(),
			agent: config.into(),
			tunnel: Mutex::default(),
		}
	}

	fn open_tunnel( &self ) -> Option<Arc<Tunnel>> {
		self.tunnel.lock().unwrap_or_else( |err| err.into_inner() ).clone().filter( |tunnel| tunnel.is_up() )
	}

	pub fn close_tunnel( &self ) {
		*self.tunnel.lock().unwrap_or_else( |err| err.into_inner() ) = None;
	}

	pub fn via( &self ) -> Via {
		if self.open_tunnel().is_some() { Via::Ssh } else { Via::Https }
	}

	fn address( &self , path: &str ) -> String {
		match self.open_tunnel() {
			Some( tunnel ) => format!( "http://127.0.0.1:{}{path}" , tunnel.port ),
			None => format!( "{}{path}" , self.server ),
		}
	}

	pub fn get( &self , path: &str ) -> Answer {
		checked( self.agent.get( self.address( path ) ).header( wire::TOKEN_HEADER , &self.token ).call()? )
	}

	pub fn head( &self , path: &str ) -> Answer {
		checked( self.agent.head( self.address( path ) ).header( wire::TOKEN_HEADER , &self.token ).call()? )
	}

	pub fn post_bytes( &self , path: &str , kind: &str , bytes: &[ u8 ] ) -> Answer {
		let request = self.agent.post( self.address( path ) ).header( wire::TOKEN_HEADER , &self.token );
		checked( request.content_type( kind ).send( bytes )? )
	}

	/// Sends a message and answers what came back, whole.
	pub fn post( &self , path: &str , message: &impl Serialize ) -> Result<Vec<u8> , Fault> {
		let text = serde_json::to_vec( message ).map_err( |err| Fault::Away( err.to_string() ) )?;
		read( self.post_bytes( path , "application/json" , &text )? )
	}

	pub fn ask<T: DeserializeOwned>( &self , path: &str , message: &impl Serialize ) -> Result<T , Fault> {
		serde_json::from_slice( &self.post( path , message )? )
			.map_err( |err| Fault::Away( format!( "its answer makes no sense: {err}" ) ) )
	}
}

/// The whole body of an answer.
pub fn read( answer: Response<ureq::Body> ) -> Result<Vec<u8> , Fault> {
	Ok( answer.into_body().into_with_config().limit( MOST_BYTES ).read_to_vec()? )
}

fn checked( answer: Response<ureq::Body> ) -> Answer {
	let status = answer.status().as_u16();
	if answer.status().is_success() {
		return Ok( answer );
	}
	let mut text = Vec::new();
	let _ = answer.into_body().into_reader().take( 64 << 10 ).read_to_end( &mut text );
	let said = serde_json::from_slice::<serde_json::Value>( &text ).ok();
	let said = said.and_then( |said| said[ "error" ].as_str().map( str::to_string ) );
	// A proxy in between has pages of its own for a server that is not there.
	match said {
		Some( said ) => Err( Fault::Refused( status , said ) ),
		None => Err( Fault::Away( format!( "it answered {status}" ) ) ),
	}
}

/// Keeps the tunnel as the server wants it. Answers why it does not work.
pub fn keep_tunnel( link: &Link , place: &Place , host: &str , port: u16 ) -> Result<() , String> {
	let known = link.tunnel.lock().unwrap_or_else( |err| err.into_inner() ).clone();
	if known.as_ref().is_some_and( |tunnel| tunnel.host == host && tunnel.is_up() ) {
		return Ok( () );
	}
	let put = |tunnel| *link.tunnel.lock().unwrap_or_else( |err| err.into_inner() ) = tunnel;
	put( None );
	if host.is_empty() || port == 0 {
		return Ok( () );
	}
	let tunnel = Tunnel::open( host , port , place )?;
	put( Some( Arc::new( tunnel ) ) );
	Ok( () )
}

#[cfg( test )]
mod tests {
	use super::check_server;

	#[test]
	fn a_token_only_goes_where_nobody_can_read_it() {
		for good in [ "https://a.example" , "https://a.example:8443/" , "http://localhost:3000" , "http://127.0.0.1:1" ] {
			assert_eq!( check_server( good ).unwrap() , good.trim_end_matches( '/' ) );
		}
		for bad in [ "http://a.example" , "http://localhost.evil.example" , "https://a.example/x" , "ftp://a" , "a.example" , "" ] {
			assert!( check_server( bad ).is_err() , "{bad}" );
		}
	}
}

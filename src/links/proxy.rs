//! What restic takes for the repo of a linked server: a server on this
//! computer only, that speaks restic's REST protocol and carries each file from
//! the real one. It only reads.

use std::net::{ Ipv4Addr , SocketAddr };
use std::sync::Weak;

use axum::body::Body;
use axum::extract::{ Request , State };
use axum::http::{ HeaderMap , StatusCode , header };
use axum::response::{ IntoResponse , Response };
use tokio::task::JoinHandle;

use super::messages::PEER_HEADER;
use super::{ Links , lock , size_of };
use crate::encryption;
use crate::errors::Result;
use crate::remotes::RUNTIME;
use crate::restic::settings;
use crate::restic::store::Kind;

const LIST_TYPE: &str = "application/vnd.x.restic.rest.v2";
const USER: &str = "restic";

pub struct Proxy {
	pub port: u16,
	password: String,
	serving: JoinHandle<()>,
}

#[derive( Clone )]
struct Inside {
	links: Weak<Links>,
	/// The `Authorization` restic sends: others on this computer do not know it.
	key: String,
}

impl Drop for Proxy {
	fn drop( &mut self ) {
		self.serving.abort();
	}
}

impl Proxy {
	pub fn start( links: Weak<Links> ) -> Result<Proxy> {
		let password = encryption::random_token::<24>();
		let key = format!( "Basic {}" , encryption::base64( format!( "{USER}:{password}" ).as_bytes() ) );
		RUNTIME.block_on( async {
			let listener = tokio::net::TcpListener::bind( SocketAddr::from( ( Ipv4Addr::LOCALHOST , 0 ) ) ).await?;
			let port = listener.local_addr()?.port();
			let answers = axum::Router::new().fallback( answer ).with_state( Inside { links , key } );
			let serving = tokio::spawn( async move {
				let _ = axum::serve( listener , answers ).await;
			});
			Ok( Proxy { port , password , serving } )
		})
	}

	/// What restic needs in its environment to be let in.
	pub fn environment( &self ) -> [ ( &'static str , &str ); 2 ] {
		[ ( "RESTIC_REST_USERNAME" , USER ) , ( "RESTIC_REST_PASSWORD" , &self.password ) ]
	}
}

/// What of which server restic wants.
#[derive( Debug , PartialEq )]
struct Wish {
	server: String,
	path: String,
	is_list: bool,
}

fn wish( path: &str ) -> Option<Wish> {
	let parts: Vec<&str> = path.trim_start_matches( '/' ).split( '/' ).collect();
	let ( server , repo , kind , name ) = match parts[ .. ] {
		[ server , repo , "config" ] => ( server , repo , "config" , "config" ),
		[ server , repo , kind , name ] => ( server , repo , kind , name ),
		_ => return None,
	};
	let is_name = name.bytes().all( |b| b.is_ascii_alphanumeric() );
	if !settings::valid_name( repo ) || !is_name || Kind::parse( kind ).is_none() {
		return None;
	}
	let mut path = format!( "/api/peer/repos/{repo}/files/{kind}" );
	if !name.is_empty() {
		path = format!( "{path}/{name}" );
	}
	Some( Wish { server: server.to_string() , path , is_list: name.is_empty() } )
}

/// `bytes=5-9` as the query for an offset and a length.
fn range( headers: &HeaderMap ) -> Option<String> {
	let ( from , to ) = headers.get( header::RANGE )?.to_str().ok()?.trim().strip_prefix( "bytes=" )?.split_once( '-' )?;
	let from: u64 = from.parse().ok()?;
	if to.is_empty() {
		return Some( format!( "?offset={from}" ) );
	}
	let length = to.parse::<u64>().ok()?.checked_sub( from )?.checked_add( 1 )?;
	Some( format!( "?offset={from}&length={length}" ) )
}

async fn answer( State( inside ): State<Inside> , request: Request ) -> Response {
	let sent = request.headers().get( header::AUTHORIZATION ).and_then( |sent| sent.to_str().ok() ).unwrap_or_default();
	if !encryption::same( sent , &inside.key ) {
		return StatusCode::UNAUTHORIZED.into_response();
	}
	let is_head = request.method() == "HEAD";
	if !is_head && request.method() != "GET" {
		return StatusCode::FORBIDDEN.into_response();
	}
	let Some( wish ) = wish( request.uri().path() ) else { return StatusCode::NOT_FOUND.into_response() };
	let Some( links ) = inside.links.upgrade() else { return StatusCode::SERVICE_UNAVAILABLE.into_response() };
	let known = lock( &links.known ).get( &wish.server ).and_then( |known| known.way.clone() );
	let server = wish.server.clone();
	let way = match known {
		Some( way ) => way,
		None => match tokio::task::spawn_blocking( { let links = links.clone(); move || links.way( &server ) } ).await {
			Ok( Ok( way ) ) => way,
			_ => return StatusCode::BAD_GATEWAY.into_response(),
		},
	};
	let part = range( request.headers() );
	let url = format!( "{}{}{}" , way.base , wish.path , part.as_deref().unwrap_or_default() );
	let ask = if is_head { way.client.head( url ) } else { way.client.get( url ) };
	let answer = match ask.header( PEER_HEADER , &way.token ).send().await {
		Ok( answer ) => answer,
		Err( _ ) => {
			links.lose( &wish.server , &way );
			return StatusCode::BAD_GATEWAY.into_response();
		}
	};
	if !answer.status().is_success() {
		return StatusCode::from_u16( answer.status().as_u16() ).unwrap_or( StatusCode::BAD_GATEWAY ).into_response();
	}
	let mut response = Response::builder().status( if part.is_some() { 206 } else { 200 } );
	response = response.header( header::CONTENT_TYPE , if wish.is_list { LIST_TYPE } else { "application/octet-stream" } );
	if let Some( size ) = size_of( &answer ) {
		response = response.header( header::CONTENT_LENGTH , size );
	}
	let body = if is_head { Body::empty() } else { Body::from_stream( answer.bytes_stream() ) };
	response.body( body ).unwrap_or_else( |_| StatusCode::BAD_GATEWAY.into_response() )
}

#[cfg( test )]
mod tests {
	use super::*;

	#[test]
	fn restic_gets_only_the_files_of_a_repo() {
		let of = |path: &str| wish( path ).map( |wish| ( wish.path , wish.is_list ) );
		assert_eq!( of( "/s1/photos/config" ).unwrap().0 , "/api/peer/repos/photos/files/config/config" );
		assert_eq!( of( "/s1/photos/data/" ).unwrap() , ( "/api/peer/repos/photos/files/data".into() , true ) );
		assert_eq!( of( "/s1/photos/data/ab12" ).unwrap().0 , "/api/peer/repos/photos/files/data/ab12" );
		for path in [ "/" , "/s1/photos/" , "/s1/../config" , "/s1/photos/other/ab" , "/s1/photos/data/../x" , "/s1/photos/data/a%2f" ] {
			assert_eq!( of( path ) , None , "{path}" );
		}
	}

	#[test]
	fn a_range_becomes_an_offset_and_a_length() {
		let of = |text: &str| range( &HeaderMap::from_iter( [ ( header::RANGE , text.parse().unwrap() ) ] ) );
		assert_eq!( of( "bytes=5-9" ).unwrap() , "?offset=5&length=5" );
		assert_eq!( of( "bytes=5-" ).unwrap() , "?offset=5" );
		assert_eq!( of( "bytes=9-5" ) , None );
	}
}

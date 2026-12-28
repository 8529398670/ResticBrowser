//! What restic takes for its repo: a small server on this computer only, that
//! speaks restic's REST protocol and carries each file to the real one.

use std::io::Read;
use std::net::Ipv4Addr;
use std::sync::{ Arc , Mutex };
use std::thread::JoinHandle;

use anyhow::{ Result , anyhow };
use tiny_http::{ Header , Method , Request , Response , Server };
use wire::RepoFile;

use crate::link::{ self , Fault , Link };

/// restic opens five connections at once.
const WORKERS: usize = 8;
const MOST_BYTES: u64 = 144 << 20;
const LIST_TYPE: &str = "application/vnd.x.restic.rest.v2";
const BYTES_TYPE: &str = "application/octet-stream";
const USER: &str = "restic";

struct Inside {
	server: Server,
	link: Arc<Link>,
	run: String,
	/// The `Authorization` restic sends: others on this computer do not know it.
	key: String,
	over: Mutex<Option<String>>,
}

pub struct Proxy {
	inside: Arc<Inside>,
	workers: Vec<JoinHandle<()>>,
	pub port: u16,
	password: String,
}

/// A status and a body, or a part of a file.
struct Reply {
	status: u16,
	kind: &'static str,
	body: Vec<u8>,
	/// For HEAD, which has no body of its own.
	size: Option<usize>,
}

impl Reply {
	fn new( status: u16 ) -> Reply {
		Reply { status , kind: BYTES_TYPE , body: Vec::new() , size: None }
	}
}

/// What restic wants, from a method and an address.
#[derive( Debug , PartialEq )]
enum Wish {
	List( String ),
	Size( String , String ),
	Read( String , String ),
	Add( String , String ),
	RemoveLock( String ),
	/// A backup never needs it.
	No,
}

fn wish( method: &Method , url: &str ) -> Wish {
	let path = url.split( '?' ).next().unwrap_or_default().trim_start_matches( '/' );
	let is_word = |word: &str| !word.is_empty() && word.bytes().all( |b| b.is_ascii_alphanumeric() );
	let own = String::from;
	match ( method , path.split_once( '/' ) ) {
		( Method::Get , None ) if path == "config" => Wish::Read( own( path ) , own( path ) ),
		( Method::Head , None ) if path == "config" => Wish::Size( own( path ) , own( path ) ),
		( Method::Get , Some( ( kind , "" ) ) ) if is_word( kind ) => Wish::List( own( kind ) ),
		( _ , Some( ( kind , name ) ) ) if is_word( kind ) && is_word( name ) => match method {
			Method::Get => Wish::Read( own( kind ) , own( name ) ),
			Method::Head => Wish::Size( own( kind ) , own( name ) ),
			Method::Post => Wish::Add( own( kind ) , own( name ) ),
			Method::Delete if kind == "locks" => Wish::RemoveLock( own( name ) ),
			_ => Wish::No,
		},
		_ => Wish::No,
	}
}

/// `bytes=5-9` as an offset and a length.
fn range( text: &str ) -> Option<( u64 , Option<u64> )> {
	let ( from , to ) = text.trim().strip_prefix( "bytes=" )?.split_once( '-' )?;
	let from: u64 = from.parse().ok()?;
	if to.is_empty() {
		return Some( ( from , None ) );
	}
	Some( ( from , Some( to.parse::<u64>().ok()?.checked_sub( from )?.checked_add( 1 )? ) ) )
}

impl Proxy {
	pub fn start( link: Arc<Link> , run: String ) -> Result<Proxy> {
		let server = Server::http( ( Ipv4Addr::LOCALHOST , 0 ) ).map_err( |err| anyhow!( "no port for restic: {err}" ) )?;
		let port = server.server_addr().to_ip().ok_or_else( || anyhow!( "no port for restic" ) )?.port();
		let mut random = [ 0u8; 24 ];
		getrandom::fill( &mut random ).map_err( |err| anyhow!( "no random numbers: {err}" ) )?;
		let password = hex::encode( random );
		let key = format!( "Basic {}" , base64( format!( "{USER}:{password}" ).as_bytes() ) );
		let inside = Arc::new( Inside { server , link , run , key , over: Mutex::default() } );
		let workers = ( 0..WORKERS )
			.map( |_| {
				let inside = inside.clone();
				std::thread::spawn( move || {
					while let Ok( request ) = inside.server.recv() {
						inside.answer( request );
					}
				})
			})
			.collect();
		Ok( Proxy { inside , workers , port , password } )
	}

	/// What restic needs in its environment to be let in.
	pub fn environment( &self ) -> [ ( &'static str , &str ); 2 ] {
		[ ( "RESTIC_REST_USERNAME" , USER ) , ( "RESTIC_REST_PASSWORD" , &self.password ) ]
	}

	/// Why there is no use in going on, once the server said so.
	pub fn over( &self ) -> Option<String> {
		self.inside.over.lock().unwrap_or_else( |err| err.into_inner() ).clone()
	}
}

impl Drop for Proxy {
	fn drop( &mut self ) {
		for _ in &self.workers {
			self.inside.server.unblock();
		}
		for worker in self.workers.drain( .. ) {
			let _ = worker.join();
		}
	}
}

impl Inside {
	fn answer( &self , mut request: Request ) {
		let is_ours = header( &request , "authorization" ).is_some_and( |sent| sent == self.key );
		let reply = if is_ours { self.serve( &mut request ) } else { Reply::new( 401 ) };
		let kind = Header::from_bytes( "Content-Type" , reply.kind ).expect( "a plain header" );
		let size = reply.size.unwrap_or( reply.body.len() );
		let response = Response::new( reply.status.into() , vec![ kind ] , reply.body.as_slice() , Some( size ) , None )
			.with_chunked_threshold( usize::MAX );
		let _ = request.respond( response );
	}

	fn serve( &self , request: &mut Request ) -> Reply {
		let wish = wish( request.method() , request.url() );
		self.carry( request , wish ).unwrap_or_else( |fault| {
			// These do not get better by asking again, which restic would do for
			// a quarter of an hour.
			if matches!( fault.status() , Some( 401 | 409 | 410 | 413 ) ) {
				self.over.lock().unwrap_or_else( |err| err.into_inner() ).get_or_insert( fault.to_string() );
			}
			Reply::new( fault.status().unwrap_or( 502 ) )
		})
	}

	fn carry( &self , request: &mut Request , wish: Wish ) -> Result<Reply , Fault> {
		let files = format!( "/api/client/runs/{}/files" , self.run );
		match wish {
			Wish::List( kind ) => {
				let text = link::read( self.link.get( &format!( "{files}/{kind}" ) )? )?;
				let list: Vec<RepoFile> = serde_json::from_slice( &text ).map_err( |err| Fault::Away( err.to_string() ) )?;
				let body = serde_json::to_vec( &list ).map_err( |err| Fault::Away( err.to_string() ) )?;
				Ok( Reply { kind: LIST_TYPE , body , ..Reply::new( 200 ) } )
			}
			Wish::Size( kind , name ) => {
				let answer = self.link.head( &format!( "{files}/{kind}/{name}" ) )?;
				let size = answer.headers().get( wire::SIZE_HEADER ).and_then( |size| size.to_str().ok()?.parse().ok() );
				let size = size.ok_or_else( || Fault::Away( "it gave no size".into() ) )?;
				Ok( Reply { size: Some( size ) , ..Reply::new( 200 ) } )
			}
			Wish::Read( kind , name ) => {
				let part = header( request , "range" ).and_then( |text| range( &text ) );
				let query = match part {
					Some( ( from , Some( length ) ) ) => format!( "?offset={from}&length={length}" ),
					Some( ( from , None ) ) => format!( "?offset={from}" ),
					None => String::new(),
				};
				let answer = self.link.get( &format!( "{files}/{kind}/{name}{query}" ) )?;
				let size = answer.headers().get( wire::SIZE_HEADER ).and_then( |size| size.to_str().ok()?.parse().ok() );
				let body = link::read( answer )?;
				if size.is_some_and( |size: usize| size != body.len() ) {
					return Err( Fault::Away( "the file came only in part".into() ) );
				}
				Ok( Reply { body , ..Reply::new( if part.is_some() { 206 } else { 200 } ) } )
			}
			Wish::Add( kind , name ) => {
				let ( length , mut bytes ) = ( request.body_length() , Vec::new() );
				let read = request.as_reader().take( MOST_BYTES + 1 ).read_to_end( &mut bytes );
				if read.is_err() || length.is_some_and( |length| length != bytes.len() ) {
					return Ok( Reply::new( 400 ) );
				}
				link::read( self.link.post_bytes( &format!( "{files}/{kind}/{name}" ) , BYTES_TYPE , &bytes )? )?;
				Ok( Reply::new( 200 ) )
			}
			Wish::RemoveLock( name ) => {
				let path = format!( "/api/client/runs/{}/locks/{name}/delete" , self.run );
				self.link.post( &path , &serde_json::json!( {} ) )?;
				Ok( Reply::new( 200 ) )
			}
			Wish::No => Ok( Reply::new( 403 ) ),
		}
	}
}

fn header( request: &Request , name: &'static str ) -> Option<String> {
	request.headers().iter().find( |header| header.field.equiv( name ) ).map( |header| header.value.to_string() )
}

fn base64( bytes: &[ u8 ] ) -> String {
	const LETTERS: &[ u8; 64 ] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
	let mut out = String::new();
	for three in bytes.chunks( 3 ) {
		let at = |n: usize| u32::from( three.get( n ).copied().unwrap_or( 0 ) );
		let bits = at( 0 ) << 16 | at( 1 ) << 8 | at( 2 );
		for n in 0..4 {
			let is_there = n <= three.len();
			out.push( if is_there { LETTERS[ ( bits >> ( 18 - 6 * n ) & 63 ) as usize ] as char } else { '=' } );
		}
	}
	out
}

#[cfg( test )]
mod tests {
	use super::*;

	#[test]
	fn restic_can_read_and_add_and_remove_only_locks() {
		let own = |a: &str , b: &str| ( a.to_string() , b.to_string() );
		let ( a , b ) = own( "data" , "ab12" );
		assert_eq!( wish( &Method::Post , "/data/ab12" ) , Wish::Add( a , b ) );
		let ( a , b ) = own( "config" , "config" );
		assert_eq!( wish( &Method::Get , "/config" ) , Wish::Read( a , b ) );
		assert_eq!( wish( &Method::Get , "/keys/" ) , Wish::List( "keys".into() ) );
		assert_eq!( wish( &Method::Delete , "/locks/ab" ) , Wish::RemoveLock( "ab".into() ) );
		for ( method , url ) in [
			( Method::Delete , "/data/ab" ),
			( Method::Delete , "/snapshots/ab" ),
			( Method::Delete , "/" ),
			( Method::Post , "/config" ),
			( Method::Post , "/?create=true" ),
			( Method::Get , "/data/../config" ),
			( Method::Get , "/data/a%2Fb" ),
		] {
			assert_eq!( wish( &method , url ) , Wish::No , "{method} {url}" );
		}
	}

	#[test]
	fn a_range_is_an_offset_and_a_length() {
		assert_eq!( range( "bytes=5-9" ) , Some( ( 5 , Some( 5 ) ) ) );
		assert_eq!( range( "bytes=5-" ) , Some( ( 5 , None ) ) );
		assert_eq!( range( "bytes=9-5" ) , None );
		assert_eq!( range( "bytes=-5" ) , None );
	}

	#[test]
	fn base64_is_padded() {
		assert_eq!( [ "" , "f" , "fo" , "foo" , "foob" ].map( |text| base64( text.as_bytes() ) ) , [ "" , "Zg==" , "Zm8=" , "Zm9v" , "Zm9vYg==" ] );
	}
}

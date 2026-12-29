//! Looks for other servers on the LAN, when the owner asks for it: every
//! address is asked at the link port whether this app is there. What answers can
//! say what it wants, so nothing is taken from it but its name: linking needs
//! the code of the real one.

use std::collections::BTreeSet;
use std::net::{ IpAddr , Ipv4Addr , SocketAddr };
use std::time::Duration;

use futures_util::{ StreamExt , stream };
use tokio::net::TcpStream;

use super::messages::{ APP , HELLO , Hello };
use super::network::{ self , Network };
use super::{ Links , tls , whole };
use crate::errors::Result;
use crate::remotes::RUNTIME;

/// The hosts of a /22, which is as large as a LAN at home gets.
const MOST_ADDRESSES: usize = 1024;
const WIDEST: u8 = 22;
/// The usual one, and those of a second and a third server on one computer.
const PORTS: [ u16; 3 ] = [ 32653 , 32654 , 32655 ];
const AT_ONCE: usize = 256;
const CONNECT: Duration = Duration::from_millis( 400 );
const ANSWER: Duration = Duration::from_secs( 3 );

#[derive( Debug , Clone , PartialEq )]
pub struct Found {
	pub address: String,
	pub id: String,
	pub name: String,
}

/// The addresses to ask: all of the LANs this computer is on.
fn addresses( networks: &[ Network ] ) -> Vec<Ipv4Addr> {
	let mut all = BTreeSet::new();
	for one in networks.iter().filter( |one| one.address.is_private() && !network::is_tailscale( IpAddr::V4( one.address ) ) ) {
		let bits = one.bits.clamp( WIDEST , 32 );
		let size = 1u32 << ( 32 - bits );
		let first = one.address.to_bits() & !( size - 1 );
		all.extend( ( first..=first + ( size - 1 ) ).map( Ipv4Addr::from_bits ) );
	}
	all.into_iter().take( MOST_ADDRESSES ).collect()
}

/// The ports to ask at each address. Who has another port may have it everywhere.
fn ports( own: u16 ) -> Vec<u16> {
	let mut all = PORTS.to_vec();
	if own > 0 && !all.contains( &own ) {
		all.push( own );
	}
	all
}

async fn is_open( address: SocketAddr ) -> Option<SocketAddr> {
	tokio::time::timeout( CONNECT , TcpStream::connect( address ) ).await.ok()?.ok().map( |_| address )
}

async fn ask( client: &reqwest::Client , address: SocketAddr ) -> Option<Found> {
	let work = async {
		let answer = client.get( format!( "https://{address}{HELLO}" ) ).send().await.ok()?;
		serde_json::from_slice::<Hello>( &whole( answer , 4096 ).await.ok()? ).ok()
	};
	let hello = tokio::time::timeout( ANSWER , work ).await.ok()??;
	let name: String = hello.name.chars().filter( |c| !c.is_control() ).take( 60 ).collect();
	( hello.app == APP ).then( || Found { address: address.to_string() , id: hello.id , name } )
}

impl Links {
	/// The servers on the LAN, without this one, each once.
	pub fn find( &self ) -> Result<Vec<Found>> {
		let ( own , host ) = ( self.own()?.id , self.host() );
		let ports = ports( self.port );
		let client = reqwest::Client::builder()
			.tls_backend_preconfigured( tls::anyone()? )
			.redirect( reqwest::redirect::Policy::none() )
			.http1_only()
			.no_proxy()
			.build()?;
		let all = addresses( &host.networks ).into_iter().flat_map( |address| {
			ports.iter().map( move |port| SocketAddr::new( address.into() , *port ) )
		});
		let mut found: Vec<Found> = RUNTIME.block_on( async {
			// One after the other: a firewall that looks at every connection is slow
			// to answer while there are so many.
			let open: Vec<SocketAddr> = stream::iter( all ).map( is_open ).buffer_unordered( AT_ONCE ).filter_map( async |open| open ).collect().await;
			stream::iter( open ).map( |address| ask( &client , address ) ).buffer_unordered( 16 ).filter_map( async |found| found ).collect().await
		});
		found.retain( |one| one.id != own );
		found.sort_by( |a , b| ( &a.name , &a.id , &a.address ).cmp( &( &b.name , &b.id , &b.address ) ) );
		found.dedup_by( |a , b| a.id == b.id );
		Ok( found )
	}
}

#[cfg( test )]
mod tests {
	use super::*;

	fn network( address: [ u8; 4 ] , bits: u8 ) -> Network {
		Network { address: address.into() , bits }
	}

	#[test]
	fn the_usual_ports_are_asked_from_any_port() {
		assert_eq!( ports( 32655 ) , PORTS );
		assert_eq!( ports( 0 ) , PORTS );
		assert_eq!( ports( 4000 ) , [ 32653 , 32654 , 32655 , 4000 ] );
	}

	#[test]
	fn only_the_lan_is_asked_and_never_too_much_of_it() {
		let lan = addresses( &[ network( [ 192 , 168 , 4 , 22 ] , 22 ) , network( [ 100 , 117 , 81 , 50 ] , 32 ) , network( [ 8 , 8 , 8 , 8 ] , 24 ) ] );
		assert_eq!( lan.len() , 1024 );
		assert_eq!( ( lan[ 0 ] , lan[ 1023 ] ) , ( Ipv4Addr::new( 192 , 168 , 4 , 0 ) , Ipv4Addr::new( 192 , 168 , 7 , 255 ) ) );
		let large = addresses( &[ network( [ 10 , 1 , 2 , 3 ] , 8 ) , network( [ 192 , 168 , 1 , 2 ] , 24 ) ] );
		assert_eq!( large.len() , MOST_ADDRESSES );
		assert!( large.contains( &Ipv4Addr::new( 10 , 1 , 2 , 3 ) ) );
	}
}

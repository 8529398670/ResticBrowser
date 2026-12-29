//! Which addresses this computer has. In a container docker/run.sh wrote them
//! down, as none of the host's can be seen from there.

use std::net::{ IpAddr , Ipv4Addr };
use std::path::Path;

#[derive( Debug , Clone , Copy , PartialEq , Eq )]
pub struct Network {
	pub address: Ipv4Addr,
	pub bits: u8,
}

#[derive( Debug , Clone , Default , PartialEq )]
pub struct Host {
	pub name: String,
	pub networks: Vec<Network>,
}

/// Tailscale gives out addresses of 100.64.0.0/10.
pub fn is_tailscale( address: IpAddr ) -> bool {
	matches!( address , IpAddr::V4( address ) if address.octets()[ 0 ] == 100 && address.octets()[ 1 ] & 0xc0 == 64 )
}

pub fn with_port( address: &str , port: u16 ) -> String {
	if address.contains( ':' ) { format!( "[{address}]:{port}" ) } else { format!( "{address}:{port}" ) }
}

fn is_useful( address: Ipv4Addr ) -> bool {
	!address.is_loopback() && !address.is_link_local() && !address.is_unspecified()
}

/// Reads lines such as `name box` and `address 192.168.1.5/24`.
pub fn read( file: &Path ) -> Host {
	parse( &std::fs::read_to_string( file ).unwrap_or_default() )
}

fn parse( text: &str ) -> Host {
	let mut host = Host::default();
	for line in text.lines() {
		match line.trim().split_once( ' ' ) {
			Some( ( "name" , name ) ) => host.name = name.trim().to_string(),
			Some( ( "address" , text ) ) => {
				let ( address , bits ) = text.trim().split_once( '/' ).unwrap_or( ( text.trim() , "32" ) );
				if let ( Ok( address ) , Ok( bits ) ) = ( address.parse() , bits.parse() )
					&& bits <= 32
					&& is_useful( address )
				{
					host.networks.push( Network { address , bits } );
				}
			}
			_ => {}
		}
	}
	host
}

/// Not of the LAN: what Docker and virtual machines make for themselves.
#[cfg( unix )]
fn is_virtual( interface: &str ) -> bool {
	[ "lo" , "docker" , "br-" , "bridge" , "veth" , "virbr" , "vmnet" , "vmenet" , "cni" , "podman" ].iter().any( |start| interface.starts_with( start ) )
}

#[cfg( unix )]
pub fn look() -> Host {
	let mut host = Host { name: name() , networks: Vec::new() };
	let mut first: *mut libc::ifaddrs = std::ptr::null_mut();
	// SAFETY: getifaddrs fills in a list that is freed below, once.
	if unsafe { libc::getifaddrs( &mut first ) } != 0 {
		return host;
	}
	let mut next = first;
	while !next.is_null() {
		// SAFETY: `next` is an entry of the list, which is not freed yet.
		let one = unsafe { &*next };
		next = one.ifa_next;
		if one.ifa_addr.is_null() || one.ifa_netmask.is_null() || one.ifa_name.is_null() {
			continue;
		}
		// SAFETY: the name is a C string of the list.
		let interface = unsafe { std::ffi::CStr::from_ptr( one.ifa_name ) }.to_string_lossy();
		// SAFETY: every address begins with its family.
		if i32::from( unsafe { ( *one.ifa_addr ).sa_family } ) != libc::AF_INET || is_virtual( &interface ) {
			continue;
		}
		// SAFETY: an address of AF_INET, and its mask, are a sockaddr_in.
		let of = |at: *mut libc::sockaddr| u32::from_be( unsafe { ( *at.cast::<libc::sockaddr_in>() ).sin_addr.s_addr } );
		let network = Network { address: of( one.ifa_addr ).into() , bits: of( one.ifa_netmask ).count_ones() as u8 };
		if is_useful( network.address ) && !host.networks.contains( &network ) {
			host.networks.push( network );
		}
	}
	// SAFETY: the list came from getifaddrs and is not used again.
	unsafe { libc::freeifaddrs( first ) };
	host
}

#[cfg( unix )]
fn name() -> String {
	let mut text = [ 0u8; 256 ];
	// SAFETY: it writes at most the length it is given.
	if unsafe { libc::gethostname( text.as_mut_ptr().cast() , text.len() ) } != 0 {
		return String::new();
	}
	let end = text.iter().position( |byte| *byte == 0 ).unwrap_or( text.len() );
	String::from_utf8_lossy( &text[ ..end ] ).trim_end_matches( ".local" ).to_string()
}

#[cfg( not( unix ) )]
pub fn look() -> Host {
	Host::default()
}

#[cfg( test )]
mod tests {
	use super::*;

	#[test]
	fn what_docker_run_wrote_is_read() {
		let host = parse( "name box\naddress 192.168.4.22/22\naddress 100.117.81.50/32\naddress 127.0.0.1/8\naddress nonsense\n" );
		assert_eq!( host.name , "box" );
		assert_eq!( host.networks , [
			Network { address: Ipv4Addr::new( 192 , 168 , 4 , 22 ) , bits: 22 },
			Network { address: Ipv4Addr::new( 100 , 117 , 81 , 50 ) , bits: 32 },
		] );
	}

	#[test]
	fn tailscale_is_told_from_the_lan() {
		assert!( is_tailscale( "100.117.81.50".parse().unwrap() ) );
		assert!( !is_tailscale( "100.1.1.1".parse().unwrap() ) );
		assert!( !is_tailscale( "192.168.4.22".parse().unwrap() ) );
	}
}

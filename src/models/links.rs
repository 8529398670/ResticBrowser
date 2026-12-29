//! Linked servers: who this server is to them, the codes they are linked with,
//! and which repos each of them may use. All of it is in `control.db`.

use serde::{ Deserialize , Serialize };

use super::credentials;
use crate::db::{ LINKS , LINK_CODES , LINK_SELF , SealedField , Tx };
use crate::encryption;
use crate::errors::{ Refusal , Result , code , conflict , not_found , refuse };
use crate::links::messages::Reach;
use crate::time::Time;

const PURPOSE: &str = "links";
const CODE_MINUTES: i64 = 15;
pub const MOST: usize = 50;
const MOST_ADDRESSES: usize = 20;
const OWN: &str = "own";

/// The fields rotation re-seals (DATA-29).
pub const SEALED_FIELDS: [ SealedField; 2 ] = [
	SealedField { bucket: LINKS , field: "token" , purpose: PURPOSE },
	SealedField { bucket: LINK_SELF , field: "key" , purpose: PURPOSE },
];

/// Who this server is to the others.
#[derive( Clone , Default , Serialize , Deserialize )]
#[serde( default )]
pub struct Own {
	pub id: String,
	/// What the others see. Empty is the name of the computer.
	pub name: String,
	/// The certificate of the link port, in base64.
	pub certificate: String,
	/// Its key. Sealed.
	pub key: String,
}

/// Lets one server link itself, once and soon.
#[derive( Debug , Clone , Default , Serialize , Deserialize )]
#[serde( default )]
struct Code {
	id: String,
	secret_hash: String,
	expires_at: Option<Time>,
}

/// A repo of this server that another may use.
#[derive( Debug , Clone , Default , PartialEq , Serialize , Deserialize )]
#[serde( default )]
pub struct Share {
	pub repo: String,
	/// Which repo it is: another can get the same name.
	pub fingerprint: String,
	pub can_add: bool,
}

#[derive( Clone , Default , Serialize , Deserialize )]
#[serde( default )]
pub struct Link {
	/// The other server's own.
	pub id: String,
	pub name: String,
	/// Of what it calls this server with.
	secret_hash: String,
	/// What this server calls it with. Sealed.
	pub token: String,
	pub addresses: Vec<String>,
	/// One the owner typed that worked. The other server does not know of it.
	pub typed: String,
	pub url: String,
	pub certificate: String,
	pub created_at: Option<Time>,
	/// When either of the two last heard from the other.
	pub last_seen: Option<Time>,
	pub shares: Vec<Share>,
}

fn no_link() -> Refusal {
	refuse( 401 , "this server is not linked" ).code( code::NOT_AUTHENTICATED )
}

fn clean( text: &str , most: usize ) -> String {
	text.chars().filter( |c| !c.is_control() ).take( most ).collect::<String>().trim().to_string()
}

/// What another server says of itself, cut to what it can be.
pub fn checked( reach: &Reach ) -> Result<Reach> {
	let is_id = ( 8..=40 ).contains( &reach.id.len() ) && reach.id.bytes().all( |b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_' );
	let is_certificate = reach.certificate.is_empty() || ( reach.certificate.len() == 64 && reach.certificate.bytes().all( |b| b.is_ascii_hexdigit() ) );
	if !is_id || !is_certificate {
		return Err( crate::errors::invalid( "that is not a server of this app" ).into() );
	}
	let addresses = reach.addresses.iter().filter( |text| text.parse::<std::net::SocketAddr>().is_ok() );
	let is_url = url::Url::parse( &reach.url ).is_ok_and( |url| url.scheme() == "https" && url.has_host() && url.username().is_empty() );
	let name = clean( &reach.name , 60 );
	Ok( Reach {
		id: reach.id.clone(),
		name: if name.is_empty() { "Server".into() } else { name },
		addresses: addresses.take( MOST_ADDRESSES ).cloned().collect(),
		url: if is_url && reach.url.len() <= 300 { reach.url.trim_end_matches( '/' ).to_string() } else { String::new() },
		certificate: reach.certificate.to_lowercase(),
	})
}

// ---------------------------------------------------------------------------
// This server

/// Who this server is, with its key opened, once it was made.
pub fn own( tx: &Tx ) -> Result<Option<Own>> {
	let Some( own ) = tx.get::<Own>( LINK_SELF , OWN )? else { return Ok( None ) };
	Ok( Some( Own { key: tx.key( PURPOSE ).open_text( &own.key )? , ..own } ) )
}

/// Keeps what was made for this server. What is there already wins.
pub fn become_own( tx: &Tx , made: Own ) -> Result<Own> {
	if let Some( own ) = own( tx )? {
		return Ok( own );
	}
	let sealed = tx.key( PURPOSE ).seal_text( &made.key );
	tx.put( LINK_SELF , OWN , &Own { key: sealed , ..made.clone() } )?;
	Ok( made )
}

pub fn rename_own( tx: &Tx , name: &str ) -> Result<()> {
	tx.update::<Own>( LINK_SELF , OWN , |own| {
		own.name = clean( name , 60 );
		Ok( () )
	})?;
	Ok( () )
}

// ---------------------------------------------------------------------------
// Linking

fn check_room( tx: &Tx ) -> Result<()> {
	if tx.list::<Link>( LINKS )?.len() >= MOST {
		return Err( conflict( format!( "at most {MOST} servers can be linked" ) ).into() );
	}
	Ok( () )
}

/// The token of a new code.
pub fn make_code( tx: &Tx ) -> Result<( String , Time )> {
	tx.delete_where::<Code>( LINK_CODES , |code| code.expires_at.is_none_or( Time::is_past ) )?;
	check_room( tx )?;
	let ( id , secret ) = ( encryption::random_token::<9>() , encryption::random_token::<32>() );
	let expires_at = Time::now().plus_minutes( CODE_MINUTES );
	let code = Code { id: id.clone() , secret_hash: encryption::hash_token( &secret ) , expires_at: Some( expires_at ) };
	tx.put( LINK_CODES , &id , &code )?;
	Ok( ( credentials::join( &id , &secret ) , expires_at ) )
}

/// Uses the token of a code up.
pub fn use_code( tx: &Tx , token: &str ) -> Result<()> {
	let refused = || refuse( 401 , "this code was used already or is too old: make a new one" ).code( code::NOT_AUTHENTICATED );
	let credential = credentials::parse( token ).ok_or_else( refused )?;
	let code = tx.get::<Code>( LINK_CODES , credential.id )?.ok_or_else( refused )?;
	if !encryption::token_matches( credential.secret , &code.secret_hash ) || code.expires_at.is_none_or( Time::is_past ) {
		return Err( refused().into() );
	}
	tx.delete( LINK_CODES , credential.id )?;
	Ok( () )
}

/// Refuses a server that is linked. It cannot take the place of its own link:
/// anyone with a code could say to be it, and get what is shared with it.
pub fn check_new( tx: &Tx , id: &str ) -> Result<()> {
	match tx.get::<Link>( LINKS , id )? {
		Some( link ) => Err( conflict( format!( "{} is linked already: unlink it here first" , link.name ) ).into() ),
		None => check_room( tx ),
	}
}

/// What another server is to call this one with, and the hash to keep of it.
pub fn make_token( id: &str ) -> ( String , String ) {
	let secret = encryption::random_token::<32>();
	( credentials::join( id , &secret ) , encryption::hash_token( &secret ) )
}

/// Keeps a link. `token` is what the other one is called with.
pub fn add( tx: &Tx , reach: &Reach , token: &str , secret_hash: &str ) -> Result<Link> {
	check_new( tx , &reach.id )?;
	if credentials::parse( token ).is_none() {
		return Err( crate::errors::invalid( "that is not a server of this app" ).into() );
	}
	let now = Time::now();
	let link = Link {
		id: reach.id.clone(),
		name: reach.name.clone(),
		secret_hash: secret_hash.to_string(),
		token: tx.key( PURPOSE ).seal_text( token ),
		addresses: reach.addresses.clone(),
		typed: String::new(),
		url: reach.url.clone(),
		certificate: reach.certificate.clone(),
		created_at: Some( now ),
		last_seen: Some( now ),
		shares: Vec::new(),
	};
	tx.put( LINKS , &link.id , &link )?;
	Ok( link )
}

/// The link a token belongs to.
pub fn authenticate( tx: &Tx , token: &str ) -> Result<Link> {
	let credential = credentials::parse( token ).ok_or_else( no_link )?;
	let link = tx.get::<Link>( LINKS , credential.id )?.ok_or_else( no_link )?;
	if !encryption::token_matches( credential.secret , &link.secret_hash ) {
		return Err( no_link().into() );
	}
	Ok( link )
}

pub fn list( tx: &Tx ) -> Result<Vec<Link>> {
	let mut all = tx.list::<Link>( LINKS )?;
	all.sort_by( |a , b| ( a.created_at , &a.id ).cmp( &( b.created_at , &b.id ) ) );
	Ok( all )
}

pub fn get( tx: &Tx , id: &str ) -> Result<Link> {
	tx.get( LINKS , id )?.ok_or_else( || not_found( "no such server" ).into() )
}

/// A link with what the other server is called with, opened.
pub fn opened( tx: &Tx , id: &str ) -> Result<Link> {
	let link = get( tx , id )?;
	Ok( Link { token: tx.key( PURPOSE ).open_text( &link.token )? , ..link } )
}

pub fn remove( tx: &Tx , id: &str ) -> Result<Link> {
	let link = get( tx , id )?;
	tx.delete( LINKS , id )?;
	Ok( link )
}

/// Writes down what the other server said of itself. Its certificate stays the
/// one it was linked with, unless it had none then.
pub fn set_typed( tx: &Tx , id: &str , address: &str ) -> Result<()> {
	tx.update::<Link>( LINKS , id , |link| {
		link.typed = address.to_string();
		Ok( () )
	})?;
	Ok( () )
}

pub fn heard( tx: &Tx , id: &str , reach: &Reach ) -> Result<()> {
	tx.update::<Link>( LINKS , id , |link| {
		link.last_seen = Some( Time::now() );
		link.name.clone_from( &reach.name );
		link.addresses.clone_from( &reach.addresses );
		link.url.clone_from( &reach.url );
		if link.certificate.is_empty() {
			link.certificate.clone_from( &reach.certificate );
		}
		Ok( () )
	})?;
	Ok( () )
}

// ---------------------------------------------------------------------------
// Shares

pub fn set_shares( tx: &Tx , id: &str , shares: &[ Share ] ) -> Result<()> {
	let changed = tx.update::<Link>( LINKS , id , |link| {
		link.shares = shares.to_vec();
		Ok( () )
	})?;
	changed.map( |_| () ).ok_or_else( || not_found( "no such server" ).into() )
}

/// Ends every share of a repo, as it is removed.
pub fn forget_repo( tx: &Tx , repo: &str ) -> Result<()> {
	for link in tx.list::<Link>( LINKS )?.into_iter().filter( |link| link.shares.iter().any( |share| share.repo == repo ) ) {
		let rest: Vec<Share> = link.shares.iter().filter( |share| share.repo != repo ).cloned().collect();
		set_shares( tx , &link.id , &rest )?;
	}
	Ok( () )
}

#[cfg( test )]
mod tests {
	use super::super::credentials::test_support::store;
	use super::*;
	use crate::errors::as_refusal;

	fn status<T>( result: Result<T> ) -> u16 {
		as_refusal( &result.err().expect( "refused" ) ).expect( "a refusal" ).status
	}

	fn other( id: &str ) -> Reach {
		Reach { id: id.into() , name: "Other".into() , addresses: vec![ "192.168.1.5:32653".into() ] , ..Reach::default() }
	}

	#[test]
	fn a_code_works_once() {
		let ( _folder , store ) = store();
		let ( token , _ ) = store.write( make_code ).unwrap();
		assert_eq!( status( store.write( |tx| use_code( tx , &format!( "{token}x" ) ) ) ) , 401 );
		store.write( |tx| use_code( tx , &token ) ).unwrap();
		assert_eq!( status( store.write( |tx| use_code( tx , &token ) ) ) , 401 );
	}

	#[test]
	fn an_old_code_does_not_work() {
		let ( _folder , store ) = store();
		let ( token , _ ) = store.write( make_code ).unwrap();
		let id = token.split_once( '.' ).unwrap().0;
		let age = |code: &mut Code| {
			code.expires_at = Some( Time::now().plus_minutes( -1 ) );
			Ok( () )
		};
		store.write( |tx| tx.update::<Code>( LINK_CODES , id , age ) ).unwrap();
		assert_eq!( status( store.write( |tx| use_code( tx , &token ) ) ) , 401 );
	}

	#[test]
	fn a_linked_server_is_known_by_its_token_until_it_is_unlinked() {
		let ( _folder , store ) = store();
		let ( theirs , hash ) = make_token( "server-one" );
		store.write( |tx| add( tx , &other( "server-one" ) , "ours.token" , &hash ) ).unwrap();
		assert_eq!( store.read( |tx| authenticate( tx , &theirs ) ).unwrap().id , "server-one" );
		assert_eq!( status( store.read( |tx| authenticate( tx , "server-one.wrong" ) ) ) , 401 );
		assert_eq!( store.read( |tx| opened( tx , "server-one" ) ).unwrap().token , "ours.token" );
		assert_ne!( store.read( |tx| get( tx , "server-one" ) ).unwrap().token , "ours.token" );
		store.write( |tx| remove( tx , "server-one" ) ).unwrap();
		assert_eq!( status( store.read( |tx| authenticate( tx , &theirs ) ) ) , 401 );
	}

	#[test]
	fn nobody_takes_the_place_of_a_linked_server() {
		let ( _folder , store ) = store();
		let ( _ , hash ) = make_token( "server-one" );
		store.write( |tx| add( tx , &other( "server-one" ) , "ours.token" , &hash ) ).unwrap();
		assert_eq!( status( store.write( |tx| add( tx , &other( "server-one" ) , "new.token" , &hash ) ) ) , 409 );
	}

	#[test]
	fn a_server_cannot_change_the_certificate_it_was_linked_with() {
		let ( _folder , store ) = store();
		let ( _ , hash ) = make_token( "server-one" );
		let first = Reach { certificate: "a".repeat( 64 ) , ..other( "server-one" ) };
		store.write( |tx| add( tx , &first , "ours.token" , &hash ) ).unwrap();
		store.write( |tx| heard( tx , "server-one" , &Reach { certificate: "b".repeat( 64 ) , ..first.clone() } ) ).unwrap();
		assert_eq!( store.read( |tx| get( tx , "server-one" ) ).unwrap().certificate , first.certificate );
	}

	#[test]
	fn a_removed_repo_is_shared_with_nobody() {
		let ( _folder , store ) = store();
		let share = |repo: &str| Share { repo: repo.into() , ..Share::default() };
		store
			.write( |tx| {
				add( tx , &other( "server-one" ) , "ours.token" , "" )?;
				set_shares( tx , "server-one" , &[ share( "photos" ) , share( "music" ) ] )?;
				forget_repo( tx , "photos" )
			})
			.unwrap();
		assert_eq!( store.read( |tx| get( tx , "server-one" ) ).unwrap().shares , [ share( "music" ) ] );
	}

	#[test]
	fn only_sound_addresses_are_taken_from_another_server() {
		let said = Reach {
			addresses: vec![ "192.168.1.5:32653".into() , "evil.example/path".into() ],
			url: "http://plain.example".into(),
			name: "a\nb".into(),
			..other( "server-one" )
		};
		let kept = checked( &said ).unwrap();
		assert_eq!( kept.addresses , [ "192.168.1.5:32653" ] );
		assert_eq!( ( kept.url.as_str() , kept.name.as_str() ) , ( "" , "ab" ) );
		assert_eq!( status( checked( &Reach { id: "../up".into() , ..said } ) ) , 400 );
	}
}

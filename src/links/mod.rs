//! Links with other servers of this app: who this one is to them, how each of
//! them is reached now, and the calls to them. What they may do here is in
//! `routes/peer.rs`.
//!
//! A server is reached at its link port, on the LAN or through Tailscale, where
//! only the certificate it was linked with is accepted, or else at its public
//! HTTPS address.

pub mod finder;
pub mod listener;
pub mod messages;
pub mod network;
mod proxy;
#[cfg( test )]
mod tests;
mod tls;

use std::collections::{ BTreeSet , HashMap };
use std::path::{ Path , PathBuf };
use std::process::Command;
use std::sync::{ Arc , Mutex , MutexGuard };
use std::time::{ Duration , Instant };

use serde::Serialize;
use serde::de::DeserializeOwned;

use self::messages::{ Greeting , Join , Opened , PEER_HEADER , Reach , Shared };
use self::network::Host;
use self::proxy::Proxy;
use crate::config::{ Config , IN_CONTAINER };
use crate::db::Store;
use crate::encryption;
use crate::errors::{ Result , conflict , invalid , invalid_field , refuse , unavailable };
use crate::models::links::{ self , Link , Own };
use crate::remotes::{ ANSWER_PATIENCE , Entry , Failed , READ_PATIENCE , RUNTIME , Reading , SEND_PATIENCE };
use crate::restic::store::Kind;
use crate::time::Time;

/// What the place of a repo on a linked server begins with, before the server's
/// id. No remote of rclone can have such a name.
pub const PREFIX: &str = "server:";
/// Told to pages when a linked server changed.
pub const TOPIC: &str = "servers";
/// Where docker/run.sh writes what the container cannot see of the host.
const HOST_FILE: &str = "host-addresses";
const CONNECT_PATIENCE: Duration = Duration::from_secs( 3 );
/// For an answer that has nothing to look up.
const GREET_PATIENCE: Duration = Duration::from_secs( 15 );
/// How often the way to a server is looked for anew, and it is told ours.
const GREET_EVERY: Duration = Duration::from_secs( 5 * 60 );
/// How often a call waits when the other server says it had too many.
const WAITS: usize = 10;
const MOST_ANSWER: usize = 64 << 20;

fn lock<T>( mutex: &Mutex<T> ) -> MutexGuard<'_ , T> {
	mutex.lock().unwrap_or_else( |err| err.into_inner() )
}

/// How a server is reached now.
#[derive( Debug , Clone , Copy , PartialEq , Eq )]
pub enum Through {
	Lan,
	Tailscale,
	Public,
}

impl Through {
	pub fn name( self ) -> &'static str {
		match self {
			Through::Lan => "lan",
			Through::Tailscale => "tailscale",
			Through::Public => "public",
		}
	}
}

#[derive( Clone )]
struct Way {
	client: reqwest::Client,
	/// `https://192.168.1.5:32653`
	base: String,
	through: Through,
	token: String,
}

/// What is known of a linked server since this one started.
#[derive( Default )]
struct Known {
	way: Option<Way>,
	looked: Option<Instant>,
	problem: String,
	shared: Vec<Shared>,
	/// Held while the way to it is looked for.
	looking: Arc<Mutex<()>>,
}

/// The same, for the owner.
#[derive( Debug , Clone , Default )]
pub struct Status {
	pub through: Option<Through>,
	pub address: String,
	pub problem: String,
	pub shared: Vec<Shared>,
}

/// How many requests of one linked server are answered at once. Each can hold a
/// thread for as long as the other side likes.
const MOST_TURNS: usize = 16;

/// The requests of linked servers that are being answered, by link.
#[derive( Default )]
pub struct Turns( Mutex<HashMap<String , usize>> );

pub struct Turn {
	turns: Arc<Turns>,
	id: String,
}

impl Turns {
	pub fn take( self: &Arc<Self> , id: &str ) -> Option<Turn> {
		let mut taken = lock( &self.0 );
		let own = taken.entry( id.to_string() ).or_default();
		if *own >= MOST_TURNS {
			return None;
		}
		*own += 1;
		Some( Turn { turns: self.clone() , id: id.to_string() } )
	}
}

impl Drop for Turn {
	fn drop( &mut self ) {
		let mut taken = lock( &self.turns.0 );
		if let Some( own ) = taken.get_mut( &self.id ) {
			*own -= 1;
			if *own == 0 {
				taken.remove( &self.id );
			}
		}
	}
}

pub struct Links {
	store: Arc<Store>,
	/// `docker.link_address`. Empty when the link port is off.
	address: String,
	port: u16,
	host_file: PathBuf,
	/// The public address, if it is HTTPS.
	url: Mutex<String>,
	known: Mutex<HashMap<String , Known>>,
	proxy: Mutex<Option<Arc<Proxy>>>,
	/// Repos that other servers added snapshots to since they were last read.
	touched: Mutex<BTreeSet<String>>,
	pub turns: Arc<Turns>,
}

impl Links {
	pub fn new( config: &Config , app_dir: &Path , store: Arc<Store> ) -> Links {
		let links = Links {
			store,
			address: config.docker.link_address.clone(),
			port: u16::try_from( config.docker.link_port ).unwrap_or( 0 ),
			host_file: app_dir.join( HOST_FILE ),
			url: Mutex::default(),
			known: Mutex::default(),
			proxy: Mutex::default(),
			touched: Mutex::default(),
			turns: Arc::default(),
		};
		links.set_url( &config.server.public_url );
		links
	}

	pub fn set_url( &self , url: &str ) {
		let url = url.trim_end_matches( '/' );
		*lock( &self.url ) = if url.starts_with( "https://" ) { url.to_string() } else { String::new() };
	}

	// -----------------------------------------------------------------------
	// This server

	/// Who this server is. It is made up the first time.
	pub fn own( &self ) -> Result<Own> {
		if let Some( own ) = self.store.read( links::own )? {
			return Ok( own );
		}
		let ( certificate , key ) = tls::make_certificate()?;
		let made = Own { id: encryption::random_token::<9>() , name: String::new() , certificate , key };
		self.store.write( |tx| links::become_own( tx , made ) )
	}

	pub fn is_listening( &self ) -> bool {
		!self.address.is_empty()
	}

	fn host( &self ) -> Host {
		if IN_CONTAINER { network::read( &self.host_file ) } else { network::look() }
	}

	fn addresses( &self , host: &Host ) -> Vec<String> {
		if !self.is_listening() {
			return Vec::new();
		}
		let is_any = self.address.parse::<std::net::IpAddr>().is_ok_and( |address| address.is_unspecified() );
		let mut all: Vec<String> = if is_any { host.networks.iter().map( |one| one.address.to_string() ).collect() } else { vec![ self.address.clone() ] };
		all.sort_by_key( |address| address.parse().is_ok_and( network::is_tailscale ) );
		all.iter().map( |address| network::with_port( address , self.port ) ).collect()
	}

	/// Who this server is and how it is reached, for another one.
	pub fn reach( &self ) -> Result<Reach> {
		let ( own , host ) = ( self.own()? , self.host() );
		let certificate = if self.is_listening() { tls::fingerprint( &own )? } else { String::new() };
		Ok( Reach {
			id: own.id,
			name: if !own.name.is_empty() { own.name } else if !host.name.is_empty() { host.name.clone() } else { "Restic Browser".into() },
			addresses: self.addresses( &host ),
			url: lock( &self.url ).clone(),
			certificate,
		})
	}

	// -----------------------------------------------------------------------
	// Linking

	/// A code another server is linked with, once and soon.
	pub fn make_code( &self ) -> Result<( String , Time )> {
		let reach = self.reach()?;
		if reach.addresses.is_empty() && reach.url.is_empty() {
			let message = "no other server could reach this one: set docker.link_address, or server.public_url to an https address";
			return Err( conflict( message ).into() );
		}
		let ( token , expires_at ) = self.store.write( links::make_code )?;
		Ok( ( Join { reach , token }.code() , expires_at ) )
	}

	/// What another server gets that sent the token of a code. The link is there
	/// when this answers.
	pub fn accept( &self , token: &str , sent: &Join ) -> Result<( Link , Join )> {
		let other = links::checked( &sent.reach )?;
		let own = self.reach()?;
		if other.id == own.id {
			return Err( conflict( "that is this server itself" ).into() );
		}
		let ( theirs , hash ) = links::make_token( &other.id );
		let link = self.store.write( |tx| {
			links::use_code( tx , token )?;
			links::add( tx , &other , &sent.token , &hash )
		})?;
		Ok( ( link , Join { reach: own , token: theirs } ) )
	}

	/// Links this server with the one that made a code. `address` is tried first.
	pub fn join( &self , code: &str , address: &str ) -> Result<Link> {
		let not_one = || invalid_field( "code" , "that is no code of another server: copy all of it" );
		let invitation = Join::from_code( code ).ok_or_else( not_one )?;
		let mut other = links::checked( &invitation.reach ).map_err( |_| not_one() )?;
		let own = self.reach()?;
		if other.id == own.id {
			return Err( invalid_field( "code" , "that is a code of this server: use it on the other one" ).into() );
		}
		self.store.read( |tx| links::check_new( tx , &other.id ) )?;
		let typed = address_of( address , self.port )?;
		if let Some( address ) = &typed {
			put_first( &mut other.addresses , address );
		}
		let ( token , hash ) = links::make_token( &other.id );
		let sent = Join { reach: own , token };
		let mut problem = "it has no address this server can use".to_string();
		for ( base , through ) in ways( &other ) {
			let client = client( through , &other.certificate )?;
			let ask = client.post( format!( "{base}/api/peer/link" ) ).header( PEER_HEADER , &invitation.token );
			match RUNTIME.block_on( answered( json( ask , &sent )? ) ) {
				Ok( ( status , text ) ) if status.is_success() => {
					let answer: Join = serde_json::from_slice( &text ).map_err( |_| not_the_app() )?;
					let heard = links::checked( &answer.reach )?;
					if heard.id != other.id {
						return Err( not_the_app() );
					}
					// What the code says of the certificate was handed over by a person.
					let kept = Reach { certificate: if other.certificate.is_empty() { heard.certificate.clone() } else { other.certificate.clone() } , ..heard };
					let link = self.store.write( |tx| links::add( tx , &kept , &answer.token , &hash ) )?;
					if let Some( address ) = typed.filter( |address| base == format!( "https://{address}" ) ) {
						self.store.write( |tx| links::set_typed( tx , &link.id , &address ) )?;
					}
					let _ = self.connect( &link.id , None );
					return Ok( link );
				}
				// It is the right server, and it says no.
				Ok( ( status , text ) ) if through != Through::Public || said( &text ).is_some() => {
					let message = said( &text ).unwrap_or_else( || format!( "the other server answered {status}" ) );
					return Err( conflict( message ).field( "code" ).into() );
				}
				Ok( ( status , _ ) ) => problem = format!( "{base} answered {status}" ),
				Err( err ) => problem = format!( "{base}: {err:#}" ),
			}
		}
		Err( unavailable( format!( "the other server does not answer: {problem}" ) ).into() )
	}

	/// Ends a link, and tells the other server if that answers.
	pub fn unlink( &self , id: &str ) -> Result<Link> {
		self.store.read( |tx| links::get( tx , id ) )?;
		let way = lock( &self.known ).get( id ).and_then( |known| known.way.clone() );
		if let Some( way ) = way {
			let ask = way.client.post( format!( "{}/api/peer/leave" , way.base ) ).header( PEER_HEADER , &way.token );
			let _ = RUNTIME.block_on( answered( json( ask , &serde_json::json!( {} ) )? ) );
		}
		self.forget( id )
	}

	/// Ends a link here only.
	pub fn forget( &self , id: &str ) -> Result<Link> {
		let link = self.store.write( |tx| links::remove( tx , id ) )?;
		lock( &self.known ).remove( id );
		Ok( link )
	}

	// -----------------------------------------------------------------------
	// Reaching them

	pub fn status( &self , id: &str ) -> Status {
		let known = lock( &self.known );
		let Some( known ) = known.get( id ) else { return Status::default() };
		Status {
			through: known.way.as_ref().map( |way| way.through ),
			address: known.way.as_ref().map( |way| way.base.trim_start_matches( "https://" ).to_string() ).unwrap_or_default(),
			problem: known.problem.clone(),
			shared: known.shared.clone(),
		}
	}

	/// What a repo of a linked server is here, as that server said last.
	pub fn shared( &self , place: &str , repo: &str ) -> Option<Shared> {
		let id = place.strip_prefix( PREFIX )?;
		lock( &self.known ).get( id )?.shared.iter().find( |one| one.repo == repo ).cloned()
	}

	/// The name of the linked server a place is on.
	pub fn name_of( &self , place: &str ) -> Option<String> {
		let id = place.strip_prefix( PREFIX )?;
		Some( self.store.read( |tx| links::get( tx , id ) ).map_or_else( |_| "an unlinked server".into() , |link| link.name ) )
	}

	/// Looks for the best way to a server, and tells it how this one is reached.
	pub fn connect( &self , id: &str , shared: Option<Vec<Shared>> ) -> Result<()> {
		let looking = lock( &self.known ).entry( id.to_string() ).or_default().looking.clone();
		let _turn = lock( &looking );
		self.connect_in_turn( id , shared ).map( |_| () )
	}

	/// What a linked server shares with this one now, as it said by itself.
	pub fn hears( &self , id: &str , shared: Vec<Shared> ) {
		lock( &self.known ).entry( id.to_string() ).or_default().shared = shared;
	}

	fn connect_in_turn( &self , id: &str , shared: Option<Vec<Shared>> ) -> Result<Way> {
		let link = self.store.read( |tx| links::opened( tx , id ) ).map_err( |_| conflict( "this server is not linked any more" ) )?;
		let greeting = Greeting { reach: self.reach()? , shared };
		let found = self.look_for( &link , &greeting );
		// Unlinked, and maybe linked anew, in the meantime: this is of no use then.
		if self.store.read( |tx| links::get( tx , id ) ).ok().is_none_or( |now| now.created_at != link.created_at ) {
			return Err( conflict( "this server is not linked any more" ).into() );
		}
		let mut all = lock( &self.known );
		let known = all.entry( id.to_string() ).or_default();
		known.looked = Some( Instant::now() );
		match found {
			Ok( ( way , answer ) ) => {
				known.way = Some( way.clone() );
				known.problem.clear();
				known.shared = answer.shared.unwrap_or_default();
				drop( all );
				self.store.write( |tx| links::heard( tx , id , &answer.reach ) )?;
				Ok( way )
			}
			Err( err ) => {
				known.way = None;
				known.problem = format!( "{err:#}" );
				Err( err )
			}
		}
	}

	fn look_for( &self , link: &Link , greeting: &Greeting ) -> Result<( Way , Greeting )> {
		let mut addresses = link.addresses.clone();
		if !link.typed.is_empty() {
			put_first( &mut addresses , &link.typed );
		}
		let reach = Reach { addresses , url: link.url.clone() , certificate: link.certificate.clone() , ..Reach::default() };
		let mut problem = "it has no address this server can use".to_string();
		for ( base , through ) in ways( &reach ) {
			let client = client( through , &link.certificate )?;
			let ask = client.post( format!( "{base}/api/peer/greet" ) ).header( PEER_HEADER , &link.token );
			match RUNTIME.block_on( answered( json( ask , greeting )? ) ) {
				Ok( ( status , text ) ) if status.is_success() => {
					let answer = serde_json::from_slice::<Greeting>( &text ).ok().and_then( |answer| {
						Some( Greeting { reach: links::checked( &answer.reach ).ok().filter( |reach| reach.id == link.id )? , ..answer } )
					});
					match answer {
						Some( answer ) => return Ok( ( Way { client , base , through , token: link.token.clone() } , answer ) ),
						None => problem = format!( "{base} is another server" ),
					}
				}
				Ok( ( status , text ) ) if status == reqwest::StatusCode::UNAUTHORIZED && said( &text ).is_some() => {
					return Err( conflict( "the other server ended this link: unlink it here too, then link them again" ).into() );
				}
				Ok( ( status , _ ) ) => problem = format!( "{base} answered {status}" ),
				Err( err ) => problem = format!( "{err:#}" ),
			}
		}
		Err( Failed { message: format!( "{} does not answer: {problem}" , link.name ) , is_missing: false }.into() )
	}

	fn way( &self , id: &str ) -> Result<Way> {
		let looking = {
			let mut known = lock( &self.known );
			let known = known.entry( id.to_string() ).or_default();
			if let Some( way ) = &known.way {
				return Ok( way.clone() );
			}
			known.looking.clone()
		};
		// Many threads can want it at once. One looks.
		let _turn = lock( &looking );
		if let Some( way ) = lock( &self.known ).get( id ).and_then( |known| known.way.clone() ) {
			return Ok( way );
		}
		self.connect_in_turn( id , None )
	}

	/// It stopped answering there. The next call looks for another way.
	fn lose( &self , id: &str , way: &Way ) {
		if let Some( known ) = lock( &self.known ).get_mut( id )
			&& known.way.as_ref().is_some_and( |own| own.base == way.base )
		{
			known.way = None;
		}
	}

	/// Greets every linked server that is due. Answers what changed.
	pub fn greet_all( &self ) -> Result<bool> {
		let mut is_new = false;
		for link in self.store.read( links::list )? {
			let before = self.status( &link.id );
			let is_due = lock( &self.known ).get( &link.id ).is_none_or( |known| {
				known.way.is_none() || known.looked.is_none_or( |at| at.elapsed() >= GREET_EVERY )
			});
			if is_due {
				let _ = self.connect( &link.id , None );
			}
			let now = self.status( &link.id );
			is_new |= before.through != now.through || before.problem != now.problem || before.shared != now.shared;
		}
		Ok( is_new )
	}

	/// This server has another name now: the others are to hear of it soon.
	pub fn greet_again( &self ) {
		lock( &self.known ).values_mut().for_each( |known| known.looked = None );
	}

	// -----------------------------------------------------------------------
	// Calls

	/// Sends a request until it is answered, and answers what is good.
	fn call( &self , place: &str , patience: Duration , ask: impl Fn( &Way ) -> Result<reqwest::RequestBuilder> ) -> Result<reqwest::Response> {
		let id = place.strip_prefix( PREFIX ).unwrap_or( place );
		let way = self.way( id )?;
		for _ in 0..WAITS {
			let request = ask( &way )?.header( PEER_HEADER , &way.token );
			let sent = RUNTIME.block_on( async { tokio::time::timeout( patience , request.send() ).await } );
			let answer = match sent {
				Ok( Ok( answer ) ) => answer,
				Ok( Err( err ) ) => {
					self.lose( id , &way );
					return Err( failed( format!( "the other server does not answer: {}" , reason( &err ) ) ) );
				}
				Err( _ ) => {
					self.lose( id , &way );
					return Err( failed( "the other server did not answer in time" ) );
				}
			};
			let status = answer.status();
			if status.is_success() {
				return Ok( answer );
			}
			if status == reqwest::StatusCode::TOO_MANY_REQUESTS {
				let wait = answer.headers().get( "retry-after" ).and_then( |wait| wait.to_str().ok()?.parse().ok() ).unwrap_or( 5 );
				std::thread::sleep( Duration::from_secs( u64::clamp( wait , 1 , 60 ) ) );
				continue;
			}
			let text = RUNTIME.block_on( whole( answer , 64 << 10 ) ).unwrap_or_default();
			return Err( self.refused( id , &way , status.as_u16() , said( &text ) ) );
		}
		Err( failed( "the other server had too many requests" ) )
	}

	/// What to do about an answer that is not a good one. Only a [`Failed`] is
	/// worth another try.
	fn refused( &self , id: &str , way: &Way , status: u16 , said: Option<String> ) -> anyhow::Error {
		match ( status , said ) {
			( 404 , _ ) => Failed { message: "the file is not there any more".into() , is_missing: true }.into(),
			( 401 , _ ) => {
				self.lose( id , way );
				conflict( "the other server ended this link" ).into()
			}
			( 413 , None ) if way.through == Through::Public => {
				refuse( 413 , "the public address of the other server takes no file this large: have the two reach each other on the LAN or through Tailscale" ).into()
			}
			( 400 | 403 | 409 | 410 | 413 , Some( said ) ) => refuse( if status == 413 { 413 } else { 409 } , format!( "the other server says: {said}" ) ).into(),
			( _ , said ) => {
				if said.is_none() {
					self.lose( id , way );
				}
				failed( format!( "the other server failed: {}" , said.unwrap_or_else( || format!( "status {status}" ) ) ) )
			}
		}
	}

	fn get<T: DeserializeOwned>( &self , place: &str , path: &str ) -> Result<T> {
		let answer = self.call( place , ANSWER_PATIENCE , |way| Ok( way.client.get( format!( "{}{path}" , way.base ) ) ) )?;
		read( answer )
	}

	/// The password of a repo of a linked server.
	pub fn password( &self , place: &str , repo: &str ) -> Result<String> {
		let path = format!( "/api/peer/repos/{repo}/open" );
		let answer = self.call( place , GREET_PATIENCE , |way| json( way.client.post( format!( "{}{path}" , way.base ) ) , &serde_json::json!( {} ) ) )?;
		Ok( read::<Opened>( answer )?.password )
	}

	// -----------------------------------------------------------------------
	// The files of their repos, in the terms of `Remotes`

	pub fn walk( &self , place: &str , path: &str ) -> Result<Vec<( String , u64 )>> {
		let Spot { repo , kind , id: None } = Spot::parse( path )? else { return Err( no_such() ) };
		let found: Vec<wire::RepoFile> = self.get( place , &format!( "/api/peer/repos/{repo}/files/{}" , kind.folder() ) )?;
		Ok( found.into_iter().map( |one| ( one.name , one.size ) ).collect() )
	}

	/// A repo there is not empty, and there is nothing else to list.
	pub fn list( &self , place: &str , path: &str ) -> Result<Vec<Entry>> {
		let size = self.stat( place , &format!( "{path}/config" ) )?;
		Ok( size.map( |size| Entry { name: "config".into() , is_folder: false , size: Some( size ) , modified: None , id: None } ).into_iter().collect() )
	}

	pub fn space( &self , place: &str , repo: &str ) -> Result<( Option<u64> , Option<u64> )> {
		let shared: Shared = self.get( place , &format!( "/api/peer/repos/{repo}" ) )?;
		let id = place.strip_prefix( PREFIX ).unwrap_or( place );
		let space = ( shared.total_bytes , shared.free_bytes );
		if let Some( known ) = lock( &self.known ).get_mut( id ) {
			known.shared.retain( |one| one.repo != repo );
			known.shared.push( shared );
		}
		Ok( space )
	}

	pub fn stat( &self , place: &str , path: &str ) -> Result<Option<u64>> {
		let file = Spot::parse( path )?.file()?;
		let found = self.call( place , ANSWER_PATIENCE , |way| Ok( way.client.head( format!( "{}{file}" , way.base ) ) ) );
		match found {
			Ok( answer ) => size_of( &answer ).map( Some ).ok_or_else( || failed( "the other server gave no size" ) ),
			Err( err ) if err.downcast_ref::<Failed>().is_some_and( |failed| failed.is_missing ) => Ok( None ),
			Err( err ) => Err( err ),
		}
	}

	pub fn open_part( &self , place: &str , path: &str , from: u64 , length: Option<u64> ) -> Result<Reading> {
		let file = Spot::parse( path )?.file()?;
		let query = match length {
			Some( length ) => format!( "?offset={from}&length={length}" ),
			None => format!( "?offset={from}" ),
		};
		let answer = self.call( place , ANSWER_PATIENCE , |way| Ok( way.client.get( format!( "{}{file}{query}" , way.base ) ) ) )?;
		Ok( Reading::new( answer ) )
	}

	/// Adds a file. The other server takes it whole or not at all.
	pub fn send( &self , file: &Path , place: &str , path: &str ) -> Result<()> {
		let to = Spot::parse( path )?.file()?;
		let size = std::fs::metadata( file )?.len();
		let answer = self.call( place , SEND_PATIENCE , |way| {
			let content = tokio::fs::File::from_std( std::fs::File::open( file )? );
			let body = reqwest::Body::wrap_stream( tokio_util::io::ReaderStream::with_capacity( content , 256 << 10 ) );
			let ask = way.client.post( format!( "{}{to}" , way.base ) ).header( "content-type" , "application/octet-stream" );
			Ok( ask.header( "content-length" , size ).body( body ) )
		})?;
		RUNTIME.block_on( whole( answer , 64 << 10 ) ).map( |_| () )
	}

	/// Has restic read a repo of a linked server, through a server of our own that
	/// only this computer can reach.
	pub fn tell_restic( self: &Arc<Self> , command: &mut Command , place: &str , repo: &str ) -> Result<()> {
		let id = place.strip_prefix( PREFIX ).unwrap_or( place );
		self.way( id )?;
		let proxy = {
			let mut proxy = lock( &self.proxy );
			match &*proxy {
				Some( proxy ) => proxy.clone(),
				None => proxy.insert( Arc::new( Proxy::start( Arc::downgrade( self ) )? ) ).clone(),
			}
		};
		command.args( [ "--repo" , &format!( "rest:http://127.0.0.1:{}/{id}/{repo}/" , proxy.port ) ] ).envs( proxy.environment() );
		Ok( () )
	}

	// -----------------------------------------------------------------------
	// What they did here

	/// Another server added a snapshot to this repo.
	pub fn touch( &self , repo: &str ) {
		lock( &self.touched ).insert( repo.to_string() );
	}

	pub fn take_touched( &self ) -> BTreeSet<String> {
		std::mem::take( &mut lock( &self.touched ) )
	}
}

/// What a path in a repo there stands for: `photos/data/ab/ab12…`.
struct Spot<'a> {
	repo: &'a str,
	kind: Kind,
	id: Option<&'a str>,
}

impl<'a> Spot<'a> {
	fn parse( path: &'a str ) -> Result<Spot<'a>> {
		let parts: Vec<&str> = path.split( '/' ).collect();
		let ( repo , kind , id ) = match parts[ .. ] {
			[ repo , "config" ] => ( repo , "config" , Some( "config" ) ),
			[ repo , kind ] => ( repo , kind , None ),
			[ repo , "data" , _ , id ] => ( repo , "data" , Some( id ) ),
			[ repo , kind , id ] => ( repo , kind , Some( id ) ),
			_ => return Err( no_such() ),
		};
		if !crate::restic::settings::valid_name( repo ) {
			return Err( no_such() );
		}
		Ok( Spot { repo , kind: Kind::parse( kind ).ok_or_else( no_such )? , id } )
	}

	fn file( &self ) -> Result<String> {
		let id = self.id.ok_or_else( no_such )?;
		Ok( format!( "/api/peer/repos/{}/files/{}/{id}" , self.repo , self.kind.folder() ) )
	}
}

fn no_such() -> anyhow::Error {
	invalid( "a linked server has only repos" ).into()
}

fn failed( message: impl Into<String> ) -> anyhow::Error {
	Failed { message: message.into() , is_missing: false }.into()
}

fn not_the_app() -> anyhow::Error {
	conflict( "what answered there is not the server that made the code" ).into()
}

/// An address someone typed, with a port. None for an empty one.
fn address_of( text: &str , port: u16 ) -> Result<Option<String>> {
	let text = text.trim().trim_start_matches( "https://" ).trim_end_matches( '/' );
	if text.is_empty() {
		return Ok( None );
	}
	if let Ok( whole ) = text.parse::<std::net::SocketAddr>() {
		return Ok( Some( whole.to_string() ) );
	}
	let address = text.parse::<std::net::IpAddr>();
	let address = address.map_err( |_| invalid_field( "address" , "address is an IP address, such as 192.168.1.5 or 192.168.1.5:32653" ) )?;
	Ok( Some( network::with_port( &address.to_string() , port ) ) )
}

/// The ways to try, the best first.
fn ways( reach: &Reach ) -> Vec<( String , Through )> {
	let mut all = Vec::new();
	// Without its certificate, nobody could tell that it is the one.
	if !reach.certificate.is_empty() {
		for address in &reach.addresses {
			let is_tailscale = address.parse::<std::net::SocketAddr>().is_ok_and( |address| network::is_tailscale( address.ip() ) );
			all.push( ( format!( "https://{address}" ) , if is_tailscale { Through::Tailscale } else { Through::Lan } ) );
		}
	}
	all.sort_by_key( |( _ , through )| *through == Through::Tailscale );
	if !reach.url.is_empty() {
		all.push( ( reach.url.clone() , Through::Public ) );
	}
	all
}

fn client( through: Through , certificate: &str ) -> Result<reqwest::Client> {
	let builder = reqwest::Client::builder()
		.user_agent( "restic-browser" )
		.connect_timeout( CONNECT_PATIENCE )
		.tcp_keepalive( Duration::from_secs( 30 ) )
		.redirect( reqwest::redirect::Policy::none() )
		.http1_only()
		.no_proxy();
	Ok( match through {
		Through::Public => builder.https_only( true ).build()?,
		_ => builder.tls_backend_preconfigured( tls::pinned( certificate )? ).build()?,
	})
}

fn json( ask: reqwest::RequestBuilder , body: &impl Serialize ) -> Result<reqwest::RequestBuilder> {
	Ok( ask.header( "content-type" , "application/json" ).body( serde_json::to_vec( body )? ) )
}

/// A short answer, whatever its status.
async fn answered( ask: reqwest::RequestBuilder ) -> Result<( reqwest::StatusCode , Vec<u8> )> {
	let work = async {
		let answer = ask.send().await.map_err( |err| anyhow::anyhow!( reason( &err ) ) )?;
		Ok( ( answer.status() , whole( answer , 1 << 20 ).await? ) )
	};
	tokio::time::timeout( GREET_PATIENCE , work ).await.map_err( |_| anyhow::anyhow!( "no answer in time" ) )?
}

fn put_first( addresses: &mut Vec<String> , address: &str ) {
	addresses.retain( |one| one != address );
	addresses.insert( 0 , address.to_string() );
}

async fn whole( answer: reqwest::Response , most: usize ) -> Result<Vec<u8>> {
	tokio::time::timeout( ANSWER_PATIENCE , pieces( answer , most ) ).await.map_err( |_| failed( "the other server answers too slowly" ) )?
}

async fn pieces( mut answer: reqwest::Response , most: usize ) -> Result<Vec<u8>> {
	let mut all = Vec::new();
	loop {
		let next = tokio::time::timeout( READ_PATIENCE , answer.chunk() ).await.map_err( |_| failed( "the other server stopped sending" ) )?;
		let Some( piece ) = next.map_err( |err| failed( format!( "the answer was cut off: {}" , reason( &err ) ) ) )? else { return Ok( all ) };
		if all.len() + piece.len() > most {
			return Err( failed( "the answer is too long" ) );
		}
		all.extend_from_slice( &piece );
	}
}

fn read<T: DeserializeOwned>( answer: reqwest::Response ) -> Result<T> {
	let text = RUNTIME.block_on( whole( answer , MOST_ANSWER ) )?;
	serde_json::from_slice( &text ).map_err( |_| failed( "the other server's answer does not read" ) )
}

fn size_of( answer: &reqwest::Response ) -> Option<u64> {
	answer.headers().get( wire::SIZE_HEADER )?.to_str().ok()?.parse().ok()
}

/// The words in a refusal of this app.
fn said( text: &[ u8 ] ) -> Option<String> {
	let answer: serde_json::Value = serde_json::from_slice( text ).ok()?;
	Some( answer[ "error" ].as_str()?.chars().filter( |c| !c.is_control() ).take( 300 ).collect() )
}

/// What went wrong at the bottom of it, without an address.
fn reason( err: &reqwest::Error ) -> String {
	if err.is_timeout() {
		return "no answer in time".into();
	}
	let mut last: &dyn std::error::Error = err;
	while let Some( next ) = last.source() {
		last = next;
	}
	last.to_string().chars().take( 200 ).collect()
}

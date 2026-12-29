//! Two servers, each with its own link port and its own data, on this computer.

use std::fs;
use std::net::SocketAddr;
use std::path::PathBuf;
use std::sync::Arc;

use super::messages::{ HELLO , Join , PEER_HEADER };
use super::*;
use crate::app::{ App , Parts };
use crate::assets::Assets;
use crate::config::{ Layout , Location , decode , live::Live };
use crate::db::{ CONTROL_MIGRATIONS , Options };
use crate::encryption::Key;
use crate::errors::Refusal;
use crate::instances::Registry;
use crate::language::Language;
use crate::models::merges::{ self , Merge , Part , State };

use crate::restic::map::tests::{ clone , restic };
use crate::restic::library::{ FreshRepo , NewRepo };
use crate::restic::store::Name;

struct Server {
	folder: tempfile::TempDir,
	app: Arc<App>,
	address: SocketAddr,
	/// Closes the link port when it is dropped.
	stop: tokio::sync::watch::Sender<bool>,
}

impl Server {
	fn new() -> Server {
		let folder = tempfile::tempdir().unwrap();
		let at = |below: &str| folder.path().join( below );
		for one in [ "config" , "slots/1" , "state" ] {
			fs::create_dir_all( at( one ) ).unwrap();
		}
		let port = std::net::TcpListener::bind( "127.0.0.1:0" ).unwrap().local_addr().unwrap().port();
		let text = format!(
			"server:\n  app_dir: {}\ndocker:\n  slots_dir: {}\n  rclone_dir: \"\"\n  link_address: 127.0.0.1\n  link_port: {port}\n",
			at( "state" ).display(),
			at( "slots" ).display()
		);
		let file = at( "config/config.yaml" );
		fs::write( &file , &text ).unwrap();
		let location = Location::of( file );
		let live = Live::new( &location , text.clone() , decode( &text ).unwrap() );
		let layout = Layout::resolve( &location , live.boot() );
		layout.create_dirs().unwrap();
		let key = Key::random();
		let options = Options { root: key.clone() , encrypt: true , migrations: CONTROL_MIGRATIONS };
		let control = Arc::new( Store::open( &layout.control_database() , &options ).unwrap() );
		let instances = Registry::load( control , &layout.app_dir , key.clone() , true , 4 ).unwrap();
		let app = Arc::new( App::new( Parts { live , layout , key , instances , assets: Assets::new( None ) , language: Language::load( &[] ).unwrap() , reload: None } ) );
		let ( stop , stopping ) = tokio::sync::watch::channel( false );
		let ( address , _ ) = RUNTIME.block_on( listener::open( &app , stopping ) ).unwrap().unwrap();
		Server { folder , app , address , stop }
	}

	fn links( &self ) -> &Arc<Links> {
		&self.app.restic.remotes.links
	}

	fn id( &self ) -> String {
		self.links().own().unwrap().id
	}

	/// What this one calls the repos of that one.
	fn place( &self ) -> String {
		format!( "{PREFIX}{}" , self.id() )
	}

	fn slot( &self , below: &str ) -> PathBuf {
		self.folder.path().join( "slots/1" ).join( below )
	}

	/// Adds a repo with nothing in it.
	fn create( &self , name: &str ) {
		let fresh = FreshRepo { name , remote: "" , slot: 1 , folder: "" , password: "test-only" , accepts_backups: false };
		self.app.restic.create( &fresh ).unwrap();
	}

	/// Adds a repo with the snapshots of a test repo.
	fn add_test_repo( &self , of: &str , name: &str ) {
		clone( of , &self.slot( name ) );
		let new = NewRepo { name , remote: "" , path: &format!( "1/{name}" ) , password: "test-only" , view: "merged" , missing_files: "grey" };
		self.app.restic.add( &new ).unwrap();
	}

	fn share( &self , with: &Server , repo: &str , can_add: bool ) {
		let share = self.app.restic.share( repo , can_add ).unwrap();
		self.store().write( |tx| links::set_shares( tx , &with.id() , &[ share ] ) ).unwrap();
		with.links().connect( &self.id() , None ).unwrap();
	}

	/// Adds a repo of another server, as the Servers screen does.
	fn take( &self , from: &Server , repo: &str , name: &str ) {
		let place = from.place();
		let password = self.links().password( &place , repo ).unwrap();
		let new = NewRepo { name , remote: &place , path: repo , password: &password , view: "merged" , missing_files: "grey" };
		self.app.restic.add( &new ).unwrap();
	}

	fn store( &self ) -> Arc<Store> {
		self.app.instances.control().store
	}

	fn copy( &self , from: &str , into: &str , at: &str ) -> String {
		let part = Part { repo: from.into() , ..Part::default() };
		let copy = Merge { kind: merges::Kind::Copy , target: into.into() , parts: vec![ part ] , at: Some( at.into() ) , zone: "UTC".into() , ..Merge::default() };
		self.store().write( |tx| {
			let id = merges::add( tx , copy )?.id;
			merges::change( tx , &id , |copy| {
				( copy.state , copy.retry_at ) = ( State::Done , copy.started_at );
				Ok( () )
			})
		}).unwrap().id
	}

	fn merge( &self , id: &str ) -> Merge {
		self.store().read( |tx| merges::get( tx , id ) ).unwrap()
	}

	/// It is time for a daily copy.
	fn make_due( &self , id: &str ) {
		self.store().write( |tx| merges::change( tx , id , |copy| {
			copy.retry_at = copy.started_at;
			Ok( () )
		})).unwrap();
	}

	fn run( &self ) -> State {
		self.app.restic.run_merge( Box::new( || {} ) ).unwrap()
	}
}

fn linked() -> ( Server , Server ) {
	let ( a , b ) = ( Server::new() , Server::new() );
	let ( code , _ ) = a.links().make_code().unwrap();
	b.links().join( &code , "" ).unwrap();
	( a , b )
}

fn status<T>( result: Result<T> ) -> u16 {
	let err = result.err().unwrap();
	err.downcast_ref::<Refusal>().unwrap_or_else( || panic!( "{err:#}" ) ).status
}

fn snapshots( folder: &std::path::Path ) -> usize {
	fs::read_dir( folder.join( "snapshots" ) ).unwrap().count()
}

#[test]
fn a_code_links_two_servers_once() {
	let ( a , b ) = ( Server::new() , Server::new() );
	let ( code , _ ) = a.links().make_code().unwrap();
	assert_eq!( status( a.links().join( &code , "" ) ) , 400 );
	b.links().join( &code , "" ).unwrap();
	assert_eq!( b.links().status( &a.id() ).through , Some( Through::Lan ) );
	a.links().connect( &b.id() , None ).unwrap();
	assert_eq!( a.links().status( &b.id() ).address , b.address.to_string() );
	// Another one with the same code, and the same one again with a new code.
	let c = Server::new();
	assert_eq!( status( c.links().join( &code , "" ) ) , 409 );
	assert!( c.store().read( links::list ).unwrap().is_empty() );
	assert_eq!( status( b.links().join( &a.links().make_code().unwrap().0 , "" ) ) , 409 );
	// Ended by one, it is ended on both.
	b.links().unlink( &a.id() ).unwrap();
	assert!( a.store().read( links::list ).unwrap().is_empty() );
	assert!( a.links().connect( &b.id() , None ).is_err() );
}

#[test]
fn a_server_with_another_certificate_is_not_believed() {
	let ( a , b , c ) = ( Server::new() , Server::new() , Server::new() );
	let ( code , _ ) = a.links().make_code().unwrap();
	let mut join = Join::from_code( &code ).unwrap();
	// Somebody else sits at the address of the code.
	join.reach.addresses = vec![ c.address.to_string() ];
	assert_eq!( status( b.links().join( &join.code() , "" ) ) , 503 );
	// The code still works, at the right one.
	b.links().join( &code , "" ).unwrap();
}

#[test]
fn another_address_is_used_when_one_does_not_answer() {
	let ( a , b ) = ( Server::new() , Server::new() );
	let ( code , _ ) = a.links().make_code().unwrap();
	let mut join = Join::from_code( &code ).unwrap();
	join.reach.addresses.insert( 0 , "127.0.0.1:9".into() );
	b.links().join( &join.code() , "" ).unwrap();
	assert_eq!( b.links().status( &a.id() ).address , a.address.to_string() );
	// One that was typed comes first, and has to be the same server.
	let c = Server::new();
	let ( code , _ ) = a.links().make_code().unwrap();
	assert_eq!( status( c.links().join( &code , "somewhere" ) ) , 400 );
	c.links().join( &code , &a.address.to_string() ).unwrap();
	// It is kept, whatever the other server says of itself.
	c.store().write( |tx| links::heard( tx , &a.id() , &Reach { addresses: vec![ "127.0.0.1:9".into() ] , ..a.links().reach().unwrap() } ) ).unwrap();
	c.links().connect( &a.id() , None ).unwrap();
	assert_eq!( c.links().status( &a.id() ).address , a.address.to_string() );
}

#[test]
fn the_link_port_serves_nothing_but_linked_servers() {
	let ( a , b ) = linked();
	let client = reqwest::Client::builder().tls_backend_preconfigured( tls::anyone().unwrap() ).no_proxy().build().unwrap();
	let get = |path: &str , token: &str| {
		let ask = client.get( format!( "https://{}{path}" , a.address ) ).header( PEER_HEADER , token ).header( "cf-connecting-ip" , "1.2.3.4" );
		RUNTIME.block_on( async { let answer = ask.send().await.unwrap(); ( answer.status().as_u16() , answer.text().await.unwrap() ) } )
	};
	assert_eq!( get( HELLO , "" ).0 , 200 );
	assert!( !get( HELLO , "" ).1.contains( "address" ) );
	for path in [ "/" , "/index.html" , "/api/session" , "/api/owner/servers" , "/api/client/hello" , "/api/peer/../owner/servers" , "//api/owner/servers" ] {
		assert_eq!( get( path , "" ).0 , 404 , "{path}" );
	}
	for token in [ "" , "wrong" , "wrong.token" ] {
		assert_eq!( get( "/api/peer/repos/Alpha" , token ).0 , 401 );
	}
	// What b sends, and nothing is shared with it.
	let token = b.store().read( |tx| links::opened( tx , &a.id() ) ).unwrap().token;
	assert_eq!( get( "/api/peer/repos/Alpha" , &token ).0 , 403 );
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn a_share_says_what_a_linked_server_may_do() {
	let ( a , b ) = linked();
	a.add_test_repo( "alpha" , "Alpha" );
	let place = a.place();
	assert_eq!( status( b.links().password( &place , "Alpha" ) ) , 409 );
	a.share( &b , "Alpha" , false );
	b.take( &a , "Alpha" , "FromA" );
	let library = &b.app.restic;
	let repo = library.get( "FromA" ).unwrap();
	assert_eq!( library.refresh( &repo , &|| {} ).unwrap().is_some() , true );
	assert!( repo.is_linked() && repo.is_connected() );
	library.runner.check( &repo.folder().unwrap() , &repo.password() , &Default::default() ).unwrap();

	// To read only.
	let content = b"some file".to_vec();
	let name = Name::new( "index" , &crate::encryption::sha256_hex( &content ) ).unwrap();
	let add = |content: &[ u8 ]| b.links().send( &{ let file = b.folder.path().join( "file" ); fs::write( &file , content ).unwrap(); file } , &place , &format!( "Alpha/{}" , name.below() ) );
	assert!( repo.folder().unwrap().check_writable().is_err() );
	assert_eq!( status( add( &content ) ) , 409 );
	a.share( &b , "Alpha" , true );
	assert!( repo.folder().unwrap().check_writable().is_ok() );
	// A file is what its name says, and is never replaced or deleted.
	assert!( add( b"something else" ).is_err() );
	assert!( !a.slot( "Alpha" ).join( name.below() ).exists() );
	add( &content ).unwrap();
	assert_eq!( fs::read( a.slot( "Alpha" ).join( name.below() ) ).unwrap() , content );
	let _ = add( b"something else" );
	assert_eq!( fs::read( a.slot( "Alpha" ).join( name.below() ) ).unwrap() , content );
	assert_eq!( status( b.app.restic.remotes.delete( &place , &format!( "Alpha/{}" , name.below() ) ) ) , 409 );
	assert_eq!( status( b.links().send( &b.folder.path().join( "file" ) , &place , &format!( "Alpha/locks/{}" , name.id() ) ) ) , 409 );
	assert!( b.links().send( &b.folder.path().join( "file" ) , &place , "Alpha/config" ).is_err() );
	// Only a repo of its own can be shared on.
	assert_eq!( status( b.app.restic.share( "FromA" , false ) ) , 409 );

	// Another repo is there now.
	fs::rename( a.slot( "Alpha" ) , a.slot( "gone" ) ).unwrap();
	clone( "beta" , &a.slot( "Alpha" ) );
	a.app.restic.remotes.links.connect( &b.id() , None ).unwrap();
	assert!( b.links().walk( &place , "Alpha/snapshots" ).is_err() );
	fs::remove_dir_all( a.slot( "Alpha" ) ).unwrap();
	fs::rename( a.slot( "gone" ) , a.slot( "Alpha" ) ).unwrap();
	a.app.restic.follow_mounts( &|| {} ).unwrap();
	assert!( b.links().walk( &place , "Alpha/snapshots" ).is_ok() );
	// No link, no files.
	a.links().forget( &b.id() ).unwrap();
	assert_eq!( status( b.links().walk( &place , "Alpha/snapshots" ) ) , 409 );
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn daily_copies_both_ways_take_turns_and_make_nothing_twice() {
	let ( a , b ) = linked();
	a.add_test_repo( "alpha" , "Alpha" );
	b.add_test_repo( "beta" , "Beta" );
	a.share( &b , "Alpha" , true );
	b.take( &a , "Alpha" , "FromA" );
	let ( of_a , of_b ) = ( snapshots( &a.slot( "Alpha" ) ) , snapshots( &b.slot( "Beta" ) ) );
	let there = b.copy( "FromA" , "Beta" , "03:00" );
	let back = b.copy( "Beta" , "FromA" , "03:00" );
	assert_eq!( b.run() , State::Done );
	// One went, and the other waited for its turn.
	assert_eq!( [ &there , &back ].iter().filter( |id| b.merge( id ).last_success.is_some() ).count() , 1 );
	assert_eq!( b.run() , State::Done );
	assert!( b.merge( &there ).last_success.is_some() && b.merge( &back ).last_success.is_some() );
	for _ in 0..2 {
		assert_eq!( snapshots( &a.slot( "Alpha" ) ) , of_a + of_b );
		assert_eq!( snapshots( &b.slot( "Beta" ) ) , of_a + of_b );
		for id in [ &there , &back ] {
			b.make_due( id );
			b.run();
			assert_eq!( ( b.merge( id ).state , b.merge( id ).problem.as_str() ) , ( State::Done , "" ) );
		}
	}
	assert_eq!( a.links().take_touched().len() , 1 );

	// A new snapshot comes over, and only that.
	restic( &a.slot( "Alpha" ) , &[ "backup" , "--host" , "a" , &format!( "{}/config" , a.folder.path().display() ) ] );
	b.make_due( &there );
	b.run();
	b.make_due( &back );
	b.run();
	assert_eq!( snapshots( &a.slot( "Alpha" ) ) , of_a + of_b + 1 );
	assert_eq!( snapshots( &b.slot( "Beta" ) ) , of_a + of_b + 1 );
	for repo in [ a.slot( "Alpha" ) , b.slot( "Beta" ) ] {
		restic( &repo , &[ "check" , "--read-data" ] );
	}
	// Its time of the day comes again tomorrow.
	assert!( !b.merge( &there ).is_due() && b.merge( &there ).next().is_some() );
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn a_daily_copy_tries_again_and_lets_others_go_first() {
	let ( a , b ) = linked();
	a.add_test_repo( "alpha" , "Alpha" );
	b.add_test_repo( "beta" , "Beta" );
	b.create( "Own" );
	a.share( &b , "Alpha" , false );
	b.take( &a , "Alpha" , "FromA" );
	let far = b.copy( "FromA" , "Own" , "03:00" );
	// The other server goes away.
	a.stop.send( true ).unwrap();
	a.links().forget( &b.id() ).unwrap();
	b.run();
	let one = b.merge( &far );
	assert_eq!( one.state , State::Failed );
	assert!( one.retry_at.is_some() && !one.is_due() , "{}" , one.problem );
	// It does not hold up what needs its repos.
	let near = b.copy( "Beta" , "Own" , "03:00" );
	assert_eq!( b.run() , State::Done );
	assert!( b.merge( &near ).last_success.is_some() );
	b.app.restic.remove( "FromA" ).unwrap();
	assert_eq!( b.merge( &far ).at , None );
}

#[test]
fn a_linked_server_gets_so_many_answers_at_once() {
	let ( a , b ) = linked();
	let turns = &a.links().turns;
	let mut held: Vec<_> = ( 0..MOST_TURNS ).map( |_| turns.take( &b.id() ).unwrap() ).collect();
	assert!( turns.take( &b.id() ).is_none() );
	assert!( turns.take( "another" ).is_some() );
	held.pop();
	assert!( turns.take( &b.id() ).is_some() );
	drop( held );
	assert!( lock( &turns.0 ).is_empty() );
}

#[test]
fn a_stranger_is_answered_before_the_body_is_there() {
	use tokio::io::{ AsyncReadExt , AsyncWriteExt };
	let ( a , b ) = linked();
	let ask = |path: &str , token: &str| RUNTIME.block_on( async {
		let connector = tokio_rustls::TlsConnector::from( Arc::new( tls::anyone().unwrap() ) );
		let stream = tokio::net::TcpStream::connect( a.address ).await.unwrap();
		let mut stream = connector.connect( rustls::pki_types::ServerName::from( a.address.ip() ) , stream ).await.unwrap();
		let head = format!( "POST {path} HTTP/1.1\r\nhost: a\r\n{PEER_HEADER}: {token}\r\ncontent-length: 1000000\r\n\r\nsome" );
		stream.write_all( head.as_bytes() ).await.unwrap();
		let mut answer = [ 0; 12 ];
		let got = tokio::time::timeout( Duration::from_secs( 10 ) , stream.read_exact( &mut answer ) ).await;
		got.ok().map( |got| { got.unwrap(); String::from_utf8_lossy( &answer ).to_string() } )
	});
	assert_eq!( ask( "/api/peer/greet" , "wrong.token" ).unwrap() , "HTTP/1.1 401" );
	// The one that is linked is waited for.
	let token = b.store().read( |tx| links::opened( tx , &a.id() ) ).unwrap().token;
	assert!( ask( "/api/peer/greet" , &token ).is_none() );
}

#[test]
fn one_address_does_not_take_every_connection() {
	let ( a , b ) = linked();
	let held: Vec<_> = ( 0..80 ).map( |_| std::net::TcpStream::connect( a.address ).unwrap() ).collect();
	assert!( b.links().connect( &a.id() , None ).is_err() );
	drop( held );
	let until = std::time::Instant::now() + Duration::from_secs( 15 );
	while b.links().connect( &a.id() , None ).is_err() {
		assert!( std::time::Instant::now() < until );
		std::thread::sleep( Duration::from_millis( 200 ) );
	}
}

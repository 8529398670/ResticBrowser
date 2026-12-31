//! Repos and clones on a WebDAV server that rclone itself plays, which can go
//! away: `cargo test restic:: -- --ignored`.

use std::fs;
use std::net::TcpListener;
use std::path::{ Path , PathBuf };
use std::process::{ Child , Command , Stdio };
use std::time::{ Duration , Instant };

use super::super::importing;
use super::super::library::{ FreshRepo , NewRepo };
use super::super::map::tests::clone;
use super::super::moving;
use super::*;
use crate::config::Config;
use crate::db::{ CONTROL_MIGRATIONS , Options , Store };
use crate::encryption::Key;
use crate::errors::Refusal;
use crate::remotes::config as sections;

struct Setup {
	folder: tempfile::TempDir,
	library: Arc<Library>,
	port: u16,
	server: Option<Child>,
}

impl Drop for Setup {
	fn drop( &mut self ) {
		self.unplug();
		self.library.remotes.stop();
	}
}

impl Setup {
	/// Two drives with alpha on the first, and a remote named nas.
	fn new() -> Setup {
		let folder = tempfile::tempdir().unwrap();
		let at = |below: &str| folder.path().join( below );
		for one in [ "slots/1" , "slots/2/other" , "remote" ] {
			fs::create_dir_all( at( one ) ).unwrap();
		}
		clone( "alpha" , &at( "slots/1/RESTIC/Alpha" ) );
		let key = Key::random();
		let options = Options { root: key.clone() , encrypt: true , migrations: CONTROL_MIGRATIONS };
		let store = Arc::new( Store::open( &at( "control.db" ) , &options ).unwrap() );
		let mut config = Config::defaults();
		config.docker.slots_dir = at( "slots" ).display().to_string();
		config.docker.rclone_dir = at( "rclone" ).display().to_string();
		let library = Arc::new( Library::open( &config , &at( "app" ) , &key , store ) );
		let new = NewRepo { name: "Alpha" , remote: "" , path: "1/RESTIC/Alpha" , password: "test-only" , view: "merged" , missing_files: "grey" };
		let repo = library.add( &new ).unwrap();
		library.refresh( &repo , &|| {} ).unwrap();
		let port = TcpListener::bind( "127.0.0.1:0" ).unwrap().local_addr().unwrap().port();
		let text = format!( "[nas]\ntype = webdav\nvendor = rclone\nurl = http://127.0.0.1:{port}\n" );
		library.remotes.save( &sections::read( &text ).unwrap() , "" , true ).unwrap();
		let mut setup = Setup { folder , library , port , server: None };
		setup.plug();
		setup
	}

	fn plug( &mut self ) {
		let mut command = Command::new( "rclone" );
		command.args( [ "serve" , "webdav" , "--config" , "/dev/null" , "--dir-cache-time" , "1s" , "--addr" ] );
		command.arg( format!( "127.0.0.1:{}" , self.port ) ).arg( self.remote( "" ) );
		self.server = Some( command.stdout( Stdio::null() ).stderr( Stdio::null() ).spawn().unwrap() );
		let until = Instant::now() + Duration::from_secs( 15 );
		while std::net::TcpStream::connect( ( "127.0.0.1" , self.port ) ).is_err() {
			assert!( Instant::now() < until );
			std::thread::sleep( Duration::from_millis( 20 ) );
		}
	}

	fn unplug( &mut self ) {
		if let Some( mut server ) = self.server.take() {
			server.kill().unwrap();
			server.wait().unwrap();
		}
	}

	fn remote( &self , below: &str ) -> PathBuf {
		self.folder.path().join( "remote" ).join( below )
	}

	fn slot( &self , below: &str ) -> PathBuf {
		self.folder.path().join( "slots" ).join( below )
	}

	fn add( &self , remote: &str , slot: u32 , folder: &str ) -> Result<String> {
		let wanted = Wanted { repo: "Alpha" , remote , slot , folder , at: Some( "03:00".into() ) , zone: "UTC" };
		self.library.add_clone( wanted ).map( |one| one.id )
	}

	fn go( &self ) -> Result<String> {
		self.library.run_clones( Arc::new( || {} ) )
	}

	fn one( &self , id: &str ) -> RepoClone {
		self.library.store.read( |tx| clones::get( tx , id ) ).unwrap()
	}

	fn moves( &self ) -> String {
		self.library.run_moves( Arc::new( || {} ) ).unwrap()
	}
}

fn status<T>( result: Result<T> ) -> u16 {
	result.err().unwrap().downcast_ref::<Refusal>().unwrap().status
}

fn restic( repo: &Path , arguments: &[ &str ] ) {
	let mut command = Command::new( "restic" );
	command.args( [ "-q" , "--no-cache" , "--password-command" , "echo test-only" , "-r" ] ).arg( repo ).args( arguments );
	let ended = command.output().unwrap();
	assert!( ended.status.success() , "{}" , String::from_utf8_lossy( &ended.stderr ) );
}

fn names( repo: &Path ) -> Vec<String> {
	let mut all: Vec<String> = Files::from( repo ).all().unwrap().iter().map( |( name , size )| format!( "{} {size}" , label( name ) ) ).collect();
	all.sort();
	all
}

#[test]
#[ignore = "needs restic, rclone and scripts/make_test_repos.sh"]
fn a_clone_on_a_remote_is_made_once_and_then_gets_what_is_new() {
	let mut setup = Setup::new();
	let source = setup.slot( "1/RESTIC/Alpha" );
	let clone = setup.remote( "off site/Alpha" );
	for ( remote , slot , folder , code ) in [ ( "none" , 1 , "x" , 404 ) , ( "" , 2 , "other" , 409 ) , ( "" , 1 , "RESTIC/Alpha/x" , 400 ) , ( "nas" , 1 , "../x" , 400 ) , ( "nas" , 1 , "" , 400 ) ] {
		assert_eq!( status( setup.add( remote , slot , folder ) ) , code , "{remote} {folder}" );
	}
	let id = setup.add( "nas" , 1 , "off site/Alpha" ).unwrap();
	assert_eq!( status( setup.add( "nas" , 1 , "off site/Alpha" ) ) , 409 );
	setup.go().unwrap();
	let one = setup.one( &id );
	assert_eq!( ( one.state , one.is_whole , one.problem.as_str() ) , ( State::Done , true , "" ) );
	assert!( one.last_success.is_some() && one.next().is_some() );
	assert_eq!( names( &source ) , names( &clone ) );
	restic( &clone , &[ "check" , "--read-data" ] );
	// It is up to date, so there is nothing to do until tomorrow.
	assert_eq!( setup.go().unwrap() , "nothing to clone" );

	// Only what is new is sent.
	fs::write( setup.slot( "2/new.txt" ) , "new" ).unwrap();
	restic( &source , &[ "backup" , setup.slot( "2/new.txt" ).to_str().unwrap() ] );
	setup.library.start_clone( &id ).unwrap();
	setup.go().unwrap();
	let one = setup.one( &id );
	assert_eq!( one.state , State::Done , "{}" , one.problem );
	assert!( ( 3..=4 ).contains( &one.sent_files ) , "{}" , one.sent_files );
	assert_eq!( names( &source ) , names( &clone ) );
	restic( &clone , &[ "check" , "--read-data" ] );

	// Without the remote it waits, and is not tried again at once.
	setup.unplug();
	setup.library.start_clone( &id ).unwrap();
	setup.go().unwrap();
	let one = setup.one( &id );
	assert_eq!( one.state , State::Waiting , "{}" , one.problem );
	assert!( one.retry_at.is_some() && !one.is_due() );
	setup.plug();
	setup.library.start_clone( &id ).unwrap();
	setup.go().unwrap();
	assert_eq!( setup.one( &id ).state , State::Done );

	// A remote in use stays, and so does what is not restic's.
	let check = |setup: &Setup| setup.library.store.read( |tx| clones::check_remote_free( tx , "nas" ) );
	assert_eq!( status( check( &setup ) ) , 409 );
	fs::write( clone.join( "mine.txt" ) , "mine" ).unwrap();
	assert!( setup.library.remove_clone( &id , true ).unwrap() );
	setup.moves();
	assert!( check( &setup ).is_ok() && setup.library.get( "Alpha" ).unwrap().kept().is_empty() );
	assert!( names( &clone ).is_empty() && clone.join( "mine.txt" ).exists() && !clone.join( "config" ).exists() );
	assert!( source.join( "config" ).exists() );
}

#[test]
#[ignore = "needs restic, rclone and scripts/make_test_repos.sh"]
fn a_clone_is_never_taken_for_the_repo_and_can_stay() {
	let setup = Setup::new();
	let id = setup.add( "" , 2 , "clones/Alpha" ).unwrap();
	setup.go().unwrap();
	assert_eq!( setup.one( &id ).state , State::Done );
	fs::rename( setup.slot( "1" ) , setup.folder.path().join( "away" ) ).unwrap();
	setup.library.drives();
	assert!( !setup.library.get( "Alpha" ).unwrap().is_connected() );
	fs::rename( setup.folder.path().join( "away" ) , setup.slot( "1" ) ).unwrap();
	setup.library.drives();
	assert!( setup.library.get( "Alpha" ).unwrap().is_connected() );
	// A damaged file of the repo is said, and never cloned.
	let pack = Files::from( setup.slot( "1/RESTIC/Alpha" ) ).all().unwrap().into_iter().find( |( name , _ )| name.kind == super::super::store::Kind::Data ).unwrap().0;
	let below = pack.below();
	let ( here , there ) = ( setup.slot( "1/RESTIC/Alpha" ).join( &below ) , setup.slot( "2/clones/Alpha" ).join( &below ) );
	let good = fs::read( &here ).unwrap();
	fs::remove_file( &there ).unwrap();
	fs::remove_file( &here ).unwrap();
	fs::write( &here , vec![ 0; good.len() ] ).unwrap();
	setup.library.start_clone( &id ).unwrap();
	assert!( setup.go().unwrap_err().to_string().contains( "damaged" ) );
	assert!( !there.exists() );
	fs::write( &here , &good ).unwrap();
	setup.library.start_clone( &id ).unwrap();
	setup.go().unwrap();
	assert_eq!( fs::read( &there ).unwrap() , good );
	// Without its files being deleted, it is an old copy of the repo.
	assert!( !setup.library.remove_clone( &id , false ).unwrap() );
	assert_eq!( setup.library.get( "Alpha" ).unwrap().kept().len() , 1 );
	setup.library.delete_kept( "Alpha" , "" , "2/clones/Alpha" ).unwrap();
	setup.moves();
	assert!( !setup.slot( "2/clones/Alpha" ).exists() && setup.slot( "1/RESTIC/Alpha/config" ).exists() );
}

#[test]
#[ignore = "needs restic, rclone and scripts/make_test_repos.sh"]
fn a_repo_lives_on_a_remote() {
	let mut setup = Setup::new();
	let library = setup.library.clone();
	fs::create_dir_all( setup.slot( "2/Photos/in/there" ) ).unwrap();
	fs::write( setup.slot( "2/Photos/in/there/a.bin" ) , vec![ 7; 3_000_000 ] ).unwrap();
	fs::write( setup.slot( "2/Photos/b.txt" ) , "words" ).unwrap();
	let fresh = |name| FreshRepo { name , remote: "nas" , slot: 1 , folder: "backups" , password: "test-only" , accepts_backups: true };
	let repo = library.create( &fresh( "Far" ) ).unwrap();
	assert!( repo.is_connected() && repo.far().is_some() );
	assert_eq!( status( library.create( &fresh( "Far" ) ) ) , 409 );
	let excludes = Vec::new();
	let import = importing::Wanted { name: "Test" , remote: "" , folder: "2/Photos" , repo: "Far" , put: "/p" , excludes , skip: Vec::new() , rename: true , at: None , zone: "UTC" };
	let import = library.add_import( import ).unwrap().id;
	assert!( library.run_imports( Arc::new( || {} ) ).unwrap().contains( "done" ) );
	let there = setup.remote( "backups/Far" );
	restic( &there , &[ "check" , "--read-data" ] );
	library.refresh( &repo , &|| {} ).unwrap();
	assert_eq!( library.get( "Far" ).unwrap().problem() , None );
	let snapshots = |name: &str| {
		let repo = library.get( name ).unwrap();
		let index = repo.index.as_ref().unwrap();
		index.store.read( |tx| index.snapshots( tx ) ).unwrap().len()
	};
	assert_eq!( snapshots( "Far" ) , 1 );

	assert!( library.make_map( &library.get( "Far" ).unwrap() , 3 , &|| {} ).unwrap().is_some() );

	// It is away after two tries, and back by itself. After a restart it is
	// known again.
	setup.unplug();
	let far = repo.far().unwrap();
	assert!( far.look().is_err() && repo.is_connected() );
	assert!( far.look().is_err() && !repo.is_connected() );
	setup.plug();
	far.look().unwrap();
	assert!( repo.is_connected() );
	let again = NewRepo { name: "Again" , remote: "nas" , path: "backups/Far" , password: "test-only" , view: "merged" , missing_files: "grey" };
	assert_eq!( status( library.add( &again ) ) , 409 );
	library.remove_import( &import ).unwrap();
	library.remove( "Far" ).unwrap();
	assert_eq!( status( library.add( &NewRepo { path: "backups/none" , ..again } ) ) , 409 );
	let again = NewRepo { name: "Again" , remote: "nas" , path: "backups/Far" , password: "test-only" , view: "merged" , missing_files: "grey" };
	let repo = library.add( &again ).unwrap();
	library.refresh( &repo , &|| {} ).unwrap();
	assert_eq!( snapshots( "Again" ) , 1 );

	// To a drive, and back.
	let before = names( &there );
	let to = |remote , slot , folder| moving::Wanted { repo: "Again" , remote , slot , folder , keep_old: false };
	library.move_repo( &to( "" , 2 , "moved/Again" ) ).unwrap();
	setup.moves();
	assert_eq!( names( &setup.slot( "2/moved/Again" ) ) , before );
	assert!( !there.exists() && library.get( "Again" ).unwrap().is_connected() );
	library.move_repo( &to( "nas" , 1 , "new/Again" ) ).unwrap();
	setup.moves();
	assert_eq!( names( &setup.remote( "new/Again" ) ) , before );
	assert!( !setup.slot( "2/moved/Again" ).exists() );
	let repo = library.get( "Again" ).unwrap();
	assert!( repo.is_connected() && repo.far().is_some() );
	let out = tempfile::tempdir().unwrap();
	restic( &setup.remote( "new/Again" ) , &[ "restore" , "latest" , "--target" , out.path().to_str().unwrap() ] );
	assert_eq!( fs::read( out.path().join( "p/in/there/a.bin" ) ).unwrap() , vec![ 7; 3_000_000 ] );
}

#[test]
#[ignore = "needs restic, rclone and scripts/make_test_repos.sh"]
fn snapshots_are_copied_into_a_repo_on_a_remote() {
	use crate::models::merges::{ self , Kind , Merge , Part };
	use crate::restic::merge::layout;

	let setup = Setup::new();
	let library = setup.library.clone();
	let fresh = FreshRepo { name: "Far" , remote: "nas" , slot: 1 , folder: "backups" , password: "test-only" , accepts_backups: false };
	library.create( &fresh ).unwrap();
	let alpha = library.get( "Alpha" ).unwrap();
	let ( snapshots , known ) = layout::plan_copy( alpha.index.as_ref().unwrap() , &[] ).unwrap();
	let count = snapshots.len();
	let part = Part { repo: "Alpha".into() , volume: String::new() , snapshots };
	let copy = Merge { kind: Kind::Copy , target: "Far".into() , check: true , parts: vec![ part ] , known , ..Merge::default() };
	let id = library.store.write( |tx| merges::add( tx , copy ) ).unwrap().id;
	library.run_merge( Box::new( || {} ) ).unwrap();
	let copy = library.store.read( |tx| merges::get( tx , &id ) ).unwrap();
	assert_eq!( ( copy.state , copy.problem.as_str() ) , ( merges::State::Done , "" ) );
	assert!( copy.parts[ 0 ].snapshots.iter().all( |one| one.checked && !one.made.is_empty() ) );
	let there = setup.remote( "backups/Far" );
	assert_eq!( fs::read_dir( there.join( "snapshots" ) ).unwrap().count() , count );
	restic( &there , &[ "check" , "--read-data" ] );
}

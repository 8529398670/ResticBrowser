//! Moves of the repos `scripts/make_test_repos.sh` makes:
//! `cargo test restic:: -- --ignored`.

use std::fs;

use super::super::library::NewRepo;
use super::super::map::tests::clone;
use std::path::{ Path , PathBuf };

use super::*;
use crate::config::Config;
use crate::db::{ CONTROL_MIGRATIONS , Options , Store };
use crate::encryption::Key;
use crate::errors::Refusal;

struct Place {
	folder: tempfile::TempDir,
	key: Key,
	store: Arc<Store>,
	config: Config,
}

impl Place {
	/// Two drives, and alpha on the first.
	fn new() -> ( Place , Arc<Library> ) {
		let folder = tempfile::tempdir().unwrap();
		let key = Key::random();
		let options = Options { root: key.clone() , encrypt: true , migrations: CONTROL_MIGRATIONS };
		let store = Arc::new( Store::open( &folder.path().join( "control.db" ) , &options ).unwrap() );
		let mut config = Config::defaults();
		config.docker.slots_dir = folder.path().join( "slots" ).display().to_string();
		let place = Place { folder , key , store , config };
		clone( "alpha" , &place.slot( "1/RESTIC/Alpha" ) );
		fs::create_dir_all( place.slot( "2/other" ) ).unwrap();
		let library = place.library();
		let new = NewRepo { name: "Alpha" , remote: "" , path: "1/RESTIC/Alpha" , password: "test-only" , view: "merged" , missing_files: "grey" };
		let repo = library.add( &new ).unwrap();
		library.refresh( &repo , &|| {} ).unwrap();
		( place , library )
	}

	fn slot( &self , below: &str ) -> PathBuf {
		self.folder.path().join( "slots" ).join( below )
	}

	fn library( &self ) -> Arc<Library> {
		Arc::new( Library::open( &self.config , &self.folder.path().join( "app" ) , &self.key , self.store.clone() ) )
	}

	fn one( &self , id: &str ) -> Move {
		self.store.read( |tx| moves::get( tx , id ) ).unwrap()
	}

	fn away( &self , slot: &str ) {
		fs::rename( self.slot( slot ) , self.folder.path().join( format!( "away-{slot}" ) ) ).unwrap();
	}

	fn back( &self , slot: &str ) {
		fs::rename( self.folder.path().join( format!( "away-{slot}" ) ) , self.slot( slot ) ).unwrap();
	}
}

fn wanted( folder: &str , slot: u32 , keep_old: bool ) -> Wanted<'_> {
	Wanted { repo: "Alpha" , remote: "" , slot , folder , keep_old }
}

fn status<T>( result: Result<T> ) -> u16 {
	result.err().unwrap().downcast_ref::<Refusal>().unwrap().status
}

fn go( library: &Library ) -> Result<String> {
	library.run_moves( Arc::new( || {} ) )
}

/// The first pack of a repo, by name.
fn files( folder: &Path ) -> Result<Vec<( Name , u64 )>> {
	Files::from( folder ).all()
}

fn a_pack( repo: &Path ) -> PathBuf {
	let ( id , _ ) = files( repo ).unwrap().into_iter().find( |( name , _ )| name.kind == Kind::Data ).unwrap();
	repo.join( "data" ).join( &id.id()[ ..2 ] ).join( id.id() )
}

/// restic itself reads every byte of it.
fn is_whole( repo: &Path ) -> bool {
	let mut child = std::process::Command::new( "restic" )
		.args( [ "-q" , "--no-cache" , "--no-lock" , "--password-command" , "echo test-only" , "-r" ] )
		.arg( repo )
		.args( [ "check" , "--read-data" ] )
		.stdout( std::process::Stdio::null() )
		.stderr( std::process::Stdio::null() )
		.spawn()
		.unwrap();
	child.wait().unwrap().success()
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn a_repo_moves_to_another_drive_and_the_old_copy_goes() {
	let ( place , library ) = Place::new();
	let before = files( &place.slot( "1/RESTIC/Alpha" ) ).unwrap();
	// Neither restic's, so neither is touched.
	fs::write( place.slot( "1/RESTIC/Alpha/data/my notes.txt" ) , "mine" ).unwrap();
	fs::write( place.slot( "1/RESTIC/other.txt" ) , "mine" ).unwrap();
	for ( folder , slot , code ) in [ ( "other" , 2 , 409 ) , ( "../x" , 2 , 400 ) , ( "/" , 2 , 400 ) , ( "a/b/c/d/e" , 2 , 400 ) , ( "x" , 3 , 503 ) , ( "RESTIC/Alpha/x" , 1 , 400 ) ] {
		assert_eq!( status( library.move_repo( &wanted( folder , slot , false ) ) ) , code , "{folder}" );
	}

	let id = library.move_repo( &wanted( "backups/Alpha" , 2 , false ) ).unwrap().id;
	assert_eq!( status( library.move_repo( &wanted( "x" , 2 , false ) ) ) , 409 );
	assert_eq!( status( library.remove( "Alpha" ) ) , 409 );
	go( &library ).unwrap();
	let one = place.one( &id );
	assert_eq!( ( one.state , one.left , one.problem.as_str() ) , ( State::Done , 1 , "" ) );

	let repo = library.get( "Alpha" ).unwrap();
	let now = place.slot( "2/backups/Alpha" );
	assert_eq!( repo.folder().unwrap() , now );
	assert_eq!( files( &now ).unwrap() , before );
	assert!( is_whole( &now ) && repo.kept().is_empty() && !repo.is_closing() );
	assert_eq!( files( &place.slot( "1/RESTIC/Alpha" ) ).unwrap() , [] );
	assert!( !place.slot( "1/RESTIC/Alpha/config" ).exists() && !place.slot( "1/RESTIC/Alpha/keys" ).exists() );
	assert_eq!( fs::read_to_string( place.slot( "1/RESTIC/Alpha/data/my notes.txt" ) ).unwrap() , "mine" );
	assert!( place.slot( "1/RESTIC/other.txt" ).exists() );
	// Nothing has to be read again, and it is there after a restart.
	assert_eq!( library.refresh( &repo , &|| {} ).unwrap().unwrap() , Default::default() );
	drop( ( repo , library ) );
	assert_eq!( place.library().get( "Alpha" ).unwrap().folder().unwrap() , now );
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn within_a_drive_only_the_folder_is_renamed() {
	let ( place , library ) = Place::new();
	let pack = a_pack( &place.slot( "1/RESTIC/Alpha" ) );
	// A copy would not keep this date.
	let old = std::time::SystemTime::UNIX_EPOCH + Duration::from_secs( 1_000_000_000 );
	fs::set_permissions( &pack , std::os::unix::fs::PermissionsExt::from_mode( 0o600 ) ).unwrap();
	fs::File::options().write( true ).open( &pack ).unwrap().set_modified( old ).unwrap();
	let id = library.move_repo( &wanted( "Photos/Alpha" , 1 , false ) ).unwrap().id;
	go( &library ).unwrap();
	assert_eq!( place.one( &id ).state , State::Done );
	let now = place.slot( "1/Photos/Alpha" );
	let repo = library.get( "Alpha" ).unwrap();
	assert_eq!( repo.folder().unwrap() , now );
	assert!( !place.slot( "1/RESTIC/Alpha" ).exists() && repo.kept().is_empty() );
	assert_eq!( fs::metadata( a_pack( &now ) ).unwrap().modified().unwrap() , old );

	// It ends right after the rename, before that is written down.
	fs::rename( &now , place.slot( "1/again" ) ).unwrap();
	let mut one = place.one( &id );
	( one.id , one.state , one.step , one.renaming ) = ( "x".into() , State::Running , Step::Copying , true );
	one.from.path = "1/Photos/Alpha".into();
	one.to.path = "1/again".into();
	place.store.write( |tx| moves::save( tx , &one ) ).unwrap();
	go( &library ).unwrap();
	assert_eq!( place.one( "x" ).state , State::Done );
	assert_eq!( repo.folder().unwrap() , place.slot( "1/again" ) );
	assert!( repo.kept().is_empty() );
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn a_damaged_file_stops_it_and_nothing_is_deleted() {
	let ( place , library ) = Place::new();
	let source = place.slot( "1/RESTIC/Alpha" );
	let pack = a_pack( &source );
	fs::set_permissions( &pack , std::os::unix::fs::PermissionsExt::from_mode( 0o600 ) ).unwrap();
	let good = fs::read( &pack ).unwrap();
	let mut bad = good.clone();
	bad[ 10 ] ^= 1;
	fs::write( &pack , &bad ).unwrap();
	let before = files( &source ).unwrap();

	let id = library.move_repo( &wanted( "Alpha" , 2 , false ) ).unwrap().id;
	assert!( go( &library ).is_err() );
	let one = place.one( &id );
	assert_eq!( one.state , State::Failed );
	assert!( one.problem.contains( pack.file_name().unwrap().to_str().unwrap() ) , "{}" , one.problem );
	let repo = library.get( "Alpha" ).unwrap();
	assert_eq!( repo.folder().unwrap() , source );
	assert_eq!( files( &source ).unwrap() , before );
	assert!( !place.slot( "2/Alpha/config" ).exists() && !repo.is_closing() );

	// With the file good again it goes on, and does not begin again.
	fs::write( &pack , &good ).unwrap();
	library.continue_move( &id ).unwrap();
	go( &library ).unwrap();
	assert_eq!( place.one( &id ).state , State::Done );
	assert!( is_whole( &place.slot( "2/Alpha" ) ) );
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn a_bad_write_is_noticed_and_written_again() {
	let ( place , library ) = Place::new();
	let id = library.move_repo( &wanted( "Alpha" , 2 , false ) ).unwrap().id;
	let changed = {
		let ( library , target , id ) = ( Arc::downgrade( &library ) , place.slot( "2/Alpha" ) , id.clone() );
		let is_done = AtomicBool::new( false );
		move || {
			let is_checking = library.upgrade().and_then( |library| library.moves.live( &id ) ).is_some_and( |live| live.phase() == Phase::Checking );
			if is_checking && !is_done.swap( true , Ordering::SeqCst ) {
				let pack = a_pack( &target );
				let size = fs::metadata( &pack ).unwrap().len();
				fs::write( &pack , vec![ 0; size as usize ] ).unwrap();
			}
		}
	};
	library.run_moves( Arc::new( changed ) ).unwrap();
	assert_eq!( place.one( &id ).state , State::Done );
	assert!( is_whole( &place.slot( "2/Alpha" ) ) );
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn it_stops_goes_on_and_can_be_given_up() {
	let ( place , library ) = Place::new();
	let source = place.slot( "1/RESTIC/Alpha" );
	let stopper = |id: &str| {
		let ( library , id ) = ( Arc::downgrade( &library ) , id.to_string() );
		Arc::new( move || {
			let library = library.upgrade().unwrap();
			if library.moves.live( &id ).is_some_and( |live| live.phase() == Phase::Checking ) {
				library.stop_move( &id ).unwrap();
			}
		})
	};
	let id = library.move_repo( &wanted( "Alpha" , 2 , false ) ).unwrap().id;
	library.run_moves( stopper( &id ) ).unwrap();
	assert_eq!( place.one( &id ).state , State::Stopped );
	assert_eq!( library.get( "Alpha" ).unwrap().folder().unwrap() , source );
	assert!( slots::fingerprint( &place.slot( "2/Alpha" ) ).is_none() );
	assert!( place.slot( "2/Alpha/data" ).is_dir() );

	// Given up: the unfinished copy goes, the repo stays.
	assert!( library.forget_move( &id ).unwrap() );
	go( &library ).unwrap();
	assert!( place.store.read( |tx| moves::get( tx , &id ) ).is_err() );
	assert!( !place.slot( "2/Alpha" ).exists() && is_whole( &source ) );

	let id = library.move_repo( &wanted( "Alpha" , 2 , true ) ).unwrap().id;
	library.run_moves( stopper( &id ) ).unwrap();
	// A snapshot more, while it stood still.
	let extra = place.folder.path().join( "note.txt" );
	fs::write( &extra , "new" ).unwrap();
	let made = std::process::Command::new( "restic" )
		.args( [ "-q" , "--no-cache" , "--password-command" , "echo test-only" , "-r" ] )
		.arg( &source )
		.arg( "backup" )
		.arg( &extra )
		.status()
		.unwrap();
	assert!( made.success() );
	library.continue_move( &id ).unwrap();
	go( &library ).unwrap();
	assert_eq!( place.one( &id ).state , State::Done );
	assert_eq!( files( &place.slot( "2/Alpha" ) ).unwrap() , files( &source ).unwrap() );
	assert!( is_whole( &place.slot( "2/Alpha" ) ) );
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn it_waits_for_a_drive() {
	let ( place , library ) = Place::new();
	let id = library.move_repo( &wanted( "Alpha" , 2 , false ) ).unwrap().id;
	for slot in [ "1" , "2" ] {
		place.away( slot );
		go( &library ).unwrap();
		assert_eq!( place.one( &id ).state , State::Waiting , "{slot}" );
		assert!( place.one( &id ).problem.contains( "not connected" ) );
		place.back( slot );
	}
	// It is unplugged in the middle.
	let ( from , to ) = ( place.slot( "2" ) , place.folder.path().join( "away-2" ) );
	library.run_moves( Arc::new( move || { let _ = fs::rename( &from , &to ); } ) ).unwrap();
	assert_eq!( place.one( &id ).state , State::Waiting );
	assert!( library.get( "Alpha" ).unwrap().is_connected() );
	place.back( "2" );
	go( &library ).unwrap();
	assert_eq!( place.one( &id ).state , State::Done );
	assert!( is_whole( &place.slot( "2/Alpha" ) ) );
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn a_kept_copy_is_never_taken_for_the_repo() {
	let ( place , library ) = Place::new();
	library.move_repo( &wanted( "Alpha" , 2 , true ) ).unwrap();
	go( &library ).unwrap();
	let ( old , now ) = ( place.slot( "1/RESTIC/Alpha" ) , place.slot( "2/Alpha" ) );
	assert!( is_whole( &old ) && is_whole( &now ) );
	let repo = library.get( "Alpha" ).unwrap();
	assert_eq!( repo.folder().unwrap() , now );
	assert!( repo.is_kept_copy( &old ) && !repo.is_kept_copy( &now ) );

	place.away( "2" );
	library.drives();
	assert!( !repo.is_connected() );
	// The repo is needed to know that nothing is only in the old copy.
	let id = library.delete_kept( "Alpha" , "" , "1/RESTIC/Alpha" ).unwrap().id;
	go( &library ).unwrap();
	assert_eq!( place.one( &id ).state , State::Waiting );
	assert!( is_whole( &old ) );
	drop( ( repo , library ) );
	let library = place.library();
	library.drives();
	assert!( !library.get( "Alpha" ).unwrap().is_connected() );
	place.back( "2" );

	assert_eq!( status( library.delete_kept( "Alpha" , "" , "2/Alpha" ) ) , 404 );
	go( &library ).unwrap();
	assert_eq!( place.one( &id ).state , State::Done );
	let repo = library.get( "Alpha" ).unwrap();
	assert!( !old.exists() && is_whole( &now ) && repo.kept().is_empty() );
	assert_eq!( repo.folder().unwrap() , now );
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn what_only_the_old_copy_has_is_not_deleted() {
	let ( place , library ) = Place::new();
	library.move_repo( &wanted( "Alpha" , 2 , true ) ).unwrap();
	go( &library ).unwrap();
	let ( old , now ) = ( place.slot( "1/RESTIC/Alpha" ) , place.slot( "2/Alpha" ) );
	let pack = a_pack( &now );
	fs::rename( &pack , place.folder.path().join( "pack" ) ).unwrap();
	let id = library.delete_kept( "Alpha" , "" , "1/RESTIC/Alpha" ).unwrap().id;
	assert!( go( &library ).is_err() );
	assert_eq!( place.one( &id ).state , State::Failed );
	assert!( is_whole( &old ) );
	assert!( !library.forget_move( &id ).unwrap() );
	assert!( is_whole( &old ) );
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn a_backup_that_runs_ends_first() {
	let ( place , library ) = Place::new();
	let run = clients::Run { id: "r".into() , repo: "Alpha".into() , ..clients::Run::default() };
	place.store.write( |tx| tx.put( crate::db::CLIENT_RUNS , "r" , &run ) ).unwrap();
	library.set_accepts_backups( "Alpha" , true ).unwrap();
	let id = library.move_repo( &wanted( "Alpha" , 2 , false ) ).unwrap().id;
	let repo = library.get( "Alpha" ).unwrap();
	std::thread::scope( |scope| {
		let moving = scope.spawn( || go( &library ).unwrap() );
		let until = Instant::now() + Duration::from_secs( 30 );
		while !library.moves.live( &id ).is_some_and( |live| live.phase() == Phase::Waiting ) {
			assert!( Instant::now() < until );
			std::thread::sleep( Duration::from_millis( 20 ) );
		}
		// The one that runs can go on, and none can start.
		assert!( repo.is_closing() && repo.folder_to_add_to().is_ok() );
		let ended = clients::Run { ended_at: Some( Time::now() ) , ..run.clone() };
		place.store.write( |tx| tx.put( crate::db::CLIENT_RUNS , "r" , &ended ) ).unwrap();
		moving.join().unwrap();
	});
	assert_eq!( place.one( &id ).state , State::Done );
	assert!( !repo.is_closing() );
	assert_eq!( repo.folder_to_add_to().unwrap() , place.slot( "2/Alpha" ) );
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn it_waits_for_what_a_linked_server_adds() {
	let ( place , library ) = Place::new();
	let id = library.move_repo( &wanted( "Alpha" , 2 , false ) ).unwrap().id;
	let adding = library.get( "Alpha" ).unwrap().adding();
	std::thread::scope( |scope| {
		let moving = scope.spawn( || go( &library ).unwrap() );
		let repo = library.get( "Alpha" ).unwrap();
		while !repo.is_closing() {
			std::thread::sleep( std::time::Duration::from_millis( 20 ) );
		}
		std::thread::sleep( std::time::Duration::from_millis( 1500 ) );
		assert!( !moving.is_finished() );
		assert!( place.slot( "1/RESTIC/Alpha/config" ).exists() );
		drop( adding );
		moving.join().unwrap();
	});
	assert_eq!( place.one( &id ).state , State::Done );
}

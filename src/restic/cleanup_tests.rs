//! Removes snapshots from repos that restic makes here, and puts them back:
//! `cargo test restic::cleanup -- --ignored`.

use std::fs;
use std::path::{ Path , PathBuf };
use std::process::{ Command , Output };

use super::super::library::NewRepo;
use super::*;
use crate::config::Config;
use crate::db::{ CONTROL_MIGRATIONS , Options , Store };
use crate::encryption::Key;
use crate::errors::Refusal;

const FIRST: &str = "2025-05-11 15:26:03";

struct Place {
	folder: tempfile::TempDir,
	library: Library,
}

impl Place {
	fn new() -> Place {
		let folder = tempfile::tempdir().unwrap();
		let options = Options { root: Key::random() , encrypt: true , migrations: CONTROL_MIGRATIONS };
		let store = Arc::new( Store::open( &folder.path().join( "control.db" ) , &options ).unwrap() );
		let mut config = Config::defaults();
		config.docker.slots_dir = folder.path().join( "slots" ).display().to_string();
		let library = Library::open( &config , &folder.path().join( "app" ) , &Key::random() , store );
		let place = Place { folder , library };
		fs::create_dir_all( place.repo().parent().unwrap() ).unwrap();
		place.restic( &[ "init" ] );
		for ( name , text ) in [ ( "a/one.txt" , "one" ) , ( "a/two.txt" , "two" ) , ( "b/deep/three.txt" , "three" ) , ( "empty.txt" , "" ) ] {
			place.write( name , text );
		}
		place
	}

	fn repo( &self ) -> PathBuf {
		self.folder.path().join( "slots/1/Main" )
	}

	fn source( &self ) -> PathBuf {
		self.folder.path().join( "source" )
	}

	fn write( &self , name: &str , text: &str ) {
		let file = self.source().join( name );
		fs::create_dir_all( file.parent().unwrap() ).unwrap();
		fs::write( file , text ).unwrap();
	}

	fn run( &self , arguments: &[ &str ] ) -> Output {
		let mut command = Command::new( "restic" );
		command.args( [ "--no-cache" , "--password-command" , "echo test-only" , "-r" ] ).arg( self.repo() );
		command.args( arguments ).output().unwrap()
	}

	fn restic( &self , arguments: &[ &str ] ) -> String {
		let out = self.run( arguments );
		assert!( out.status.success() , "{}" , String::from_utf8_lossy( &out.stderr ) );
		String::from_utf8( out.stdout ).unwrap()
	}

	/// Backs the source up as it is, without `leave_out`, and answers the id.
	fn backup( &self , time: &str , leave_out: &[ &str ] ) -> String {
		let source = self.source().display().to_string();
		let left: Vec<String> = leave_out.iter().map( |name| format!( "--exclude={source}/{name}" ) ).collect();
		let mut arguments = vec![ "backup" , "--json" , "--host" , "win11" , "--tag" , "Notes" , "--time" , time ];
		arguments.extend( left.iter().map( String::as_str ) );
		arguments.push( &source );
		let said = self.restic( &arguments );
		let summary: serde_json::Value = serde_json::from_str( said.lines().last().unwrap() ).unwrap();
		summary[ "snapshot_id" ].as_str().unwrap().to_string()
	}

	fn open( &self ) -> Arc<Repo> {
		let new = NewRepo { name: "Main" , remote: "" , path: "1/Main" , password: "test-only" , view: "merged" , missing_files: "grey" };
		let repo = self.library.add( &new ).unwrap();
		self.scan( &repo );
		repo
	}

	fn scan( &self , repo: &Repo ) {
		self.library.refresh( repo , &|| {} ).unwrap().unwrap();
	}

	fn ids( &self ) -> HashSet<String> {
		there( &Files::from( self.repo().as_path() ) ).unwrap()
	}

	fn found( &self , repo: &Repo ) -> Vec<( String , String , u64 )> {
		self.library.leftovers( repo ).unwrap().into_iter().map( |one| ( one.snapshot.id , one.keep.id , one.missing ) ).collect()
	}

	fn is_sound( &self ) -> bool {
		self.run( &[ "check" , "--read-data" ] ).status.success()
	}
}

fn status<T>( result: Result<T> ) -> u16 {
	let err = result.err().unwrap();
	err.downcast_ref::<Refusal>().unwrap_or_else( || panic!( "{err:#}" ) ).status
}

fn ls( place: &Place , id: &str ) -> String {
	place.restic( &[ "ls" , "--long" , id ] )
}

fn a_file( folder: &Path ) -> usize {
	fs::read_dir( folder ).unwrap().count()
}

#[test]
#[ignore = "needs restic"]
fn a_retry_makes_the_first_try_needless_and_it_can_come_back() {
	let place = Place::new();
	let less = place.backup( FIRST , &[ "a/two.txt" , "b/deep/three.txt" ] );
	let whole = place.backup( FIRST , &[] );
	let later = place.backup( "2025-06-01 10:00:00" , &[] );
	let repo = place.open();
	assert_eq!( place.found( &repo ) , [ ( less.clone() , whole.clone() , 2 ) ] );
	let before = ls( &place , &less );

	// Not the other way round, and not for one that is not there.
	let library = &place.library;
	assert_eq!( status( library.remove_snapshot( "Main" , &whole , Because::Kept( &less ) ) ) , 409 );
	assert_eq!( status( library.remove_snapshot( "Main" , &less , Because::Kept( &less ) ) ) , 409 );
	assert_eq!( status( library.remove_snapshot( "Main" , &"0".repeat( 64 ) , Because::Kept( &whole ) ) ) , 404 );
	assert_eq!( status( library.remove_snapshot( "Main" , &less[ ..8 ] , Because::Kept( &whole ) ) ) , 404 );
	assert_eq!( place.ids().len() , 3 );

	let one = library.remove_snapshot( "Main" , &less , Because::Kept( &whole ) ).unwrap();
	assert_eq!( place.ids() , HashSet::from( [ whole.clone() , later.clone() ] ) );
	// The index does not know yet, and still nothing offers it again.
	assert!( place.found( &repo ).is_empty() );
	assert_eq!( library.removed_snapshots().unwrap().len() , 1 );
	assert_eq!( a_file( &place.repo().join( "locks" ) ) , 0 );
	assert!( place.is_sound() );
	place.scan( &repo );
	assert!( place.found( &repo ).is_empty() );

	library.put_back( &one.id ).unwrap();
	assert_eq!( place.ids().len() , 3 );
	assert_eq!( ls( &place , &less ) , before );
	assert!( library.removed_snapshots().unwrap().is_empty() );
	assert_eq!( status( library.put_back( &one.id ) ) , 404 );
	assert!( place.is_sound() );
	place.scan( &repo );
	assert_eq!( place.found( &repo ) , [ ( less , whole , 2 ) ] );
}

#[test]
#[ignore = "needs restic"]
fn one_of_equal_ones_stays() {
	let place = Place::new();
	let ids: Vec<String> = ( 0..3 ).map( |_| place.backup( FIRST , &[] ) ).collect();
	let less = place.backup( FIRST , &[ "a/one.txt" ] );
	let repo = place.open();
	let found = place.found( &repo );
	assert_eq!( found.len() , 3 );
	let kept: HashSet<&String> = found.iter().map( |( _ , keep , _ )| keep ).collect();
	assert_eq!( kept.len() , 1 );
	assert!( found.iter().all( |( id , _ , _ )| !kept.contains( id ) ) );
	assert!( found.iter().all( |( id , _ , missing )| *missing == u64::from( *id == less ) ) );
	for ( id , keep , _ ) in &found {
		place.library.remove_snapshot( "Main" , id , Because::Kept( keep ) ).unwrap();
	}
	assert_eq!( place.ids().len() , 1 );
	assert!( ids.iter().any( |id| place.ids().contains( id ) ) );
}

#[test]
#[ignore = "needs restic"]
fn one_with_anything_of_its_own_is_no_leftover() {
	let place = Place::new();
	place.write( "a/own.txt" , "only here" );
	let more = place.backup( FIRST , &[ "a/two.txt" ] );
	fs::remove_file( place.source().join( "a/own.txt" ) ).unwrap();
	let whole = place.backup( FIRST , &[] );
	place.write( "a/one.txt" , "one, changed" );
	let changed = place.backup( FIRST , &[] );
	let repo = place.open();
	assert!( place.found( &repo ).is_empty() );
	let library = &place.library;
	for ( id , keep ) in [ ( &more , &whole ) , ( &whole , &changed ) , ( &changed , &whole ) ] {
		assert_eq!( status( library.remove_snapshot( "Main" , id , Because::Kept( keep ) ) ) , 409 );
	}

	let only = library.only_in( "Main" , &more ).unwrap();
	assert_eq!( ( only.files , only.bytes ) , ( 1 , 9 ) );
	assert_eq!( only.some , [ place.source().join( "a/own.txt" ).display().to_string() ] );
	assert_eq!( status( library.remove_snapshot( "Main" , &more , Because::Accepted( 0 ) ) ) , 409 );
	assert_eq!( place.ids().len() , 3 );
	library.remove_snapshot( "Main" , &more , Because::Accepted( 1 ) ).unwrap();
	assert_eq!( place.ids().len() , 2 );
	// one.txt as it was is in this one only, now that the other is gone.
	assert_eq!( library.only_in( "Main" , &whole ).unwrap().files , 1 );
}

#[test]
#[ignore = "needs restic"]
fn what_was_moved_is_not_only_there() {
	let place = Place::new();
	let first = place.backup( FIRST , &[] );
	fs::rename( place.source().join( "a" ) , place.source().join( "moved" ) ).unwrap();
	place.backup( "2025-06-01 10:00:00" , &[] );
	let _repo = place.open();
	assert_eq!( place.library.only_in( "Main" , &first ).unwrap() , Only::default() );
}

#[test]
#[ignore = "needs restic"]
fn nothing_goes_while_the_repo_is_in_use_or_read_only() {
	let place = Place::new();
	let less = place.backup( FIRST , &[ "a/two.txt" ] );
	let whole = place.backup( FIRST , &[] );
	let repo = place.open();
	// A backup that waits for its input holds a lock.
	let mut busy = Command::new( "restic" )
		.args( [ "-q" , "--no-cache" , "--password-command" , "echo test-only" , "-r" ] )
		.arg( place.repo() )
		.args( [ "backup" , "--stdin" ] )
		.stdin( std::process::Stdio::piped() )
		.spawn()
		.unwrap();
	let locks = place.repo().join( "locks" );
	// restic writes it under another name first.
	for _ in 0..200 {
		if problem( &repo ).is_some() {
			break;
		}
		std::thread::sleep( std::time::Duration::from_millis( 50 ) );
	}
	assert_eq!( problem( &repo ) , Some( "in_use" ) );
	assert_eq!( status( place.library.remove_snapshot( "Main" , &less , Because::Kept( &whole ) ) ) , 409 );
	// restic itself refuses too, should the lock come after the look.
	let folder = repo.folder().unwrap();
	assert_eq!( status( place.library.runner.forget( &folder , &repo.password() , &less ) ) , 409 );
	assert_eq!( a_file( &locks ) , 1 );
	assert_eq!( place.ids().len() , 2 );
	busy.kill().unwrap();
	busy.wait().unwrap();
	place.restic( &[ "unlock" , "--remove-all" ] );
	assert_eq!( problem( &repo ) , None );

	#[cfg( unix )]
	{
		use std::os::unix::fs::PermissionsExt;
		let snapshots = place.repo().join( "snapshots" );
		fs::set_permissions( &snapshots , fs::Permissions::from_mode( 0o500 ) ).unwrap();
		assert!( place.library.remove_snapshot( "Main" , &less , Because::Kept( &whole ) ).is_err() );
		fs::set_permissions( &snapshots , fs::Permissions::from_mode( 0o700 ) ).unwrap();
		assert_eq!( place.ids().len() , 2 );
		assert!( place.library.removed_snapshots().unwrap().is_empty() );
	}
}

#[test]
#[ignore = "needs restic"]
fn after_a_prune_it_stays_gone() {
	let place = Place::new();
	place.write( "a/own.txt" , "only here" );
	let more = place.backup( FIRST , &[] );
	fs::remove_file( place.source().join( "a/own.txt" ) ).unwrap();
	place.backup( "2025-06-01 10:00:00" , &[] );
	let _repo = place.open();
	let one = place.library.remove_snapshot( "Main" , &more , Because::Accepted( 1 ) ).unwrap();
	place.restic( &[ "prune" ] );
	assert_eq!( status( place.library.put_back( &one.id ) ) , 409 );
	assert_eq!( place.ids().len() , 1 );
	assert!( place.is_sound() );
}

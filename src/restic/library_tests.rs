//! Checks against the repos `scripts/make_test_repos.sh` makes:
//! `cargo test restic:: -- --ignored`.

use std::fs;
use std::io::Read;

use super::super::map::tests::{ clone , made };
use super::super::runner::Wanted;
use super::*;
use crate::db::{ CONTROL_MIGRATIONS , Options };
use crate::errors::Refusal;

struct Place {
	folder: tempfile::TempDir,
	key: Key,
	store: Arc<Store>,
	config: Config,
}

impl Place {
	fn new() -> Place {
		let folder = tempfile::tempdir().unwrap();
		let key = Key::random();
		let options = Options { root: key.clone() , encrypt: true , migrations: CONTROL_MIGRATIONS };
		let store = Arc::new( Store::open( &folder.path().join( "control.db" ) , &options ).unwrap() );
		let mut config = Config::defaults();
		config.docker.slots_dir = folder.path().join( "slots" ).display().to_string();
		Place { folder , key , store , config }
	}

	fn slot( &self , below: &str ) -> PathBuf {
		self.folder.path().join( "slots" ).join( below )
	}

	fn library( &self ) -> Library {
		Library::open( &self.config , &self.folder.path().join( "app" ) , &self.key , self.store.clone() )
	}
}

fn new<'a>( name: &'a str , path: &'a str , password: &'a str ) -> NewRepo<'a> {
	NewRepo { name , remote: "" , path , password , view: "merged" , missing_files: "grey" }
}

fn status<T>( result: Result<T> ) -> u16 {
	result.err().unwrap().downcast_ref::<Refusal>().unwrap().status
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn a_repo_is_added_found_again_and_removed() {
	let place = Place::new();
	clone( "beta" , &place.slot( "1/RESTIC/Beta" ) );
	clone( "empty" , &place.slot( "1/RESTIC/Empty" ) );
	let library = place.library();
	assert_eq!( library.drives().repos.len() , 2 );

	assert_eq!( status( library.add( &new( "Beta" , "1/RESTIC/Beta" , "wrong" ) ) ) , 400 );
	assert_eq!( status( library.add( &new( "Beta" , "1/RESTIC/Beta" , "test-only\n" ) ) ) , 400 );
	assert_eq!( status( library.add( &new( "a/b" , "1/RESTIC/Beta" , "test-only" ) ) ) , 400 );
	for path in [ "1/RESTIC/../RESTIC/Beta" , "../slots/1/RESTIC/Beta" , "2" , "" ] {
		assert_eq!( status( library.add( &new( "Beta" , path , "test-only" ) ) ) , 404 , "{path}" );
	}
	assert!( library.repos().is_empty() && place.store.read( restic_repos::list ).unwrap().is_empty() );

	let beta = library.add( &new( "Beta" , "1/RESTIC/Beta" , "test-only" ) ).unwrap();
	assert_eq!( status( library.add( &new( "beta" , "1/RESTIC/Empty" , "test-only" ) ) ) , 409 );
	assert_eq!( status( library.add( &new( "Again" , "1/RESTIC/Beta" , "test-only" ) ) ) , 409 );
	assert!( !format!( "{:?}" , beta.password() ).contains( "test-only" ) );
	assert_eq!( library.refresh( &beta , &|| {} ).unwrap().unwrap().added , 1 );
	assert!( library.make_map( &beta , 7 , &|| {} ).unwrap().is_some() );
	assert!( library.newest_map( &beta ).is_some() );

	// restic opens it with the typed password.
	let index = beta.index.as_ref().unwrap();
	let id = index.store.read( |tx| index.snapshots( tx ) ).unwrap().remove( 0 ).id;
	let source = fs::canonicalize( made().join( "src/documents/notes/beta.txt" ) ).unwrap();
	let wanted = Wanted {
		repo: &beta.folder().unwrap(),
		password: &beta.password(),
		snapshot: &id,
		path: source.to_str().unwrap(),
		archive: None,
	};
	let mut text = String::new();
	library.runner.dump( &wanted ).unwrap().read_to_string( &mut text ).unwrap();
	assert_eq!( text , "only in beta\n" );

	// The drive moves to another slot, and another repo is where it was.
	fs::create_dir_all( place.slot( "4" ) ).unwrap();
	fs::rename( place.slot( "1/RESTIC/Beta" ) , place.slot( "4/moved" ) ).unwrap();
	fs::rename( place.slot( "1/RESTIC/Empty" ) , place.slot( "1/RESTIC/Beta" ) ).unwrap();
	assert!( !beta.is_connected() );
	library.drives();
	assert_eq!( beta.folder().unwrap() , place.slot( "4/moved" ) );
	drop( ( beta , library ) );

	// It is there after a restart, and an unplugged drive is no problem.
	let library = place.library();
	let beta = library.get( "Beta" ).unwrap();
	assert_eq!( beta.folder().unwrap() , place.slot( "4/moved" ) );
	assert_eq!( status( library.set_password( "Beta" , "wrong" ) ) , 400 );
	library.set_password( "Beta" , "test-only" ).unwrap();
	fs::rename( place.slot( "4" ) , place.folder.path().join( "unplugged" ) ).unwrap();
	assert_eq!( library.refresh_all( &|| {} ).unwrap() , "nothing new" );
	assert!( beta.problem().is_none() );
	assert_eq!( status( library.set_password( "Beta" , "test-only" ) ) , 503 );

	library.remove( "Beta" ).unwrap();
	assert!( library.repos().is_empty() && place.store.read( restic_repos::list ).unwrap().is_empty() );
	assert!( !library.index_file( "Beta" ).exists() );
	assert_eq!( library.maps.list().len() , 1 );
	assert_eq!( status( library.remove( "Beta" ) ) , 404 );
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn a_repo_of_the_config_is_changed_there_only() {
	let mut place = Place::new();
	let entry = serde_json::json!( {
		"name": "Empty" , "path": made().join( "empty" ) , "password_file": made().join( "test.pass" ),
	});
	place.config.restic.repos = vec![ entry.to_string() ];
	let library = place.library();
	assert_eq!( library.repos().len() , 1 );
	assert_eq!( status( library.remove( "Empty" ) ) , 409 );
	assert_eq!( status( library.set_password( "Empty" , "x" ) ) , 409 );
	assert!( library.make_due_maps( 24 , 7 , &|| {} ).unwrap().starts_with( "Empty: " ) );
	assert_eq!( library.make_due_maps( 24 , 7 , &|| {} ).unwrap() , "nothing new" );
	assert_eq!( library.make_due_maps( 0 , 7 , &|| {} ).unwrap() , "off" );
}

fn fresh<'a>( name: &'a str , slot: u32 , folder: &'a str ) -> FreshRepo<'a> {
	FreshRepo { name , remote: "" , slot , folder , password: "made here" , accepts_backups: true }
}

#[test]
#[ignore = "needs restic"]
fn a_new_repo_is_made_on_a_drive_and_accepts_backups() {
	let place = Place::new();
	fs::create_dir_all( place.slot( "2/Other" ) ).unwrap();
	fs::write( place.slot( "2/file" ) , "" ).unwrap();
	let library = place.library();

	assert_eq!( status( library.create( &fresh( "Desk" , 3 , "" ) ) ) , 503 );
	for folder in [ "../1" , ".hidden" , "a/b/c/d" , "file" ] {
		assert_eq!( status( library.create( &fresh( "Desk" , 2 , folder ) ) ) , 400 , "{folder}" );
	}
	assert_eq!( status( library.create( &fresh( "Other" , 2 , "" ) ) ) , 409 );
	assert_eq!( status( library.create( &fresh( "a/b" , 2 , "" ) ) ) , 400 );
	#[cfg( unix )]
	{
		std::os::unix::fs::symlink( place.folder.path() , place.slot( "2/link" ) ).unwrap();
		assert_eq!( status( library.create( &fresh( "Desk" , 2 , "link" ) ) ) , 400 );
	}

	let desk = library.create( &fresh( "Desk" , 2 , "backups/computers" ) ).unwrap();
	assert_eq!( desk.folder_to_add_to().unwrap() , place.slot( "2/backups/computers/Desk" ) );
	assert_eq!( status( library.create( &fresh( "desk" , 2 , "" ) ) ) , 409 );
	assert!( library.refresh( &desk , &|| {} ).unwrap().is_some() );
	library.set_accepts_backups( "Desk" , false ).unwrap();
	assert_eq!( status( desk.folder_to_add_to() ) , 409 );
	library.set_accepts_backups( "Desk" , true ).unwrap();
	drop( ( desk , library ) );

	// After a restart it is as it was.
	let library = place.library();
	assert!( library.get( "Desk" ).unwrap().accepts_backups() );
	assert!( slots::look( &place.folder.path().join( "slots" ) ).slots[ 0 ].takes_repos );
}

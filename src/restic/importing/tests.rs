//! Imports from a WebDAV server that rclone itself plays, and from a drive:
//! `cargo test restic:: -- --ignored`.

use std::collections::BTreeMap;
use std::fs;
use std::net::TcpListener;
use std::process::{ Child , Command , Stdio };
use std::time::{ Duration , Instant };

use super::super::library::FreshRepo;
use super::*;
use crate::config::Config;
use crate::db::{ CONTROL_MIGRATIONS , Options , Store };
use crate::encryption::Key;
use crate::errors::Refusal;
use crate::remotes::config;

struct Place {
	folder: tempfile::TempDir,
	library: Arc<Library>,
	port: u16,
	server: Option<Child>,
}

impl Drop for Place {
	fn drop( &mut self ) {
		self.unplug();
		self.library.remotes.stop();
	}
}

impl Place {
	/// A drive with a new repo on it, and a remote named nas.
	fn new() -> Place {
		let folder = tempfile::tempdir().unwrap();
		let at = |below: &str| folder.path().join( below );
		for one in [ "slots/1/RESTIC" , "slots/2" , "remote" ] {
			fs::create_dir_all( at( one ) ).unwrap();
		}
		let key = Key::random();
		let options = Options { root: key.clone() , encrypt: true , migrations: CONTROL_MIGRATIONS };
		let store = Arc::new( Store::open( &at( "control.db" ) , &options ).unwrap() );
		let mut config = Config::defaults();
		config.docker.slots_dir = at( "slots" ).display().to_string();
		config.docker.rclone_dir = at( "rclone" ).display().to_string();
		let library = Arc::new( Library::open( &config , &at( "app" ) , &key , store ) );
		let fresh = FreshRepo { name: "Into" , remote: "" , slot: 1 , folder: "RESTIC" , password: "test-only" , accepts_backups: false };
		library.create( &fresh ).unwrap();
		let port = TcpListener::bind( "127.0.0.1:0" ).unwrap().local_addr().unwrap().port();
		let text = format!( "[nas]\ntype = webdav\nvendor = rclone\nurl = http://127.0.0.1:{port}\n" );
		library.remotes.save( &config::read( &text ).unwrap() , "" , true ).unwrap();
		let mut place = Place { folder , library , port , server: None };
		place.plug();
		place
	}

	fn plug( &mut self ) {
		let mut command = Command::new( "rclone" );
		command.args( [ "serve" , "webdav" , "--config" , "/dev/null" , "--dir-cache-time" , "0s" , "--addr" ] );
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

	fn repo( &self ) -> PathBuf {
		self.folder.path().join( "slots/1/RESTIC/Into" )
	}

	fn add( &self , remote: &str , folder: &str ) -> String {
		let excludes = vec![ "*.tmp".to_string() ];
		let wanted = Wanted { name: "Test" , remote , folder , repo: "Into" , put: "/nas//all/" , excludes , skip: Vec::new() , rename: true , at: None , zone: "UTC" };
		self.library.add_import( wanted ).unwrap().id
	}

	fn go( &self ) -> String {
		self.library.run_imports( Arc::new( || {} ) ).unwrap()
	}

	fn one( &self , id: &str ) -> Import {
		self.library.store.read( |tx| imports::get( tx , id ) ).unwrap()
	}

	fn again( &self , id: &str ) -> Import {
		self.library.start_import( id ).unwrap();
		self.go();
		self.one( id )
	}

	fn restic( &self , arguments: &[ &str ] ) {
		let mut command = Command::new( "restic" );
		command.args( [ "-q" , "--no-cache" , "--password-command" , "echo test-only" , "-r" ] ).arg( self.repo() ).args( arguments );
		let ended = command.output().unwrap();
		assert!( ended.status.success() , "{}" , String::from_utf8_lossy( &ended.stderr ) );
	}

	/// What a snapshot has in a folder: each file with its date and content.
	fn restored( &self , id: &str , below: &str ) -> BTreeMap<PathBuf , ( u64 , Vec<u8> )> {
		let out = tempfile::tempdir().unwrap();
		self.restic( &[ "restore" , id , "--target" , out.path().to_str().unwrap() ] );
		contents( &out.path().join( below ) )
	}
}

fn contents( folder: &Path ) -> BTreeMap<PathBuf , ( u64 , Vec<u8> )> {
	let ( mut all , mut left ) = ( BTreeMap::new() , vec![ folder.to_path_buf() ] );
	while let Some( at ) = left.pop() {
		for entry in fs::read_dir( at ).unwrap() {
			let path = entry.unwrap().path();
			if path.is_dir() {
				left.push( path );
				continue;
			}
			let date = path.metadata().unwrap().modified().unwrap().duration_since( std::time::UNIX_EPOCH ).unwrap().as_secs();
			all.insert( path.strip_prefix( folder ).unwrap().to_path_buf() , ( date , fs::read( &path ).unwrap() ) );
		}
	}
	all
}

fn status<T>( result: Result<T> ) -> u16 {
	result.err().unwrap().downcast_ref::<Refusal>().unwrap().status
}

fn noise( size: usize , seed: u64 ) -> Vec<u8> {
	let mut state = seed + 1;
	let next = || {
		state = state.wrapping_mul( 6_364_136_223_846_793_005 ).wrapping_add( 1_442_695_040_888_963_407 );
		( state >> 40 ) as u8
	};
	std::iter::repeat_with( next ).take( size ).collect()
}

fn fill( folder: &Path ) {
	for ( name , bytes ) in [
		( "a.txt" , noise( 10 , 1 ) ) , ( "a/b/deep.bin" , noise( 3_000_000 , 2 ) ) , ( "a-b.txt" , noise( 20 , 3 ) ),
		( "ü [x] 100% #1?.txt" , noise( 30 , 4 ) ) , ( "Ordner mit Leerzeichen/leer" , Vec::new() ) , ( "z/big.bin" , noise( 5_000_000 , 5 ) ),
	] {
		let path = folder.join( name );
		fs::create_dir_all( path.parent().unwrap() ).unwrap();
		fs::write( path , bytes ).unwrap();
	}
}

#[test]
#[ignore = "needs restic and rclone"]
fn a_remote_is_imported_and_only_what_changed_is_read_again() {
	let place = Place::new();
	fill( &place.remote( "" ) );
	let there = contents( &place.remote( "" ) );
	fs::write( place.remote( "a/left.tmp" ) , b"no" ).unwrap();
	let id = place.add( "nas" , "" );
	place.go();
	let first = place.one( &id );
	assert_eq!( ( first.state , first.problem.as_str() , first.skipped_count ) , ( State::Done , "" , 0 ) );
	assert_eq!( ( first.files , first.bytes ) , ( 6 , 8_000_060 ) );
	assert_eq!( place.restored( &first.snapshot , "nas/all" ) , there );

	let second = place.again( &id );
	assert_eq!( ( second.state , second.files , second.bytes , second.unchanged ) , ( State::Done , 0 , 0 , true ) );
	assert_eq!( second.snapshot , first.snapshot );

	fs::write( place.remote( "a/b/new.txt" ) , b"new" ).unwrap();
	fs::remove_file( place.remote( "z/big.bin" ) ).unwrap();
	fs::remove_file( place.remote( "a/left.tmp" ) ).unwrap();
	let third = place.again( &id );
	assert_eq!( ( third.state , third.files , third.bytes , third.unchanged ) , ( State::Done , 1 , 3 , false ) );
	assert_eq!( place.restored( &third.snapshot , "nas/all" ) , contents( &place.remote( "" ) ) );
	place.restic( &[ "check" , "--read-data" ] );
	assert_eq!( fs::read_dir( place.repo().join( "snapshots" ) ).unwrap().count() , 2 );

	// The repo and the remote stay as long as the import does.
	assert_eq!( status( place.library.remove( "Into" ) ) , 409 );
	place.library.remove_import( &id ).unwrap();
	place.library.remove( "Into" ).unwrap();
}

#[test]
#[ignore = "needs restic and rclone"]
fn the_usual_junk_stays_out_until_it_is_wanted() {
	let place = Place::new();
	let app = "Root/Android/data/com.groupme.android";
	let ( kept , junk ) = ( [ format!( "{app}/files/a.txt" ) , "Root/DCIM/b.jpg".into() ] , [ format!( "{app}/cache/groupme_image_cache/-1844" ) , "Root/web/node_modules/x.js".into() ] );
	for name in kept.iter().chain( &junk ) {
		fs::create_dir_all( place.remote( name ).parent().unwrap() ).unwrap();
		fs::write( place.remote( name ) , name ).unwrap();
	}
	let add = |folder: &str| {
		let wanted = Wanted { name: "Test" , remote: "nas" , folder , repo: "Into" , put: "/p" , excludes: Vec::new() , skip: junk::usual() , rename: true , at: None , zone: "UTC" };
		place.library.add_import( wanted ).unwrap().id
	};
	let id = add( "" );
	// What Android/data means is still known below it.
	let below = add( "Root/Android/data" );
	place.go();
	let names = |id: &str| place.restored( &place.one( id ).snapshot , "p" ).into_keys().collect::<Vec<_>>();
	assert_eq!( names( &id ) , kept.each_ref().map( PathBuf::from ) );
	assert_eq!( names( &below ) , [ PathBuf::from( "com.groupme.android/files/a.txt" ) ] );

	place.library.store.write( |tx| imports::change( tx , &id , |one| { one.skip.clear(); Ok( () ) } ) ).unwrap();
	place.again( &id );
	assert_eq!( names( &id ).len() , 4 );
}

#[test]
#[ignore = "needs restic and rclone"]
fn files_without_a_size_are_read_again_only_when_their_date_changed() {
	let place = Place::new();
	place.library.remotes.hides_sizes.store( true , Ordering::Relaxed );
	fill( &place.remote( "" ) );
	let id = place.add( "nas" , "" );
	place.go();
	let first = place.one( &id );
	assert_eq!( ( first.state , first.files , first.skipped_count ) , ( State::Done , 6 , 0 ) , "{}" , first.problem );
	assert_eq!( place.restored( &first.snapshot , "nas/all" ) , contents( &place.remote( "" ) ) );
	let second = place.again( &id );
	assert_eq!( ( second.files , second.unchanged ) , ( 0 , true ) );
	let later = std::time::SystemTime::now() + Duration::from_secs( 5 );
	fs::File::options().write( true ).open( place.remote( "a.txt" ) ).unwrap().set_modified( later ).unwrap();
	assert_eq!( place.again( &id ).files , 1 );
}

#[test]
#[ignore = "needs restic and rclone"]
fn files_of_one_name_are_left_out_or_renamed() {
	let place = Place::new();
	place.library.remotes.has_doubles.store( true , Ordering::Relaxed );
	for name in [ "a~1.txt" , "a~2.txt" , "b.txt" , "F~1/x~1.bin" , "F~1/x~2.bin" , "F~2/in/y.txt" , "F~2/x.bin" ] {
		fs::create_dir_all( place.remote( name ).parent().unwrap() ).unwrap();
		fs::write( place.remote( name ) , format!( "this is {name}" ) ).unwrap();
	}
	let id = place.add( "nas" , "" );
	let rename = |to: bool| place.library.store.write( |tx| imports::change( tx , &id , |one| { one.rename = to; Ok( () ) } ) ).unwrap();
	rename( false );
	// A step for every file: what was left out is still known at the end.
	place.library.run_imports_by( 1 , Arc::new( || {} ) ).unwrap();
	let first = place.one( &id );
	assert_eq!( ( first.state , first.renamed ) , ( State::Done , 0 ) , "{}" , first.problem );
	let left: Vec<_> = first.skipped.iter().map( |one| ( one.path.as_str() , one.problem.as_str() ) ).collect();
	assert_eq!( left , [ "F" , "F/x.bin" , "a.txt" ].map( |path| ( path , SAME_NAME ) ) );
	assert_eq!( place.restored( &first.snapshot , "nas/all" )[ Path::new( "a.txt" ) ].1 , b"this is a~1.txt" );

	rename( true );
	let second = place.again( &id );
	assert_eq!( ( second.state , second.skipped_count , second.renamed ) , ( State::Done , 0 , 3 ) , "{}" , second.problem );
	let texts = place.restored( &second.snapshot , "nas/all" ).into_iter().map( |( path , ( _ , bytes ) )| ( path.display().to_string() , String::from_utf8( bytes ).unwrap() ) );
	let expected = [
		( "F (2)/in/y.txt" , "F~2/in/y.txt" ) , ( "F (2)/x.bin" , "F~2/x.bin" ) , ( "F/x (2).bin" , "F~1/x~2.bin" ) , ( "F/x.bin" , "F~1/x~1.bin" ),
		( "a (2).txt" , "a~2.txt" ) , ( "a.txt" , "a~1.txt" ) , ( "b.txt" , "b.txt" ),
	];
	assert_eq!( texts.collect::<BTreeMap<_ , _>>() , expected.map( |( path , from )| ( path.to_string() , format!( "this is {from}" ) ) ).into() );
	// They have the same names again, so nothing is read.
	let third = place.again( &id );
	assert_eq!( ( third.files , third.unchanged , third.renamed ) , ( 0 , true , 3 ) );
	assert!( !place.library.import_folder( &id ).exists() );
}

#[test]
#[ignore = "needs restic and rclone"]
fn it_says_how_far_it_is() {
	let place = Place::new();
	for number in 0 .. 40 {
		fs::write( place.remote( &format!( "{number:03}.bin" ) ) , noise( 300_000 , number ) ).unwrap();
	}
	let id = place.add( "nas" , "" );
	let seen = {
		let seen = Arc::new( Mutex::new( Vec::new() ) );
		let ( noted , library , id ) = ( seen.clone() , Arc::downgrade( &place.library ) , id.clone() );
		let changed = move || {
			// Told while the import takes or gives up its place, which is locked then.
			let Some( library ) = library.upgrade() else { return };
			let Ok( running ) = library.imports.running.try_lock() else { return };
			if let Some( live ) = running.as_ref().filter( |live| live.id == id ) {
				lock( &noted ).push( ( live.done_files.load( Ordering::SeqCst ) , live.done_bytes.load( Ordering::SeqCst ) , live.total() ) );
			}
		};
		// Many steps, each of which goes through everything again.
		place.library.run_imports_by( 2_000_000 , Arc::new( changed ) ).unwrap();
		let seen = lock( &seen ).clone();
		assert!( seen.is_sorted_by_key( |( files , bytes , _ )| ( *files , *bytes ) ) , "{seen:?}" );
		seen
	};
	let all = Some( ( 40 , 12_000_000 ) );
	assert!( seen.iter().any( |( .. , total )| *total == all ) , "{seen:?}" );
	assert!( seen.iter().all( |( files , bytes , _ )| *files <= 40 && *bytes <= 12_000_000 ) , "{seen:?}" );
}

#[test]
#[ignore = "needs restic and rclone"]
fn one_that_was_cut_off_goes_on() {
	let mut place = Place::new();
	// Files are looked for well ahead of the one that is read, so it takes many.
	for number in 0 .. 200 {
		fs::write( place.remote( &format!( "{number:03}.bin" ) ) , noise( 300_000 , number ) ).unwrap();
	}
	let id = place.add( "nas" , "" );
	// Stopped by the owner once some steps are done.
	std::thread::scope( |scope| {
		scope.spawn( || place.library.run_imports_by( 2_000_000 , Arc::new( || {} ) ).unwrap() );
		while place.one( &id ).files < 4 {
			std::thread::sleep( Duration::from_millis( 1 ) );
		}
		place.library.stop_import( &id ).unwrap();
	});
	let part = place.one( &id );
	assert_eq!( part.state , State::Stopped );
	assert!( !part.held.is_empty() && part.files < 200 , "{part:?}" );
	assert_eq!( fs::read_dir( place.repo().join( "snapshots" ) ).unwrap().count() , 0 );

	// The remote is away: it waits, and goes on later.
	place.unplug();
	let away = place.again( &id );
	assert_eq!( ( away.state , away.retry_at.is_some() ) , ( State::Waiting , true ) , "{}" , away.problem );
	assert_eq!( place.go() , "nothing to import" );
	place.plug();
	let done = place.again( &id );
	assert_eq!( ( done.state , done.skipped_count ) , ( State::Done , 0 ) , "{}" , done.problem );
	// Only the step it was in is read again.
	assert!( ( 200 .. 300 ).contains( &done.files ) , "{}" , done.files );
	assert_eq!( place.restored( &done.snapshot , "nas/all" ) , contents( &place.remote( "" ) ) );
	place.restic( &[ "check" , "--read-data" ] );
}

#[test]
#[ignore = "needs restic and rclone"]
fn a_drive_is_imported_and_what_does_not_read_is_named() {
	use std::os::unix::fs::{ PermissionsExt , symlink };

	let place = Place::new();
	let photos = place.folder.path().join( "slots/2/Photos" );
	fill( &photos );
	symlink( "/etc" , photos.join( "link" ) ).unwrap();
	fs::write( photos.join( "locked.txt" ) , b"locked" ).unwrap();
	fs::set_permissions( photos.join( "locked.txt" ) , fs::Permissions::from_mode( 0o000 ) ).unwrap();
	symlink( place.folder.path() , place.folder.path().join( "slots/2/out" ) ).unwrap();
	place.library.drives();

	let id = place.add( "" , "2/Photos" );
	place.go();
	let one = place.one( &id );
	assert_eq!( ( one.state , one.skipped_count , one.files ) , ( State::Done , 1 , 6 ) , "{}" , one.problem );
	assert_eq!( one.skipped[ 0 ].path , "locked.txt" );
	let out = tempfile::tempdir().unwrap();
	place.restic( &[ "restore" , &one.snapshot , "--target" , out.path().to_str().unwrap() ] );
	assert_eq!( fs::read_link( out.path().join( "nas/all/link" ) ).unwrap() , Path::new( "/etc" ) );

	let refused = |folder: &str , put: &str| {
		let wanted = Wanted { name: "No" , remote: "" , folder , repo: "Into" , put , excludes: Vec::new() , skip: Vec::new() , rename: true , at: None , zone: "UTC" };
		status( place.library.add_import( wanted ) )
	};
	// The repo is in it, it is not on a drive, and it leads off the drive.
	for folder in [ "1/RESTIC" , "1" , "1/RESTIC/Into/data" , "" , "../remote" , "2/../../remote" , "2/out/remote" , "2/none" ] {
		assert_eq!( refused( folder , "/x" ) , 400 , "{folder}" );
	}
	assert_eq!( refused( "2/Photos" , "/a/../b" ) , 400 );
}

#[test]
#[ignore = "needs rclone"]
fn remotes_come_from_the_server_and_the_app() {
	let place = Place::new();
	fs::create_dir_all( place.remote( "below/here" ) ).unwrap();
	let remotes = &place.library.remotes;
	let names = || remotes.all().unwrap().0.into_iter().map( |one| ( one.name , one.is_added , one.problem.is_empty() ) ).collect::<Vec<_>>();
	assert_eq!( names() , [ ( "nas".to_string() , true , true ) ] );
	assert_eq!( remotes.list( "nas" , "below" ).unwrap()[ 0 ].name , "here" );

	// The server's file changes while rclone runs.
	let rclone = place.folder.path().join( "rclone" );
	fs::create_dir_all( &rclone ).unwrap();
	let text = format!(
		"[theirs]\ntype = webdav\nurl = http://127.0.0.1:{}/below\n\n[bad]\ntype = sftp\nhost = x\nssh = touch /tmp/x\n\n[here]\ntype = local\n\n[nas]\ntype = local\n",
		place.port
	);
	fs::write( rclone.join( "rclone.conf" ) , text ).unwrap();
	remotes.look_again();
	let expected = [ ( "theirs" , false , true ) , ( "bad" , false , false ) , ( "here" , false , false ) , ( "nas" , true , true ) ];
	assert_eq!( names() , expected.map( |( name , added , fine )| ( name.to_string() , added , fine ) ) );
	assert_eq!( remotes.list( "theirs" , "" ).unwrap()[ 0 ].name , "here" );
	assert_eq!( status( remotes.list( "bad" , "" ) ) , 409 );
	assert_eq!( status( remotes.list( "none" , "" ) ) , 404 );

	let save = |text: &str , is_new| remotes.save( &config::read( text ).unwrap() , "" , is_new );
	assert_eq!( status( save( "[Theirs]\ntype = smb\nhost = x" , true ) ) , 409 );
	assert_eq!( status( save( "[x]\ntype = local" , true ) ) , 409 );
	assert_eq!( status( save( "[x]\ntype = webdav\nurl = http://x\nbearer_token_command = id" , true ) ) , 409 );
	assert_eq!( status( save( "[x]\ntype = alias\nremote = /etc" , true ) ) , 409 );
	save( "[x]\ntype = alias\nremote = theirs:here" , true ).unwrap();
	assert!( remotes.list( "x" , "" ).unwrap().is_empty() );

	// A password is not kept as it was typed, and a guest has none.
	let hidden = remotes.obscure( "test-only" ).unwrap();
	assert!( !hidden.is_empty() && hidden != "test-only" );
	// One that dies is started again.
	remotes.stop();
	assert_eq!( remotes.list( "nas" , "below" ).unwrap().len() , 1 );
}

#[test]
#[ignore = "needs restic and rclone"]
fn an_import_follows_its_folder_to_another_place() {
	let place = Place::new();
	fill( &place.remote( "" ) );
	let there = contents( &place.remote( "" ) );
	let id = place.add( "nas" , "" );
	place.go();
	let first = place.one( &id );
	place.library.move_folder( "Into" , "/nas/all" , "/School/gdrive" ).unwrap();
	let go = || {
		place.library.run_folder_moves( Arc::new( || {} ) ).unwrap();
		place.library.store.read( crate::models::folder_moves::list ).unwrap()[ 0 ].state
	};
	// An import that is to run goes first.
	place.library.start_import( &id ).unwrap();
	assert_eq!( go() , State::Waiting );
	assert_eq!( place.one( &id ).put , "/nas/all" );
	place.go();
	assert_eq!( go() , State::Done );
	let moved = place.one( &id );
	assert_eq!( moved.put , "/School/gdrive" );
	assert_ne!( moved.snapshot , first.snapshot );
	assert_eq!( place.restored( &moved.snapshot , "School/gdrive" ) , there );

	// It goes on there, and reads only what is new.
	let again = place.again( &id );
	assert_eq!( ( again.state , again.files , again.bytes ) , ( State::Done , 0 , 0 ) );
	// The folders above it are its own from then on.
	assert!( place.again( &id ).unchanged );
	fs::write( place.remote( "a/b/new.txt" ) , b"new" ).unwrap();
	let next = place.again( &id );
	assert_eq!( ( next.state , next.files , next.bytes ) , ( State::Done , 1 , 3 ) , "{}" , next.problem );
	assert_eq!( place.restored( &next.snapshot , "School/gdrive" ) , contents( &place.remote( "" ) ) );
	place.restic( &[ "check" , "--read-data" ] );
}

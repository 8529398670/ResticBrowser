//! Moves of folders in repos that restic makes here, and that restic reads after:
//! `cargo test restic::rearrange -- --ignored`.

use std::collections::BTreeMap;
use std::fs;
use std::path::{ Path , PathBuf };
use std::process::Command;

use super::*;
use crate::config::Config;
use crate::db::{ CONTROL_MIGRATIONS , Options , Store };
use crate::encryption::Key;
use crate::errors::Refusal;
use crate::models::merges::Merge;
use crate::restic::library::NewRepo;

type Contents = BTreeMap<String , ( u32 , i64 , Vec<u8> )>;

struct Place {
	folder: tempfile::TempDir,
	library: Library,
	repo: Arc<Repo>,
}

impl Place {
	/// A repo with three snapshots: two of `source`, which have the folder `Misc`,
	/// and one of `other`, which has not.
	fn new( version: &str ) -> Place {
		let folder = tempfile::tempdir().unwrap();
		let root = folder.path();
		let options = Options { root: Key::random() , encrypt: true , migrations: CONTROL_MIGRATIONS };
		let store = Arc::new( Store::open( &root.join( "control.db" ) , &options ).unwrap() );
		let mut config = Config::defaults();
		config.docker.slots_dir = root.join( "slots" ).display().to_string();
		fs::create_dir_all( root.join( "slots/1" ) ).unwrap();
		restic( root , &[ "init" , "--repository-version" , version ] );
		write( root , "source/Misc/Notes/todo.txt" , b"first" );
		write( root , "source/Misc/Notes/deep/r\u{e9}sum\u{e9} \u{1f338} \"x\".txt" , b"odd name" );
		write( root , "source/Misc/Notes/large.bin" , &noise( 3_000_000 ) );
		write( root , "source/Misc/stays.txt" , b"stays" );
		write( root , "source/School/WSU/a.txt" , b"school" );
		std::os::unix::fs::symlink( "todo.txt" , root.join( "source/Misc/Notes/link" ) ).unwrap();
		write( root , "other/b.txt" , b"other" );
		backup( root , "2025-01-01 10:00:00" , "source" );
		write( root , "source/Misc/Notes/todo.txt" , b"second" );
		backup( root , "2025-01-02 10:00:00" , "source" );
		backup( root , "2025-01-03 10:00:00" , "other" );
		let library = Library::open( &config , &root.join( "app" ) , &Key::random() , store );
		let new = NewRepo { name: "Main" , remote: "" , path: "1/Main" , password: "test-only" , view: "merged" , missing_files: "grey" };
		let repo = library.add( &new ).unwrap();
		library.refresh( &repo , &|| {} ).unwrap();
		Place { folder , library , repo }
	}

	fn at( &self , below: &str ) -> PathBuf {
		self.folder.path().join( below )
	}

	/// The path in the snapshots of something in `source`.
	fn inside( &self , below: &str ) -> String {
		self.at( "source" ).canonicalize().unwrap().join( below ).display().to_string()
	}

	fn begin( &self , from: &str , to: &str ) -> String {
		self.library.move_folder( "Main" , &self.inside( from ) , &self.inside( to ) ).unwrap().id
	}

	fn one( &self , id: &str ) -> FolderMove {
		self.library.store.read( |tx| folder_moves::get( tx , id ) ).unwrap()
	}

	fn go( &self , id: &str ) -> FolderMove {
		let _ = self.library.run_folder_moves( Arc::new( || {} ) );
		self.one( id )
	}

	fn moved( &self , from: &str , to: &str ) -> FolderMove {
		let one = self.go( &self.begin( from , to ) );
		assert_eq!( ( one.state , one.problem.as_str() ) , ( State::Done , "" ) );
		one
	}

	/// The snapshots by id, as restic has them.
	fn snapshots( &self ) -> BTreeMap<String , serde_json::Value> {
		let all: Vec<serde_json::Value> = serde_json::from_str( &restic( self.folder.path() , &[ "snapshots" , "--json" ] ) ).unwrap();
		all.into_iter().map( |one| ( one[ "id" ].as_str().unwrap().to_string() , one ) ).collect()
	}

	/// All that restic restores of a snapshot, by its path in it.
	fn restored( &self , id: &str ) -> Contents {
		let out = tempfile::tempdir().unwrap();
		restic( self.folder.path() , &[ "restore" , id , "--target" , out.path().to_str().unwrap() ] );
		contents( out.path() )
	}

	fn check( &self ) {
		restic( self.folder.path() , &[ "check" , "--read-data" ] );
		assert_eq!( fs::read_dir( self.at( "slots/1/Main/locks" ) ).unwrap().count() , 0 );
	}

	fn data( &self ) -> u64 {
		contents( &self.at( "slots/1/Main/data" ) ).values().map( |file| file.2.len() as u64 ).sum()
	}
}

fn write( root: &Path , name: &str , bytes: &[ u8 ] ) {
	let file = root.join( name );
	fs::create_dir_all( file.parent().unwrap() ).unwrap();
	fs::write( file , bytes ).unwrap();
}

fn noise( size: usize ) -> Vec<u8> {
	let mut bytes = vec![ 0; size ];
	getrandom::fill( &mut bytes ).unwrap();
	bytes
}

fn restic( root: &Path , arguments: &[ &str ] ) -> String {
	let mut command = Command::new( "restic" );
	command.args( [ "-q" , "--no-cache" , "--password-command" , "echo test-only" , "-r" ] ).arg( root.join( "slots/1/Main" ) );
	let ended = command.args( arguments ).output().unwrap();
	assert!( ended.status.success() , "{arguments:?}: {}" , String::from_utf8_lossy( &ended.stderr ) );
	String::from_utf8( ended.stdout ).unwrap()
}

fn backup( root: &Path , time: &str , folder: &str ) {
	let folder = root.join( folder ).canonicalize().unwrap();
	restic( root , &[ "backup" , "--host" , "win11" , "--tag" , "Daily" , "--time" , time , folder.to_str().unwrap() ] );
}

/// Every file and link with its mode, date and content.
fn contents( folder: &Path ) -> Contents {
	use std::os::unix::fs::MetadataExt;

	let ( mut all , mut left ) = ( BTreeMap::new() , vec![ folder.to_path_buf() ] );
	while let Some( at ) = left.pop() {
		for entry in fs::read_dir( at ).unwrap() {
			let path = entry.unwrap().path();
			let facts = path.symlink_metadata().unwrap();
			let own = format!( "/{}" , path.strip_prefix( folder ).unwrap().display() );
			if facts.is_symlink() {
				all.insert( own , ( 0 , 0 , fs::read_link( &path ).unwrap().display().to_string().into_bytes() ) );
			} else if facts.is_dir() {
				left.push( path );
			} else {
				all.insert( own , ( facts.mode() , facts.mtime() , fs::read( &path ).unwrap() ) );
			}
		}
	}
	all
}

fn status<T>( result: Result<T> ) -> u16 {
	let err = result.err().unwrap();
	err.downcast_ref::<Refusal>().unwrap_or_else( || panic!( "{err:#}" ) ).status
}

fn moves_in_all_history( version: &str ) {
	let place = Place::new( version );
	let before = place.snapshots();
	let files: BTreeMap<&String , Contents> = before.keys().map( |id| ( id , place.restored( id ) ) ).collect();
	let ( from , to ) = ( place.inside( "Misc/Notes" ) , place.inside( "School/New/Papers" ) );
	let preview = place.library.preview_folder_move( "Main" , &from , &to ).unwrap();
	assert_eq!( ( preview.snapshots , preview.joined , preview.files , preview.clashes.len() ) , ( 2 , 0 , 3 , 0 ) );
	assert!( preview.bytes >= 3_000_000 );
	assert_eq!( place.snapshots() , before );

	let data = place.data();
	let one = place.moved( "Misc/Notes" , "School/New/Papers" );
	place.check();
	assert!( place.data() - data < 100_000 , "{} bytes were added" , place.data() - data );
	let after = place.snapshots();
	assert_eq!( ( one.snapshots.len() , after.len() ) , ( 2 , 3 ) );
	for ( id , old ) in &before {
		let Some( pair ) = one.snapshots.iter().find( |pair| pair.old == *id ) else {
			assert_eq!( after.get( id ) , Some( old ) );
			continue;
		};
		assert!( !after.contains_key( id ) );
		let new = &after[ &pair.new ];
		assert_eq!( new[ "original" ] , id.as_str() );
		for field in [ "time" , "hostname" , "username" , "tags" , "paths" ] {
			assert_eq!( new[ field ] , old[ field ] , "{field}" );
		}
		let wanted: Contents = files[ id ].iter().map( |( path , file )| ( now_at( path , &from , &to ) , file.clone() ) ).collect();
		assert_eq!( place.restored( &pair.new ) , wanted );
		assert!( wanted.keys().any( |path| path.starts_with( &to ) ) );
	}

	// The app shows it there, and nowhere else.
	let index = &place.repo.index.as_ref().unwrap();
	let has = |path: &str| index.store.read( |tx| index.at( tx , path ) ).unwrap().iter().any( |child| !child.versions.is_empty() );
	assert!( has( &to ) && !has( &from ) );

	// The old ones can be put back.
	let removed = place.library.removed_snapshots().unwrap();
	assert_eq!( removed.len() , 2 );
	for ( _ , one ) in removed {
		place.library.put_back( &one.id ).unwrap();
		assert_eq!( place.restored( &one.snapshot ) , files[ &one.snapshot ] );
	}
	place.check();
	// A second try finds the new ones, and makes none twice.
	let again = place.moved( "Misc/Notes" , "School/New/Papers" );
	let sorted = |one: &FolderMove| one.snapshots.iter().map( |pair| ( pair.old.clone() , pair.new.clone() ) ).collect::<BTreeMap<_ , _>>();
	assert_eq!( sorted( &again ) , sorted( &one ) );
	assert_eq!( place.snapshots() , after );
	place.check();
}

#[test]
#[ignore = "needs restic"]
fn a_folder_moves_in_all_history() {
	moves_in_all_history( "2" );
}

#[test]
#[ignore = "needs restic"]
fn a_folder_moves_in_a_repo_of_the_first_version() {
	moves_in_all_history( "1" );
}

#[test]
#[ignore = "needs restic"]
fn a_folder_goes_there_and_back() {
	let place = Place::new( "2" );
	let trees = |place: &Place| place.snapshots().values().map( |one| one[ "tree" ].as_str().unwrap().to_string() ).collect::<std::collections::BTreeSet<_>>();
	let before = trees( &place );
	place.moved( "Misc/Notes" , "School/Notes" );
	assert_ne!( trees( &place ) , before );
	place.moved( "School/Notes" , "Misc/Notes" );
	assert_eq!( trees( &place ) , before );
	// Out of what was backed up, so the snapshots name the new place as well.
	let old = place.inside( "Misc/Notes" );
	let id = place.library.move_folder( "Main" , &old , "/Papers" ).unwrap().id;
	let one = place.go( &id );
	assert_eq!( ( one.state , one.problem.as_str() ) , ( State::Done , "" ) );
	for pair in &one.snapshots {
		assert_eq!( place.snapshots()[ &pair.new ][ "paths" ] , serde_json::json!( [ "/Papers" , place.inside( "" ).trim_end_matches( '/' ) ] ) );
		assert!( place.restored( &pair.new ).contains_key( "/Papers/todo.txt" ) );
	}
	place.check();
}

#[test]
#[ignore = "needs restic"]
fn files_that_differ_stop_it_before_anything_is_written() {
	let place = Place::new( "2" );
	write( place.folder.path() , "source/School/Notes/todo.txt" , b"another" );
	backup( place.folder.path() , "2025-01-04 10:00:00" , "source" );
	let before = contents( &place.at( "slots" ) );
	let clash = place.inside( "School/Notes/todo.txt" );
	let preview = place.library.preview_folder_move( "Main" , &place.inside( "Misc/Notes" ) , &place.inside( "School/Notes" ) ).unwrap();
	assert_eq!( ( preview.snapshots , preview.joined , &preview.clashes ) , ( 3 , 1 , &vec![ clash.clone() ] ) );
	let one = place.go( &place.begin( "Misc/Notes" , "School/Notes" ) );
	assert_eq!( ( one.state , &one.clashes ) , ( State::Failed , &vec![ clash ] ) );
	assert!( contents( &place.at( "slots" ) ) == before );
	// The repo is free again, and the record can go.
	place.library.store.write( |tx| folder_moves::remove( tx , &one.id ) ).unwrap();
	place.moved( "Misc/Notes" , "School/Other" );
	place.check();
}

#[test]
#[ignore = "needs restic"]
fn one_that_was_cut_off_goes_on_without_making_any_twice() {
	// Where it is stopped: at this many reports of the run.
	std::thread::scope( |scope| {
		for first in 1..5 {
			scope.spawn( move || ( first..15 ).step_by( 4 ).for_each( cut_off_at ) );
		}
	});
}

fn cut_off_at( stop_at: u64 ) {
	let place = Place::new( "2" );
	// A folder in one of its own name, as this is what can be moved twice.
	write( place.folder.path() , "source/School/School/School/x.txt" , b"x" );
	backup( place.folder.path() , "2025-01-04 10:00:00" , "source" );
	backup( place.folder.path() , "2025-01-05 10:00:00" , "source" );
	let files: BTreeMap<String , Contents> = place.snapshots().into_keys().map( |id| ( id.clone() , place.restored( &id ) ) ).collect();
	let id = place.begin( "School/School" , "School" );
	let library = Arc::new( place.library );
	let ( seen , other ) = ( AtomicU64::new( 0 ) , Arc::downgrade( &library ) );
	let cut = move || {
		if seen.fetch_add( 1 , Ordering::Relaxed ) + 1 == stop_at {
			other.upgrade().unwrap().rearranges.stop();
		}
	};
	let _ = library.run_folder_moves( Arc::new( cut ) );
	let place = Place { library: Arc::into_inner( library ).unwrap() , folder: place.folder , repo: place.repo };
	let mut one = place.one( &id );
	if one.state == State::Done {
		return;
	}
	assert_eq!( one.state , State::Running , "{stop_at}: {}" , one.problem );
	assert_eq!( status( place.library.remove( "Main" ) ) , 409 );
	// As if it had ended before it could note the last snapshot that it made.
	if let Some( pair ) = one.snapshots.iter_mut().rev().find( |pair| !pair.new.is_empty() && place.snapshots().contains_key( &pair.old ) ) {
		pair.new.clear();
		place.library.store.write( |tx| folder_moves::save( tx , &one ) ).unwrap();
	}
	let one = place.go( &id );
	assert_eq!( ( one.state , one.problem.as_str() , one.snapshots.len() ) , ( State::Done , "" , 2 ) , "{stop_at}" );
	let after = place.snapshots();
	assert_eq!( after.len() , 5 , "{stop_at}" );
	let ( from , to ) = ( place.inside( "School/School" ) , place.inside( "School" ) );
	for pair in &one.snapshots {
		let wanted: Contents = files[ &pair.old ].iter().map( |( path , file )| ( now_at( path , &from , &to ) , file.clone() ) ).collect();
		assert_eq!( place.restored( &pair.new ) , wanted , "{stop_at}" );
	}
	place.check();
}

#[test]
#[ignore = "needs restic"]
fn what_makes_no_sense_or_is_in_use_is_refused_or_waits() {
	let place = Place::new( "2" );
	let try_it = |from: &str , to: &str| place.library.move_folder( "Main" , from , to );
	for ( from , to ) in [ ( "/" , "/a" ) , ( "/a" , "/" ) , ( "/a" , "/a/" ) , ( "/a" , "/a/b" ) , ( "/a/../b" , "/c" ) , ( "" , "/c" ) ] {
		assert!( [ 400 , 422 ].contains( &status( try_it( from , to ) ) ) , "{from} {to}" );
	}
	assert_eq!( status( place.library.preview_folder_move( "Main" , "/nothing" , "/b" ) ) , 404 );
	assert_eq!( status( place.library.move_folder( "None" , "/a" , "/b" ) ) , 404 );

	let id = place.begin( "Misc/Notes" , "School/Notes" );
	assert_eq!( status( try_it( "/a" , "/b" ) ) , 409 );
	assert_eq!( status( place.library.remove( "Main" ) ) , 409 );
	place.repo.importing.store( true , Ordering::Relaxed );
	assert_eq!( place.go( &id ).state , State::Waiting );
	place.repo.importing.store( false , Ordering::Relaxed );
	assert!( !place.repo.is_closing() );
	place.library.stop_folder_move( &id ).unwrap();
	assert_eq!( place.go( &id ).state , State::Stopped );

	// A copy that is not done needs the snapshots as they are.
	let copy = Merge { id: "a".into() , target: "Main".into() , state: State::Failed , ..Merge::default() };
	place.library.store.write( |tx| tx.put( crate::db::MERGES , "a" , &copy ) ).unwrap();
	assert_eq!( status( place.library.continue_folder_move( &id ) ) , 409 );
	place.library.store.write( |tx| merges::save( tx , &Merge { state: State::Done , ..copy } ) ).unwrap();
	place.library.continue_folder_move( &id ).unwrap();

	fs::rename( place.at( "slots/1" ) , place.at( "away" ) ).unwrap();
	assert_eq!( place.go( &id ).state , State::Waiting );
	fs::rename( place.at( "away" ) , place.at( "slots/1" ) ).unwrap();
	let one = place.go( &id );
	assert_eq!( ( one.state , one.problem.as_str() ) , ( State::Done , "" ) );
	assert_eq!( status( place.library.continue_folder_move( &id ) ) , 409 );
	place.check();
}

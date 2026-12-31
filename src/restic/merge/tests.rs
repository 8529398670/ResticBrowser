//! Merges of the repos `scripts/make_test_repos.sh` makes:
//! `cargo test restic:: -- --ignored`.

use std::collections::BTreeMap;
use std::fs;
use std::io::Write;
use std::process::{ Command , Stdio };
use std::time::Duration;

use sha2::{ Digest , Sha256 };

use super::super::library::{ FreshRepo , NewRepo };
use super::super::map::tests::clone;
use super::*;
use crate::config::Config;
use crate::db::{ CONTROL_MIGRATIONS , Options , Store };
use crate::encryption::Key;
use crate::models::merges::{ Damaged , Layout , Part };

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
		fs::create_dir_all( folder.path().join( "slots/2/x" ) ).unwrap();
		Place { folder , key , store , config }
	}

	fn slot( &self , below: &str ) -> PathBuf {
		self.folder.path().join( "slots" ).join( below )
	}

	fn library( &self ) -> Arc<Library> {
		let app = self.folder.path().join( "app" );
		Arc::new( Library::open( &self.config , &app , &self.key , self.store.clone() ) )
	}

	/// Adds the repos of slot 1 and starts a merge record for them.
	fn begin( &self , library: &Library , names: &[ &str ] , layout: Layout ) -> String {
		let mut parts = Vec::new();
		for name in names {
			let path = format!( "1/{name}" );
			let new = NewRepo { name , remote: "" , path: &path , password: "test-only" , view: "merged" , missing_files: "grey" };
			let repo = library.add( &new ).unwrap();
			library.refresh( &repo , &|| {} ).unwrap();
			let snapshots = layout::plan_of( layout , name , repo.index.as_ref().unwrap() ).unwrap();
			parts.push( Part { repo: name.to_string() , volume: name.to_string() , snapshots } );
		}
		let fresh = FreshRepo { name: "All" , remote: "" , slot: 2 , folder: "" , password: "test-only" , accepts_backups: false };
		library.create( &fresh ).unwrap();
		let merge = Merge { target: "All".into() , layout , check: true , parts , ..Merge::default() };
		self.store.write( |tx| merges::add( tx , merge ) ).unwrap().id
	}

	fn merge( &self , id: &str ) -> Merge {
		self.store.read( |tx| merges::get( tx , id ) ).unwrap()
	}

	fn again( &self , id: &str , change: impl Fn( &mut Merge ) ) {
		let change = |merge: &mut Merge| {
			change( merge );
			Ok( () )
		};
		self.store.write( |tx| merges::go_on( tx , id , change ) ).unwrap();
	}
}

fn restic( repo: &Path , arguments: &[ &str ] , input: Option<&[ u8 ]> ) -> String {
	let mut child = Command::new( "restic" )
		.args( [ "-q" , "--no-cache" , "--password-command" , "echo test-only" , "-r" ] )
		.arg( repo )
		.args( arguments )
		.stdin( Stdio::piped() )
		.stdout( Stdio::piped() )
		.stderr( Stdio::piped() )
		.spawn()
		.unwrap();
	child.stdin.take().unwrap().write_all( input.unwrap_or_default() ).unwrap();
	let ended = child.wait_with_output().unwrap();
	assert!( ended.status.success() , "{}" , String::from_utf8_lossy( &ended.stderr ) );
	String::from_utf8( ended.stdout ).unwrap()
}

fn count_snapshots( repo: &Path ) -> usize {
	fs::read_dir( repo.join( "snapshots" ) ).unwrap().count()
}

fn walk( folder: &Path , see: &mut dyn FnMut( &Path ) ) {
	for entry in fs::read_dir( folder ).unwrap() {
		let path = entry.unwrap().path();
		see( &path );
		if path.symlink_metadata().unwrap().is_dir() {
			walk( &path , see );
		}
	}
}

/// All there is to know of what is in a folder.
fn contents( folder: &Path ) -> BTreeMap<PathBuf , String> {
	use std::os::unix::fs::MetadataExt;

	let mut all = BTreeMap::new();
	walk( folder , &mut |path| {
		let facts = path.symlink_metadata().unwrap();
		let inside = if facts.is_symlink() {
			fs::read_link( path ).unwrap().display().to_string()
		} else if facts.is_file() {
			hex::encode( Sha256::digest( fs::read( path ).unwrap() ) )
		} else {
			String::new()
		};
		// restic does not set the date of a link everywhere.
		let date = if facts.is_symlink() { ( 0 , 0 ) } else { ( facts.mtime() , facts.mtime_nsec() ) };
		let known = format!( "{:o} {}.{} {inside}" , facts.mode() , date.0 , date.1 );
		all.insert( path.strip_prefix( folder ).unwrap().to_path_buf() , known );
	});
	assert!( !all.is_empty() );
	all
}

/// Restores a snapshot, and says what is in one folder of it.
fn restored( place: &Place , repo: &Path , id: &str , below: &str ) -> BTreeMap<PathBuf , String> {
	let out = tempfile::tempdir_in( place.folder.path() ).unwrap();
	restic( repo , &[ "restore" , "--no-lock" , id , "--target" , out.path().to_str().unwrap() ] , None );
	contents( &out.path().join( below.trim_start_matches( '/' ) ) )
}

fn assert_same( new: &BTreeMap<PathBuf , String> , old: &BTreeMap<PathBuf , String> ) {
	let paths: std::collections::BTreeSet<_> = new.keys().chain( old.keys() ).collect();
	let others: Vec<_> = paths.into_iter().filter( |path| new.get( *path ) != old.get( *path ) ).collect();
	let shown: Vec<_> = others.iter().take( 5 ).map( |path| ( path , new.get( *path ) , old.get( *path ) ) ).collect();
	assert!( others.is_empty() , "{} differ: {shown:#?}" , others.len() );
}

fn quiet() -> Box<dyn Fn() + Send + Sync> {
	Box::new( || {} )
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn repos_are_merged_whole_and_left_as_they_were() {
	let place = Place::new();
	clone( "alpha" , &place.slot( "1/Alpha" ) );
	clone( "beta" , &place.slot( "1/Beta" ) );
	let before = contents( &place.slot( "1" ) );
	let library = place.library();
	let id = place.begin( &library , &[ "Alpha" , "Beta" ] , Layout::Clean );
	assert!( library.remove( "Alpha" ).is_err() && library.set_accepts_backups( "All" , true ).is_err() );
	library.run_merge_by( 1_000_000 , quiet() ).unwrap();
	let merge = place.merge( &id );
	assert_eq!( ( merge.state , merge.problem.as_str() ) , ( State::Done , "" ) );
	assert_eq!( contents( &place.slot( "1" ) ) , before );
	assert!( !library.merge_folder( &id ).exists() );

	let all = place.slot( "2/All" );
	restic( &all , &[ "check" , "--read-data" ] , None );
	let made: usize = merge.parts.iter().map( |part| part.snapshots.len() ).sum();
	assert_eq!( count_snapshots( &all ) , made + 1 );
	let latest: serde_json::Value = serde_json::from_str( &restic( &all , &[ "snapshots" , "--json" , "latest" ] , None ) ).unwrap();
	let latest = latest.as_array().unwrap().iter().map( |one| one[ "time" ].as_str().unwrap().to_string() ).max();
	assert!( latest.is_some() );
	for part in &merge.parts {
		let old = place.slot( &format!( "1/{}" , part.repo ) );
		for one in [ part.snapshots.first().unwrap() , part.snapshots.last().unwrap() ] {
			assert!( one.checked && one.counted && one.damaged.is_empty() );
			assert!( one.put.starts_with( &format!( "/{}" , part.volume ) ) );
			assert_same(
				&restored( &place , &all , &one.made , &one.put ),
				&restored( &place , &old , &one.id , &one.strip ),
			);
		}
		let last = layout::newest( std::slice::from_ref( part ) )[ 0 ].clone();
		let combined = restored( &place , &all , &merge.combined , &last.put );
		for ( path , known ) in restored( &place , &old , &last.id , &last.strip ) {
			if !known.ends_with( ' ' ) {
				assert_eq!( combined.get( &path ) , Some( &known ) , "{}" , path.display() );
			}
		}
	}
	// What is in both repos is there once.
	let large = merge.parts[ 1 ].snapshots[ 0 ].added;
	assert!( large < 1_000_000 , "{large} bytes were added again" );

	// As if this program had ended before it could note what it had made.
	place.again( &id , |merge| {
		merge.combined.clear();
		let last = merge.parts[ 1 ].snapshots.last_mut().unwrap();
		( last.made , last.checked ) = ( String::new() , false );
	});
	library.run_merge( quiet() ).unwrap();
	assert_eq!( place.merge( &id ).state , State::Done );
	assert_eq!( count_snapshots( &all ) , made + 1 );
	assert_eq!( place.merge( &id ).combined , merge.combined );
	library.remove( "Alpha" ).unwrap();
}

/// Runs a merge, and stops it once it has read so much of one snapshot.
fn run_a_while( library: &Library , id: &str , step: u64 , by_owner: bool ) {
	std::thread::scope( |scope| {
		let run = scope.spawn( || library.run_merge_by( step , quiet() ).unwrap() );
		while !run.is_finished() {
			let live = library.merges.live( id );
			if live.is_some_and( |live| live.now().phase == Phase::Copying && live.just_read() > 200_000 ) {
				if by_owner {
					library.stop_merge( id ).unwrap();
				} else {
					library.merges.stop();
				}
			}
			std::thread::sleep( Duration::from_millis( 1 ) );
		}
	});
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn a_stopped_merge_goes_on_to_the_same_end() {
	let place = Place::new();
	clone( "alpha" , &place.slot( "1/Alpha" ) );
	let library = place.library();
	let id = place.begin( &library , &[ "Alpha" ] , Layout::Full );
	run_a_while( &library , &id , 1_000_000 , true );
	let merge = place.merge( &id );
	assert_eq!( merge.state , State::Stopped );
	assert_eq!( count_snapshots( &place.slot( "2/All" ) ) , merge.parts[ 0 ].snapshots.iter().filter( |one| !one.made.is_empty() ).count() );
	// Stopped ones do not go on by themselves.
	library.run_merge( quiet() ).unwrap();
	assert_eq!( place.merge( &id ).state , State::Stopped );

	// The end of this program is no stop.
	place.again( &id , |_| {} );
	run_a_while( &library , &id , 500_000 , false );
	assert_eq!( place.merge( &id ).state , State::Running );
	drop( library );
	let library = place.library();
	library.run_merge( quiet() ).unwrap();
	let merge = place.merge( &id );
	assert_eq!( ( merge.state , merge.problem.as_str() ) , ( State::Done , "" ) );
	let one = merge.parts[ 0 ].snapshots.last().unwrap();
	assert_eq!( ( one.strip.as_str() , one.put.as_str() ) , ( "/" , "/Alpha" ) );
	let old = restored( &place , &place.slot( "1/Alpha" ) , &one.id , "/" );
	assert_same( &restored( &place , &place.slot( "2/All" ) , &one.made , "/Alpha" ) , &old );
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn a_damaged_file_stops_the_merge_until_it_is_left_out() {
	let place = Place::new();
	clone( "alpha" , &place.slot( "1/Alpha" ) );
	let mut packs = Vec::new();
	walk( &place.slot( "1/Alpha/data" ) , &mut |path| {
		if path.is_file() {
			packs.push( ( path.metadata().unwrap().len() , path.to_path_buf() ) );
		}
	});
	let ( size , pack ) = packs.into_iter().max().unwrap();
	let library = place.library();
	let id = place.begin( &library , &[ "Alpha" ] , Layout::Clean );
	let mut bytes = fs::read( &pack ).unwrap();
	let middle = usize::try_from( size / 2 ).unwrap();
	bytes[ middle ] ^= 0xff;
	fs::set_permissions( &pack , std::os::unix::fs::PermissionsExt::from_mode( 0o600 ) ).unwrap();
	fs::write( &pack , &bytes ).unwrap();

	assert!( library.run_merge( quiet() ).is_err() );
	let merge = place.merge( &id );
	assert_eq!( merge.state , State::Failed );
	let damaged = merge.parts[ 0 ].snapshots[ 0 ].damaged.clone();
	assert_eq!( damaged.len() , 1 , "{damaged:?}" );
	assert!( damaged[ 0 ].path.starts_with( "/Alpha/" ) && damaged[ 0 ].path.ends_with( "large.bin" ) , "{damaged:?}" );
	assert!( merge.problem.contains( "Alpha" ) );
	assert_eq!( count_snapshots( &place.slot( "2/All" ) ) , 0 );

	// It is damaged still.
	place.again( &id , |_| {} );
	let _ = library.run_merge( quiet() );
	assert_eq!( place.merge( &id ).parts[ 0 ].snapshots[ 0 ].damaged , damaged );
	// The file is in other snapshots too, by other names in some.
	for _ in 0..10 {
		place.again( &id , |merge| merge.leave_out_damaged() );
		let _ = library.run_merge( quiet() );
		if place.merge( &id ).state == State::Done {
			break;
		}
	}
	let merge = place.merge( &id );
	assert_eq!( ( merge.state , merge.problem.as_str() ) , ( State::Done , "" ) );
	let one = &merge.parts[ 0 ].snapshots[ 0 ];
	assert_eq!( one.left_out , damaged );
	let listing = restic( &place.slot( "2/All" ) , &[ "ls" , &one.made ] , None );
	assert!( !listing.contains( "large.bin" ) && listing.contains( "report.txt" ) );
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn a_merge_waits_for_its_drive() {
	let place = Place::new();
	clone( "beta" , &place.slot( "1/Beta" ) );
	let library = place.library();
	let id = place.begin( &library , &[ "Beta" ] , Layout::Blended );
	fs::rename( place.slot( "1" ) , place.folder.path().join( "unplugged" ) ).unwrap();
	library.run_merge( quiet() ).unwrap();
	let merge = place.merge( &id );
	assert_eq!( merge.state , State::Waiting );
	assert!( merge.problem.contains( "Beta" ) );
	library.stop_merge( &id ).unwrap();
	assert_eq!( place.merge( &id ).state , State::Stopped );
	assert!( library.stop_merge( &id ).is_err() );
	place.again( &id , |_| {} );
	fs::rename( place.folder.path().join( "unplugged" ) , place.slot( "1" ) ).unwrap();
	library.drives();
	library.run_merge( quiet() ).unwrap();
	let merge = place.merge( &id );
	assert_eq!( ( merge.state , merge.problem.as_str() ) , ( State::Done , "" ) );
	let one = &merge.parts[ 0 ].snapshots[ 0 ];
	assert_eq!( ( one.strip.as_str() , one.put.as_str() ) , ( "/" , "/" ) );
	let old = restored( &place , &place.slot( "1/Beta" ) , &one.id , "/" );
	assert_same( &restored( &place , &place.slot( "2/All" ) , &one.made , "/" ) , &old );
}

#[test]
#[ignore = "needs restic"]
fn a_file_that_only_changed_inside_is_read_again() {
	let place = Place::new();
	let quietly = place.slot( "1/Quiet" );
	restic( &quietly , &[ "init" ] , None );
	for text in [ "one" , "two" ] {
		let backup = [ "backup" , "--stdin" , "--stdin-filename" , "/same.txt" , "--time" , "2025-01-01 10:00:00" ];
		restic( &quietly , &backup , Some( text.as_bytes() ) );
	}
	let library = place.library();
	let id = place.begin( &library , &[ "Quiet" ] , Layout::Clean );
	library.run_merge( quiet() ).unwrap();
	let merge = place.merge( &id );
	assert_eq!( ( merge.state , merge.problem.as_str() ) , ( State::Done , "" ) );
	let snapshots = &merge.parts[ 0 ].snapshots;
	assert!( snapshots.iter().any( |one| one.alone ) , "restic gave the two different dates" );
	let texts: std::collections::BTreeSet<String> = snapshots
		.iter()
		.map( |one| restic( &place.slot( "2/All" ) , &[ "dump" , &one.made , &one.paths[ 0 ] ] , None ) )
		.collect();
	assert_eq!( texts.into_iter().collect::<Vec<_>>() , [ "one" , "two" ] );
}

/// Adds a repo of a slot and reads it.
fn added( library: &Library , path: &str , name: &str ) -> Arc<Repo> {
	let new = NewRepo { name , remote: "" , path , password: "test-only" , view: "merged" , missing_files: "grey" };
	let repo = library.add( &new ).unwrap();
	library.refresh( &repo , &|| {} ).unwrap();
	repo
}

/// Starts a copy of these snapshots of a repo into Beta, or of all.
fn begin_copy( place: &Place , from: &Repo , picked: &[ String ] ) -> String {
	copy_into( place , from , "Beta" , picked )
}

fn copy_into( place: &Place , from: &Repo , target: &str , picked: &[ String ] ) -> String {
	let ( snapshots , known ) = layout::plan_copy( from.index.as_ref().unwrap() , picked ).unwrap();
	let part = Part { repo: from.entry.name.clone() , volume: String::new() , snapshots };
	let copy = Merge { kind: Kind::Copy , target: target.into() , check: true , parts: vec![ part ] , known , ..Merge::default() };
	place.store.write( |tx| merges::add( tx , copy ) ).unwrap().id
}

fn facts( repo: &Path , id: &str ) -> serde_json::Value {
	let all: serde_json::Value = serde_json::from_str( &restic( repo , &[ "snapshots" , "--no-lock" , "--json" , id ] , None ) ).unwrap();
	let mut one = all[ 0 ].clone();
	for field in [ "id" , "short_id" , "tree" , "parent" , "original" , "summary" , "program_version" , "parents" ] {
		one.as_object_mut().unwrap().remove( field );
	}
	one
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn a_repo_is_copied_into_one_that_has_its_own() {
	let place = Place::new();
	let ( alpha , beta ) = ( place.slot( "1/Alpha" ) , place.slot( "2/Beta" ) );
	clone( "alpha" , &alpha );
	clone( "beta" , &beta );
	let ( old , own ) = ( contents( &alpha ) , contents( &beta ) );
	let had = count_snapshots( &beta );
	let library = place.library();
	let from = added( &library , "1/Alpha" , "Alpha" );
	added( &library , "2/Beta" , "Beta" );

	// Only what was picked arrives.
	let ( all , _ ) = layout::plan_copy( from.index.as_ref().unwrap() , &[] ).unwrap();
	let picked = [ all[ 1 ].id.clone() , all[ 3 ].id.clone() ];
	let id = begin_copy( &place , &from , &picked );
	assert!( library.remove( "Alpha" ).is_err() && library.remove( "Beta" ).is_err() );
	library.run_merge_by( 1_000_000 , quiet() ).unwrap();
	let copy = place.merge( &id );
	assert_eq!( ( copy.state , copy.problem.as_str() , copy.combined.as_str() ) , ( State::Done , "" , "" ) );
	assert_eq!( count_snapshots( &beta ) , had + 2 );
	assert_eq!( copy.known.len() , all.len() );

	// The rest comes later, and what is there is not made again.
	let id = begin_copy( &place , &from , &[] );
	library.run_merge( quiet() ).unwrap();
	let whole = place.merge( &id );
	assert_eq!( ( whole.state , whole.problem.as_str() ) , ( State::Done , "" ) );
	assert_eq!( count_snapshots( &beta ) , had + all.len() );
	assert_eq!( whole.parts[ 0 ].snapshots[ 1 ].made , copy.parts[ 0 ].snapshots[ 0 ].made );
	for one in &whole.parts[ 0 ].snapshots {
		assert!( one.checked );
		assert_eq!( facts( &beta , &one.made ) , facts( &alpha , &one.id ) );
		assert_same( &restored( &place , &beta , &one.made , "/" ) , &restored( &place , &alpha , &one.id , "/" ) );
	}
	restic( &beta , &[ "check" , "--read-data" ] , None );
	assert_eq!( contents( &alpha ) , old );
	let now = contents( &beta );
	// The date of a folder changes with what is added to it.
	assert!( own.iter().filter( |( path , _ )| beta.join( path ).is_file() ).all( |( path , known )| now.get( path ) == Some( known ) ) );
	assert!( own.keys().all( |path| now.contains_key( path ) ) );

	// And back: they are Alpha's own.
	let id = {
		let back = library.get( "Beta" ).unwrap();
		library.refresh( &back , &|| {} ).unwrap();
		let made: Vec<String> = whole.parts[ 0 ].snapshots.iter().map( |one| one.made.clone() ).collect();
		copy_into( &place , &back , "Alpha" , &made )
	};
	library.run_merge( quiet() ).unwrap();
	assert_eq!( place.merge( &id ).state , State::Done , "{}" , place.merge( &id ).problem );
	assert_eq!( count_snapshots( &alpha ) , all.len() );
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn a_copy_makes_anew_what_is_there_but_not_the_same() {
	let place = Place::new();
	let ( alpha , beta ) = ( place.slot( "1/Alpha" ) , place.slot( "2/Beta" ) );
	clone( "alpha" , &alpha );
	clone( "beta" , &beta );
	let library = place.library();
	let from = added( &library , "1/Alpha" , "Alpha" );
	added( &library , "2/Beta" , "Beta" );
	let first = layout::plan_copy( from.index.as_ref().unwrap() , &[] ).unwrap().0[ 0 ].id.clone();
	restic( &beta , &[ "copy" , "--from-repo" , alpha.to_str().unwrap() , "--from-password-command" , "echo test-only" , &first ] , None );
	// One by restic itself is as good.
	let had = count_snapshots( &beta );
	begin_copy( &place , &from , std::slice::from_ref( &first ) );
	library.run_merge( quiet() ).unwrap();
	assert_eq!( count_snapshots( &beta ) , had );
	// One that a file was left out of is not.
	restic( &beta , &[ "forget" , &restic( &beta , &[ "snapshots" , "--json" ] , None ).parse::<serde_json::Value>().unwrap().as_array().unwrap().iter().find( |one| one[ "original" ] == first.as_str() ).unwrap()[ "id" ].as_str().unwrap().to_string() ] , None );
	let id = begin_copy( &place , &from , std::slice::from_ref( &first ) );
	let mut copy = place.merge( &id );
	let one = &mut copy.parts[ 0 ].snapshots[ 0 ];
	one.left_out = vec![ Damaged { path: format!( "{}/notes/report.txt" , one.paths[ 0 ] ) , problem: "test".into() } ];
	place.store.write( |tx| merges::save( tx , &copy ) ).unwrap();
	library.run_merge( quiet() ).unwrap();
	assert_eq!( count_snapshots( &beta ) , had );
	let id = begin_copy( &place , &from , std::slice::from_ref( &first ) );
	library.run_merge( quiet() ).unwrap();
	let one = place.merge( &id ).parts[ 0 ].snapshots[ 0 ].clone();
	assert!( one.anew && one.checked );
	assert_eq!( count_snapshots( &beta ) , had + 1 );
	assert_same( &restored( &place , &beta , &one.made , "/" ) , &restored( &place , &alpha , &first , "/" ) );
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn a_copy_that_was_cut_off_goes_on_beside_a_merge_and_takes_what_is_new() {
	let place = Place::new();
	let ( alpha , all ) = ( place.slot( "1/Alpha" ) , place.slot( "2/All" ) );
	clone( "alpha" , &alpha );
	let library = place.library();
	// The same snapshots, in other folders.
	let merged = place.begin( &library , &[ "Alpha" ] , Layout::Full );
	library.run_merge( quiet() ).unwrap();
	let merged = place.merge( &merged );
	assert_eq!( ( merged.state , merged.problem.as_str() ) , ( State::Done , "" ) );
	let had = count_snapshots( &all );

	let from = library.get( "Alpha" ).unwrap();
	let id = copy_into( &place , &from , "All" , &[] );
	run_a_while( &library , &id , 1_000_000 , true );
	assert_eq!( place.merge( &id ).state , State::Stopped );
	place.again( &id , |_| {} );
	run_a_while( &library , &id , 500_000 , false );
	assert_eq!( place.merge( &id ).state , State::Running );
	drop( ( from , library ) );
	let library = place.library();
	library.run_merge( quiet() ).unwrap();
	let copy = place.merge( &id );
	assert_eq!( ( copy.state , copy.problem.as_str() ) , ( State::Done , "" ) );
	let count = copy.parts[ 0 ].snapshots.len();
	assert_eq!( count_snapshots( &all ) , had + count );
	for ( one , other ) in copy.parts[ 0 ].snapshots.iter().zip( &merged.parts[ 0 ].snapshots ) {
		assert!( one.checked && !one.anew && one.made != other.made );
		assert_eq!( facts( &all , &one.made ) , facts( &alpha , &one.id ) );
	}

	// One more is made, and only that one is copied.
	let files = place.folder.path().join( "files" );
	fs::create_dir( &files ).unwrap();
	fs::write( files.join( "later.txt" ) , "later" ).unwrap();
	restic( &alpha , &[ "backup" , files.to_str().unwrap() ] , None );
	let from = library.get( "Alpha" ).unwrap();
	library.refresh( &from , &|| {} ).unwrap();
	let from = library.get( "Alpha" ).unwrap();
	let ( mut plan , known ) = layout::plan_copy( from.index.as_ref().unwrap() , &[] ).unwrap();
	plan.retain( |one| !copy.known.contains( &one.id ) );
	assert_eq!( plan.len() , 1 );
	place.again( &id , |copy| {
		copy.parts[ 0 ].snapshots.extend( plan.clone() );
		copy.known.clone_from( &known );
	});
	library.run_merge( quiet() ).unwrap();
	let now = place.merge( &id );
	assert_eq!( ( now.state , now.problem.as_str() ) , ( State::Done , "" ) );
	assert_eq!( count_snapshots( &all ) , had + count + 1 );
	let last = now.parts[ 0 ].snapshots.last().unwrap();
	assert_same( &restored( &place , &all , &last.made , "/" ) , &restored( &place , &alpha , &last.id , "/" ) );
	restic( &all , &[ "check" , "--read-data" ] , None );
}

#[test]
fn a_record_from_before_copies_is_a_merge() {
	let old: Merge = serde_json::from_str( r#"{"id":"a","target":"All","parts":[{"repo":"Alpha","snapshots":[{"id":"b"}]}]}"# ).unwrap();
	assert_eq!( ( old.kind , old.known.len() , old.parts[ 0 ].snapshots[ 0 ].anew ) , ( Kind::Merge , 0 , false ) );
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn a_moved_folder_is_neither_copied_nor_merged_again() {
	let place = Place::new();
	let ( alpha , all ) = ( place.slot( "1/Alpha" ) , place.slot( "2/All" ) );
	clone( "alpha" , &alpha );
	let library = place.library();
	let merged = place.begin( &library , &[ "Alpha" ] , Layout::Full );
	library.run_merge( quiet() ).unwrap();
	// A copy of what was merged, to a third repo.
	let fresh = FreshRepo { name: "Third" , remote: "" , slot: 2 , folder: "" , password: "test-only" , accepts_backups: false };
	library.create( &fresh ).unwrap();
	let source = library.get( "All" ).unwrap();
	library.refresh( &source , &|| {} ).unwrap();
	let copy = copy_into( &place , &library.get( "All" ).unwrap() , "Third" , &[] );
	library.run_merge( quiet() ).unwrap();
	assert_eq!( ( place.merge( &merged ).state , place.merge( &copy ).state ) , ( State::Done , State::Done ) );
	let had = ( count_snapshots( &all ) , count_snapshots( &place.slot( "2/Third" ) ) );
	let before = place.merge( &merged );

	library.move_folder( "All" , "/Alpha" , "/School/Alpha" ).unwrap();
	library.run_folder_moves( Arc::new( || {} ) ).unwrap();
	let after = place.merge( &merged );
	assert_ne!( after.parts[ 0 ].snapshots[ 0 ].made , before.parts[ 0 ].snapshots[ 0 ].made );
	assert_eq!( count_snapshots( &all ) , had.0 );
	for one in &after.parts[ 0 ].snapshots {
		assert!( all.join( "snapshots" ).join( &one.made ).is_file() );
	}

	// The copy knows them all, and has nothing to send.
	assert_eq!( library.copy_new( &copy ).err().unwrap().downcast_ref::<crate::errors::Refusal>().unwrap().status , 409 );
	// The merge goes on, and makes none of them again.
	place.again( &merged , |merge| merge.combined.clear() );
	library.run_merge( quiet() ).unwrap();
	let last = place.merge( &merged );
	assert_eq!( ( last.state , last.problem.as_str() ) , ( State::Done , "" ) );
	assert_eq!( last.parts[ 0 ].snapshots.iter().map( |one| &one.made ).collect::<Vec<_>>() , after.parts[ 0 ].snapshots.iter().map( |one| &one.made ).collect::<Vec<_>>() );
	assert!( count_snapshots( &all ) <= had.0 + 1 );
	assert_eq!( count_snapshots( &place.slot( "2/Third" ) ) , had.1 );
	restic( &all , &[ "check" , "--read-data" ] , None );
}

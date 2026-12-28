//! Checks against the repos `scripts/make_test_repos.sh` makes:
//! `cargo test restic:: -- --ignored`.

use super::*;
use std::process::Command;

pub fn made() -> PathBuf {
	Path::new( env!( "CARGO_MANIFEST_DIR" ) ).join( ".run/test-repos" )
}

fn password() -> Password {
	Password::File( made().join( "test.pass" ) )
}

pub fn restic( repo: &Path , arguments: &[ &str ] ) -> String {
	let out = Command::new( "restic" )
		.arg( "--repo" )
		.arg( repo )
		.arg( "--password-file" )
		.arg( made().join( "test.pass" ) )
		.arg( "--no-cache" )
		.args( arguments )
		.output()
		.unwrap();
	assert!( out.status.success() , "{}" , String::from_utf8_lossy( &out.stderr ) );
	String::from_utf8( out.stdout ).unwrap()
}

pub fn clone( name: &str , to: &Path ) {
	fs::create_dir_all( to.parent().unwrap() ).unwrap();
	assert!( Command::new( "cp" ).arg( "-R" ).arg( made().join( name ) ).arg( to ).status().unwrap().success() );
}

fn never() -> AtomicBool {
	AtomicBool::new( false )
}

fn packs( repo: &Path ) -> BTreeSet<String> {
	folders( &repo.join( "data" ) ).iter().flat_map( |part| names( &repo.join( "data" ).join( part ) ).unwrap() ).collect()
}

/// Changes a byte in the middle of a file.
fn damage( file: &Path ) {
	assert!( Command::new( "chmod" ).arg( "u+w" ).arg( file ).status().unwrap().success() );
	let mut bytes = fs::read( file ).unwrap();
	let middle = bytes.len() / 2;
	bytes[ middle ] ^= 1;
	fs::write( file , bytes ).unwrap();
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn a_map_is_everything_but_the_contents() {
	let folder = tempfile::tempdir().unwrap();
	let ( repo , map ) = ( made().join( "alpha" ) , folder.path().join( "map" ) );
	let facts = copy( &repo , &password() , None , &map , &never() ).unwrap();
	assert_eq!( facts.snapshots , 6 );
	assert_eq!( check_files( &map ).unwrap() , facts );

	// Only packs with folder listings, and all of those.
	let opened = reader::open( &repo , &password() ).unwrap();
	let wanted: BTreeSet<String> = listing_packs( &opened ).unwrap().into_iter().map( |( name , _ )| name ).collect();
	assert_eq!( packs( &map ) , wanted );
	assert!( packs( &map ).len() < packs( &repo ).len() );

	// restic itself sees the same snapshots and files in it.
	assert_eq!( restic( &map , &[ "snapshots" , "--json" ] ) , restic( &repo , &[ "snapshots" , "--json" ] ) );
	assert_eq!( restic( &map , &[ "ls" , "--json" , "latest" ] ) , restic( &repo , &[ "ls" , "--json" , "latest" ] ) );
	let walked = check_contents( &map , &password() ).unwrap();
	assert!( walked.snapshots == 6 && walked.files > 2500 && walked.chunks > 2500 , "{walked:?}" );
	assert!( check_contents( &map , &Password::Text( "wrong".into() ) ).unwrap_err().is::<reader::WrongPassword>() );
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn a_map_brings_back_a_repo_that_lost_its_index_and_folders() {
	let folder = tempfile::tempdir().unwrap();
	let ( repo , map ) = ( folder.path().join( "repo" ) , folder.path().join( "map" ) );
	clone( "alpha" , &repo );
	copy( &repo , &password() , None , &map , &never() ).unwrap();
	let mut tar = Vec::new();
	pack( &map , &mut tar ).unwrap();

	for name in packs( &map ) {
		fs::remove_file( repo.join( pack_path( &name ) ) ).unwrap();
	}
	fs::remove_dir_all( repo.join( "index" ) ).unwrap();
	fs::remove_dir_all( repo.join( "snapshots" ) ).unwrap();

	let unpacked = folder.path().join( "unpacked" );
	fs::create_dir( &unpacked ).unwrap();
	unpack( &tar[ .. ] , &unpacked ).unwrap();
	assert_eq!( contents( &unpacked ).unwrap() , contents( &map ).unwrap() );
	let from = format!( "{}/" , unpacked.display() );
	assert!( Command::new( "rsync" ).args( [ "-a" , &from ] ).arg( &repo ).status().unwrap().success() );
	restic( &repo , &[ "check" , "--read-data" ] );
	assert_eq!( restic( &repo , &[ "snapshots" , "--json" ] ) , restic( &made().join( "alpha" ) , &[ "snapshots" , "--json" ] ) );
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn maps_are_made_when_something_changed_and_the_oldest_go() {
	let folder = tempfile::tempdir().unwrap();
	let repo = folder.path().join( "repo" );
	clone( "beta" , &repo );
	let maps = Maps::new( folder.path().join( "maps" ) );
	let make = || {
		// A map's name has its second in it.
		std::thread::sleep( std::time::Duration::from_millis( 1100 ) );
		maps.make( "Beta" , &repo , &password() , 2 , &never() )
	};
	let first = make().unwrap().unwrap();
	assert!( make().unwrap().is_none() );

	let note = folder.path().join( "note.txt" );
	let mut made = vec![ first.id ];
	for text in [ "one" , "two" ] {
		fs::write( &note , text ).unwrap();
		restic( &repo , &[ "backup" , note.to_str().unwrap() ] );
		made.push( make().unwrap().unwrap().id );
	}
	made.reverse();
	let kept: Vec<String> = maps.list().into_iter().map( |kept| kept.id ).collect();
	assert_eq!( kept , made[ ..2 ] );
	assert!( maps.find( &made[ 2 ] ).is_err() && maps.find( "../../etc" ).is_err() );
	for id in &kept {
		check_files( &maps.find( id ).unwrap().1 ).unwrap();
	}
	#[cfg( unix )]
	{
		use std::os::unix::fs::MetadataExt;
		let key = names( &repo.join( "keys" ) ).unwrap().pop_first().unwrap();
		let shared = maps.find( &kept[ 0 ] ).unwrap().1.join( "keys" ).join( key );
		assert_eq!( fs::metadata( shared ).unwrap().nlink() , 2 );
	}

	// What is damaged in the last map is copied again, not carried on.
	let last = maps.find( &kept[ 0 ] ).unwrap().1;
	let held = packs( &last ).pop_first().unwrap();
	damage( &last.join( pack_path( &held ) ) );
	fs::write( &note , "three" ).unwrap();
	restic( &repo , &[ "backup" , note.to_str().unwrap() ] );
	let after = make().unwrap().unwrap();
	check_files( &maps.find( &after.id ).unwrap().1 ).unwrap();

	// A damaged repo gives no map, and takes none away.
	let before: Vec<String> = maps.list().into_iter().map( |kept| kept.id ).collect();
	fs::write( &note , "four" ).unwrap();
	restic( &repo , &[ "backup" , note.to_str().unwrap() ] );
	let newest = names( &repo.join( "snapshots" ) ).unwrap();
	let known = names( &maps.find( &after.id ).unwrap().1.join( "snapshots" ) ).unwrap();
	damage( &repo.join( "snapshots" ).join( newest.difference( &known ).next().unwrap() ) );
	let why = make().unwrap_err().to_string();
	assert!( why.contains( "damaged" ) , "{why}" );
	assert_eq!( maps.list().into_iter().map( |kept| kept.id ).collect::<Vec<_>>() , before );
	let own = folder.path().join( "maps" ).join( before[ 0 ].split( '/' ).next().unwrap() );
	assert!( folders( &own ).iter().all( |name| !name.starts_with( UNFINISHED ) ) );
}

#[test]
fn a_tar_that_is_not_a_map_is_refused() {
	let id = "ab".repeat( 32 );
	for good in [ "config".into() , "keys".into() , format!( "index/{id}" ) , "data/ab".into() , format!( "data/ab/{id}" ) ] {
		assert!( is_map_path( &good ) , "{good}" );
	}
	for bad in [ "".into() , "/config".into() , "../config".into() , "keys/../x".into() , "data/cd/x".into() , format!( "data/cd/{id}" ) , format!( "locks/{id}" ) , format!( "./keys/{id}" ) ] {
		assert!( !is_map_path( &bad ) , "{bad}" );
	}
	let mut tar = tar::Builder::new( Vec::new() );
	let mut header = tar::Header::new_gnu();
	header.set_size( 1 );
	tar.append_data( &mut header , "other.txt" , &b"x"[ .. ] ).unwrap();
	let folder = tempfile::tempdir().unwrap();
	assert!( unpack( &tar.into_inner().unwrap()[ .. ] , folder.path() ).is_err() );
	assert_eq!( fs::read_dir( folder.path() ).unwrap().count() , 0 );
}

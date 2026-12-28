//! Checks against the repos `scripts/make_test_repos.sh` makes, and against
//! what `restic` itself says about them:
//! `cargo test index:: -- --ignored`.

use std::collections::BTreeMap;
use std::path::{ Path , PathBuf };
use std::process::Command;
use std::sync::Arc;
use std::sync::atomic::AtomicBool;

use super::query::{ self , Ask , Paths , Source , View };
use super::scan::{ self , Outcome , Watch };
use super::{ Index , Kind , join , latest };
use crate::encryption::Key;
use crate::errors::Result;
use crate::restic::reader::{ self , Password };

const DOCS: &str = "/documents";

fn made() -> PathBuf {
	Path::new( env!( "CARGO_MANIFEST_DIR" ) ).join( ".run/test-repos" )
}

fn restic( repo: &Path , arguments: &[ &str ] ) -> String {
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

fn refresh( index: &Index , repo: &Path , stop: bool ) -> Result<Outcome> {
	let stop = AtomicBool::new( stop );
	let opened = reader::open( repo , &Password::File( made().join( "test.pass" ) ) )?;
	scan::refresh( index , opened , &Watch { stop: &stop , progress: &|_| {} } )
}

fn empty_index( folder: &tempfile::TempDir , name: &str ) -> Index {
	Index::open( &folder.path().join( format!( "{name}.db" ) ) , &Key::random() , true ).unwrap()
}

type Listing = BTreeMap<String , ( Kind , u64 , i64 )>;

fn walk( index: &Index , number: u32 ) -> Listing {
	let mut found = Listing::new();
	index
		.store
		.read( |tx| {
			let mut folders = vec![ "/".to_string() ];
			while let Some( folder ) = folders.pop() {
				for child in index.folder( tx , &folder )? {
					let mut held =
						child.versions.iter().filter( |version| version.runs.iter().any( |own| own == number ) );
					let Some( version ) = held.next() else { continue };
					assert!( held.next().is_none() , "two versions of {} in one snapshot" , child.name );
					let path = join( &folder , &child.name );
					// A folder's own date is the newest it had, so it is not compared.
					let entry = match version.kind {
						Kind::Folder => {
							folders.push( path.clone() );
							( Kind::Folder , 0 , 0 )
						}
						kind => ( kind , version.size , version.modified.unwrap().div_euclid( 1000 ) ),
					};
					found.insert( path , entry );
				}
			}
			Ok( () )
		})
		.unwrap();
	found
}

fn list( repo: &Path , id: &str ) -> Listing {
	let mut found = Listing::new();
	for line in restic( repo , &[ "ls" , "--json" , id ] ).lines() {
		let node: serde_json::Value = serde_json::from_str( line ).unwrap();
		let Some( path ) = node[ "path" ].as_str() else { continue };
		let kind = match node[ "type" ].as_str().unwrap() {
			"dir" => Kind::Folder,
			"file" => Kind::File,
			"symlink" => Kind::Link,
			_ => Kind::Other,
		};
		let time: jiff::Timestamp = node[ "mtime" ].as_str().unwrap().parse().unwrap();
		let entry = if kind == Kind::Folder {
			( kind , 0 , 0 )
		} else {
			( kind , node[ "size" ].as_u64().unwrap_or( 0 ) , time.as_second() )
		};
		found.insert( path.to_string() , entry );
	}
	found
}

fn assert_matches( index: &Index , repo: &Path , wanted: usize ) {
	let snapshots = index.store.read( |tx| index.snapshots( tx ) ).unwrap();
	assert_eq!( snapshots.len() , wanted );
	for snapshot in snapshots {
		assert!( snapshot.ready );
		let own = walk( index , snapshot.number );
		assert!( own.len() > 4 , "{} paths" , own.len() );
		assert_eq!( own , list( repo , &snapshot.id ) );
	}
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn the_index_is_what_restic_lists() {
	let folder = tempfile::tempdir().unwrap();
	for ( name , snapshots ) in [ ( "alpha" , 6 ) , ( "beta" , 1 ) , ( "empty" , 0 ) ] {
		let index = empty_index( &folder , name );
		let repo = made().join( name );
		assert_eq!( refresh( &index , &repo , false ).unwrap().added , snapshots );
		assert_matches( &index , &repo , snapshots );
		assert_eq!( refresh( &index , &repo , false ).unwrap() , Outcome::default() );
	}
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn follows_forgotten_and_new_snapshots_and_survives_a_stop() {
	let folder = tempfile::tempdir().unwrap();
	let repo = folder.path().join( "repo" );
	assert!( Command::new( "cp" ).arg( "-R" ).arg( made().join( "alpha" ) ).arg( &repo ).status().unwrap().success() );
	let index = empty_index( &folder , "own" );
	assert!( refresh( &index , &repo , true ).is_err() );
	let shown = index.store.read( |tx| index.snapshots( tx ) ).unwrap();
	assert!( shown.iter().all( |snapshot| !snapshot.ready ) && latest( &shown , i64::MAX ).is_empty() );
	assert_eq!( refresh( &index , &repo , false ).unwrap().added , 6 );
	assert_matches( &index , &repo , 6 );

	let snapshots = index.store.read( |tx| index.snapshots( tx ) ).unwrap();
	restic( &repo , &[ "forget" , &snapshots[ 0 ].id , &snapshots[ 4 ].id ] );
	assert_eq!( refresh( &index , &repo , false ).unwrap() , Outcome { added: 0 , removed: 2 } );
	assert_matches( &index , &repo , 4 );
	// What is left is what a new index of the same repo has.
	let sources = [ source( "own" , index ) ];
	assert_eq!( find( &sources , &full( View::Merged ) , "new.txt" ) , Vec::<String>::new() );

	let more = folder.path().join( "more" );
	std::fs::create_dir( &more ).unwrap();
	for number in 0..5 {
		std::fs::write( more.join( format!( "{number}.txt" ) ) , "x" ).unwrap();
	}
	restic( &repo , &[ "backup" , more.to_str().unwrap() ] );
	assert_eq!( refresh( &sources[ 0 ].index , &repo , false ).unwrap() , Outcome { added: 1 , removed: 0 } );
	assert_matches( &sources[ 0 ].index , &repo , 5 );
}

fn source( name: &str , index: Index ) -> Source {
	Source { name: name.into() , index: Arc::new( index ) }
}

fn both( folder: &tempfile::TempDir ) -> Vec<Source> {
	let scanned = |name: &str| {
		let index = empty_index( folder , name );
		refresh( &index , &made().join( name ) , false ).unwrap();
		source( name , index )
	};
	vec![ scanned( "alpha" ) , scanned( "beta" ) ]
}

fn ask( view: View ) -> Ask {
	Ask { view , paths: Paths::Backup , at: 0 , hide_missing: false }
}

fn full( view: View ) -> Ask {
	Ask { paths: Paths::Full , ..ask( view ) }
}

fn find( sources: &[ Source ] , ask: &Ask , words: &str ) -> Vec<String> {
	query::search( sources , ask , words ).unwrap().0.into_iter().map( |row| row.path ).collect()
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn the_views_answer_what_they_say() {
	let folder = tempfile::tempdir().unwrap();
	let all = both( &folder );
	let alpha = &all[ ..1 ];
	let names = |sources: &[ Source ] , ask: &Ask , path: &str| -> Vec<String> {
		query::tree( sources , ask , path ).unwrap().into_iter().map( |row| row.name ).collect()
	};
	let row = |sources: &[ Source ] , ask: &Ask , folder: &str , name: &str| {
		query::tree( sources , ask , folder ).unwrap().into_iter().find( |row| row.name == name )
	};

	// The backed-up folders are the top.
	assert_eq!( names( alpha , &ask( View::Merged ) , "/" ) , [ "documents" , "elsewhere" ] );
	assert_eq!( names( alpha , &full( View::Merged ) , "/" ) , [ "Users" ] );

	// Merged: everything that ever was.
	let merged = ask( View::Merged );
	assert_eq!( names( alpha , &merged , DOCS ) , [ "many" , "notes" , "old-layout" , "photos" , "thesis" ] );
	let todo = row( alpha , &merged , "/documents/notes" , "todo.txt" ).unwrap();
	assert_eq!( ( todo.versions , todo.snapshots , todo.missing ) , ( 3 , 5 , false ) );
	let deleted = row( alpha , &merged , "/documents/notes" , "deleted.txt" ).unwrap();
	assert_eq!( ( deleted.versions , deleted.snapshots , deleted.missing ) , ( 1 , 2 , true ) );
	// A later backup of another folder does not make these look deleted.
	assert!( !row( alpha , &merged , "/" , "documents" ).unwrap().missing );
	let hidden = Ask { hide_missing: true , ..merged };
	assert!( row( alpha , &hidden , "/documents/notes" , "deleted.txt" ).is_none() );
	assert!( row( alpha , &hidden , DOCS , "old-layout" ).is_none() );

	// Moved: the old places are part of the new one.
	let moved = ask( View::Moved );
	assert!( row( alpha , &moved , DOCS , "old-layout" ).is_none() );
	let intro = row( alpha , &moved , "/documents/thesis" , "introduction.md" ).unwrap();
	assert_eq!( ( intro.versions , intro.snapshots , intro.moved_from ) , ( 1 , 5 , 2 ) );
	assert!( row( alpha , &moved , "/documents/thesis" , "chapter1.md" ).is_none() );
	assert!( row( alpha , &moved , "/documents/notes" , "deleted.txt" ).unwrap().missing );
	let versions = query::versions( alpha , &moved , "/documents/thesis/introduction.md" , false ).unwrap();
	assert_eq!( versions.versions.len() , 3 );
	assert!( versions.versions.iter().all( |version| version.content == 0 && !version.likely ) );

	// Point in time: as it was.
	let march = crate::time::Time::parse( "2025-03-15T00:00:00Z" ).unwrap();
	let point = Ask { at: march.unix_millis() , ..ask( View::Point ) };
	assert_eq!( names( alpha , &point , "/" ) , [ "documents" ] );
	assert_eq!( names( alpha , &point , DOCS ) , [ "many" , "notes" , "photos" , "thesis" ] );
	assert!( row( alpha , &point , "/documents/notes" , "new.txt" ).is_none() );
	assert_eq!( row( alpha , &point , "/documents/notes" , "todo.txt" ).unwrap().versions , 1 );

	// Two repos: one row, and the content they share is one version.
	let todo = row( &all , &merged , "/documents/notes" , "todo.txt" ).unwrap();
	assert_eq!( ( todo.versions , todo.snapshots ) , ( 3 , 6 ) );
	assert_eq!( todo.repos , [ "alpha" , "beta" ] );
	assert_eq!( todo.newest.repo , "beta" );
	let large = query::versions( &all , &merged , "/documents/thesis/figures/large.bin" , false ).unwrap().versions;
	assert_eq!( large.len() , 2 );
	assert_eq!( large[ 0 ].content , large[ 1 ].content );
	assert!( large.iter().any( |version| version.likely ) );
}

#[test]
#[ignore = "needs restic and scripts/make_test_repos.sh"]
fn search_copies_duplicates_and_differences() {
	let folder = tempfile::tempdir().unwrap();
	let all = both( &folder );
	let alpha = &all[ ..1 ];
	let merged = ask( View::Merged );
	assert_eq!( find( alpha , &merged , "INTRO" ) , [ "/documents/thesis/introduction.md" ] );
	assert_eq!( find( alpha , &merged , "thesis/ch" ).len() , 2 );
	assert_eq!( find( alpha , &merged , "日本語" ).len() , 1 );
	assert_eq!( find( alpha , &ask( View::Moved ) , "chapter1" ) , Vec::<String>::new() );
	let ( rows , more ) = query::search( alpha , &merged , "file-" ).unwrap();
	assert!( more && rows.len() == query::MOST_MATCHES );

	let index = &alpha[ 0 ].index;
	let duplicates = index.store.read( |tx| index.duplicates( tx ) ).unwrap();
	assert_eq!( duplicates.len() , 1 );
	assert_eq!( ( duplicates[ 0 ].count , duplicates[ 0 ].size ) , ( 2 , 8893 ) );

	let snapshots = index.store.read( |tx| index.snapshots( tx ) ).unwrap();
	let top = find( alpha , &full( View::Merged ) , "report" );
	let report = top.iter().find( |path| path.ends_with( "/notes/report.txt" ) ).unwrap();
	let located = query::locate( index , &snapshots[ 0 ].id , report ).unwrap();
	let copies = query::copies( &all , &located , "alpha" ).unwrap();
	assert_eq!( copies.len() , 3 , "{:?}" , copies.iter().map( |copy| &copy.path ).collect::<Vec<_>>() );
	assert!( copies.iter().all( |copy| copy.current && !copy.likely ) );
	assert!( query::locate( index , &snapshots[ 5 ].id , report ).is_err() );
	let large = find( alpha , &full( View::Merged ) , "thesis/figures/large" );
	let located = query::locate( index , &snapshots[ 4 ].id , large.last().unwrap() ).unwrap();
	assert!( query::copies( &all , &located , "alpha" ).unwrap().iter().any( |copy| copy.likely && copy.repo == "beta" ) );

	let differ = |after: ( &Source , u32 ) , path: &str| -> Vec<( String , String )> {
		let before = ( &alpha[ 0 ] , snapshots[ 3 ].number );
		let found = query::differences( before , after , Paths::Backup , path ).unwrap();
		found.into_iter().map( |one| ( one.name , one.status ) ).collect()
	};
	let pair = |name: &str , status: &str| ( name.to_string() , status.to_string() );
	let next = ( &alpha[ 0 ] , snapshots[ 4 ].number );
	assert_eq!( differ( next , DOCS ) , [ pair( "notes" , "changed" ) ] );
	assert_eq!( differ( next , "/documents/notes" ) , [ pair( "new.txt" , "added" ) ] );
	let beta = all[ 1 ].index.store.read( |tx| all[ 1 ].index.snapshots( tx ) ).unwrap();
	let other = ( &all[ 1 ] , beta[ 0 ].number );
	assert_eq!( differ( other , DOCS ) , [ pair( "notes" , "changed" ) , pair( "thesis" , "likely_same" ) ] );
}

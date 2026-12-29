//! Where the files of an old repo go in the new one.

use std::collections::{ BTreeMap , BTreeSet };

use crate::errors::{ Result , invalid_field };
use crate::index::{ self , Index , Kind , Snapshot };
use crate::models::merges::{ Copied , Layout , Part };

/// How deep a volume can be.
const DEPTH: usize = 4;
/// How many folders and files a count of clashes looks at.
const MOST_LOOKED_AT: usize = 200_000;

/// A volume's name, cleaned: `Dropbox/School`.
pub fn volume( text: &str ) -> Result<String> {
	let parts: Vec<&str> = text.split( '/' ).map( str::trim ).filter( |part| !part.is_empty() ).collect();
	let is_sound = |part: &&str| {
		part.len() <= 100
			&& !matches!( *part , "." | ".." )
			&& !part.contains( |c: char| c.is_control() || "\\:*?\"<>|".contains( c ) )
	};
	if parts.is_empty() || parts.len() > DEPTH || !parts.iter().all( is_sound ) {
		let message = "a volume has to be a plain folder name, or up to 4 of them with / between";
		return Err( invalid_field( "volume" , message ).into() );
	}
	Ok( parts.join( "/" ) )
}

/// Whether one is the other or inside it. Some systems that files are restored
/// on do not tell case apart.
pub fn overlap( a: &str , b: &str ) -> bool {
	let ( a , b ) = ( format!( "{}/" , a.to_lowercase() ) , format!( "{}/" , b.to_lowercase() ) );
	a.starts_with( &b ) || b.starts_with( &a )
}

fn parent( path: &str ) -> String {
	index::split( path ).map_or( "/" , |( folder , _ )| folder ).to_string()
}

fn base( path: &str ) -> &str {
	index::split( path ).map_or( "" , |( _ , name )| name )
}

fn is_inside( path: &str , folder: &str ) -> bool {
	folder == "/" || path == folder || path.strip_prefix( folder ).is_some_and( |rest| rest.starts_with( '/' ) )
}

fn common( paths: &[ String ] ) -> String {
	let mut shared = paths.first().cloned().unwrap_or_else( || "/".into() );
	while !paths.iter().all( |path| is_inside( path , &shared ) ) {
		shared = parent( &shared );
	}
	shared
}

/// `path` with `strip` taken off and `put` in its place.
pub fn moved( path: &str , strip: &str , put: &str ) -> String {
	let rest = if strip == "/" { path } else { path.strip_prefix( strip ).unwrap_or( path ) };
	let whole = format!( "{}/{}" , put.trim_end_matches( '/' ) , rest.trim_start_matches( '/' ) );
	let whole = whole.trim_end_matches( '/' );
	if whole.is_empty() { "/".into() } else { whole.into() }
}

/// A snapshot's backed-up folders, by their paths in its tree. A backup of a
/// relative path keeps only the end of it in the tree.
fn in_tree( snapshot: &Snapshot , is_folder: &dyn Fn( &str ) -> Option<bool> ) -> ( Vec<String> , String ) {
	let mut paths = Vec::new();
	let mut tops = Vec::new();
	for path in &snapshot.paths {
		let path = if path.len() > 1 { path.trim_end_matches( '/' ) } else { path };
		// `/home/me/notes` , then `/me/notes` and `/notes`.
		let mut ends = path.match_indices( '/' ).map( |( at , _ )| &path[ at.. ] );
		let found = ends.find_map( |end| Some( ( end.to_string() , is_folder( end )? ) ) );
		let ( path , folder ) = found.unwrap_or_else( || ( "/".into() , true ) );
		tops.push( if folder { path.clone() } else { parent( &path ) } );
		paths.push( path );
	}
	( paths , common( &tops ) )
}

/// What to make of each snapshot. `is_folder` says what is at a path in one.
pub fn plan(
	layout: Layout,
	volume: &str,
	snapshots: &[ Snapshot ],
	is_folder: &dyn Fn( &Snapshot , &str ) -> Option<bool>,
) -> Vec<Copied> {
	let found: Vec<_> = snapshots.iter().map( |one| in_tree( one , &|path| is_folder( one , path ) ) ).collect();
	let tops: Vec<String> = found.iter().map( |( _ , top )| top.clone() ).collect();
	let names: BTreeSet<String> = tops.iter().map( |top| base( top ).to_lowercase() ).collect();
	let shared = common( &tops );
	let put = if layout == Layout::Blended { "/".to_string() } else { format!( "/{volume}" ) };
	snapshots
		.iter()
		.zip( found )
		.map( |( snapshot , ( paths , top ) )| {
			let strip = match layout {
				Layout::Full | Layout::Blended => "/".into(),
				// The same folder each time, maybe from another drive.
				Layout::Clean if names.len() == 1 => top,
				// Or one has the others in it, and their levels have to line up.
				Layout::Clean if shared != "/" || tops.contains( &shared ) => shared.clone(),
				Layout::Clean => parent( &top ),
			};
			Copied {
				id: snapshot.id.clone(),
				host: snapshot.host.clone(),
				time: snapshot.time,
				paths: paths.iter().map( |path| moved( path , &strip , &put ) ).collect(),
				strip,
				put: put.clone(),
				..Copied::default()
			}
		})
		.collect()
}

/// [`plan`] for the snapshots an index has.
pub fn plan_of( layout: Layout , volume: &str , index: &Index ) -> Result<Vec<Copied>> {
	index.store.read( |tx| {
		let snapshots: Vec<Snapshot> = index.snapshots( tx )?.into_iter().filter( |one| one.ready ).collect();
		let is_folder = |snapshot: &Snapshot , path: &str| {
			if path == "/" {
				return Some( true );
			}
			let names = index.at( tx , path ).ok()?;
			let mut versions = names.iter().flat_map( |child| &child.versions );
			let own = versions.find( |version| version.runs.iter().any( |number| number == snapshot.number ) )?;
			Some( own.kind == Kind::Folder )
		};
		Ok( plan( layout , volume , &snapshots , &is_folder ) )
	})
}

/// What to make of the snapshots of a repo that is copied as it is: these, or
/// all when none are named. The other answer is every snapshot it has.
pub fn plan_copy( index: &Index , picked: &[ String ] ) -> Result<( Vec<Copied> , Vec<String> )> {
	let mut snapshots = index.store.read( |tx| index.snapshots( tx ) )?;
	snapshots.retain( |one| one.ready );
	let known = snapshots.iter().map( |one| one.id.clone() ).collect();
	let wanted = snapshots.into_iter().filter( |one| picked.is_empty() || picked.contains( &one.id ) );
	let plan = wanted
		.map( |one| Copied {
			id: one.id,
			host: one.host,
			time: one.time,
			strip: "/".into(),
			put: "/".into(),
			paths: one.paths,
			..Copied::default()
		})
		.collect();
	Ok( ( plan , known ) )
}

/// Something right in a volume.
pub struct Top {
	pub name: String,
	pub is_folder: bool,
	pub files: u64,
	pub bytes: u64,
}

/// What the newest snapshots have where their contents are taken from.
pub fn tops( copies: &[ &Copied ] , index: &Index ) -> Result<Vec<Top>> {
	index.store.read( |tx| {
		let numbers: BTreeMap<String , u32> = index.snapshots( tx )?.into_iter().map( |one| ( one.id , one.number ) ).collect();
		let mut found = BTreeMap::<String , Top>::new();
		for one in copies {
			let Some( number ) = numbers.get( &one.id ) else { continue };
			for child in index.folder( tx , &one.strip )? {
				let Some( now ) = child.versions.iter().find( |version| version.runs.iter().any( |run| run == *number ) ) else { continue };
				let ( is_folder , files ) = ( now.kind == Kind::Folder , now.files.unwrap_or( 1 ) );
				let top = Top { name: child.name.clone() , is_folder , files , bytes: now.size };
				// Two snapshots can both have some of a folder: the one with more tells more.
				if found.get( &child.name ).is_none_or( |own| own.files < top.files ) {
					found.insert( child.name.clone() , top );
				}
			}
		}
		Ok( found.into_values().collect() )
	})
}

/// The snapshots that together hold everything: of each repo the newest of
/// each computer and place, without those a newer one covers.
pub fn newest( parts: &[ Part ] ) -> Vec<&Copied> {
	let mut all = Vec::new();
	for part in parts {
		let mut kept: Vec<&Copied> = Vec::new();
		let mut snapshots: Vec<&Copied> = part.snapshots.iter().collect();
		snapshots.sort_by_key( |one| std::cmp::Reverse( one.time ) );
		for one in snapshots {
			let is_covered = kept.iter().any( |newer| {
				newer.host == one.host
					&& one.paths.iter().all( |path| newer.paths.iter().any( |own| is_inside( path , own ) ) )
			});
			if !is_covered {
				kept.push( one );
			}
		}
		all.extend( kept );
	}
	all
}

/// The files of a blended tree that are in the newest snapshots of two repos
/// and differ, and whether there are more than were counted.
pub fn clashes( indexes: &[ &Index ] ) -> Result<( u64 , bool )> {
	let mut last = Vec::new();
	for index in indexes {
		let snapshots = index.store.read( |tx| index.snapshots( tx ) )?;
		last.push( index::latest( &snapshots , i64::MAX ) );
	}
	let ( mut count , mut looked_at ) = ( 0 , 0 );
	let mut waiting = vec![ ( "/".to_string() , ( 0..indexes.len() ).collect::<Vec<_>>() ) ];
	while let Some( ( folder , members ) ) = waiting.pop() {
		// By name: the repos with a folder there, and the contents of files.
		let mut names = BTreeMap::<String , ( Vec<usize> , Vec<( usize , u64 , Option<String> )> )>::new();
		for member in members {
			let index = indexes[ member ];
			for child in index.store.read( |tx| index.folder( tx , &folder ) )? {
				looked_at += 1;
				let is_last = |number: u32| last[ member ].contains( &number );
				let Some( now ) = child.versions.iter().find( |version| version.runs.iter().any( is_last ) ) else { continue };
				let entry = names.entry( child.name.clone() ).or_default();
				if now.kind == Kind::Folder {
					entry.0.push( member );
				} else {
					entry.1.push( ( member , now.size , now.content.clone() ) );
				}
			}
		}
		if looked_at > MOST_LOOKED_AT {
			return Ok( ( count , true ) );
		}
		for ( name , ( folders , files ) ) in names {
			let differs = |file: &( usize , u64 , Option<String> )| {
				let first = &files[ 0 ];
				// Repos cut large files differently, so only sizes can be compared.
				file.1 != first.1 || ( file.1 < index::NEVER_CUT && file.2 != first.2 )
			};
			if ( !files.is_empty() && !folders.is_empty() ) || files.iter().any( differs ) {
				count += 1;
			}
			if folders.len() > 1 {
				waiting.push( ( index::join( &folder , &name ) , folders ) );
			}
		}
	}
	Ok( ( count , false ) )
}

#[cfg( test )]
mod tests {
	use super::*;

	fn snapshot( id: &str , paths: &[ &str ] ) -> Snapshot {
		Snapshot { id: id.into() , paths: paths.iter().map( |path| path.to_string() ).collect() , ready: true , ..Snapshot::default() }
	}

	fn places( layout: Layout , snapshots: &[ Snapshot ] ) -> Vec<( String , Vec<String> )> {
		let is_folder = |_: &Snapshot , path: &str| Some( !path.ends_with( ".txt" ) );
		plan( layout , "V" , snapshots , &is_folder ).into_iter().map( |one| ( one.strip , one.paths ) ).collect()
	}

	fn place( strip: &str , paths: &[ &str ] ) -> ( String , Vec<String> ) {
		( strip.into() , paths.iter().map( |path| path.to_string() ).collect() )
	}

	#[test]
	fn a_clean_volume_has_no_old_path() {
		let one = [ snapshot( "a" , &[ "/F/Dropbox/School" ] ) ];
		assert_eq!( places( Layout::Clean , &one ) , [ place( "/F/Dropbox/School" , &[ "/V" ] ) ] );
		assert_eq!( places( Layout::Full , &one ) , [ place( "/" , &[ "/V/F/Dropbox/School" ] ) ] );
		assert_eq!( places( Layout::Blended , &one ) , [ place( "/" , &[ "/F/Dropbox/School" ] ) ] );
	}

	#[test]
	fn one_folder_on_two_drives_is_one_place() {
		let two = [ snapshot( "a" , &[ "/F/Dropbox/School" ] ) , snapshot( "b" , &[ "/media/disk/school" ] ) ];
		assert_eq!(
			places( Layout::Clean , &two ),
			[ place( "/F/Dropbox/School" , &[ "/V" ] ) , place( "/media/disk/school" , &[ "/V" ] ) ]
		);
	}

	#[test]
	fn different_folders_stay_apart() {
		let near = [ snapshot( "a" , &[ "/src/documents" ] ) , snapshot( "b" , &[ "/src/elsewhere" ] ) ];
		assert_eq!(
			places( Layout::Clean , &near ),
			[ place( "/src" , &[ "/V/documents" ] ) , place( "/src" , &[ "/V/elsewhere" ] ) ]
		);
		let far = [ snapshot( "a" , &[ "/C/Users/x" ] ) , snapshot( "b" , &[ "/D/Photos" , "/D/Photos/a.txt" ] ) ];
		assert_eq!(
			places( Layout::Clean , &far ),
			[ place( "/C/Users" , &[ "/V/x" ] ) , place( "/D" , &[ "/V/Photos" , "/V/Photos/a.txt" ] ) ]
		);
		let merged = [ snapshot( "a" , &[ "/School" ] ) , snapshot( "b" , &[ "/Notes" , "/School" ] ) ];
		assert_eq!(
			places( Layout::Clean , &merged ),
			[ place( "/" , &[ "/V/School" ] ) , place( "/" , &[ "/V/Notes" , "/V/School" ] ) ]
		);
		let file = [ snapshot( "a" , &[ "/etc/hosts.txt" ] ) ];
		assert_eq!( places( Layout::Clean , &file ) , [ place( "/etc" , &[ "/V/hosts.txt" ] ) ] );
	}

	#[test]
	fn a_relative_backup_is_found_by_the_end_of_its_path() {
		let is_folder = |_: &Snapshot , path: &str| ( path == "/me/notes" ).then_some( true );
		let made = plan( Layout::Clean , "V" , &[ snapshot( "a" , &[ "/home/me/notes" ] ) ] , &is_folder );
		assert_eq!( ( made[ 0 ].strip.as_str() , made[ 0 ].paths[ 0 ].as_str() ) , ( "/me/notes" , "/V" ) );
		let is_folder = |_: &Snapshot , path: &str| ( path == "/notes" ).then_some( true );
		let made = plan( Layout::Clean , "V" , &[ snapshot( "a" , &[ "/home/me/notes" ] ) ] , &is_folder );
		assert_eq!( ( made[ 0 ].strip.as_str() , made[ 0 ].paths[ 0 ].as_str() ) , ( "/notes" , "/V" ) );
		let made = plan( Layout::Clean , "V" , &[ snapshot( "a" , &[ "/home/me/." ] ) ] , &|_ , _| None );
		assert_eq!( ( made[ 0 ].strip.as_str() , made[ 0 ].paths[ 0 ].as_str() ) , ( "/" , "/V" ) );
	}

	#[test]
	fn volumes_are_plain_and_apart() {
		assert_eq!( volume( " Dropbox / School/" ).unwrap() , "Dropbox/School" );
		for bad in [ "" , "/" , "a/../b" , "." , "a/b/c/d/e" , "a\nb" , "a:b" ] {
			assert!( volume( bad ).is_err() , "{bad}" );
		}
		assert!( overlap( "School" , "school" ) && overlap( "a/b" , "A" ) );
		assert!( !overlap( "School" , "School2" ) );
	}

	#[test]
	fn the_combined_snapshot_leaves_out_what_is_covered() {
		let one = |id: &str , host: &str , time: i64 , paths: &[ &str ]| Copied {
			id: id.into(),
			host: host.into(),
			time,
			paths: paths.iter().map( |path| path.to_string() ).collect(),
			..Copied::default()
		};
		let part = Part {
			snapshots: vec![
				one( "old" , "pc" , 1 , &[ "/V/a" ] ),
				one( "other" , "mac" , 2 , &[ "/V/a" ] ),
				one( "apart" , "pc" , 3 , &[ "/V/b" ] ),
				one( "new" , "pc" , 4 , &[ "/V/a" , "/V/c" ] ),
			],
			..Part::default()
		};
		let parts = [ part ];
		let ids: Vec<&str> = newest( &parts ).into_iter().map( |one| one.id.as_str() ).collect();
		assert_eq!( ids , [ "new" , "apart" , "other" ] );
	}
}

//! What is worked out once after a scan, so no page has to wait for it: the
//! rows search walks, the duplicates, and which files moved where.

use std::collections::{ BTreeMap , HashMap , HashSet };
use std::sync::atomic::{ AtomicBool , Ordering };
use std::time::Instant;

use anyhow::bail;

use super::{ Duplicate , FolderPart , Index , Moved , NameRow , PART , Place , Snapshot , Totals , latest };
use super::{ join , split };
use crate::db::{ RESTIC_CONTENT , RESTIC_FACTS , RESTIC_FOLDERS , RESTIC_MOVES , RESTIC_NAMES , Tx };
use crate::errors::Result;

/// How many groups of duplicates are kept, and how many places of each.
const GROUPS: usize = 2000;
const PLACES: usize = 50;
/// Files smaller than this are not worth listing as duplicates.
const WORTH_LISTING: u64 = 1024;
const MOVES_AT_ONCE: usize = 5000;

pub fn run( index: &Index , start: Instant , stop: &AtomicBool ) -> Result<()> {
	let snapshots = index.store.read( |tx| index.snapshots( tx ) )?;
	let current: HashSet<u32> = latest( &snapshots , i64::MAX ).into_iter().collect();
	let ( files , folders ) = names( index , stop )?;
	let mut moves = HashMap::new();
	let mut duplicates = Vec::new();
	for first in 0..=u8::MAX {
		if stop.load( Ordering::Relaxed ) {
			bail!( "the server is stopping" );
		}
		index.store.read( |tx| {
			let mut groups: BTreeMap<Vec<u8> , Vec<Place>> = BTreeMap::new();
			for ( key , place ) in tx.entries_from::<Place>( RESTIC_CONTENT , &[ first ] )? {
				groups.entry( key[ ..16 ].to_vec() ).or_default().push( place );
			}
			for ( content , places ) in groups.into_iter().filter( |( _ , places )| places.len() > 1 ) {
				duplicates.extend( duplicate( &places , &current ) );
				find_moves( index , tx , &hex::encode( content ) , &places , &snapshots , &current , &mut moves )?;
			}
			Ok( () )
		})?;
		duplicates.sort_by_key( |group| std::cmp::Reverse( group.waste() ) );
		duplicates.truncate( GROUPS );
	}
	write_moves( index , moves )?;
	index.store.write( |tx| {
		tx.put( RESTIC_FACTS , "duplicates" , &duplicates )?;
		let totals = Totals {
			files,
			folders,
			scan_seconds: start.elapsed().as_secs(),
			scanned_at: super::scan::now_unix(),
			finished: true,
		};
		tx.put( RESTIC_FACTS , "totals" , &totals )
	})
}

fn names( index: &Index , stop: &AtomicBool ) -> Result<( u64 , u64 )> {
	let ( mut files , mut folders , mut blocks ) = ( 0 , 0 , 0u32 );
	let mut rows: Vec<NameRow> = Vec::new();
	let put = |rows: Vec<NameRow> , block: u32| {
		index.store.write( |tx| tx.put( RESTIC_NAMES , u64::from( block ) , &rows ) )
	};
	for first in 0..=u8::MAX {
		if stop.load( Ordering::Relaxed ) {
			bail!( "the server is stopping" );
		}
		let parts = index.store.read( |tx| tx.entries_from::<FolderPart>( RESTIC_FOLDERS , &[ first ] ) )?;
		for ( _ , part ) in parts {
			for child in &part.children {
				let is_folder = child.is_folder();
				if is_folder { folders += 1 } else { files += 1 }
				rows.push( NameRow { path: join( &part.path , &child.name ) , is_folder } );
			}
			if rows.len() >= PART {
				put( std::mem::take( &mut rows ) , blocks )?;
				blocks += 1;
			}
		}
	}
	if !rows.is_empty() {
		put( rows , blocks )?;
		blocks += 1;
	}
	index.store.write( |tx| {
		let before = tx.get::<u32>( RESTIC_FACTS , "name-blocks" )?.unwrap_or( 0 );
		for left in blocks..before {
			tx.delete( RESTIC_NAMES , u64::from( left ) )?;
		}
		tx.put( RESTIC_FACTS , "name-blocks" , &blocks )
	})?;
	Ok( ( files , folders ) )
}

fn duplicate( places: &[ Place ] , current: &HashSet<u32> ) -> Option<Duplicate> {
	let size = places[ 0 ].size;
	if size < WORTH_LISTING {
		return None;
	}
	let mut paths: Vec<String> = places
		.iter()
		.filter( |place| place.runs.iter().any( |number| current.contains( &number ) ) )
		.map( |place| place.path.clone() )
		.collect();
	let count = paths.len() as u64;
	paths.sort();
	paths.truncate( PLACES );
	( count > 1 ).then_some( Duplicate { size , count , paths } )
}

/// A file moved when it is gone from where it was, and the same content first
/// turned up somewhere else in a later snapshot. A copy that was already there
/// is a copy.
fn find_moves(
	index: &Index,
	tx: &Tx,
	content: &str,
	places: &[ Place ],
	snapshots: &[ Snapshot ],
	current: &HashSet<u32>,
	moves: &mut HashMap<String , String>,
) -> Result<()> {
	let times: HashMap<u32 , i64> =
		snapshots.iter().filter( |snapshot| snapshot.ready ).map( |each| ( each.number , each.time ) ).collect();
	let time_of = |place: &Place| {
		let seen: Vec<i64> = place.runs.iter().filter_map( |number| times.get( &number ).copied() ).collect();
		Some( ( *seen.iter().min()? , *seen.iter().max()? ) )
	};
	for gone in places {
		if gone.runs.iter().any( |number| current.contains( &number ) ) {
			continue;
		}
		let Some( ( _ , last ) ) = time_of( gone ) else { continue };
		let name = split( &gone.path ).map_or( "" , |( _ , name )| name );
		let next = places
			.iter()
			.filter( |place| place.path != gone.path )
			.filter_map( |place| Some( ( time_of( place )?.0 , place ) ) )
			.filter( |( first , _ )| *first > last )
			.min_by_key( |( first , place )| {
				let keeps_name = split( &place.path ).is_some_and( |( _ , other )| other == name );
				( *first , !keeps_name , place.path.clone() )
			});
		let Some( ( _ , next ) ) = next else { continue };
		// Only what the file held last says where it went: an older content
		// that turns up elsewhere is someone else's copy.
		let held_last = index.at( tx , &gone.path )?.iter().any( |child| {
			let newest = child
				.versions
				.iter()
				.filter_map( |version| {
					let last = version.runs.iter().filter_map( |number| times.get( &number ) ).max()?;
					Some( ( last , version ) )
				})
				.max_by_key( |( last , _ )| **last );
			newest.is_some_and( |( _ , version )| version.content.as_deref() == Some( content ) )
		});
		if held_last {
			moves.insert( gone.path.clone() , next.path.clone() );
		}
	}
	Ok( () )
}

fn write_moves( index: &Index , moves: HashMap<String , String> ) -> Result<()> {
	let mut records: BTreeMap<String , Moved> = BTreeMap::new();
	for start in moves.keys() {
		// A file that moved twice is where it is now.
		let mut end = start;
		let mut passed = HashSet::new();
		while let Some( next ) = moves.get( end ) {
			if !passed.insert( end ) {
				break;
			}
			end = next;
		}
		if end == start || moves.contains_key( end ) {
			continue;
		}
		records.entry( start.clone() ).or_default().to = Some( end.clone() );
		records.entry( end.clone() ).or_default().from.push( start.clone() );
	}
	index.store.write( |tx| {
		tx.delete_where::<serde::de::IgnoredAny>( RESTIC_MOVES , |_| true )?;
		Ok( () )
	})?;
	let mut records: Vec<_> = records.into_iter().collect();
	records.iter_mut().for_each( |( _ , moved )| moved.from.sort() );
	for some in records.chunks( MOVES_AT_ONCE ) {
		index.store.write( |tx| {
			some.iter().try_for_each( |( path , moved )| tx.put( RESTIC_MOVES , index.key( path ) , moved ) )
		})?;
	}
	Ok( () )
}

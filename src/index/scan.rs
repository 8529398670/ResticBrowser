//! Brings an index up to date with its repo.
//!
//! All new snapshots are walked together: a folder's tree is read once however
//! many snapshots share it, and its record is written once.

use std::collections::{ BTreeMap , HashMap };
use std::sync::atomic::{ AtomicBool , Ordering };
use std::time::Instant;

use anyhow::bail;
use rustic_core::TreeId;
use sha2::{ Digest , Sha256 };

use super::runs::Runs;
use super::{ Child , FolderPart , Index , Kind , Place , Snapshot , Version , finish , join , tops };
use crate::db::{ RESTIC_CONTENT , RESTIC_FACTS , RESTIC_FOLDERS , RESTIC_SNAPSHOTS , Tx };
use crate::errors::Result;
use crate::restic::names;
use crate::restic::reader::{ Found , Listings , Opened };
use crate::time::Time;

/// How many rows are gathered before they are written.
const BATCH: usize = 20_000;

/// What a running scan tells about itself, and how it is told to stop.
pub struct Watch<'a> {
	pub stop: &'a AtomicBool,
	/// Called with the number of folders read so far.
	pub progress: &'a ( dyn Fn( u64 ) + Sync ),
}

#[derive( Debug , Clone , Copy , Default , PartialEq , Eq )]
pub struct Outcome {
	pub added: usize,
	pub removed: usize,
}

/// Adds the repo's new snapshots and removes the forgotten ones. A scan that
/// was cut off goes on from the start of its snapshots, which changes nothing
/// that was already written.
pub fn refresh( index: &Index , opened: Opened , watch: &Watch ) -> Result<Outcome> {
	let start = Instant::now();
	let found = opened.snapshots()?;
	let known = index.store.read( |tx| index.snapshots( tx ) )?;
	let forgotten: Vec<Snapshot> =
		known.iter().filter( |old| found.iter().all( |new| new.id != old.id ) ).cloned().collect();
	let is_first = known.iter().all( |snapshot| !snapshot.ready ) && known.is_empty();
	let new = number_new( index , &known , found )?;
	let totals = index.store.read( |tx| index.totals( tx ) )?;
	if new.is_empty() && forgotten.is_empty() && ( totals.finished || known.is_empty() ) {
		return Ok( Outcome::default() );
	}
	index.store.write( |tx| {
		tx.put( RESTIC_FACTS , "totals" , &super::Totals { finished: false , ..totals } )
	})?;

	if !forgotten.is_empty() {
		forget( index , &forgotten , watch )?;
	}
	if !new.is_empty() {
		let trees = opened.listings( new.iter().any( |( _ , snapshot )| snapshot.is_windows ) )?;
		let mut walk = Walk {
			index,
			trees: &trees,
			is_first,
			folders: BTreeMap::new(),
			places: Vec::new(),
			waiting: 0,
			read: 0,
			watch,
		};
		let mut tops: Vec<( TreeId , Runs )> = Vec::new();
		for ( number , snapshot ) in &new {
			add_tree( &mut tops , snapshot.tree , &Runs::one( *number ) );
		}
		walk.folder( "/" , &tops )?;
		walk.write()?;
		index.store.write( |tx| {
			for ( number , _ ) in &new {
				tx.update::<Snapshot>( RESTIC_SNAPSHOTS , u64::from( *number ) , |snapshot| {
					snapshot.ready = true;
					Ok( () )
				})?;
			}
			tops::fill( index , tx )
		})?;
	}
	finish::run( index , start , watch.stop )?;
	Ok( Outcome { added: new.len() , removed: forgotten.len() } )
}

/// Gives each new snapshot its number, and answers all that still need a scan.
fn number_new( index: &Index , known: &[ Snapshot ] , found: Vec<Found> ) -> Result<Vec<( u32 , Found )>> {
	index.store.write( |tx| {
		let mut new = Vec::new();
		for snapshot in found {
			match known.iter().find( |old| old.id == snapshot.id ) {
				Some( old ) if old.ready => {}
				Some( old ) => new.push( ( old.number , snapshot ) ),
				None => {
					let number = u32::try_from( tx.next_id( RESTIC_SNAPSHOTS )? )?;
					let record = Snapshot {
						number,
						id: snapshot.id.clone(),
						time: snapshot.time,
						host: snapshot.host.clone(),
						user: snapshot.user.clone(),
						tags: snapshot.tags.clone(),
						paths: snapshot.paths.clone(),
						tops: None,
						size: snapshot.size,
						ready: false,
					};
					tx.put( RESTIC_SNAPSHOTS , u64::from( number ) , &record )?;
					new.push( ( number , snapshot ) );
				}
			}
		}
		Ok( new )
	})
}

fn add_tree( trees: &mut Vec<( TreeId , Runs )> , id: TreeId , runs: &Runs ) {
	match trees.iter_mut().find( |( own , _ )| *own == id ) {
		Some( ( _ , own ) ) => own.add( runs ),
		None => trees.push( ( id , runs.clone() ) ),
	}
}

/// What a folder's tree comes to, with everything below it.
#[derive( Clone )]
struct Sum {
	content: String,
	look: String,
	size: u64,
	files: u64,
}

struct Walk<'a> {
	index: &'a Index,
	trees: &'a Listings,
	/// Nothing is in the index yet, so nothing has to be read back.
	is_first: bool,
	folders: BTreeMap<String , Vec<Child>>,
	places: Vec<( String , Place )>,
	waiting: usize,
	read: u64,
	watch: &'a Watch<'a>,
}

impl Walk<'_> {
	/// Walks a folder in every state the new snapshots have it in, and answers
	/// what each state comes to, in the order of `states`.
	fn folder( &mut self , path: &str , states: &[ ( TreeId , Runs ) ] ) -> Result<Vec<Sum>> {
		if self.watch.stop.load( Ordering::Relaxed ) {
			bail!( "the scan was stopped" );
		}
		let mut children: BTreeMap<( String , bool ) , Child> = BTreeMap::new();
		// Each folder inside: its trees, and which state has which.
		let mut inside: BTreeMap<String , Vec<( TreeId , Runs )>> = BTreeMap::new();
		let mut entries: Vec<Vec<( String , Entry )>> = Vec::with_capacity( states.len() );
		for ( id , runs ) in states {
			let mut own = Vec::new();
			for ( node , created ) in self.trees.read( id )? {
				let name = names::to_text( &node.name() );
				// Nothing real has such a name, and a path could not hold it.
				if name.is_empty() || name == "." || name == ".." || name.contains( '/' ) {
					continue;
				}
				let modified = node.meta.mtime.map( |time| time.as_millisecond() );
				if let Some( tree ) = node.subtree {
					add_tree( inside.entry( name.clone() ).or_default() , tree , runs );
					own.push( ( name , Entry::Folder( tree , modified , created ) ) );
					continue;
				}
				let kind = if node.is_file() {
					Kind::File
				} else if node.is_symlink() {
					Kind::Link
				} else {
					Kind::Other
				};
				let content = node.content.as_deref().filter( |ids| !ids.is_empty() ).map( |ids| {
					let mut hash = Sha256::new();
					ids.iter().for_each( |id| hash.update( id.to_hex().as_str() ) );
					hex::encode( &hash.finalize()[ ..16 ] )
				});
				let target = ( kind == Kind::Link )
					.then( || names::to_text( node.node_type.to_link().as_os_str() ) );
				let version = Version {
					runs: runs.clone(),
					kind,
					size: if kind == Kind::File { node.meta.size } else { 0 },
					modified,
					created,
					content,
					look: None,
					files: None,
					target,
				};
				own.push( ( name.clone() , Entry::Leaf( version.clone() ) ) );
				children
					.entry( ( name.clone() , false ) )
					.or_insert_with( || Child { name , versions: Vec::new() } )
					.add( version );
			}
			own.sort_by( |a , b| a.0.cmp( &b.0 ) );
			entries.push( own );
		}
		self.read += 1;
		if self.read.is_multiple_of( 200 ) {
			( self.watch.progress )( self.read );
		}

		let mut sums: HashMap<( String , TreeId ) , Sum> = HashMap::new();
		for ( name , trees ) in inside {
			let done = self.folder( &join( path , &name ) , &trees )?;
			for ( ( id , _ ) , sum ) in trees.into_iter().zip( done ) {
				sums.insert( ( name.clone() , id ) , sum );
			}
		}

		let mut answer = Vec::with_capacity( states.len() );
		for ( own , ( _ , runs ) ) in entries.into_iter().zip( states ) {
			let mut content = Sha256::new();
			let mut look = Sha256::new();
			let ( mut size , mut files ) = ( 0u64 , 0u64 );
			for ( name , entry ) in own {
				let version = match entry {
					Entry::Leaf( version ) => version,
					Entry::Folder( tree , modified , created ) => {
						let sum = &sums[ &( name.clone() , tree ) ];
						let version = Version {
							runs: runs.clone(),
							kind: Kind::Folder,
							size: sum.size,
							modified,
							created,
							content: Some( sum.content.clone() ),
							look: Some( sum.look.clone() ),
							files: Some( sum.files ),
							target: None,
						};
						children
							.entry( ( name.clone() , true ) )
							.or_insert_with( || Child { name: name.clone() , versions: Vec::new() } )
							.add( version.clone() );
						version
					}
				};
				size += version.size;
				files += version.files.unwrap_or( u64::from( version.kind == Kind::File ) );
				let common = format!( "{:?}\0{name}\0{}\0{:?}\0" , version.kind , version.size , version.target );
				content.update( &common );
				content.update( version.content.as_deref().unwrap_or_default() );
				content.update( "\0" );
				look.update( &common );
				match &version.look {
					Some( below ) => look.update( below ),
					None => look.update( format!( "{:?}" , version.modified.map( |ms| ms.div_euclid( 1000 ) ) ) ),
				}
				look.update( "\0" );
			}
			answer.push( Sum {
				content: hex::encode( &content.finalize()[ ..16 ] ),
				look: hex::encode( &look.finalize()[ ..16 ] ),
				size,
				files,
			});
		}
		self.keep( path , children.into_values().collect() )?;
		Ok( answer )
	}

	fn keep( &mut self , path: &str , children: Vec<Child> ) -> Result<()> {
		self.waiting += children.len() + 1;
		for child in &children {
			for version in child.versions.iter().filter( |version| version.kind == Kind::File ) {
				let Some( content ) = &version.content else { continue };
				let place = Place {
					path: join( path , &child.name ),
					size: version.size,
					runs: version.runs.clone(),
				};
				self.places.push( ( content.clone() , place ) );
			}
		}
		self.folders.insert( path.to_string() , children );
		if self.waiting >= BATCH { self.write() } else { Ok( () ) }
	}

	fn write( &mut self ) -> Result<()> {
		let folders = std::mem::take( &mut self.folders );
		let places = std::mem::take( &mut self.places );
		self.waiting = 0;
		let index = self.index;
		index.store.write( |tx| {
			for ( path , children ) in folders {
				let merged = if self.is_first {
					children
				} else {
					merge( index.folder( tx , &path )? , children )
				};
				index.put_folder( tx , &path , merged )?;
			}
			for ( content , place ) in places {
				put_place( index , tx , &content , place )?;
			}
			Ok( () )
		})
	}
}

enum Entry {
	/// Its tree, and when it was modified and created.
	Folder( TreeId , Option<i64> , Option<i64> ),
	Leaf( Version ),
}

fn merge( old: Vec<Child> , new: Vec<Child> ) -> Vec<Child> {
	let mut all: BTreeMap<( String , bool ) , Child> =
		old.into_iter().map( |child| ( ( child.name.clone() , child.is_folder() ) , child ) ).collect();
	for child in new {
		match all.entry( ( child.name.clone() , child.is_folder() ) ) {
			std::collections::btree_map::Entry::Occupied( mut own ) => {
				child.versions.into_iter().for_each( |version| own.get_mut().add( version ) );
			}
			std::collections::btree_map::Entry::Vacant( empty ) => {
				empty.insert( child );
			}
		}
	}
	all.into_values().collect()
}

/// One record for each content and path: a file that is everywhere does not
/// make one record grow without end.
fn put_place( index: &Index , tx: &Tx , content: &str , mut place: Place ) -> Result<()> {
	let mut key = hex::decode( content )?;
	key.extend_from_slice( &index.key( &place.path ) );
	if let Some( old ) = tx.get::<Place>( RESTIC_CONTENT , key.as_slice() )? {
		place.runs.add( &old.runs );
	}
	tx.put( RESTIC_CONTENT , key , &place )
}

/// Takes the forgotten snapshots out of every record.
fn forget( index: &Index , forgotten: &[ Snapshot ] , watch: &Watch ) -> Result<()> {
	let is_kept = |number: u32| forgotten.iter().all( |snapshot| snapshot.number != number );
	// Hidden first, so nobody sees half of one.
	index.store.write( |tx| {
		for snapshot in forgotten {
			let hidden = Snapshot { ready: false , ..snapshot.clone() };
			tx.put( RESTIC_SNAPSHOTS , u64::from( snapshot.number ) , &hidden )?;
		}
		Ok( () )
	})?;
	for first in 0..=u8::MAX {
		if watch.stop.load( Ordering::Relaxed ) {
			bail!( "the server is stopping" );
		}
		index.store.write( |tx| {
			// By folder, because taking children out can leave fewer parts.
			let mut folders: BTreeMap<String , Vec<Child>> = BTreeMap::new();
			for ( _ , part ) in tx.entries_from::<FolderPart>( RESTIC_FOLDERS , &[ first ] )? {
				folders.entry( part.path ).or_default().extend( part.children );
			}
			for ( path , mut children ) in folders {
				for child in &mut children {
					child.versions.iter_mut().for_each( |version| version.runs.keep( is_kept ) );
					child.versions.retain( |version| !version.runs.is_empty() );
				}
				children.retain( |child| !child.versions.is_empty() );
				index.put_folder( tx , &path , children )?;
			}
			for ( key , mut place ) in tx.entries_from::<Place>( RESTIC_CONTENT , &[ first ] )? {
				let before = place.runs.clone();
				place.runs.keep( is_kept );
				if place.runs.is_empty() {
					tx.delete( RESTIC_CONTENT , key )?;
				} else if place.runs != before {
					tx.put( RESTIC_CONTENT , key , &place )?;
				}
			}
			Ok( () )
		})?;
	}
	index.store.write( |tx| {
		for snapshot in forgotten {
			tx.delete( RESTIC_SNAPSHOTS , u64::from( snapshot.number ) )?;
		}
		Ok( () )
	})
}

pub( super ) fn now_unix() -> i64 {
	Time::now().unix()
}

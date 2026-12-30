//! Which snapshots add nothing to another one, and what would be gone with one.

use std::collections::{ BTreeMap , HashSet };

use super::{ Index , Kind , Snapshot , Version , join };
use crate::db::Tx;
use crate::errors::{ Result , not_found };

/// How many of the files only one snapshot has are named.
const NAMED: usize = 5;

/// A snapshot that has nothing another one of the same backup does not have.
#[derive( Debug , Clone )]
pub struct Leftover {
	pub snapshot: Snapshot,
	/// The one that has everything.
	pub keep: Snapshot,
	/// How many files `keep` has besides.
	pub missing: u64,
}

/// The files that no other snapshot has.
#[derive( Debug , Clone , Default , PartialEq )]
pub struct Only {
	pub files: u64,
	pub bytes: u64,
	/// The paths of some of them.
	pub some: Vec<String>,
}

fn holds( version: &Version , number: u32 ) -> bool {
	version.runs.iter().any( |own| own == number )
}

/// How many files `keep` has that `less` does not, or `None` when `less` has
/// anything of its own. Only for two backups of the same folders.
fn missing( index: &Index , tx: &Tx , less: u32 , keep: u32 ) -> Result<Option<u64>> {
	let mut found = 0;
	let mut folders = vec![ "/".to_string() ];
	while let Some( folder ) = folders.pop() {
		for child in index.folder( tx , &folder )? {
			let of = |number| child.versions.iter().find( |version| holds( version , number ) );
			match ( of( less ) , of( keep ) ) {
				( None , None ) => {}
				( Some( _ ) , None ) => return Ok( None ),
				( None , Some( more ) ) => found += if more.kind == Kind::Folder { more.files.unwrap_or( 0 ) } else { 1 },
				( Some( one ) , Some( more ) ) => {
					let is_same = one.kind == more.kind && one.size == more.size && one.content == more.content && one.target == more.target;
					// A folder's content covers everything below it.
					if is_same {
						continue;
					}
					if one.kind != Kind::Folder || more.kind != Kind::Folder {
						return Ok( None );
					}
					folders.push( join( &folder , &child.name ) );
				}
			}
		}
	}
	Ok( Some( found ) )
}

/// The snapshots that are there and read, oldest first.
fn present( index: &Index , tx: &Tx , there: &HashSet<String> ) -> Result<Vec<Snapshot>> {
	Ok( index.snapshots( tx )?.into_iter().filter( |one| one.ready && there.contains( &one.id ) ).collect() )
}

/// The snapshots of one backup that another one of the same computer, date and
/// folders makes needless, as when it was run again for what could not be read.
/// `there` are the ids the repo has now.
pub fn leftovers( index: &Index , there: &HashSet<String> ) -> Result<Vec<Leftover>> {
	index.store.read( |tx| {
		let mut same: BTreeMap<( i64 , String , Vec<String> ) , Vec<Snapshot>> = BTreeMap::new();
		for snapshot in present( index , tx , there )? {
			let mut paths = snapshot.paths.clone();
			paths.sort();
			same.entry( ( snapshot.time , snapshot.host.clone() , paths ) ).or_default().push( snapshot );
		}
		let mut found = Vec::new();
		for mut left in same.into_values() {
			let covering = |one: &Snapshot , others: &[ Snapshot ]| -> Result<Option<( Snapshot , u64 )>> {
				for other in others.iter().filter( |other| other.number != one.number ) {
					if let Some( missing ) = missing( index , tx , one.number , other.number )? {
						return Ok( Some( ( other.clone() , missing ) ) );
					}
				}
				Ok( None )
			};
			// Each is held against those still left, so one of two equal ones stays.
			let mut needless = Vec::new();
			let mut at = 0;
			while at < left.len() {
				match covering( &left[ at ] , &left )? {
					Some( _ ) => needless.push( left.remove( at ) ),
					None => at += 1,
				}
			}
			// Only now is it known which ones stay.
			for snapshot in needless {
				if let Some( ( keep , missing ) ) = covering( &snapshot , &left )? {
					found.push( Leftover { snapshot , keep , missing } );
				}
			}
		}
		Ok( found )
	})
}

/// What no other snapshot of the repo has, wherever it is there.
pub fn only_in( index: &Index , there: &HashSet<String> , id: &str ) -> Result<Only> {
	index.store.read( |tx| {
		let all = present( index , tx , there )?;
		let own = all.iter().find( |one| one.id == id ).ok_or_else( || not_found( "no such snapshot" ) )?.number;
		let others: HashSet<u32> = all.iter().map( |one| one.number ).filter( |number| *number != own ).collect();
		let is_elsewhere = |version: &Version| version.runs.iter().any( |number| others.contains( &number ) );
		let mut only = Only::default();
		let mut folders = vec![ "/".to_string() ];
		while let Some( folder ) = folders.pop() {
			for child in index.folder( tx , &folder )? {
				let Some( version ) = child.versions.iter().find( |version| holds( version , own ) ) else { continue };
				if is_elsewhere( version ) {
					continue;
				}
				let path = join( &folder , &child.name );
				if version.kind == Kind::Folder {
					folders.push( path );
					continue;
				}
				// An empty file has no content to lose.
				let Some( content ) = &version.content else { continue };
				if index.places( tx , content )?.iter().any( |place| place.runs.iter().any( |number| others.contains( &number ) ) ) {
					continue;
				}
				only.files += 1;
				only.bytes += version.size;
				if only.some.len() < NAMED {
					only.some.push( path );
				}
			}
		}
		Ok( only )
	})
}

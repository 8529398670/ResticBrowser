//! Where the backed-up folders of a snapshot are in its tree. A backup of a
//! relative path records the whole path, but its tree has only the end of it,
//! and a backup of `.` has only what was in the folder.

use std::collections::HashMap;
use std::rc::Rc;

use super::{ Child , Index , Snapshot , join , split };
use crate::db::{ RESTIC_SNAPSHOTS , Tx };
use crate::errors::Result;

/// Works out the tops of every scanned snapshot that has none yet: new ones,
/// and those of an index made before they were kept.
pub fn fill( index: &Index , tx: &Tx ) -> Result<()> {
	let mut look = Look { index , tx , read: HashMap::new() };
	for mut snapshot in index.snapshots( tx )?.into_iter().filter( is_waiting ) {
		snapshot.tops = Some( look.tops( &snapshot )? );
		tx.put( RESTIC_SNAPSHOTS , u64::from( snapshot.number ) , &snapshot )?;
	}
	Ok( () )
}

pub fn is_waiting( snapshot: &Snapshot ) -> bool {
	snapshot.ready && snapshot.tops.is_none()
}

struct Look<'a> {
	index: &'a Index,
	tx: &'a Tx<'a>,
	/// Folders already read: most snapshots ask for the same ones.
	read: HashMap<String , Rc<Vec<Child>>>,
}

impl Look<'_> {
	fn folder( &mut self , path: &str ) -> Result<Rc<Vec<Child>>> {
		if let Some( known ) = self.read.get( path ) {
			return Ok( known.clone() );
		}
		let children = Rc::new( self.index.folder( self.tx , path )? );
		self.read.insert( path.to_string() , children.clone() );
		Ok( children )
	}

	fn has( &mut self , number: u32 , path: &str ) -> Result<bool> {
		let Some( ( folder , name ) ) = split( path ) else { return Ok( path == "/" ) };
		Ok( self.folder( folder )?.iter().any( |child| child.name == name && holds( child , number ) ) )
	}

	/// The longest end of a path that the snapshot has.
	fn end_of( &mut self , number: u32 , path: &str ) -> Result<Option<String>> {
		for ( at , _ ) in path.match_indices( '/' ) {
			if self.has( number , &path[ at.. ] )? {
				return Ok( Some( path[ at.. ].to_string() ) );
			}
		}
		Ok( None )
	}

	fn tops( &mut self , snapshot: &Snapshot ) -> Result<Vec<String>> {
		let mut tops: Vec<String> = Vec::new();
		let mut all_there = true;
		for recorded in &snapshot.paths {
			let path = format!( "/{}" , recorded.trim_start_matches( "./" ).trim_matches( '/' ) );
			let found = self.end_of( snapshot.number , &path )?;
			all_there &= found.as_ref() == Some( &path );
			tops.extend( found );
		}
		if !all_there {
			// Whatever is outside the folders found was backed up too.
			for child in self.folder( "/" )?.iter().filter( |child| holds( child , snapshot.number ) ) {
				let own = join( "/" , &child.name );
				let below = format!( "{own}/" );
				if !tops.iter().any( |top| top == "/" || *top == own || top.starts_with( &below ) ) {
					tops.push( own );
				}
			}
		}
		tops.sort();
		tops.dedup();
		Ok( tops )
	}
}

fn holds( child: &Child , number: u32 ) -> bool {
	child.versions.iter().any( |version| version.runs.iter().any( |own| own == number ) )
}

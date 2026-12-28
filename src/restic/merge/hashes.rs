//! The SHA-256 of the contents that were copied, and the ones that were read
//! back and found right. One database for each merge, removed at its end.

use std::path::Path;
use std::sync::Mutex;

use rustic_core::DataId;
use sha2::{ Digest , Sha256 };

use super::lock;
use crate::db::{ MERGE_CHECKED , MERGE_HASHES , Options , Store };
use crate::encryption::Key;
use crate::errors::Result;

const BATCH: usize = 2000;

pub type Hash = [ u8; 32 ];

pub struct Hashes {
	store: Store,
	waiting: Mutex<Vec<( Hash , Hash )>>,
	checked: Mutex<Vec<Hash>>,
}

/// The hash of a content that is one piece is the name of the piece.
pub fn needs_one( content: &[ DataId ] ) -> bool {
	content.len() > 1
}

fn key( content: &[ DataId ] ) -> Hash {
	let mut hash = Sha256::new();
	content.iter().for_each( |id| hash.update( id.to_hex().as_str() ) );
	hash.finalize().into()
}

/// One for an old content and the new one made of it.
fn pair( old: &[ DataId ] , new: &[ DataId ] ) -> Hash {
	let mut hash = Sha256::new();
	hash.update( key( old ) );
	hash.update( key( new ) );
	hash.finalize().into()
}

impl Hashes {
	pub fn open( file: &Path , root: &Key , encrypt: bool ) -> Result<Hashes> {
		let store = Store::open( file , &Options { root: root.clone() , encrypt , migrations: &[] } )?;
		Ok( Hashes { store , waiting: Mutex::default() , checked: Mutex::default() } )
	}

	pub fn add( &self , content: &[ DataId ] , hash: Hash ) {
		let is_full = {
			let mut waiting = lock( &self.waiting );
			waiting.push( ( key( content ) , hash ) );
			waiting.len() >= BATCH
		};
		// One that is lost is only made again from the old repo.
		if is_full && let Err( err ) = self.flush() {
			eprintln!( "[restic] hashes of a merge were not kept: {err:#}" );
		}
	}

	pub fn get( &self , content: &[ DataId ] ) -> Result<Option<Hash>> {
		if let [ only ] = content {
			let mut hash = Hash::default();
			hex::decode_to_slice( only.to_hex().as_str() , &mut hash )?;
			return Ok( Some( hash ) );
		}
		let found = self.store.read( |tx| tx.get::<String>( MERGE_HASHES , &key( content )[ .. ] ) )?;
		let mut hash = Hash::default();
		Ok( found.filter( |text| hex::decode_to_slice( text , &mut hash ).is_ok() ).map( |_| hash ) )
	}

	pub fn is_checked( &self , old: &[ DataId ] , new: &[ DataId ] ) -> Result<bool> {
		let pair = pair( old , new );
		if lock( &self.checked ).contains( &pair ) {
			return Ok( true );
		}
		Ok( self.store.read( |tx| tx.get::<bool>( MERGE_CHECKED , &pair[ .. ] ) )?.is_some() )
	}

	pub fn set_checked( &self , old: &[ DataId ] , new: &[ DataId ] ) -> Result<()> {
		let mut checked = lock( &self.checked );
		checked.push( pair( old , new ) );
		let is_full = checked.len() >= BATCH;
		drop( checked );
		if is_full { self.flush() } else { Ok( () ) }
	}

	pub fn flush( &self ) -> Result<()> {
		let ( hashes , checked ) = ( lock( &self.waiting ).split_off( 0 ) , lock( &self.checked ).split_off( 0 ) );
		if hashes.is_empty() && checked.is_empty() {
			return Ok( () );
		}
		self.store.write( |tx| {
			for ( key , hash ) in &hashes {
				tx.put( MERGE_HASHES , &key[ .. ] , &hex::encode( hash ) )?;
			}
			checked.iter().try_for_each( |pair| tx.put( MERGE_CHECKED , &pair[ .. ] , &true ) )
		})
	}
}

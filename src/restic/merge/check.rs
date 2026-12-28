//! Compares a new snapshot with the old one it was made from.

use std::collections::{ BTreeMap , HashSet };
use std::path::Path;

use anyhow::bail;
use rustic_core::TreeId;
use rustic_core::repofile::Node;
use sha2::{ Digest , Sha256 };

use super::hashes::{ Hash , Hashes };
use super::{ Full , Live , Stopped };
use crate::errors::Result;
use crate::restic::names;

const PIECE: usize = 1 << 20;

pub struct Check<'a> {
	pub old: &'a Full,
	pub new: &'a Full,
	pub live: &'a Live,
	pub hashes: &'a Hashes,
	pub left_out: HashSet<String>,
	/// Contents are read back too.
	pub every_byte: bool,
}

/// All that is known of a file or folder but what is in it.
fn facts( node: &Node ) -> Node {
	Node { content: None , subtree: None , ..node.clone() }
}

impl Check<'_> {
	pub fn folder( &self , path: &Path , old: TreeId , new: TreeId ) -> Result<()> {
		if self.live.is_stopping() {
			return Err( Stopped.into() );
		}
		let ( old , new ) = ( self.old.get_tree( &old )? , self.new.get_tree( &new )? );
		let mut new: BTreeMap<String , Node> = new.nodes.into_iter().map( |node| ( node.name.clone() , node ) ).collect();
		for before in old.nodes {
			let at = path.join( before.name() );
			let shown = names::to_text( at.as_os_str() );
			let is_left_out = self.left_out.contains( &shown );
			if is_left_out && !before.is_dir() {
				continue;
			}
			let Some( now ) = new.remove( &before.name ) else { bail!( "{shown} is not in the new repo" ) };
			if facts( &before ) != facts( &now ) {
				bail!( "{shown} has other dates, size or rights in the new repo" );
			}
			if let ( Some( before ) , Some( now ) ) = ( before.subtree , now.subtree ) {
				if !is_left_out {
					self.folder( &at , before , now )?;
				}
			} else if before.is_dir() {
				bail!( "{shown} has no contents in the new repo" );
			} else if before.is_file() && self.every_byte {
				self.live.reads( &at );
				self.file( &shown , &before , &now )?;
			}
		}
		match new.into_values().next() {
			Some( more ) => bail!( "{} is only in the new repo" , names::to_text( path.join( more.name() ).as_os_str() ) ),
			None => Ok( () ),
		}
	}

	fn file( &self , shown: &str , before: &Node , now: &Node ) -> Result<()> {
		let ( old , new ) = ( before.content.as_deref().unwrap_or_default() , now.content.as_deref().unwrap_or_default() );
		if self.hashes.is_checked( old , new )? {
			return Ok( () );
		}
		let wanted = match self.hashes.get( old )? {
			Some( hash ) => hash,
			None => self.hash( self.old , before , false )?,
		};
		if self.hash( self.new , now , true )? != wanted {
			bail!( "{shown} has other contents in the new repo" );
		}
		self.hashes.set_checked( old , new )
	}

	fn hash( &self , repo: &Full , node: &Node , counts: bool ) -> Result<Hash> {
		let file = repo.open_file( node )?;
		let ( mut hash , mut at ) = ( Sha256::new() , 0 );
		loop {
			if self.live.is_stopping() {
				return Err( Stopped.into() );
			}
			let piece = repo.read_file_at( &file , at , PIECE )?;
			if piece.is_empty() {
				return Ok( hash.finalize().into() );
			}
			at += piece.len();
			hash.update( &piece );
			if counts {
				self.live.read( piece.len() as u64 );
			}
		}
	}
}

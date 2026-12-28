//! One snapshot of an old repo, as something to back up.

use std::collections::HashSet;
use std::io::{ self , Read };
use std::path::{ Path , PathBuf };
use std::sync::atomic::{ AtomicBool , Ordering };
use std::sync::{ Arc , Mutex };

use bytes::{ Buf , Bytes };
use rustic_core::repofile::Node;
use rustic_core::vfs::OpenFile;
use rustic_core::{ DataId , ReadSource , ReadSourceEntry , ReadSourceOpen , RusticResult , TreeId };
use sha2::{ Digest , Sha256 };

use super::hashes::{ self , Hashes };
use super::{ Full , Live , lock };
use crate::models::merges::Damaged;
use crate::restic::names;

const PIECE: usize = 1 << 20;
/// More would not help anyone.
const MOST_DAMAGED: usize = 1000;

/// What the parts of one step share.
pub struct Step {
	pub repo: Arc<Full>,
	pub live: Arc<Live>,
	pub hashes: Arc<Hashes>,
	pub damaged: Mutex<Vec<Damaged>>,
	/// Paths to go on without.
	pub left_out: HashSet<String>,
	/// The walk came to the snapshot's end.
	pub is_whole: AtomicBool,
}

impl Step {
	fn damage( &self , path: &Path , problem: &str ) {
		let mut damaged = lock( &self.damaged );
		if damaged.len() < MOST_DAMAGED {
			// What does not decrypt was changed after it was written.
			let problem = if problem.contains( "cryptographic" ) {
				"its data in the old repo is damaged"
			} else {
				problem.lines().find( |line| !line.trim().is_empty() ).unwrap_or_default().trim()
			};
			let problem = problem.to_string();
			damaged.push( Damaged { path: names::to_text( path.as_os_str() ) , problem } );
		}
	}

	fn is_left_out( &self , path: &Path ) -> bool {
		!self.left_out.is_empty() && self.left_out.contains( &names::to_text( path.as_os_str() ) )
	}
}

/// The tree at `strip`, and the folder itself unless that is the top.
pub fn top( repo: &Full , tree: TreeId , strip: &str ) -> RusticResult<( TreeId , Option<Node> )> {
	if strip == "/" {
		return Ok( ( tree , None ) );
	}
	let node = repo.node_from_path( tree , Path::new( &names::to_os( strip ) ) )?;
	Ok( ( node.subtree.unwrap_or( tree ) , Some( node ) ) )
}

pub struct Source {
	pub step: Arc<Step>,
	/// Of the folder whose contents are taken.
	pub tree: TreeId,
	pub node: Option<Node>,
	pub put: PathBuf,
	/// Ends after about this many bytes of files.
	pub limit: u64,
}

impl ReadSource for Source {
	type Open = ToRead;
	type Iter = Walk;

	fn size( &self ) -> RusticResult<Option<u64>> {
		Ok( None )
	}

	fn entries( &self ) -> Walk {
		let first = self.node.clone().filter( |_| self.put != Path::new( "/" ) ).map( |mut node| {
			node.subtree = None;
			node.name = names::to_text( self.put.file_name().unwrap_or_default() );
			ReadSourceEntry { path: self.put.clone() , node , open: None }
		});
		let next = ( !self.step.is_left_out( &self.put ) ).then( || ( self.put.clone() , self.tree ) );
		Walk { step: self.step.clone() , first , next , stack: Vec::new() , left: self.limit }
	}
}

pub struct Walk {
	step: Arc<Step>,
	first: Option<ReadSourceEntry<ToRead>>,
	/// A folder to go into.
	next: Option<( PathBuf , TreeId )>,
	stack: Vec<( PathBuf , std::vec::IntoIter<Node> )>,
	left: u64,
}

impl Iterator for Walk {
	type Item = RusticResult<ReadSourceEntry<ToRead>>;

	fn next( &mut self ) -> Option<Self::Item> {
		if let Some( first ) = self.first.take() {
			return Some( Ok( first ) );
		}
		loop {
			if self.left == 0 || self.step.live.is_stopping() {
				return None;
			}
			if let Some( ( path , tree ) ) = self.next.take() {
				match self.step.repo.get_tree( &tree ) {
					Ok( tree ) => self.stack.push( ( path , tree.nodes.into_iter() ) ),
					Err( err ) => {
						self.step.damage( &path , &err.display_log() );
						return Some( Err( err ) );
					}
				}
			}
			let Some( ( folder , nodes ) ) = self.stack.last_mut() else {
				self.step.is_whole.store( true , Ordering::SeqCst );
				return None;
			};
			let Some( mut node ) = nodes.next() else {
				self.stack.pop();
				continue;
			};
			let path = folder.join( node.name() );
			let is_left_out = self.step.is_left_out( &path );
			let mut open = None;
			if node.is_dir() {
				self.next = node.subtree.take().filter( |_| !is_left_out ).map( |tree| ( path.clone() , tree ) );
			} else if is_left_out {
				continue;
			} else if node.is_file() {
				self.left = self.left.saturating_sub( node.meta.size.max( 1 ) );
				open = Some( ToRead { step: self.step.clone() , path: path.clone() , node: node.clone() } );
				node.content = None;
			}
			return Some( Ok( ReadSourceEntry { path , node , open } ) );
		}
	}
}

pub struct ToRead {
	step: Arc<Step>,
	path: PathBuf,
	node: Node,
}

impl ReadSourceOpen for ToRead {
	type Reader = Reading;

	fn open( self ) -> RusticResult<Reading> {
		let content = self.node.content.clone().unwrap_or_default();
		let file = self.step.repo.open_file( &self.node ).inspect_err( |err| {
			self.step.damage( &self.path , &err.display_log() );
		})?;
		self.step.live.reads( &self.path );
		let hash = hashes::needs_one( &content ).then( Sha256::new );
		Ok( Reading { step: self.step , path: self.path , content , file , at: 0 , piece: Bytes::new() , hash } )
	}
}

pub struct Reading {
	step: Arc<Step>,
	path: PathBuf,
	content: Vec<DataId>,
	file: OpenFile,
	at: usize,
	piece: Bytes,
	/// Of all that was read, for the check later on.
	hash: Option<Sha256>,
}

impl Read for Reading {
	fn read( &mut self , into: &mut [ u8 ] ) -> io::Result<usize> {
		if into.is_empty() {
			return Ok( 0 );
		}
		if self.piece.is_empty() {
			if self.step.live.is_stopping() {
				return Err( io::Error::other( "the merge was stopped" ) );
			}
			let read = self.step.repo.read_file_at( &self.file , self.at , PIECE );
			self.piece = read.map_err( |err| {
				self.step.damage( &self.path , &err.display_log() );
				io::Error::other( err )
			})?;
			if self.piece.is_empty() {
				if let Some( hash ) = self.hash.take() {
					self.step.hashes.add( &self.content , hash.finalize().into() );
				}
				return Ok( 0 );
			}
			self.at += self.piece.len();
			self.step.live.read( self.piece.len() as u64 );
			if let Some( hash ) = &mut self.hash {
				hash.update( &self.piece );
			}
		}
		let some = into.len().min( self.piece.len() );
		self.piece.copy_to_slice( &mut into[ ..some ] );
		Ok( some )
	}
}

//! Folder listings with a folder at another place, and how they are written into
//! a repo. rustic_core saves only the listings it makes itself, so the pack and
//! its index are put together here, the way restic has them.

use std::collections::{ BTreeMap , HashMap , HashSet };

use aes256ctr_poly1305aes::aead::Aead;
use aes256ctr_poly1305aes::{ Aes256CtrPoly1305Aes , Key , KeyInit , Nonce };
use anyhow::anyhow;
use rustic_core::TreeId;
use rustic_core::repofile::{ MasterKey , Metadata , Node , NodeType , Tree };
use serde_json::json;
use sha2::{ Digest , Sha256 };

use crate::errors::Result;
use crate::index::join;
use crate::restic::files::Files;
use crate::restic::names;
use crate::restic::store::Name;

/// About how large a pack is.
const PACK: usize = 16 << 20;
/// More would not help anyone.
pub const MOST_CLASHES: usize = 100;

/// Whether `path` is `folder` or inside it.
pub fn is_inside( path: &str , folder: &str ) -> bool {
	folder == "/" || path == folder || path.strip_prefix( folder ).is_some_and( |rest| rest.starts_with( '/' ) )
}

fn is_below( path: &str , folder: &str ) -> bool {
	path != folder && is_inside( path , folder )
}

/// The names of a listing, in the order restic has them.
type Entries = BTreeMap<Vec<u8> , ( String , Vec<( Node , String )> )>;

/// The path of a new folder, and what it is made of: listings, and where they were.
type Made = ( String , Vec<( Option<TreeId> , String )> );

/// Makes the listings that are new, and keeps them until they are written.
pub struct Trees<'a> {
	read: &'a dyn Fn( &TreeId ) -> Result<Tree>,
	from: &'a str,
	to: &'a str,
	/// The listings that differ from those that were read.
	pub made: HashMap<TreeId , Vec<u8>>,
	/// Paths that two different files would have.
	pub clashes: Vec<String>,
	/// What came of the same folders in another snapshot.
	done: HashMap<Made , TreeId>,
}

impl<'a> Trees<'a> {
	pub fn new( read: &'a dyn Fn( &TreeId ) -> Result<Tree> , from: &'a str , to: &'a str ) -> Trees<'a> {
		Trees { read , from , to , made: HashMap::new() , clashes: Vec::new() , done: HashMap::new() }
	}

	/// What is at `path` below `top`.
	pub fn at( &self , top: TreeId , path: &str ) -> Result<Option<Node>> {
		at( self.read , top , path )
	}

	/// The top listing of a snapshot with the folder at its new place, or none if
	/// the snapshot does not have it. With clashes the answer is of no use.
	pub fn rearranged( &mut self , top: TreeId ) -> Result<Option<TreeId>> {
		let Some( moving ) = self.at( top , self.from )? else { return Ok( None ) };
		Ok( Some( self.folder( "/" , vec![ ( Some( top ) , "/".into() ) ] , &moving )? ) )
	}

	/// The listing of a new folder that has what is in all of `parts`, each a
	/// listing and the path it was at.
	fn folder( &mut self , path: &str , parts: Vec<( Option<TreeId> , String )> , moving: &Node ) -> Result<TreeId> {
		let key = ( path.to_string() , parts.clone() );
		// The way to the new place depends on what goes there, too.
		let is_on_the_way = is_below( self.to , path );
		if !is_on_the_way && let Some( done ) = self.done.get( &key ) {
			return Ok( *done );
		}
		let mut entries = Entries::new();
		let mut put = |node: Node , was: String| {
			let name = node.name();
			let entry = entries.entry( name.as_encoded_bytes().to_vec() ).or_insert_with( || ( names::to_text( &name ) , Vec::new() ) );
			entry.1.push( ( node.clone() , was ) );
		};
		for ( tree , was ) in &parts {
			let Some( tree ) = tree else { continue };
			for node in ( self.read )( tree )?.nodes {
				let own = join( was , &names::to_text( &node.name() ) );
				if own != self.from {
					put( node , own );
				}
			}
		}
		if is_on_the_way {
			let rest = self.to[ path.len().. ].trim_start_matches( '/' );
			let next = rest.split( '/' ).next().unwrap_or_default();
			if next == rest {
				put( renamed( moving , next ) , self.from.to_string() );
			} else {
				// A folder on the way. The one that is there goes first.
				put( new_folder( next ) , String::new() );
			}
		}

		let mut tree = Tree::default();
		for ( _ , ( name , found ) ) in entries {
			let own = join( path , &name );
			if let Some( node ) = self.entry( &own , found , moving )? {
				tree.nodes.push( node );
			}
		}
		let ( content , id ) = tree.serialize().map_err( |err| anyhow!( "a folder could not be written down: {err}" ) )?;
		if !parts.iter().any( |( tree , _ )| *tree == Some( id ) ) {
			self.made.insert( id , content );
		}
		if !is_on_the_way {
			self.done.insert( key , id );
		}
		Ok( id )
	}

	/// One entry of a new folder, out of all that get this path.
	fn entry( &mut self , path: &str , found: Vec<( Node , String )> , moving: &Node ) -> Result<Option<Node>> {
		let folders = found.iter().filter( |( node , _ )| node.is_dir() ).count();
		let Some( ( first , was ) ) = found.first().cloned() else { return Ok( None ) };
		if folders == 0 {
			if found.iter().all( |( node , _ )| is_alike( node , &first ) ) {
				return Ok( Some( first ) );
			}
		} else if folders == found.len() {
			let changes = is_below( self.to , path ) || is_below( self.from , &was );
			if found.len() == 1 && !changes && first.subtree.is_some() {
				return Ok( Some( first ) );
			}
			let parts = found.into_iter().map( |( node , was )| ( node.subtree , was ) ).collect();
			let subtree = Some( self.folder( path , parts , moving )? );
			return Ok( Some( Node { subtree , ..first } ) );
		}
		if self.clashes.len() < MOST_CLASHES && !self.clashes.iter().any( |known| known == path ) {
			self.clashes.push( path.to_string() );
		}
		Ok( Some( first ) )
	}
}

/// The same file: one of the two is enough.
fn is_alike( a: &Node , b: &Node ) -> bool {
	let content = |node: &Node| node.content.clone().unwrap_or_default();
	a.node_type == b.node_type && a.meta.size == b.meta.size && content( a ) == content( b )
}

fn renamed( node: &Node , name: &str ) -> Node {
	let named = Node::new_node( &names::to_os( name ) , NodeType::Dir , Metadata::default() );
	Node { name: named.name , ..node.clone() }
}

fn new_folder( name: &str ) -> Node {
	let meta = Metadata { mode: Some( 0o755 ) , ..Metadata::default() };
	Node::new_node( &names::to_os( name ) , NodeType::Dir , meta )
}

pub fn at( read: &dyn Fn( &TreeId ) -> Result<Tree> , top: TreeId , path: &str ) -> Result<Option<Node>> {
	let mut now = Some( top );
	let mut found = None;
	for name in path.split( '/' ).filter( |name| !name.is_empty() ) {
		let Some( tree ) = now else { return Ok( None ) };
		let name = names::to_os( name );
		found = read( &tree )?.nodes.into_iter().find( |node| *node.name() == *name );
		let Some( node ) = &found else { return Ok( None ) };
		now = node.subtree;
	}
	Ok( found )
}

/// Compares the snapshots as they are in the repo with what they came from,
/// without the code that made them.
pub struct Check<'a> {
	pub read: &'a dyn Fn( &TreeId ) -> Result<Tree>,
	pub from: &'a str,
	pub to: &'a str,
	/// Folders found right before.
	pub seen: HashSet<( TreeId , TreeId , String )>,
}

impl Check<'_> {
	/// Everything of `old` is in `new`, at its place, and nothing else is.
	pub fn run( &mut self , old: TreeId , new: TreeId ) -> Result<()> {
		self.all_there( old , new , "/" )?;
		self.none_else( old , new , "/" )
	}

	/// Where a path of the old snapshot is in the new one.
	fn now_at( &self , path: &str ) -> String {
		if is_inside( path , self.from ) { format!( "{}{}" , self.to , &path[ self.from.len().. ] ) } else { path.to_string() }
	}

	/// `old` is what the old snapshot had at `path`, and `top` the whole new one.
	fn all_there( &mut self , old: TreeId , top: TreeId , path: &str ) -> Result<()> {
		let here = if path == "/" { Some( top ) } else { at( self.read , top , &self.now_at( path ) )?.and_then( |node| node.subtree ) };
		let here = here.ok_or_else( || anyhow!( "{path} is not in the new snapshot" ) )?;
		if !is_below( self.from , path ) && ( here == old || !self.seen.insert( ( old , here , path.to_string() ) ) ) {
			return Ok( () );
		}
		let now: HashMap<_ , Node> = ( self.read )( &here )?.nodes.into_iter().map( |node| ( node.name().into_owned() , node ) ).collect();
		for node in ( self.read )( &old )?.nodes {
			let own = join( path , &names::to_text( &node.name() ) );
			let there = if own == self.from { at( self.read , top , self.to )? } else { now.get( &*node.name() ).cloned() };
			let there = there.ok_or_else( || anyhow!( "{own} is not in the new snapshot" ) )?;
			match node.subtree {
				Some( tree ) if there.is_dir() => self.all_there( tree , top , &own )?,
				None if is_alike( &node , &there ) => {}
				_ => return Err( anyhow!( "{own} is not the same in the new snapshot" ) ),
			}
		}
		Ok( () )
	}

	/// Every path of the new snapshot comes from the old one. `new` is what it has
	/// at `path`, and `old` the whole old one.
	fn none_else( &self , old: TreeId , new: TreeId , path: &str ) -> Result<()> {
		for node in ( self.read )( &new )?.nodes {
			let own = join( path , &names::to_text( &node.name() ) );
			let stayed = if is_inside( &own , self.from ) { None } else { at( self.read , old , &own )? };
			let came = if is_inside( &own , self.to ) { at( self.read , old , &format!( "{}{}" , self.from , &own[ self.to.len().. ] ) )? } else { None };
			let is_on_the_way = is_below( self.to , &own );
			if stayed.is_none() && came.is_none() && !is_on_the_way {
				return Err( anyhow!( "{own} was not in the old snapshot" ) );
			}
			let Some( tree ) = node.subtree else { continue };
			let is_same = [ &stayed , &came ].into_iter().flatten().any( |node| node.subtree == Some( tree ) );
			if !is_same || is_on_the_way || is_below( self.from , &own ) {
				self.none_else( old , tree , &own )?;
			}
		}
		Ok( () )
	}
}

/// Encrypts as restic does: the nonce, the content, and what proves it.
struct Lock( Key );

impl Lock {
	fn new( key: &MasterKey ) -> Result<Lock> {
		let whole = [ &key.encrypt[ .. ] , &key.mac.k , &key.mac.r ].concat();
		Ok( Lock( Key::try_from( &whole[ .. ] ).map_err( |_| anyhow!( "the repo's key has another length" ) )? ) )
	}

	fn encrypt( &self , content: &[ u8 ] ) -> Result<Vec<u8>> {
		let mut nonce = [ 0u8; 16 ];
		getrandom::fill( &mut nonce ).map_err( |err| anyhow!( "no random numbers: {err}" ) )?;
		let locked = Aes256CtrPoly1305Aes::new( &self.0 ).encrypt( &Nonce::from( nonce ) , content );
		let locked = locked.map_err( |_| anyhow!( "a folder could not be encrypted" ) )?;
		Ok( [ &nonce[ .. ] , &locked ].concat() )
	}
}

fn add( files: &Files , kind: &str , content: &[ u8 ] ) -> Result<String> {
	let id = hex::encode( Sha256::digest( content ) );
	files.add( &Name::new( kind , &id )? , content , || Ok( () ) )?;
	Ok( id )
}

/// Writes listings into a repo: in packs, and then an index that names them. Each
/// pack is read back first, so the index never names one that is not there whole.
pub fn write( files: &Files , key: &MasterKey , trees: &[ ( TreeId , Vec<u8> ) ] ) -> Result<()> {
	if trees.is_empty() {
		return Ok( () );
	}
	let lock = Lock::new( key )?;
	let mut packs = Vec::new();
	let mut rest = trees;
	while !rest.is_empty() {
		let ( mut pack , mut header , mut blobs , mut count ) = ( Vec::new() , Vec::new() , Vec::new() , 0 );
		for ( id , content ) in rest {
			if pack.len() >= PACK {
				break;
			}
			let locked = lock.encrypt( content )?;
			let length = u32::try_from( locked.len() )?;
			let id = id.to_hex().to_string();
			// One entry: what it is (a folder, not compressed), its length and its id.
			header.push( 1 );
			header.extend( length.to_le_bytes() );
			header.extend( hex::decode( &id )? );
			blobs.push( json!( { "id": id , "type": "tree" , "offset": pack.len() , "length": length } ) );
			pack.extend( locked );
			count += 1;
		}
		rest = &rest[ count.. ];
		let header = lock.encrypt( &header )?;
		pack.extend( &header );
		pack.extend( u32::try_from( header.len() )?.to_le_bytes() );
		let id = add( files , "data" , &pack )?;
		if !files.is_sound( &Name::new( "data" , &id )? )? {
			anyhow::bail!( "a new pack does not read back as it was written: is the drive all right?" );
		}
		packs.push( json!( { "id": id , "blobs": blobs } ) );
	}
	let index = serde_json::to_vec( &json!( { "packs": packs } ) )?;
	add( files , "index" , &lock.encrypt( &index )? )?;
	Ok( () )
}

#[cfg( test )]
#[path = "trees_tests.rs"]
mod tests;

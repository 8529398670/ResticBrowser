//! Moves in folder trees that are only in memory.

use std::cell::RefCell;

use super::*;

#[derive( Default )]
struct Shelf( RefCell<HashMap<TreeId , Tree>> );

impl Shelf {
	fn read( &self , id: &TreeId ) -> Result<Tree> {
		self.0.borrow().get( id ).cloned().ok_or_else( || anyhow!( "no such folder" ) )
	}

	/// The top of a tree with these files, each `path=content`.
	fn tree( &self , files: &[ &str ] ) -> TreeId {
		let mut inside: BTreeMap<&str , Vec<String>> = BTreeMap::new();
		let mut nodes = Vec::new();
		for file in files {
			let ( path , content ) = file.split_once( '=' ).unwrap();
			match path.split_once( '/' ) {
				Some( ( folder , below ) ) => inside.entry( folder ).or_default().push( format!( "{below}={content}" ) ),
				None => {
					let meta = Metadata { size: content.len() as u64 , ..Metadata::default() };
					let mut node = Node::new_node( &names::to_os( path ) , NodeType::File , meta );
					node.content = Some( vec![ hex::encode( Sha256::digest( content ) ).parse().unwrap() ] );
					nodes.push( node );
				}
			}
		}
		for ( name , below ) in inside {
			let below: Vec<&str> = below.iter().map( String::as_str ).filter( |file| *file != "=" ).collect();
			nodes.push( Node { subtree: Some( self.tree( &below ) ) , ..new_folder( name ) } );
		}
		nodes.sort_by_key( |node| node.name().into_owned() );
		self.keep( Tree { nodes } )
	}

	fn keep( &self , tree: Tree ) -> TreeId {
		let ( _ , id ) = tree.serialize().unwrap();
		self.0.borrow_mut().insert( id , tree );
		id
	}

	/// Moves a folder, checks what came of it, and answers the new top.
	fn moved( &self , top: TreeId , from: &str , to: &str ) -> std::result::Result<TreeId , Vec<String>> {
		let read = |id: &TreeId| self.read( id );
		let mut trees = Trees::new( &read , from , to );
		let new = trees.rearranged( top ).unwrap().unwrap();
		if !trees.clashes.is_empty() {
			return Err( trees.clashes );
		}
		let made = trees.made;
		for ( id , content ) in made {
			let tree: Tree = serde_json::from_slice( &content ).unwrap();
			assert_eq!( tree.serialize().unwrap().1 , id );
			self.0.borrow_mut().insert( id , tree );
		}
		self.check( top , new , from , to ).unwrap();
		Ok( new )
	}

	fn check( &self , old: TreeId , new: TreeId , from: &str , to: &str ) -> Result<()> {
		let read = |id: &TreeId| self.read( id );
		Check { read: &read , from , to , seen: HashSet::new() }.run( old , new )
	}
}

const FILES: &[ &str ] = &[ "Misc/Notes/a=1" , "Misc/Notes/deep/b=2" , "Misc/c=3" , "School/WSU/d=4" , "e=5" ];

#[test]
fn a_folder_moves_and_the_rest_stays() {
	let shelf = Shelf::default();
	let top = shelf.tree( FILES );
	let new = shelf.moved( top , "/Misc/Notes" , "/School/Notes" ).unwrap();
	assert_eq!( new , shelf.tree( &[ "Misc/c=3" , "School/Notes/a=1" , "School/Notes/deep/b=2" , "School/WSU/d=4" , "e=5" ] ) );
	// And back again.
	assert_eq!( shelf.moved( new , "/School/Notes" , "/Misc/Notes" ).unwrap() , top );
}

#[test]
fn it_can_get_a_new_name_and_new_folders_above_it() {
	let shelf = Shelf::default();
	let top = shelf.tree( FILES );
	let named = shelf.moved( top , "/Misc" , "/Other" ).unwrap();
	assert_eq!( named , shelf.tree( &[ "Other/Notes/a=1" , "Other/Notes/deep/b=2" , "Other/c=3" , "School/WSU/d=4" , "e=5" ] ) );
	let deep = shelf.moved( top , "/School/WSU" , "/New/One/Two" ).unwrap();
	let read = |id: &TreeId| shelf.read( id );
	assert!( at( &read , deep , "/New/One/Two/d" ).unwrap().is_some() );
	// The folder it was in stays, empty.
	assert!( at( &read , deep , "/School" ).unwrap().is_some() && at( &read , deep , "/School/WSU" ).unwrap().is_none() );
}

#[test]
fn two_folders_with_one_name_are_joined() {
	let shelf = Shelf::default();
	let top = shelf.tree( &[ "A/x/same=1" , "A/x/one=2" , "B/x/same=1" , "B/x/two=3" ] );
	let new = shelf.moved( top , "/A/x" , "/B/x" ).unwrap();
	let read = |id: &TreeId| shelf.read( id );
	for path in [ "/B/x/same" , "/B/x/one" , "/B/x/two" ] {
		assert!( at( &read , new , path ).unwrap().is_some() , "{path}" );
	}
	// One level up, where a folder of its own name is in it as well.
	let top = shelf.tree( &[ "School/School/School/a=1" , "School/School/b=2" , "School/c=3" ] );
	let new = shelf.moved( top , "/School/School" , "/School" ).unwrap();
	assert_eq!( new , shelf.tree( &[ "School/School/a=1" , "School/b=2" , "School/c=3" ] ) );
}

#[test]
fn files_that_differ_stop_it() {
	let shelf = Shelf::default();
	let top = shelf.tree( &[ "A/x/f=1" , "A/x/g=1" , "A/x/h/i=1" , "B/x/f=2" , "B/x/g=1" , "B/x/h=9" ] );
	assert_eq!( shelf.moved( top , "/A/x" , "/B/x" ).unwrap_err() , [ "/B/x/f" , "/B/x/h" ] );
	// A file is where a folder on the way has to be.
	assert_eq!( shelf.moved( top , "/A/x" , "/B/x/f/x" ).unwrap_err() , [ "/B/x/f" ] );
}

#[test]
fn a_snapshot_without_the_folder_is_left_alone() {
	let shelf = Shelf::default();
	let top = shelf.tree( FILES );
	let read = |id: &TreeId| shelf.read( id );
	let mut trees = Trees::new( &read , "/Misc/Nothing" , "/School/Nothing" );
	assert!( trees.rearranged( top ).unwrap().is_none() && trees.made.is_empty() );
}

#[test]
fn names_of_any_kind_stay_as_they_are() {
	let shelf = Shelf::default();
	let odd = names::to_text( &std::ffi::OsString::from( "tab\there \"quoted\" back\\slash \u{1f338}" ) );
	#[cfg( unix )]
	let odd = odd + &names::to_text( std::os::unix::ffi::OsStrExt::from_bytes( &b"bad\xff"[ .. ] ) );
	let top = shelf.tree( &[ &format!( "A/{odd}/{odd}=1" ) , "B/b=2" ] );
	let new = shelf.moved( top , &format!( "/A/{odd}" ) , &format!( "/B/{odd} 2" ) ).unwrap();
	let read = |id: &TreeId| shelf.read( id );
	assert!( at( &read , new , &format!( "/B/{odd} 2/{odd}" ) ).unwrap().is_some() );
}

#[test]
fn the_check_finds_what_is_missing_changed_or_added() {
	let shelf = Shelf::default();
	let top = shelf.tree( FILES );
	let good = [ "Misc/c=3" , "School/Notes/a=1" , "School/Notes/deep/b=2" , "School/WSU/d=4" , "e=5" ];
	let check = |files: &[ &str ]| shelf.check( top , shelf.tree( files ) , "/Misc/Notes" , "/School/Notes" );
	check( &good ).unwrap();
	for at in 0..good.len() {
		let mut less = good.to_vec();
		less.remove( at );
		assert!( check( &less ).is_err() , "without {}" , good[ at ] );
		let mut other = good.to_vec();
		let changed = format!( "{}9" , good[ at ] );
		other[ at ] = &changed;
		assert!( check( &other ).is_err() , "{changed}" );
	}
	for more in [ "Misc/Notes/a=1" , "School/new=1" , "School/Notes/deep/new=1" , "new/new=1" ] {
		assert!( check( &[ &good[ .. ] , &[ more ] ].concat() ).is_err() , "{more}" );
	}
}

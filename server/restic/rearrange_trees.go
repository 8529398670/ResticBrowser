package restic

import (
	fmt "fmt"
	os "os"
	slices "slices"
	sort "sort"
	strings "strings"

	archive "resticbrowser/server/archive"
	index "resticbrowser/server/index"
	names "resticbrowser/server/names"
	restic "resticbrowser/third_party/restic/restic"
)

// Folder listings with a folder at another place. The new listings are written
// into the repo by restic's own code, inside archive.Write, so they are the
// bytes restic has for them.

// folderMostClashes is how many paths are told of when files clash: more would
// not help anyone.
const folderMostClashes = 100

// folderIsInside says whether path is folder or inside it.
func folderIsInside( path string , folder string ) ( inside bool ) {
	if folder == "/" || path == folder {
		inside = true
		return
	}
	rest , has_prefix := strings.CutPrefix( path , folder )
	inside = has_prefix && strings.HasPrefix( rest , "/" )
	return
}

func folderIsBelow( path string , folder string ) ( below bool ) {
	below = path != folder && folderIsInside( path , folder )
	return
}

// folderNowAt is the path that something has after the move.
func folderNowAt( path string , from string , to string ) ( now string ) {
	if folderIsInside( path , from ) { now = to + path[ len( from ): ] } else { now = path }
	return
}

// treeReader reads the nodes of a folder listing.
type treeReader func( id restic.ID ) ( nodes []*restic.Node , err error )

// folderPart is a listing and the path it was at. tree is nil for none.
type folderPart struct {
	tree *restic.ID
	was  string
}

type folderFound struct {
	node *restic.Node
	was  string
}

// folderEntry is what gets one name in a new listing.
type folderEntry struct {
	// text is the name as text.
	text  string
	found []folderFound
}

// folderTrees makes the listings that are new, and keeps them until they are
// written.
type folderTrees struct {
	read treeReader
	from string
	to   string
	// made are the listings that differ from those that were read, as restic
	// stores them.
	made map[ restic.ID ][]byte
	// clashes are paths that two different files would have.
	clashes []string
	// done is what came of the same folders in another snapshot.
	done map[ string ]restic.ID
}

func newFolderTrees( read treeReader , from string , to string ) ( trees *folderTrees ) {
	trees = &folderTrees{ read: read , from: from , to: to , made: map[ restic.ID ][]byte{} , clashes: []string{} , done: map[ string ]restic.ID{} }
	return
}

// folderKey tells what a new folder is made of: its path, and the listings with
// where they were.
func folderKey( path string , parts []folderPart ) ( key string ) {
	var out strings.Builder
	fmt.Fprintf( &out , "%d:%s" , len( path ) , path )
	for _ , part := range parts {
		if part.tree == nil {
			out.WriteString( "-" )
		} else {
			out.WriteString( "+" )
			out.Write( part.tree[ : ] )
		}
		fmt.Fprintf( &out , "%d:%s" , len( part.was ) , part.was )
	}
	key = out.String()
	return
}

// at is what is at path below top.
func ( trees *folderTrees ) at( top restic.ID , path string ) ( node *restic.Node , err error ) {
	node , err = folderAt( trees.read , top , path )
	return
}

// rearranged is the top listing of a snapshot with the folder at its new place,
// or nil if the snapshot does not have it. With clashes the answer is of no use.
func ( trees *folderTrees ) rearranged( top restic.ID ) ( id *restic.ID , err error ) {
	moving , err := trees.at( top , trees.from )
	if err != nil || moving == nil { return }
	made , err := trees.folder( "/" , []folderPart{ { tree: &top , was: "/" } } , moving )
	if err != nil { return }
	id = &made
	return
}

// folder is the listing of a new folder that has what is in all of parts, each a
// listing and the path it was at.
func ( trees *folderTrees ) folder( path string , parts []folderPart , moving *restic.Node ) ( id restic.ID , err error ) {
	key := folderKey( path , parts )
	// The way to the new place depends on what goes there, too.
	on_the_way := folderIsBelow( trees.to , path )
	if on_the_way == false {
		if done , has := trees.done[ key ]; has {
			id = done
			return
		}
	}
	entries := map[ string ]*folderEntry{}
	put := func( node *restic.Node , was string ) {
		entry := entries[ node.Name ]
		if entry == nil {
			entry = &folderEntry{ text: names.ToText( node.Name ) }
			entries[ node.Name ] = entry
		}
		entry.found = append( entry.found , folderFound{ node: node , was: was } )
	}
	for _ , part := range parts {
		if part.tree == nil { continue }
		nodes , read_err := trees.read( *part.tree )
		if read_err != nil {
			err = read_err
			return
		}
		for _ , node := range nodes {
			own := index.Join( part.was , names.ToText( node.Name ) )
			if own != trees.from { put( node , own ) }
		}
	}
	if on_the_way {
		rest := strings.TrimLeft( trees.to[ len( path ): ] , "/" )
		next , _ , has_more := strings.Cut( rest , "/" )
		if has_more == false {
			put( folderRenamed( moving , next ) , trees.from )
		} else {
			// A folder on the way. The one that is there goes first.
			put( folderNew( next ) , "" )
		}
	}

	// In the order restic has them: by the bytes of the names.
	raw := make( []string , 0 , len( entries ) )
	for name := range entries { raw = append( raw , name ) }
	sort.Strings( raw )
	nodes := []*restic.Node{}
	for _ , name := range raw {
		group := entries[ name ]
		node , entry_err := trees.entry( index.Join( path , group.text ) , group.found , moving )
		if entry_err != nil {
			err = entry_err
			return
		}
		if node != nil { nodes = append( nodes , node ) }
	}
	content , err := archive.Listing( nodes )
	if err != nil {
		err = fmt.Errorf( "a folder could not be written down: %w" , err )
		return
	}
	id = restic.Hash( content )
	has_it := slices.ContainsFunc( parts , func( part folderPart ) bool { return part.tree != nil && *part.tree == id } )
	if has_it == false { trees.made[ id ] = content }
	if on_the_way == false { trees.done[ key ] = id }
	return
}

// entry is one entry of a new folder, out of all that get this path.
func ( trees *folderTrees ) entry( path string , found []folderFound , moving *restic.Node ) ( node *restic.Node , err error ) {
	if len( found ) == 0 { return }
	first , was := found[ 0 ].node , found[ 0 ].was
	folders := 0
	for _ , one := range found {
		if one.node.Type == restic.NodeTypeDir { folders++ }
	}
	if folders == 0 {
		alike := true
		for _ , one := range found {
			if folderIsAlike( one.node , first ) == false { alike = false }
		}
		if alike {
			node = first
			return
		}
	} else if folders == len( found ) {
		changes := folderIsBelow( trees.to , path ) || folderIsBelow( trees.from , was )
		if len( found ) == 1 && changes == false && first.Subtree != nil {
			node = first
			return
		}
		parts := make( []folderPart , 0 , len( found ) )
		for _ , one := range found { parts = append( parts , folderPart{ tree: one.node.Subtree , was: one.was } ) }
		subtree , folder_err := trees.folder( path , parts , moving )
		if folder_err != nil {
			err = folder_err
			return
		}
		own := *first
		own.Subtree = &subtree
		node = &own
		return
	}
	if len( trees.clashes ) < folderMostClashes && slices.Contains( trees.clashes , path ) == false {
		trees.clashes = append( trees.clashes , path )
	}
	node = first
	return
}

// folderIsAlike says it is the same file: one of the two is enough.
func folderIsAlike( a *restic.Node , b *restic.Node ) ( alike bool ) {
	alike = a.Type == b.Type && a.Size == b.Size && slices.Equal( a.Content , b.Content )
	return
}

// folderRenamed is the node with another name.
func folderRenamed( node *restic.Node , name string ) ( renamed *restic.Node ) {
	own := *node
	own.Name = names.ToOS( name )
	renamed = &own
	return
}

// folderNew is a folder that is only on the way to another.
func folderNew( name string ) ( node *restic.Node ) {
	node = &restic.Node{ Name: names.ToOS( name ) , Type: restic.NodeTypeDir , Mode: os.ModeDir | 0o755 }
	return
}

// folderAt is what is at path below the listing top.
func folderAt( read treeReader , top restic.ID , path string ) ( found *restic.Node , err error ) {
	now := &top
	for _ , part := range strings.Split( path , "/" ) {
		if part == "" { continue }
		if now == nil {
			found = nil
			return
		}
		nodes , read_err := read( *now )
		if read_err != nil {
			found , err = nil , read_err
			return
		}
		name := names.ToOS( part )
		found = nil
		for _ , node := range nodes {
			if node.Name == name {
				found = node
				break
			}
		}
		if found == nil { return }
		now = found.Subtree
	}
	return
}

// folderSeen is a pair of folders that were found alike at a path.
type folderSeen struct {
	old  restic.ID
	here restic.ID
	path string
}

// folderCheck compares the snapshots as they are in the repo with what they
// came from, without the code that made them.
type folderCheck struct {
	read treeReader
	from string
	to   string
	// seen are folders found right before.
	seen map[ folderSeen ]bool
}

func newFolderCheck( read treeReader , from string , to string ) ( check *folderCheck ) {
	check = &folderCheck{ read: read , from: from , to: to , seen: map[ folderSeen ]bool{} }
	return
}

// run says everything of old is in new, at its place, and nothing else is.
func ( check *folderCheck ) run( old restic.ID , new restic.ID ) ( err error ) {
	if err = check.allThere( old , new , "/" ); err != nil { return }
	err = check.noneElse( old , new , "/" )
	return
}

// allThere checks old, what the old snapshot had at path, against top, the whole
// new one.
func ( check *folderCheck ) allThere( old restic.ID , top restic.ID , path string ) ( err error ) {
	var here *restic.ID
	if path == "/" {
		here = &top
	} else {
		node , at_err := folderAt( check.read , top , folderNowAt( path , check.from , check.to ) )
		if at_err != nil {
			err = at_err
			return
		}
		if node != nil { here = node.Subtree }
	}
	if here == nil {
		err = fmt.Errorf( "%s is not in the new snapshot" , path )
		return
	}
	if folderIsBelow( check.from , path ) == false {
		if *here == old { return }
		key := folderSeen{ old: old , here: *here , path: path }
		if check.seen[ key ] { return }
		check.seen[ key ] = true
	}
	now_nodes , err := check.read( *here )
	if err != nil { return }
	now := make( map[ string ]*restic.Node , len( now_nodes ) )
	for _ , node := range now_nodes { now[ node.Name ] = node }
	old_nodes , err := check.read( old )
	if err != nil { return }
	for _ , node := range old_nodes {
		own := index.Join( path , names.ToText( node.Name ) )
		var there *restic.Node
		if own == check.from {
			if there , err = folderAt( check.read , top , check.to ); err != nil { return }
		} else {
			there = now[ node.Name ]
		}
		if there == nil {
			err = fmt.Errorf( "%s is not in the new snapshot" , own )
			return
		}
		switch {
		case node.Subtree != nil && there.Type == restic.NodeTypeDir:
			if err = check.allThere( *node.Subtree , top , own ); err != nil { return }
		case node.Subtree == nil && folderIsAlike( node , there ):
		default:
			err = fmt.Errorf( "%s is not the same in the new snapshot" , own )
			return
		}
	}
	return
}

// noneElse checks every path of the new snapshot comes from the old one. new is
// what it has at path, and old the whole old one.
func ( check *folderCheck ) noneElse( old restic.ID , new restic.ID , path string ) ( err error ) {
	nodes , err := check.read( new )
	if err != nil { return }
	for _ , node := range nodes {
		own := index.Join( path , names.ToText( node.Name ) )
		var stayed , came *restic.Node
		if folderIsInside( own , check.from ) == false {
			if stayed , err = folderAt( check.read , old , own ); err != nil { return }
		}
		if folderIsInside( own , check.to ) {
			if came , err = folderAt( check.read , old , check.from + own[ len( check.to ): ] ); err != nil { return }
		}
		is_on_the_way := folderIsBelow( check.to , own )
		if stayed == nil && came == nil && is_on_the_way == false {
			err = fmt.Errorf( "%s was not in the old snapshot" , own )
			return
		}
		if node.Subtree == nil { continue }
		tree := *node.Subtree
		is_same := ( stayed != nil && stayed.Subtree != nil && *stayed.Subtree == tree ) || ( came != nil && came.Subtree != nil && *came.Subtree == tree )
		if is_same == false || is_on_the_way || folderIsBelow( check.from , own ) {
			if err = check.noneElse( old , tree , own ); err != nil { return }
		}
	}
	return
}

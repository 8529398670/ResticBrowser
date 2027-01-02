package restic

import (
	json "encoding/json"
	fmt "fmt"
	slices "slices"
	sort "sort"
	strings "strings"
	testing "testing"

	archive "resticbrowser/server/archive"
	names "resticbrowser/server/names"
	restic "resticbrowser/third_party/restic/restic"
)

// Moves in folder trees that are only in memory.

type folderShelf struct {
	trees map[ restic.ID ][]*restic.Node
}

func newFolderShelf() ( shelf *folderShelf ) {
	shelf = &folderShelf{ trees: map[ restic.ID ][]*restic.Node{} }
	return
}

func ( shelf *folderShelf ) read( id restic.ID ) ( nodes []*restic.Node , err error ) {
	nodes , has := shelf.trees[ id ]
	if has == false { err = fmt.Errorf( "no such folder" ) }
	return
}

// tree is the top of a tree with these files, each path=content.
func ( shelf *folderShelf ) tree( files []string ) ( id restic.ID ) {
	inside := map[ string ][]string{}
	nodes := []*restic.Node{}
	for _ , file := range files {
		path , content , _ := strings.Cut( file , "=" )
		if folder , below , has_more := strings.Cut( path , "/" ); has_more {
			inside[ folder ] = append( inside[ folder ] , below + "=" + content )
			continue
		}
		node := &restic.Node{ Name: names.ToOS( path ) , Type: restic.NodeTypeFile , Size: uint64( len( content ) ) }
		node.Content = restic.IDs{ restic.Hash( []byte( content ) ) }
		nodes = append( nodes , node )
	}
	for name , below := range inside {
		kept := []string{}
		for _ , file := range below {
			if file != "=" { kept = append( kept , file ) }
		}
		subtree := shelf.tree( kept )
		node := folderNew( name )
		node.Subtree = &subtree
		nodes = append( nodes , node )
	}
	sort.Slice( nodes , func( a int , b int ) bool { return nodes[ a ].Name < nodes[ b ].Name } )
	id = shelf.keep( nodes )
	return
}

func ( shelf *folderShelf ) keep( nodes []*restic.Node ) ( id restic.ID ) {
	content , err := archive.Listing( nodes )
	if err != nil { panic( err ) }
	id = restic.Hash( content )
	shelf.trees[ id ] = nodes
	return
}

// moved moves a folder, checks what came of it, and answers the new top. Clashes
// are an error.
func ( shelf *folderShelf ) moved( top restic.ID , from string , to string ) ( new restic.ID , clashes []string ) {
	trees := newFolderTrees( shelf.read , from , to )
	made , err := trees.rearranged( top )
	if err != nil || made == nil { panic( fmt.Sprintf( "%v %v" , made , err ) ) }
	if len( trees.clashes ) > 0 {
		clashes = trees.clashes
		return
	}
	for id , content := range trees.made {
		tree := &restic.Tree{}
		if err := json.Unmarshal( content , tree ); err != nil { panic( err ) }
		again , err := archive.Listing( tree.Nodes )
		if err != nil || restic.Hash( again ) != id { panic( "a new folder does not have its own id" ) }
		shelf.trees[ id ] = tree.Nodes
	}
	if err := shelf.check( top , *made , from , to ); err != nil { panic( err ) }
	new = *made
	return
}

func ( shelf *folderShelf ) check( old restic.ID , new restic.ID , from string , to string ) ( err error ) {
	err = newFolderCheck( shelf.read , from , to ).run( old , new )
	return
}

var folderFiles = []string{ "Misc/Notes/a=1" , "Misc/Notes/deep/b=2" , "Misc/c=3" , "School/WSU/d=4" , "e=5" }

func TestAFolderMovesAndTheRestStays( t *testing.T ) {
	t.Parallel()
	shelf := newFolderShelf()
	top := shelf.tree( folderFiles )
	new , clashes := shelf.moved( top , "/Misc/Notes" , "/School/Notes" )
	if len( clashes ) > 0 { t.Fatalf( "clashes %v" , clashes ) }
	if want := shelf.tree( []string{ "Misc/c=3" , "School/Notes/a=1" , "School/Notes/deep/b=2" , "School/WSU/d=4" , "e=5" } ); new != want { t.Errorf( "not the tree that was wanted" ) }
	// And back again.
	back , _ := shelf.moved( new , "/School/Notes" , "/Misc/Notes" )
	if back != top { t.Errorf( "it did not come back" ) }
}

func TestItCanGetANewNameAndNewFoldersAboveIt( t *testing.T ) {
	t.Parallel()
	shelf := newFolderShelf()
	top := shelf.tree( folderFiles )
	named , _ := shelf.moved( top , "/Misc" , "/Other" )
	if want := shelf.tree( []string{ "Other/Notes/a=1" , "Other/Notes/deep/b=2" , "Other/c=3" , "School/WSU/d=4" , "e=5" } ); named != want { t.Errorf( "not the tree that was wanted" ) }
	deep , _ := shelf.moved( top , "/School/WSU" , "/New/One/Two" )
	if node , err := folderAt( shelf.read , deep , "/New/One/Two/d" ); err != nil || node == nil { t.Errorf( "d is not there: %v" , err ) }
	// The folder it was in stays, empty.
	school , _ := folderAt( shelf.read , deep , "/School" )
	wsu , _ := folderAt( shelf.read , deep , "/School/WSU" )
	if school == nil || wsu != nil { t.Errorf( "School %v, WSU %v" , school , wsu ) }
}

func TestTwoFoldersWithOneNameAreJoined( t *testing.T ) {
	t.Parallel()
	shelf := newFolderShelf()
	top := shelf.tree( []string{ "A/x/same=1" , "A/x/one=2" , "B/x/same=1" , "B/x/two=3" } )
	new , _ := shelf.moved( top , "/A/x" , "/B/x" )
	for _ , path := range []string{ "/B/x/same" , "/B/x/one" , "/B/x/two" } {
		if node , err := folderAt( shelf.read , new , path ); err != nil || node == nil { t.Errorf( "%s is not there: %v" , path , err ) }
	}
	// One level up, where a folder of its own name is in it as well.
	top = shelf.tree( []string{ "School/School/School/a=1" , "School/School/b=2" , "School/c=3" } )
	up , _ := shelf.moved( top , "/School/School" , "/School" )
	if want := shelf.tree( []string{ "School/School/a=1" , "School/b=2" , "School/c=3" } ); up != want { t.Errorf( "not the tree that was wanted" ) }
}

func TestFilesThatDifferStopIt( t *testing.T ) {
	t.Parallel()
	shelf := newFolderShelf()
	top := shelf.tree( []string{ "A/x/f=1" , "A/x/g=1" , "A/x/h/i=1" , "B/x/f=2" , "B/x/g=1" , "B/x/h=9" } )
	if _ , clashes := shelf.moved( top , "/A/x" , "/B/x" ); slices.Equal( clashes , []string{ "/B/x/f" , "/B/x/h" } ) == false { t.Errorf( "clashes %v" , clashes ) }
	// A file is where a folder on the way has to be.
	if _ , clashes := shelf.moved( top , "/A/x" , "/B/x/f/x" ); slices.Equal( clashes , []string{ "/B/x/f" } ) == false { t.Errorf( "clashes %v" , clashes ) }
}

func TestASnapshotWithoutTheFolderIsLeftAlone( t *testing.T ) {
	t.Parallel()
	shelf := newFolderShelf()
	top := shelf.tree( folderFiles )
	trees := newFolderTrees( shelf.read , "/Misc/Nothing" , "/School/Nothing" )
	made , err := trees.rearranged( top )
	if err != nil || made != nil || len( trees.made ) != 0 { t.Errorf( "%v %v %d" , made , err , len( trees.made ) ) }
}

func TestNamesOfAnyKindStayAsTheyAre( t *testing.T ) {
	t.Parallel()
	shelf := newFolderShelf()
	odd := names.ToText( "tab\there \"quoted\" back\\slash \U0001f338" ) + names.ToText( "bad\xff" )
	top := shelf.tree( []string{ "A/" + odd + "/" + odd + "=1" , "B/b=2" } )
	new , _ := shelf.moved( top , "/A/" + odd , "/B/" + odd + " 2" )
	if node , err := folderAt( shelf.read , new , "/B/" + odd + " 2/" + odd ); err != nil || node == nil { t.Errorf( "the name is not there: %v" , err ) }
}

func TestTheCheckFindsWhatIsMissingChangedOrAdded( t *testing.T ) {
	t.Parallel()
	shelf := newFolderShelf()
	top := shelf.tree( folderFiles )
	good := []string{ "Misc/c=3" , "School/Notes/a=1" , "School/Notes/deep/b=2" , "School/WSU/d=4" , "e=5" }
	check := func( files []string ) ( err error ) {
		err = shelf.check( top , shelf.tree( files ) , "/Misc/Notes" , "/School/Notes" )
		return
	}
	if err := check( good ); err != nil { t.Fatal( err ) }
	for at := range good {
		less := slices.Delete( slices.Clone( good ) , at , at + 1 )
		if check( less ) == nil { t.Errorf( "without %s" , good[ at ] ) }
		other := slices.Clone( good )
		changed := good[ at ] + "9"
		other[ at ] = changed
		if check( other ) == nil { t.Errorf( "%s" , changed ) }
	}
	for _ , more := range []string{ "Misc/Notes/a=1" , "School/new=1" , "School/Notes/deep/new=1" , "new/new=1" } {
		if check( append( slices.Clone( good ) , more ) ) == nil { t.Errorf( "%s" , more ) }
	}
}

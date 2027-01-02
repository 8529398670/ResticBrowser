package archive

import (
	bytes "bytes"
	context "context"
	slices "slices"

	repository "resticbrowser/third_party/restic/repository"
	restic "resticbrowser/third_party/restic/restic"
)

// parents are the snapshots whose files are not read again, at the folder the
// walk is in.
type parents struct {
	ctx  context.Context
	repo *repository.Repository
	ids  []restic.ID
	tops []restic.ID
	// now is the listings of this folder in each of them.
	now   []map[string]*restic.Node
	above [][]map[string]*restic.Node
}

// newParents loads the snapshots. What does not load is left out: its files
// are only read again.
func newParents( ctx context.Context , repo *repository.Repository , ids []string ) ( all *parents ) {
	all = &parents{ ctx: ctx , repo: repo }
	for _ , text := range ids {
		id , err := restic.ParseID( text )
		if err != nil { continue }
		snapshot , err := Load( ctx , repo , id )
		if err != nil { continue }
		listing , err := all.load( snapshot.Tree )
		if err != nil { continue }
		all.ids = append( all.ids , id )
		all.tops = append( all.tops , snapshot.Tree )
		all.now = append( all.now , listing )
	}
	return
}

func ( all *parents ) load( id restic.ID ) ( listing map[string]*restic.Node , err error ) {
	tree , err := restic.LoadTree( all.ctx , all.repo , id )
	if err != nil { return }
	listing = make( map[string]*restic.Node , len( tree.Nodes ) )
	for _ , node := range tree.Nodes {
		if _ , has := listing[ node.Name ]; has == false { listing[ node.Name ] = node }
	}
	return
}

// top is the whole tree of the first.
func ( all *parents ) top() ( id *restic.ID ) {
	if len( all.tops ) > 0 { id = &all.tops[ 0 ] }
	return
}

// is says which parent has the same thing at this place.
func ( all *parents ) is( node *restic.Node ) ( same *restic.Node , known match ) {
	for _ , listing := range all.now {
		old := listing[ node.Name ]
		if old == nil { continue }
		known = notMatched
		if Alike( old , node ) {
			same , known = old , matched
			return
		}
	}
	return
}

// find is the content of an unchanged file.
func ( all *parents ) find( node *restic.Node ) ( content restic.IDs , known match ) {
	same , known := all.is( node )
	if same != nil { content = same.Content }
	return
}

// enter goes into a folder. The subtree it had is put in node, for a moment,
// to tell whether it changed.
func ( all *parents ) enter( node *restic.Node , name string ) ( known match ) {
	same , known := all.is( node )
	if same != nil { node.Subtree = same.Subtree }
	trees := []restic.ID{}
	for _ , listing := range all.now {
		old := listing[ name ]
		if old == nil || old.Subtree == nil || slices.Contains( trees , *old.Subtree ) { continue }
		trees = append( trees , *old.Subtree )
	}
	// The order decides which of two alike is taken.
	slices.SortFunc( trees , func( a restic.ID , b restic.ID ) int { return bytes.Compare( a[ : ] , b[ : ] ) } )
	all.above = append( all.above , all.now )
	all.now = nil
	for _ , tree := range trees {
		if listing , err := all.load( tree ); err == nil { all.now = append( all.now , listing ) }
	}
	return
}

func ( all *parents ) leave() {
	last := len( all.above ) - 1
	all.now , all.above = all.above[ last ] , all.above[ :last ]
}

// Alike is what counts as an unchanged file: size and times, and the inode if
// both have one.
func Alike( a *restic.Node , b *restic.Node ) ( is_alike bool ) {
	is_alike = a.Type == b.Type &&
		a.Size == b.Size &&
		a.ModTime.Equal( b.ModTime ) &&
		( a.ChangeTime.IsZero() || b.ChangeTime.IsZero() || a.ChangeTime.Equal( b.ChangeTime ) ) &&
		( a.Inode == 0 || b.Inode == 0 || a.Inode == b.Inode )
	return
}

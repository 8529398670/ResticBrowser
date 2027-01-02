package archive

import (
	context "context"
	slices "slices"
	sort "sort"

	repository "resticbrowser/third_party/restic/repository"
	restic "resticbrowser/third_party/restic/restic"
)

// Merge makes one tree of several. Folders of one name are put together; of
// anything else the one that was changed last is taken. Of two that are equal
// it is the one of the later tree. Call it inside Write.
func Merge( ctx context.Context , repo *repository.Repository , trees []restic.ID , summary *restic.SnapshotSummary ) ( id restic.ID , err error ) {
	named := map[string][]*restic.Node{}
	for _ , tree := range trees {
		listing , load_err := restic.LoadTree( ctx , repo , tree )
		if load_err != nil {
			err = load_err
			return
		}
		for _ , node := range listing.Nodes { named[ node.Name ] = append( named[ node.Name ] , node ) }
	}
	all := make( []string , 0 , len( named ) )
	for name := range named { all = append( all , name ) }
	sort.Strings( all )
	nodes := make( []*restic.Node , 0 , len( all ) )
	for _ , name := range all {
		below := []restic.ID{}
		best := named[ name ][ 0 ]
		for _ , node := range named[ name ] {
			if node.Type == restic.NodeTypeDir && node.Subtree != nil { below = append( below , *node.Subtree ) }
			if node.ModTime.Before( best.ModTime ) == false { best = node }
		}
		own := *best
		if own.Type == restic.NodeTypeDir {
			subtree , merge_err := Merge( ctx , repo , below , summary )
			if merge_err != nil {
				err = merge_err
				return
			}
			own.Subtree = &subtree
		} else {
			summary.FilesUnmodified++
			summary.TotalFilesProcessed++
			summary.TotalBytesProcessed += own.Size
		}
		nodes = append( nodes , &own )
	}
	content , err := Listing( nodes )
	if err != nil { return }
	id , _ , _ , err = repo.SaveBlob( ctx , restic.TreeBlob , content , restic.ID{} , false )
	if err != nil { return }
	if slices.Contains( trees , id ) || len( trees ) == 0 { summary.DirsUnmodified++ } else { summary.DirsChanged++ }
	return
}

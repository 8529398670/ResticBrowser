package restic

// Checking a map: that every file is what its name says, and that with the
// password every folder reads and every chunk has a place.

import (
	context "context"
	fmt "fmt"
	io "io"
	os "os"
	filepath "path/filepath"
	strings "strings"

	names "resticbrowser/server/names"
	repo "resticbrowser/server/repo"
	restic "resticbrowser/third_party/restic/restic"
)

// Walked is what a check with the password read.
type Walked struct {
	Snapshots int
	Folders   int
	Files     int
	Chunks    int
}

// CheckMapFiles checks every file of a map against its name. It answers how
// many there are.
func CheckMapFiles( map_folder string ) ( facts Facts , err error ) {
	paths , err := mapContents( map_folder )
	if err != nil {
		err = fmt.Errorf( "this is not a map: %w" , err )
		return
	}
	for _ , path := range paths {
		whole := filepath.Join( map_folder , filepath.FromSlash( path ) )
		if info , stat_err := os.Stat( whole ); stat_err == nil && info.IsDir() { continue }
		file , open_err := os.Open( whole )
		if open_err != nil { return Facts{} , open_err }
		size , hash , pass_err := mapPass( file , filepath.FromSlash( path ) , io.Discard )
		file.Close()
		if pass_err != nil { return Facts{} , pass_err }
		if path != "config" && path[ strings.LastIndex( path , "/" ) + 1: ] != hash {
			err = fmt.Errorf( "%s is damaged: its contents do not match its name" , filepath.FromSlash( path ) )
			return Facts{} , err
		}
		facts.Files++
		facts.Bytes += size
		if strings.HasPrefix( path , "snapshots/" ) { facts.Snapshots++ }
	}
	return
}

// CheckMapContents reads every folder of every snapshot, and looks up every
// chunk of every file in the index.
func CheckMapContents( map_folder string , password repo.Password ) ( done Walked , err error ) {
	opened , err := repo.Open( repo.InFolder( map_folder ) , password )
	if err != nil { return }
	defer opened.Close()
	snapshots , err := opened.Snapshots()
	if err != nil { return }
	listings , err := opened.Listings( false )
	if err != nil { return }
	known := map[restic.ID]bool{}
	err = opened.Repo.ListBlobs( context.Background() , func( blob restic.PackedBlob ) {
		if blob.Type == restic.DataBlob { known[ blob.ID ] = true }
	})
	if err != nil { return }
	done.Snapshots = len( snapshots )
	waiting := make( []restic.ID , 0 , len( snapshots ) )
	for _ , snapshot := range snapshots { waiting = append( waiting , snapshot.Tree ) }
	seen := map[restic.ID]bool{}
	for len( waiting ) > 0 {
		id := waiting[ len( waiting ) - 1 ]
		waiting = waiting[ :len( waiting ) - 1 ]
		if seen[ id ] { continue }
		seen[ id ] = true
		done.Folders++
		listed , read_err := listings.Read( id )
		if read_err != nil {
			err = fmt.Errorf( "a folder does not read: %w" , read_err )
			return
		}
		for _ , entry := range listed {
			node := entry.Node
			if node.Subtree != nil { waiting = append( waiting , *node.Subtree ) }
			if node.Type == restic.NodeTypeFile { done.Files++ }
			for _ , chunk := range node.Content {
				if known[ chunk ] == false {
					err = fmt.Errorf( "the index does not say where a chunk of %q is" , names.ToText( node.Name ) )
					return
				}
				done.Chunks++
			}
		}
	}
	return
}

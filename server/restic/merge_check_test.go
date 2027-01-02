package restic

import (
	context "context"
	json "encoding/json"
	filepath "path/filepath"
	strings "strings"
	testing "testing"

	archive "resticbrowser/server/archive"
	restic "resticbrowser/third_party/restic/restic"
)

// The blended snapshots of this app's older versions list some files twice.
// Such a folder is the same as its copy, and is not when one of them is gone
// or differs.
func TestMergeCheckTakesANameThatIsThereTwice( t *testing.T ) {
	place := mergePlace( t )
	clonedRepo( t , "alpha" , place.slot( "1/Alpha" ) )
	library := place.library( t )
	own := mergeAdded( t , library , "1/Alpha" , "Alpha" )
	opened , err := unlockTarget( newTarget( own.Folder() , filepath.Join( place.folder , "aside" ) , func( uint64 ) {} ) , own.Password() , "" )
	must( t , err )
	defer opened.Close()
	must( t , opened.LoadIndex( context.Background() , nil ) )
	node := func( name string , size uint64 ) ( one *restic.Node ) {
		one = &restic.Node{ Name: name , Type: restic.NodeTypeFile , Size: size , Content: restic.IDs{} }
		return
	}
	folder := func( nodes ...*restic.Node ) ( id restic.ID ) {
		t.Helper()
		raw , err := json.Marshal( map[ string ]any{ "nodes": nodes } )
		must( t , err )
		must( t , archive.Write( context.Background() , opened , func( ctx context.Context ) ( err error ) {
			id , _ , _ , err = opened.SaveBlob( ctx , restic.TreeBlob , append( raw , '\n' ) , restic.ID{} , false )
			return
		}) )
		return
	}
	check := &mergeCheck{ old: opened , now: opened , live: &MergeLive{} }
	old := folder( node( "new\nline.txt" , 8 ) , node( "new.txt" , 4 ) , node( "new\nline.txt" , 8 ) , node( "new.txt" , 4 ) )
	must( t , check.folder( "/" , old , old ) )
	for _ , wrong := range []struct{ now restic.ID ; says string }{
		{ folder( node( "new\nline.txt" , 8 ) , node( "new.txt" , 4 ) , node( "new\nline.txt" , 8 ) ) , "is not in the copy" },
		{ folder( node( "new\nline.txt" , 8 ) , node( "new.txt" , 4 ) , node( "new\nline.txt" , 8 ) , node( "new.txt" , 5 ) ) , "has other dates, size or rights" },
		{ folder( node( "new\nline.txt" , 8 ) , node( "new.txt" , 4 ) , node( "new\nline.txt" , 8 ) , node( "new.txt" , 4 ) , node( "new.txt" , 4 ) ) , "is only in the copy" },
	} {
		err := check.folder( "/" , old , wrong.now )
		if err == nil || strings.Contains( err.Error() , wrong.says ) == false { t.Errorf( "%v, not %q" , err , wrong.says ) }
	}
}

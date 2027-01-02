package restic

import (
	reflect "reflect"
	testing "testing"

	index "resticbrowser/server/index"
	models "resticbrowser/server/models"
)

// A place is a strip and the paths of a snapshot, as a plan has them.
type mergeSpotted struct {
	strip string
	paths []string
}

func mergeSnapshot( id string , paths ...string ) ( one index.Snapshot ) {
	one = index.Snapshot{ ID: id , Paths: paths , Ready: true }
	return
}

// mergePlaces plans with every path that does not end in .txt a folder.
func mergePlaces( layout models.MergeLayout , snapshots ...index.Snapshot ) ( places []mergeSpotted ) {
	is_folder := func( _ *index.Snapshot , path string ) ( folder bool , ok bool ) {
		return len( path ) < 4 || path[ len( path ) - 4: ] != ".txt" , true
	}
	places = []mergeSpotted{}
	for _ , one := range planMerge( layout , "V" , snapshots , is_folder ) { places = append( places , mergeSpotted{ strip: one.Strip , paths: one.Paths } ) }
	return
}

func mergeSpot( strip string , paths ...string ) ( place mergeSpotted ) {
	place = mergeSpotted{ strip: strip , paths: paths }
	return
}

func mergeWantPlaces( t *testing.T , got []mergeSpotted , wanted ...mergeSpotted ) {
	t.Helper()
	if reflect.DeepEqual( got , wanted ) == false { t.Errorf( "got %v, wanted %v" , got , wanted ) }
}

func TestMergeACleanVolumeHasNoOldPath( t *testing.T ) {
	t.Parallel()
	one := mergeSnapshot( "a" , "/F/Dropbox/School" )
	mergeWantPlaces( t , mergePlaces( models.LayoutClean , one ) , mergeSpot( "/F/Dropbox/School" , "/V" ) )
	mergeWantPlaces( t , mergePlaces( models.LayoutFull , one ) , mergeSpot( "/" , "/V/F/Dropbox/School" ) )
	mergeWantPlaces( t , mergePlaces( models.LayoutBlended , one ) , mergeSpot( "/" , "/F/Dropbox/School" ) )
}

func TestMergeOneFolderOnTwoDrivesIsOnePlace( t *testing.T ) {
	t.Parallel()
	two := []index.Snapshot{ mergeSnapshot( "a" , "/F/Dropbox/School" ) , mergeSnapshot( "b" , "/media/disk/school" ) }
	mergeWantPlaces( t , mergePlaces( models.LayoutClean , two... ) , mergeSpot( "/F/Dropbox/School" , "/V" ) , mergeSpot( "/media/disk/school" , "/V" ) )
}

func TestMergeDifferentFoldersStayApart( t *testing.T ) {
	t.Parallel()
	near := []index.Snapshot{ mergeSnapshot( "a" , "/src/documents" ) , mergeSnapshot( "b" , "/src/elsewhere" ) }
	mergeWantPlaces( t , mergePlaces( models.LayoutClean , near... ) , mergeSpot( "/src" , "/V/documents" ) , mergeSpot( "/src" , "/V/elsewhere" ) )
	far := []index.Snapshot{ mergeSnapshot( "a" , "/C/Users/x" ) , mergeSnapshot( "b" , "/D/Photos" , "/D/Photos/a.txt" ) }
	mergeWantPlaces( t , mergePlaces( models.LayoutClean , far... ) , mergeSpot( "/C/Users" , "/V/x" ) , mergeSpot( "/D" , "/V/Photos" , "/V/Photos/a.txt" ) )
	merged := []index.Snapshot{ mergeSnapshot( "a" , "/School" ) , mergeSnapshot( "b" , "/Notes" , "/School" ) }
	mergeWantPlaces( t , mergePlaces( models.LayoutClean , merged... ) , mergeSpot( "/" , "/V/School" ) , mergeSpot( "/" , "/V/Notes" , "/V/School" ) )
	file := mergeSnapshot( "a" , "/etc/hosts.txt" )
	mergeWantPlaces( t , mergePlaces( models.LayoutClean , file ) , mergeSpot( "/etc" , "/V/hosts.txt" ) )
}

func TestMergeARelativeBackupIsFoundByTheEndOfItsPath( t *testing.T ) {
	t.Parallel()
	only := func( wanted string ) pathKind {
		return func( _ *index.Snapshot , path string ) ( is_folder bool , ok bool ) { return true , path == wanted }
	}
	made := planMerge( models.LayoutClean , "V" , []index.Snapshot{ mergeSnapshot( "a" , "/home/me/notes" ) } , only( "/me/notes" ) )
	if made[ 0 ].Strip != "/me/notes" || made[ 0 ].Paths[ 0 ] != "/V" { t.Errorf( "%q %q" , made[ 0 ].Strip , made[ 0 ].Paths[ 0 ] ) }
	made = planMerge( models.LayoutClean , "V" , []index.Snapshot{ mergeSnapshot( "a" , "/home/me/notes" ) } , only( "/notes" ) )
	if made[ 0 ].Strip != "/notes" || made[ 0 ].Paths[ 0 ] != "/V" { t.Errorf( "%q %q" , made[ 0 ].Strip , made[ 0 ].Paths[ 0 ] ) }
	nothing := func( _ *index.Snapshot , _ string ) ( is_folder bool , ok bool ) { return }
	made = planMerge( models.LayoutClean , "V" , []index.Snapshot{ mergeSnapshot( "a" , "/home/me/." ) } , nothing )
	if made[ 0 ].Strip != "/" || made[ 0 ].Paths[ 0 ] != "/V" { t.Errorf( "%q %q" , made[ 0 ].Strip , made[ 0 ].Paths[ 0 ] ) }
}

func TestMergeVolumesArePlainAndApart( t *testing.T ) {
	t.Parallel()
	clean , err := Volume( " Dropbox / School/" )
	if err != nil || clean != "Dropbox/School" { t.Errorf( "%q, %v" , clean , err ) }
	for _ , bad := range []string{ "" , "/" , "a/../b" , "." , "a/b/c/d/e" , "a\nb" , "a:b" } {
		if _ , err := Volume( bad ); err == nil { t.Errorf( "%q was taken" , bad ) }
	}
	if VolumesOverlap( "School" , "school" ) == false || VolumesOverlap( "a/b" , "A" ) == false { t.Error( "these overlap" ) }
	if VolumesOverlap( "School" , "School2" ) { t.Error( "these do not overlap" ) }
}

func TestMergeTheCombinedSnapshotLeavesOutWhatIsCovered( t *testing.T ) {
	t.Parallel()
	one := func( id string , host string , time int64 , paths ...string ) ( copied models.MergeCopied ) {
		copied = models.MergeCopied{ ID: id , Host: host , Time: time , Paths: paths }
		return
	}
	part := models.MergePart{ Snapshots: []models.MergeCopied{
		one( "old" , "pc" , 1 , "/V/a" ) ,
		one( "other" , "mac" , 2 , "/V/a" ) ,
		one( "apart" , "pc" , 3 , "/V/b" ) ,
		one( "new" , "pc" , 4 , "/V/a" , "/V/c" ) ,
	}}
	ids := []string{}
	for _ , copied := range newestCopied( []models.MergePart{ part } ) { ids = append( ids , copied.ID ) }
	if reflect.DeepEqual( ids , []string{ "new" , "apart" , "other" } ) == false { t.Errorf( "got %v" , ids ) }
}

package restic

import (
	bytes "bytes"
	sha256 "crypto/sha256"
	hex "encoding/hex"
	json "encoding/json"
	fmt "fmt"
	fs "io/fs"
	os "os"
	exec "os/exec"
	filepath "path/filepath"
	reflect "reflect"
	runtime "runtime"
	slices "slices"
	sort "sort"
	strings "strings"
	testing "testing"
	time "time"

	db "resticbrowser/server/db"
	models "resticbrowser/server/models"
)

// Merges of the repos scripts/make_test_repos.sh makes. They need restic.

// mergePlace is an app with a slot 2 for the new repo.
func mergePlace( t *testing.T ) ( place *testPlace ) {
	t.Helper()
	needsRestic( t )
	place = newPlace( t )
	must( t , os.MkdirAll( place.slot( "2/x" ) , 0o700 ) )
	return
}

// mergeBegin adds the repos of slot 1 and starts a merge record for them.
func mergeBegin( t *testing.T , place *testPlace , library *Library , names []string , layout models.MergeLayout ) ( id string ) {
	t.Helper()
	parts := []models.MergePart{}
	for _ , name := range names {
		own := mergeAdded( t , library , "1/" + name , name )
		snapshots , err := PlanMergeOf( layout , name , own.Index )
		must( t , err )
		parts = append( parts , models.MergePart{ Repo: name , Volume: name , Snapshots: snapshots } )
	}
	_ , err := library.Create( &FreshRepo{ Name: "All" , Slot: 2 , Password: "test-only" } )
	must( t , err )
	merge := &models.Merge{ Target: "All" , Layout: layout , Check: true , Parts: parts }
	id = mergeStore( t , place , merge )
	return
}

// mergeStore adds a merge record.
func mergeStore( t *testing.T , place *testPlace , merge *models.Merge ) ( id string ) {
	t.Helper()
	must( t , place.store.Write( func( tx *db.Tx ) ( err error ) {
		added , err := models.AddMerge( tx , merge )
		if err == nil { id = added.ID }
		return
	}))
	return
}

func mergeGet( t *testing.T , place *testPlace , id string ) ( merge *models.Merge ) {
	t.Helper()
	must( t , place.store.Read( func( tx *db.Tx ) ( err error ) {
		merge , err = models.GetMerge( tx , id )
		return
	}))
	return
}

// mergeSave writes a merge record as it is.
func mergeSave( t *testing.T , place *testPlace , merge *models.Merge ) {
	t.Helper()
	must( t , place.store.Write( func( tx *db.Tx ) error { return models.SaveMerge( tx , merge ) } ))
}

// mergeAgain changes a merge that is not running, and has it go on.
func mergeAgain( t *testing.T , place *testPlace , id string , change func( merge *models.Merge ) ) {
	t.Helper()
	must( t , place.store.Write( func( tx *db.Tx ) ( err error ) {
		_ , err = models.GoOnMerge( tx , id , func( merge *models.Merge ) error {
			change( merge )
			return nil
		})
		return
	}))
}

// mergeRestic runs restic on a repo of the test. input is for its stdin.
func mergeRestic( t *testing.T , repo string , input []byte , arguments ...string ) ( out string ) {
	t.Helper()
	command := exec.Command( "restic" , append( []string{ "-q" , "--no-cache" , "-r" , repo } , arguments... )... )
	command.Env = append( os.Environ() , "RESTIC_PASSWORD=test-only" )
	if input != nil { command.Stdin = bytes.NewReader( input ) }
	var problem bytes.Buffer
	command.Stderr = &problem
	raw , err := command.Output()
	if err != nil { t.Fatalf( "restic %v: %v: %s" , arguments , err , problem.String() ) }
	out = string( raw )
	return
}

func mergeCountSnapshots( t *testing.T , repo string ) ( count int ) {
	t.Helper()
	found , err := os.ReadDir( filepath.Join( repo , "snapshots" ) )
	must( t , err )
	count = len( found )
	return
}

// mergeWalk calls see with every path inside a folder, not the folder itself.
func mergeWalk( t *testing.T , folder string , see func( path string , entry fs.DirEntry ) ) {
	t.Helper()
	must( t , filepath.WalkDir( folder , func( path string , entry fs.DirEntry , err error ) error {
		if err != nil { return err }
		if path != folder { see( path , entry ) }
		return nil
	}))
}

// mergeContents is all there is to know of what is in a folder.
func mergeContents( t *testing.T , folder string ) ( all map[ string ]string ) {
	t.Helper()
	all = map[ string ]string{}
	mergeWalk( t , folder , func( path string , entry fs.DirEntry ) {
		facts , err := os.Lstat( path )
		must( t , err )
		inside := ""
		switch {
		case facts.Mode() & fs.ModeSymlink != 0:
			target , err := os.Readlink( path )
			must( t , err )
			inside = target
		case facts.Mode().IsRegular():
			raw , err := os.ReadFile( path )
			must( t , err )
			sum := sha256.Sum256( raw )
			inside = hex.EncodeToString( sum[ : ] )
		}
		// restic does not set the date of a link everywhere.
		date := facts.ModTime().UnixNano()
		if facts.Mode() & fs.ModeSymlink != 0 { date = 0 }
		relative , err := filepath.Rel( folder , path )
		must( t , err )
		all[ relative ] = fmt.Sprintf( "%o %d %s" , uint32( facts.Mode() ) , date , inside )
	})
	if len( all ) == 0 { t.Fatalf( "%s is empty" , folder ) }
	return
}

// mergeRestored restores a snapshot, and says what is in one folder of it.
func mergeRestored( t *testing.T , place *testPlace , repo string , id string , below string ) ( all map[ string ]string ) {
	t.Helper()
	out , err := os.MkdirTemp( place.folder , "restored" )
	must( t , err )
	mergeRestic( t , repo , nil , "restore" , "--no-lock" , id , "--target" , out )
	all = mergeContents( t , filepath.Join( out , strings.TrimLeft( below , "/" ) ) )
	return
}

// mergeRestoredAnyway is mergeRestored for a repo with a damaged file: restic
// restores the rest and then says it failed.
func mergeRestoredAnyway( t *testing.T , place *testPlace , repo string , id string , below string ) ( all map[ string ]string ) {
	t.Helper()
	out , err := os.MkdirTemp( place.folder , "restored" )
	must( t , err )
	command := exec.Command( "restic" , "-q" , "--no-cache" , "-r" , repo , "restore" , "--no-lock" , id , "--target" , out )
	command.Env = append( os.Environ() , "RESTIC_PASSWORD=test-only" )
	_ = command.Run()
	all = mergeContents( t , filepath.Join( out , strings.TrimLeft( below , "/" ) ) )
	return
}

func mergeAssertSame( t *testing.T , now map[ string ]string , old map[ string ]string ) {
	t.Helper()
	paths := map[ string ]bool{}
	for path := range now { paths[ path ] = true }
	for path := range old { paths[ path ] = true }
	others := []string{}
	for path := range paths {
		a , in_now := now[ path ]
		b , in_old := old[ path ]
		if in_now != in_old || a != b { others = append( others , path ) }
	}
	if len( others ) == 0 { return }
	sort.Strings( others )
	shown := []string{}
	for _ , path := range others[ :min( 5 , len( others ) ) ] { shown = append( shown , fmt.Sprintf( "%q: new %q, old %q" , path , now[ path ] , old[ path ] ) ) }
	t.Errorf( "%d differ: %s" , len( others ) , strings.Join( shown , "; " ) )
}

// mergeRunAWhile runs a merge, and stops it once it has read so much of one
// snapshot.
func mergeRunAWhile( t *testing.T , library *Library , id string , step uint64 , by_owner bool ) {
	t.Helper()
	mergeRunWatching( t , library , id , step , func( live *MergeLive ) {
		if by_owner {
			must( t , library.StopMerge( id ) )
		} else {
			library.Merges.Stop()
		}
	})
}

// mergeRunWatching runs a merge, and calls react while it copies and has read
// a good part of a snapshot.
func mergeRunWatching( t *testing.T , library *Library , id string , step uint64 , react func( live *MergeLive ) ) {
	t.Helper()
	ended := make( chan error , 1 )
	go func() {
		_ , err := library.runMergeBy( step , quietly )
		ended <- err
	}()
	for {
		select {
		case err := <-ended:
			must( t , err )
			return
		default:
		}
		if live , ok := library.Merges.Live( id ); ok && live.Now().Phase == MergeCopying && live.JustRead() > 200_000 { react( live ) }
		time.Sleep( time.Millisecond )
	}
}

func TestMergeReposAreMergedWholeAndLeftAsTheyWere( t *testing.T ) {
	t.Parallel()
	place := mergePlace( t )
	clonedRepo( t , "alpha" , place.slot( "1/Alpha" ) )
	clonedRepo( t , "beta" , place.slot( "1/Beta" ) )
	before := mergeContents( t , place.slot( "1" ) )
	library := place.library( t )
	id := mergeBegin( t , place , library , []string{ "Alpha" , "Beta" } , models.LayoutClean )
	if library.Remove( "Alpha" ) == nil || library.SetAcceptsBackups( "All" , true ) == nil { t.Error( "a repo of a merge was changed" ) }
	_ , err := library.runMergeBy( 1_000_000 , quietly )
	must( t , err )
	merge := mergeGet( t , place , id )
	if merge.State != models.StateDone || merge.Problem != "" { t.Fatalf( "%v %q" , merge.State , merge.Problem ) }
	mergeAssertSame( t , mergeContents( t , place.slot( "1" ) ) , before )
	if _ , err := os.Stat( library.mergeFolder( id ) ); err == nil { t.Error( "its folder is still there" ) }

	all := place.slot( "2/All" )
	mergeRestic( t , all , nil , "check" , "--read-data" )
	made := 0
	for _ , part := range merge.Parts { made += len( part.Snapshots ) }
	if count := mergeCountSnapshots( t , all ); count != made + 1 { t.Errorf( "%d snapshots, not %d" , count , made + 1 ) }
	var latest []map[ string ]any
	must( t , json.Unmarshal( []byte( mergeRestic( t , all , nil , "snapshots" , "--json" , "latest" ) ) , &latest ) )
	if len( latest ) == 0 { t.Error( "no latest snapshot" ) }
	for _ , part := range merge.Parts {
		old := place.slot( "1/" + part.Repo )
		for _ , one := range []models.MergeCopied{ part.Snapshots[ 0 ] , part.Snapshots[ len( part.Snapshots ) - 1 ] } {
			if one.Checked == false || one.Counted == false || len( one.Damaged ) != 0 { t.Errorf( "%+v" , one ) }
			if strings.HasPrefix( one.Put , "/" + part.Volume ) == false { t.Errorf( "%q is not in /%s" , one.Put , part.Volume ) }
			mergeAssertSame( t , mergeRestored( t , place , all , one.Made , one.Put ) , mergeRestored( t , place , old , one.ID , one.Strip ) )
		}
		last := newestCopied( []models.MergePart{ part } )[ 0 ]
		combined := mergeRestored( t , place , all , merge.Combined , last.Put )
		for path , known := range mergeRestored( t , place , old , last.ID , last.Strip ) {
			if strings.HasSuffix( known , " " ) { continue }
			if combined[ path ] != known { t.Errorf( "%s: %q, not %q" , path , combined[ path ] , known ) }
		}
	}
	// What is in both repos is there once.
	if large := merge.Parts[ 1 ].Snapshots[ 0 ].Added; large >= 1_000_000 { t.Errorf( "%d bytes were added again" , large ) }

	// As if this program had ended before it could note what it had made.
	mergeAgain( t , place , id , func( merge *models.Merge ) {
		merge.Combined = ""
		last := &merge.Parts[ 1 ].Snapshots[ len( merge.Parts[ 1 ].Snapshots ) - 1 ]
		last.Made , last.Checked = "" , false
	})
	_ , err = library.RunMerge( quietly )
	must( t , err )
	if state := mergeGet( t , place , id ).State; state != models.StateDone { t.Errorf( "%v" , state ) }
	if count := mergeCountSnapshots( t , all ); count != made + 1 { t.Errorf( "%d snapshots after going on, not %d" , count , made + 1 ) }
	if combined := mergeGet( t , place , id ).Combined; combined != merge.Combined { t.Errorf( "combined %s, not %s" , combined , merge.Combined ) }
	must( t , library.Remove( "Alpha" ) )
}

func TestMergeAStoppedMergeGoesOnToTheSameEnd( t *testing.T ) {
	t.Parallel()
	place := mergePlace( t )
	clonedRepo( t , "alpha" , place.slot( "1/Alpha" ) )
	library := place.library( t )
	id := mergeBegin( t , place , library , []string{ "Alpha" } , models.LayoutFull )
	mergeRunAWhile( t , library , id , 1_000_000 , true )
	merge := mergeGet( t , place , id )
	if merge.State != models.StateStopped { t.Fatalf( "%v, not stopped" , merge.State ) }
	made := 0
	for _ , one := range merge.Parts[ 0 ].Snapshots {
		if one.Made != "" { made++ }
	}
	if count := mergeCountSnapshots( t , place.slot( "2/All" ) ); count != made { t.Errorf( "%d snapshots for %d made" , count , made ) }
	// Stopped ones do not go on by themselves.
	_ , err := library.RunMerge( quietly )
	must( t , err )
	if state := mergeGet( t , place , id ).State; state != models.StateStopped { t.Errorf( "%v, not stopped" , state ) }

	// The end of this program is no stop.
	mergeAgain( t , place , id , func( _ *models.Merge ) {} )
	mergeRunAWhile( t , library , id , 500_000 , false )
	if state := mergeGet( t , place , id ).State; state != models.StateRunning { t.Errorf( "%v, not running" , state ) }
	library.Close()
	library = place.library( t )
	_ , err = library.RunMerge( quietly )
	must( t , err )
	merge = mergeGet( t , place , id )
	if merge.State != models.StateDone || merge.Problem != "" { t.Fatalf( "%v %q" , merge.State , merge.Problem ) }
	one := merge.Parts[ 0 ].Snapshots[ len( merge.Parts[ 0 ].Snapshots ) - 1 ]
	if one.Strip != "/" || one.Put != "/Alpha" { t.Errorf( "%q %q" , one.Strip , one.Put ) }
	old := mergeRestored( t , place , place.slot( "1/Alpha" ) , one.ID , "/" )
	mergeAssertSame( t , mergeRestored( t , place , place.slot( "2/All" ) , one.Made , "/Alpha" ) , old )
}

// mergeBiggestPack is the largest file of the data folder of a repo.
func mergeBiggestPack( t *testing.T , repo string ) ( pack string , size int64 ) {
	t.Helper()
	mergeWalk( t , filepath.Join( repo , "data" ) , func( path string , entry fs.DirEntry ) {
		if entry.Type().IsRegular() == false { return }
		facts , err := entry.Info()
		must( t , err )
		if facts.Size() > size || ( facts.Size() == size && path > pack ) { pack , size = path , facts.Size() }
	})
	if pack == "" { t.Fatal( "no pack" ) }
	return
}

// mergeDamage changes a byte in the middle of a pack.
func mergeDamage( t *testing.T , pack string , size int64 ) {
	t.Helper()
	raw , err := os.ReadFile( pack )
	must( t , err )
	raw[ size / 2 ] ^= 0xff
	must( t , os.Chmod( pack , 0o600 ) )
	must( t , os.WriteFile( pack , raw , 0o600 ) )
}

func TestMergeADamagedFileStopsTheMergeUntilItIsLeftOut( t *testing.T ) {
	t.Parallel()
	place := mergePlace( t )
	clonedRepo( t , "alpha" , place.slot( "1/Alpha" ) )
	pack , size := mergeBiggestPack( t , place.slot( "1/Alpha" ) )
	library := place.library( t )
	id := mergeBegin( t , place , library , []string{ "Alpha" } , models.LayoutClean )
	mergeDamage( t , pack , size )

	if _ , err := library.RunMerge( quietly ); err == nil { t.Error( "a damaged file did not fail the merge" ) }
	merge := mergeGet( t , place , id )
	if merge.State != models.StateFailed { t.Fatalf( "%v, not failed" , merge.State ) }
	damaged := merge.Parts[ 0 ].Snapshots[ 0 ].Damaged
	if len( damaged ) != 1 { t.Fatalf( "%+v" , damaged ) }
	if strings.HasPrefix( damaged[ 0 ].Path , "/Alpha/" ) == false || strings.HasSuffix( damaged[ 0 ].Path , "large.bin" ) == false { t.Errorf( "%+v" , damaged ) }
	if strings.Contains( merge.Problem , "Alpha" ) == false { t.Errorf( "%q" , merge.Problem ) }
	if count := mergeCountSnapshots( t , place.slot( "2/All" ) ); count != 0 { t.Errorf( "%d snapshots in the new repo" , count ) }

	// It is damaged still.
	mergeAgain( t , place , id , func( _ *models.Merge ) {} )
	_ , _ = library.RunMerge( quietly )
	if again := mergeGet( t , place , id ).Parts[ 0 ].Snapshots[ 0 ].Damaged; reflect.DeepEqual( again , damaged ) == false { t.Errorf( "%+v, not %+v" , again , damaged ) }
	// The file is in other snapshots too, by other names in some.
	for range 10 {
		mergeAgain( t , place , id , func( merge *models.Merge ) { merge.LeaveOutDamaged() } )
		_ , _ = library.RunMerge( quietly )
		if mergeGet( t , place , id ).State == models.StateDone { break }
	}
	merge = mergeGet( t , place , id )
	if merge.State != models.StateDone || merge.Problem != "" { t.Fatalf( "%v %q" , merge.State , merge.Problem ) }
	one := merge.Parts[ 0 ].Snapshots[ 0 ]
	if reflect.DeepEqual( one.LeftOut , damaged ) == false { t.Errorf( "left out %+v, not %+v" , one.LeftOut , damaged ) }
	listing := mergeRestic( t , place.slot( "2/All" ) , nil , "ls" , one.Made )
	if strings.Contains( listing , "large.bin" ) || strings.Contains( listing , "report.txt" ) == false { t.Errorf( "the listing has the wrong files" ) }
}

func TestMergeAMergeWaitsForItsDrive( t *testing.T ) {
	t.Parallel()
	place := mergePlace( t )
	clonedRepo( t , "beta" , place.slot( "1/Beta" ) )
	library := place.library( t )
	id := mergeBegin( t , place , library , []string{ "Beta" } , models.LayoutBlended )
	unplugged := filepath.Join( place.folder , "unplugged" )
	must( t , os.Rename( place.slot( "1" ) , unplugged ) )
	_ , err := library.RunMerge( quietly )
	must( t , err )
	merge := mergeGet( t , place , id )
	if merge.State != models.StateWaiting { t.Fatalf( "%v, not waiting" , merge.State ) }
	if strings.Contains( merge.Problem , "Beta" ) == false { t.Errorf( "%q" , merge.Problem ) }
	must( t , library.StopMerge( id ) )
	if state := mergeGet( t , place , id ).State; state != models.StateStopped { t.Errorf( "%v, not stopped" , state ) }
	if library.StopMerge( id ) == nil { t.Error( "a stopped merge was stopped" ) }
	mergeAgain( t , place , id , func( _ *models.Merge ) {} )
	must( t , os.Rename( unplugged , place.slot( "1" ) ) )
	library.Drives()
	_ , err = library.RunMerge( quietly )
	must( t , err )
	merge = mergeGet( t , place , id )
	if merge.State != models.StateDone || merge.Problem != "" { t.Fatalf( "%v %q" , merge.State , merge.Problem ) }
	one := merge.Parts[ 0 ].Snapshots[ 0 ]
	if one.Strip != "/" || one.Put != "/" { t.Errorf( "%q %q" , one.Strip , one.Put ) }
	old := mergeRestored( t , place , place.slot( "1/Beta" ) , one.ID , "/" )
	mergeAssertSame( t , mergeRestored( t , place , place.slot( "2/All" ) , one.Made , "/" ) , old )
}

func TestMergeAFileThatOnlyChangedInsideIsReadAgain( t *testing.T ) {
	t.Parallel()
	place := mergePlace( t )
	quiet := place.slot( "1/Quiet" )
	mergeRestic( t , quiet , nil , "init" )
	for _ , text := range []string{ "one" , "two" } {
		mergeRestic( t , quiet , []byte( text ) , "backup" , "--stdin" , "--stdin-filename" , "/same.txt" , "--time" , "2025-01-01 10:00:00" )
	}
	library := place.library( t )
	id := mergeBegin( t , place , library , []string{ "Quiet" } , models.LayoutClean )
	_ , err := library.RunMerge( quietly )
	must( t , err )
	merge := mergeGet( t , place , id )
	if merge.State != models.StateDone || merge.Problem != "" { t.Fatalf( "%v %q" , merge.State , merge.Problem ) }
	snapshots := merge.Parts[ 0 ].Snapshots
	if slices.ContainsFunc( snapshots , func( one models.MergeCopied ) bool { return one.Alone } ) == false { t.Error( "restic gave the two different dates" ) }
	texts := map[ string ]bool{}
	for _ , one := range snapshots { texts[ mergeRestic( t , place.slot( "2/All" ) , nil , "dump" , one.Made , one.Paths[ 0 ] ) ] = true }
	found := []string{}
	for text := range texts { found = append( found , text ) }
	sort.Strings( found )
	if reflect.DeepEqual( found , []string{ "one" , "two" } ) == false { t.Errorf( "%q" , found ) }
}

// mergeAdded adds a repo of a slot and reads it.
func mergeAdded( t *testing.T , library *Library , path string , name string ) ( own *Repo ) {
	t.Helper()
	own , err := library.Add( newTestRepo( name , path , "test-only" ) )
	must( t , err )
	_ , err = library.Refresh( own , quietly )
	must( t , err )
	return
}

// mergeBeginCopy starts a copy of these snapshots of a repo into Beta, or of
// all.
func mergeBeginCopy( t *testing.T , place *testPlace , from *Repo , picked []string ) ( id string ) {
	t.Helper()
	id = mergeCopyInto( t , place , from , "Beta" , picked )
	return
}

func mergeCopyInto( t *testing.T , place *testPlace , from *Repo , target string , picked []string ) ( id string ) {
	t.Helper()
	snapshots , known , err := PlanCopy( from.Index , picked )
	must( t , err )
	part := models.MergePart{ Repo: from.Entry.Name , Snapshots: snapshots }
	id = mergeStore( t , place , &models.Merge{ Kind: models.KindCopy , Target: target , Check: true , Parts: []models.MergePart{ part } , Known: known } )
	return
}

// mergeSnapshotsOf is what restic says of the snapshots of a repo, or of one.
func mergeSnapshotsOf( t *testing.T , repo string , id string ) ( all []map[ string ]any ) {
	t.Helper()
	arguments := []string{ "snapshots" , "--no-lock" , "--json" }
	if id != "" { arguments = append( arguments , id ) }
	must( t , json.Unmarshal( []byte( mergeRestic( t , repo , nil , arguments... ) ) , &all ) )
	return
}

// mergeFacts is what is the same in a snapshot and its copy.
func mergeFacts( t *testing.T , repo string , id string ) ( facts map[ string ]any ) {
	t.Helper()
	all := mergeSnapshotsOf( t , repo , id )
	if len( all ) == 0 { t.Fatalf( "%s has no snapshot %s" , repo , id ) }
	facts = all[ 0 ]
	for _ , field := range []string{ "id" , "short_id" , "tree" , "parent" , "original" , "summary" , "program_version" , "parents" } { delete( facts , field ) }
	return
}

func TestMergeARepoIsCopiedIntoOneThatHasItsOwn( t *testing.T ) {
	t.Parallel()
	place := mergePlace( t )
	alpha , beta := place.slot( "1/Alpha" ) , place.slot( "2/Beta" )
	clonedRepo( t , "alpha" , alpha )
	clonedRepo( t , "beta" , beta )
	old , own := mergeContents( t , alpha ) , mergeContents( t , beta )
	had := mergeCountSnapshots( t , beta )
	library := place.library( t )
	from := mergeAdded( t , library , "1/Alpha" , "Alpha" )
	mergeAdded( t , library , "2/Beta" , "Beta" )

	// Only what was picked arrives.
	all , _ , err := PlanCopy( from.Index , nil )
	must( t , err )
	picked := []string{ all[ 1 ].ID , all[ 3 ].ID }
	id := mergeBeginCopy( t , place , from , picked )
	if library.Remove( "Alpha" ) == nil || library.Remove( "Beta" ) == nil { t.Error( "a repo of a copy was removed" ) }
	_ , err = library.runMergeBy( 1_000_000 , quietly )
	must( t , err )
	copied := mergeGet( t , place , id )
	if copied.State != models.StateDone || copied.Problem != "" || copied.Combined != "" { t.Fatalf( "%v %q %q" , copied.State , copied.Problem , copied.Combined ) }
	if count := mergeCountSnapshots( t , beta ); count != had + 2 { t.Errorf( "%d snapshots, not %d" , count , had + 2 ) }
	if len( copied.Known ) != len( all ) { t.Errorf( "%d known, not %d" , len( copied.Known ) , len( all ) ) }

	// The rest comes later, and what is there is not made again.
	id = mergeBeginCopy( t , place , from , nil )
	_ , err = library.RunMerge( quietly )
	must( t , err )
	whole := mergeGet( t , place , id )
	if whole.State != models.StateDone || whole.Problem != "" { t.Fatalf( "%v %q" , whole.State , whole.Problem ) }
	if count := mergeCountSnapshots( t , beta ); count != had + len( all ) { t.Errorf( "%d snapshots, not %d" , count , had + len( all ) ) }
	if whole.Parts[ 0 ].Snapshots[ 1 ].Made != copied.Parts[ 0 ].Snapshots[ 0 ].Made { t.Error( "a snapshot was made again" ) }
	for _ , one := range whole.Parts[ 0 ].Snapshots {
		if one.Checked == false { t.Errorf( "%s was not checked" , one.ID ) }
		if reflect.DeepEqual( mergeFacts( t , beta , one.Made ) , mergeFacts( t , alpha , one.ID ) ) == false { t.Errorf( "%s has other facts" , one.ID ) }
		mergeAssertSame( t , mergeRestored( t , place , beta , one.Made , "/" ) , mergeRestored( t , place , alpha , one.ID , "/" ) )
	}
	mergeRestic( t , beta , nil , "check" , "--read-data" )
	mergeAssertSame( t , mergeContents( t , alpha ) , old )
	now := mergeContents( t , beta )
	// The date of a folder changes with what is added to it.
	for path , known := range own {
		if facts , err := os.Stat( filepath.Join( beta , path ) ); err == nil && facts.Mode().IsRegular() && now[ path ] != known { t.Errorf( "%s changed" , path ) }
		if _ , has := now[ path ]; has == false { t.Errorf( "%s is gone" , path ) }
	}

	// And back: they are Alpha's own.
	back , err := library.Get( "Beta" )
	must( t , err )
	_ , err = library.Refresh( back , quietly )
	must( t , err )
	made := []string{}
	for _ , one := range whole.Parts[ 0 ].Snapshots { made = append( made , one.Made ) }
	id = mergeCopyInto( t , place , back , "Alpha" , made )
	_ , err = library.RunMerge( quietly )
	must( t , err )
	if back := mergeGet( t , place , id ); back.State != models.StateDone { t.Errorf( "%v: %s" , back.State , back.Problem ) }
	if count := mergeCountSnapshots( t , alpha ); count != len( all ) { t.Errorf( "Alpha has %d snapshots, not %d" , count , len( all ) ) }
}

func TestMergeACopyMakesAnewWhatIsThereButNotTheSame( t *testing.T ) {
	t.Parallel()
	place := mergePlace( t )
	alpha , beta := place.slot( "1/Alpha" ) , place.slot( "2/Beta" )
	clonedRepo( t , "alpha" , alpha )
	clonedRepo( t , "beta" , beta )
	library := place.library( t )
	from := mergeAdded( t , library , "1/Alpha" , "Alpha" )
	mergeAdded( t , library , "2/Beta" , "Beta" )
	plan , _ , err := PlanCopy( from.Index , nil )
	must( t , err )
	first := plan[ 0 ].ID
	mergeRestic( t , beta , nil , "copy" , "--from-repo" , alpha , "--from-password-command" , "echo test-only" , first )
	// One by restic itself is as good.
	had := mergeCountSnapshots( t , beta )
	mergeBeginCopy( t , place , from , []string{ first } )
	_ , err = library.RunMerge( quietly )
	must( t , err )
	if count := mergeCountSnapshots( t , beta ); count != had { t.Errorf( "%d snapshots, not %d" , count , had ) }
	// One that a file was left out of is not.
	for _ , one := range mergeSnapshotsOf( t , beta , "" ) {
		if one[ "original" ] == first { mergeRestic( t , beta , nil , "forget" , one[ "id" ].( string ) ) }
	}
	id := mergeBeginCopy( t , place , from , []string{ first } )
	copied := mergeGet( t , place , id )
	one := &copied.Parts[ 0 ].Snapshots[ 0 ]
	one.LeftOut = []models.Damaged{ { Path: one.Paths[ 0 ] + "/notes/report.txt" , Problem: "test" } }
	mergeSave( t , place , copied )
	_ , err = library.RunMerge( quietly )
	must( t , err )
	if count := mergeCountSnapshots( t , beta ); count != had { t.Errorf( "%d snapshots after one with a file left out, not %d" , count , had ) }
	id = mergeBeginCopy( t , place , from , []string{ first } )
	_ , err = library.RunMerge( quietly )
	must( t , err )
	done := mergeGet( t , place , id ).Parts[ 0 ].Snapshots[ 0 ]
	if done.Anew == false || done.Checked == false { t.Errorf( "anew %v, checked %v" , done.Anew , done.Checked ) }
	if count := mergeCountSnapshots( t , beta ); count != had + 1 { t.Errorf( "%d snapshots, not %d" , count , had + 1 ) }
	mergeAssertSame( t , mergeRestored( t , place , beta , done.Made , "/" ) , mergeRestored( t , place , alpha , first , "/" ) )
}

func TestMergeACopyThatWasCutOffGoesOnBesideAMergeAndTakesWhatIsNew( t *testing.T ) {
	t.Parallel()
	place := mergePlace( t )
	alpha , all := place.slot( "1/Alpha" ) , place.slot( "2/All" )
	clonedRepo( t , "alpha" , alpha )
	library := place.library( t )
	// The same snapshots, in other folders.
	merged := mergeBegin( t , place , library , []string{ "Alpha" } , models.LayoutFull )
	_ , err := library.RunMerge( quietly )
	must( t , err )
	made := mergeGet( t , place , merged )
	if made.State != models.StateDone || made.Problem != "" { t.Fatalf( "%v %q" , made.State , made.Problem ) }
	had := mergeCountSnapshots( t , all )

	from , err := library.Get( "Alpha" )
	must( t , err )
	id := mergeCopyInto( t , place , from , "All" , nil )
	mergeRunAWhile( t , library , id , 1_000_000 , true )
	if state := mergeGet( t , place , id ).State; state != models.StateStopped { t.Fatalf( "%v, not stopped" , state ) }
	mergeAgain( t , place , id , func( _ *models.Merge ) {} )
	mergeRunAWhile( t , library , id , 500_000 , false )
	if state := mergeGet( t , place , id ).State; state != models.StateRunning { t.Errorf( "%v, not running" , state ) }
	library.Close()
	library = place.library( t )
	_ , err = library.RunMerge( quietly )
	must( t , err )
	copied := mergeGet( t , place , id )
	if copied.State != models.StateDone || copied.Problem != "" { t.Fatalf( "%v %q" , copied.State , copied.Problem ) }
	count := len( copied.Parts[ 0 ].Snapshots )
	if now := mergeCountSnapshots( t , all ); now != had + count { t.Errorf( "%d snapshots, not %d" , now , had + count ) }
	for at , one := range copied.Parts[ 0 ].Snapshots {
		if one.Checked == false || one.Anew || one.Made == made.Parts[ 0 ].Snapshots[ at ].Made { t.Errorf( "%+v" , one ) }
		if reflect.DeepEqual( mergeFacts( t , all , one.Made ) , mergeFacts( t , alpha , one.ID ) ) == false { t.Errorf( "%s has other facts" , one.ID ) }
	}

	// One more is made, and only that one is copied.
	files := filepath.Join( place.folder , "files" )
	must( t , os.Mkdir( files , 0o700 ) )
	must( t , os.WriteFile( filepath.Join( files , "later.txt" ) , []byte( "later" ) , 0o600 ) )
	mergeRestic( t , alpha , nil , "backup" , files )
	from , err = library.Get( "Alpha" )
	must( t , err )
	_ , err = library.Refresh( from , quietly )
	must( t , err )
	from , err = library.Get( "Alpha" )
	must( t , err )
	plan , known , err := PlanCopy( from.Index , nil )
	must( t , err )
	plan = slices.DeleteFunc( plan , func( one models.MergeCopied ) bool { return slices.Contains( copied.Known , one.ID ) } )
	if len( plan ) != 1 { t.Fatalf( "%d new snapshots" , len( plan ) ) }
	mergeAgain( t , place , id , func( copy *models.Merge ) {
		copy.Parts[ 0 ].Snapshots = append( copy.Parts[ 0 ].Snapshots , plan... )
		copy.Known = slices.Clone( known )
	})
	_ , err = library.RunMerge( quietly )
	must( t , err )
	now := mergeGet( t , place , id )
	if now.State != models.StateDone || now.Problem != "" { t.Fatalf( "%v %q" , now.State , now.Problem ) }
	if total := mergeCountSnapshots( t , all ); total != had + count + 1 { t.Errorf( "%d snapshots, not %d" , total , had + count + 1 ) }
	last := now.Parts[ 0 ].Snapshots[ len( now.Parts[ 0 ].Snapshots ) - 1 ]
	mergeAssertSame( t , mergeRestored( t , place , all , last.Made , "/" ) , mergeRestored( t , place , alpha , last.ID , "/" ) )
	mergeRestic( t , all , nil , "check" , "--read-data" )
}

func TestMergeARecordFromBeforeCopiesIsAMerge( t *testing.T ) {
	t.Parallel()
	var old models.Merge
	must( t , json.Unmarshal( []byte( `{"id":"a","target":"All","parts":[{"repo":"Alpha","snapshots":[{"id":"b"}]}]}` ) , &old ) )
	if old.Kind != models.KindMerge || len( old.Known ) != 0 || old.Parts[ 0 ].Snapshots[ 0 ].Anew { t.Errorf( "%+v" , old ) }
}

func TestMergeAMovedFolderIsNeitherCopiedNorMergedAgain( t *testing.T ) {
	t.Parallel()
	place := mergePlace( t )
	alpha , all := place.slot( "1/Alpha" ) , place.slot( "2/All" )
	clonedRepo( t , "alpha" , alpha )
	library := place.library( t )
	merged := mergeBegin( t , place , library , []string{ "Alpha" } , models.LayoutFull )
	_ , err := library.RunMerge( quietly )
	must( t , err )
	// A copy of what was merged, to a third repo.
	_ , err = library.Create( &FreshRepo{ Name: "Third" , Slot: 2 , Password: "test-only" } )
	must( t , err )
	source , err := library.Get( "All" )
	must( t , err )
	_ , err = library.Refresh( source , quietly )
	must( t , err )
	source , err = library.Get( "All" )
	must( t , err )
	copied := mergeCopyInto( t , place , source , "Third" , nil )
	_ , err = library.RunMerge( quietly )
	must( t , err )
	if a , b := mergeGet( t , place , merged ).State , mergeGet( t , place , copied ).State; a != models.StateDone || b != models.StateDone { t.Fatalf( "%v, %v" , a , b ) }
	had := []int{ mergeCountSnapshots( t , all ) , mergeCountSnapshots( t , place.slot( "2/Third" ) ) }
	before := mergeGet( t , place , merged )

	_ , err = library.MoveFolder( "All" , "/Alpha" , "/School/Alpha" )
	must( t , err )
	_ , err = library.RunFolderMoves( quietly )
	must( t , err )
	after := mergeGet( t , place , merged )
	if after.Parts[ 0 ].Snapshots[ 0 ].Made == before.Parts[ 0 ].Snapshots[ 0 ].Made { t.Error( "the first snapshot was not replaced" ) }
	if count := mergeCountSnapshots( t , all ); count != had[ 0 ] { t.Errorf( "%d snapshots, not %d" , count , had[ 0 ] ) }
	for _ , one := range after.Parts[ 0 ].Snapshots {
		if facts , err := os.Stat( filepath.Join( all , "snapshots" , one.Made ) ); err != nil || facts.Mode().IsRegular() == false { t.Errorf( "%s is not in the new repo" , one.Made ) }
	}

	// The copy knows them all, and has nothing to send.
	_ , err = library.CopyNew( copied )
	wantStatus( t , 409 , err )
	// The merge goes on, and makes none of them again.
	mergeAgain( t , place , merged , func( merge *models.Merge ) { merge.Combined = "" } )
	_ , err = library.RunMerge( quietly )
	must( t , err )
	last := mergeGet( t , place , merged )
	if last.State != models.StateDone || last.Problem != "" { t.Fatalf( "%v %q" , last.State , last.Problem ) }
	madeOf := func( merge *models.Merge ) ( made []string ) {
		for _ , one := range merge.Parts[ 0 ].Snapshots { made = append( made , one.Made ) }
		return
	}
	if reflect.DeepEqual( madeOf( last ) , madeOf( after ) ) == false { t.Errorf( "%v, not %v" , madeOf( last ) , madeOf( after ) ) }
	if count := mergeCountSnapshots( t , all ); count > had[ 0 ] + 1 { t.Errorf( "%d snapshots, at most %d" , count , had[ 0 ] + 1 ) }
	if count := mergeCountSnapshots( t , place.slot( "2/Third" ) ); count != had[ 1 ] { t.Errorf( "%d snapshots in Third, not %d" , count , had[ 1 ] ) }
	mergeRestic( t , all , nil , "check" , "--read-data" )
}

// ---------------------------------------------------------------------------
// What Rust did not test

// mergeEveryMadeIsThere says the new repo has a snapshot for each made one, a
// combined one at most, and no other: no half snapshot.
func mergeEveryMadeIsThere( t *testing.T , repo string , merge *models.Merge ) {
	t.Helper()
	wanted := map[ string ]bool{}
	for _ , part := range merge.Parts {
		for _ , one := range part.Snapshots {
			if one.Made != "" { wanted[ one.Made ] = true }
		}
	}
	found , err := os.ReadDir( filepath.Join( repo , "snapshots" ) )
	must( t , err )
	for _ , entry := range found {
		if wanted[ entry.Name() ] { continue }
		// Only the snapshot that holds everything may be there besides, and only
		// when it is noted.
		if merge.Combined != entry.Name() { t.Errorf( "the new repo has a snapshot the merge does not know: %s" , entry.Name() ) }
	}
	for made := range wanted {
		if _ , err := os.Stat( filepath.Join( repo , "snapshots" , made ) ); err != nil { t.Errorf( "the snapshot %s is noted but not there" , made ) }
	}
}

func TestMergeADamagedPackLeavesNoHalfSnapshotAndTheRestIsTheSame( t *testing.T ) {
	t.Parallel()
	place := mergePlace( t )
	clonedRepo( t , "alpha" , place.slot( "1/Alpha" ) )
	pack , size := mergeBiggestPack( t , place.slot( "1/Alpha" ) )
	library := place.library( t )
	id := mergeBegin( t , place , library , []string{ "Alpha" } , models.LayoutFull )
	mergeDamage( t , pack , size )
	all := place.slot( "2/All" )

	_ , err := library.RunMerge( quietly )
	if err == nil { t.Error( "a damaged file did not fail the merge" ) }
	merge := mergeGet( t , place , id )
	if merge.State != models.StateFailed { t.Fatalf( "%v, not failed" , merge.State ) }
	mergeEveryMadeIsThere( t , all , merge )
	// What a merge keeps of a step is in this app's folder, not in the repo.
	for _ , one := range merge.Parts[ 0 ].Snapshots {
		if one.Held == "" { continue }
		if _ , err := os.Stat( filepath.Join( all , "snapshots" , one.Held ) ); err == nil { t.Errorf( "the step %s is in the new repo" , one.Held ) }
	}
	for range 10 {
		mergeAgain( t , place , id , func( merge *models.Merge ) { merge.LeaveOutDamaged() } )
		_ , _ = library.RunMerge( quietly )
		if mergeGet( t , place , id ).State == models.StateDone { break }
	}
	merge = mergeGet( t , place , id )
	if merge.State != models.StateDone || merge.Problem != "" { t.Fatalf( "%v %q" , merge.State , merge.Problem ) }
	mergeEveryMadeIsThere( t , all , merge )
	mergeRestic( t , all , nil , "check" , "--read-data" )
	// All that could be read is there, with what it was.
	for _ , one := range merge.Parts[ 0 ].Snapshots {
		now := mergeRestored( t , place , all , one.Made , one.Put )
		old := mergeRestoredAnyway( t , place , place.slot( "1/Alpha" ) , one.ID , one.Strip )
		for path , known := range old {
			if strings.HasSuffix( known , " " ) || strings.HasSuffix( path , "large.bin" ) { continue }
			if now[ path ] != known { t.Errorf( "%s: %q, not %q" , path , now[ path ] , known ) }
		}
		for path := range now {
			if strings.HasSuffix( path , "large.bin" ) && len( one.LeftOut ) > 0 { t.Errorf( "%s is there but was left out" , path ) }
		}
	}
}

func TestMergeADriveThatGoesAwayInTheMiddleOfACopyIsWaitedFor( t *testing.T ) {
	t.Parallel()
	place := mergePlace( t )
	clonedRepo( t , "alpha" , place.slot( "1/Alpha" ) )
	library := place.library( t )
	id := mergeBegin( t , place , library , []string{ "Alpha" } , models.LayoutFull )
	all := place.slot( "2/All" )
	unplugged := filepath.Join( place.folder , "unplugged" )
	gone := false
	mergeRunWatching( t , library , id , 1_000_000 , func( live *MergeLive ) {
		if gone { return }
		must( t , os.Rename( place.slot( "1" ) , unplugged ) )
		gone = true
	})
	if gone == false { t.Fatal( "the merge ended before it read much" ) }
	merge := mergeGet( t , place , id )
	if merge.State != models.StateWaiting || strings.Contains( merge.Problem , "Alpha" ) == false { t.Fatalf( "%v %q, not waiting for Alpha" , merge.State , merge.Problem ) }
	mergeEveryMadeIsThere( t , all , merge )

	// Nothing runs while it is away.
	_ , err := library.RunMerge( quietly )
	must( t , err )
	if state := mergeGet( t , place , id ).State; state != models.StateWaiting { t.Errorf( "%v, not waiting" , state ) }
	mergeEveryMadeIsThere( t , all , mergeGet( t , place , id ) )

	must( t , os.Rename( unplugged , place.slot( "1" ) ) )
	library.Drives()
	_ , err = library.RunMerge( quietly )
	must( t , err )
	merge = mergeGet( t , place , id )
	if merge.State != models.StateDone || merge.Problem != "" { t.Fatalf( "%v %q" , merge.State , merge.Problem ) }
	mergeEveryMadeIsThere( t , all , merge )
	mergeRestic( t , all , nil , "check" , "--read-data" )
	for _ , one := range merge.Parts[ 0 ].Snapshots {
		if one.Checked == false || len( one.Damaged ) != 0 { t.Errorf( "%+v" , one ) }
		mergeAssertSame( t , mergeRestored( t , place , all , one.Made , one.Put ) , mergeRestored( t , place , place.slot( "1/Alpha" ) , one.ID , one.Strip ) )
	}
}

func TestMergeAHashesFileThatIsNoDatabaseIsReplaced( t *testing.T ) {
	t.Parallel()
	noise := bytes.Repeat( []byte{ 0xa5 , 0x5a , 0x00 , 0xff } , 4096 )
	for _ , wanted := range []struct{ name string ; bytes []byte ; before bool }{
		{ "short text after a stop" , []byte( "this is no database" ) , false } ,
		{ "noise after a stop" , noise , false } ,
		{ "empty after a stop" , []byte{} , false } ,
		{ "noise before the first run" , noise , true } ,
	} {
		t.Run( wanted.name , func( t *testing.T ) {
			t.Parallel()
			place := mergePlace( t )
			clonedRepo( t , "alpha" , place.slot( "1/Alpha" ) )
			library := place.library( t )
			id := mergeBegin( t , place , library , []string{ "Alpha" } , models.LayoutFull )
			file := filepath.Join( library.mergeFolder( id ) , "hashes.db" )
			if wanted.before {
				must( t , os.MkdirAll( filepath.Dir( file ) , 0o700 ) )
				must( t , os.WriteFile( file , wanted.bytes , 0o600 ) )
			} else {
				mergeRunAWhile( t , library , id , 1_000_000 , true )
				if state := mergeGet( t , place , id ).State; state != models.StateStopped { t.Fatalf( "%v, not stopped" , state ) }
				if _ , err := os.Stat( file ); err != nil { t.Fatalf( "the merge has no file of hashes: %v" , err ) }
				must( t , os.WriteFile( file , wanted.bytes , 0o600 ) )
				mergeAgain( t , place , id , func( _ *models.Merge ) {} )
			}
			_ , err := library.RunMerge( quietly )
			must( t , err )
			merge := mergeGet( t , place , id )
			if merge.State != models.StateDone || merge.Problem != "" { t.Fatalf( "%v %q" , merge.State , merge.Problem ) }
			mergeEveryMadeIsThere( t , place.slot( "2/All" ) , merge )
			mergeRestic( t , place.slot( "2/All" ) , nil , "check" , "--read-data" )
			for _ , one := range merge.Parts[ 0 ].Snapshots {
				if one.Checked == false { t.Errorf( "%s was not checked" , one.ID ) }
				mergeAssertSame( t , mergeRestored( t , place , place.slot( "2/All" ) , one.Made , one.Put ) , mergeRestored( t , place , place.slot( "1/Alpha" ) , one.ID , one.Strip ) )
			}
		})
	}
}

func TestMergeAFileNameThatIsNotUTF8IsCopiedUnderTheSameBytes( t *testing.T ) {
	t.Parallel()
	place := mergePlace( t )
	if runtime.GOOS == "windows" { t.Skip( "names there are text" ) }
	files := filepath.Join( place.folder , "odd" )
	bad_file , bad_folder := "bad\xff\xfename.txt" , "folder\xc3(" 
	if err := os.MkdirAll( filepath.Join( files , bad_folder ) , 0o700 ); err != nil { t.Skipf( "the file system refuses such names: %v" , err ) }
	if err := os.WriteFile( filepath.Join( files , bad_file ) , []byte( "odd file" ) , 0o600 ); err != nil { t.Skipf( "the file system refuses such names: %v" , err ) }
	must( t , os.WriteFile( filepath.Join( files , bad_folder , "inside.txt" ) , []byte( "inside" ) , 0o600 ) )
	must( t , os.WriteFile( filepath.Join( files , "plain.txt" ) , []byte( "plain" ) , 0o600 ) )
	mergeRestic( t , place.slot( "1/Odd" ) , nil , "init" )
	mergeRestic( t , place.slot( "1/Odd" ) , nil , "backup" , "--host" , "testhost" , files )
	library := place.library( t )
	id := mergeBegin( t , place , library , []string{ "Odd" } , models.LayoutFull )
	_ , err := library.RunMerge( quietly )
	must( t , err )
	merge := mergeGet( t , place , id )
	if merge.State != models.StateDone || merge.Problem != "" { t.Fatalf( "%v %q" , merge.State , merge.Problem ) }
	all := place.slot( "2/All" )
	mergeRestic( t , all , nil , "check" , "--read-data" )
	one := merge.Parts[ 0 ].Snapshots[ 0 ]
	now := mergeRestored( t , place , all , one.Made , one.Put + files )
	old := mergeRestored( t , place , place.slot( "1/Odd" ) , one.ID , files )
	mergeAssertSame( t , now , old )
	for _ , name := range []string{ bad_file , filepath.Join( bad_folder , "inside.txt" ) } {
		if _ , has := now[ name ]; has == false { t.Errorf( "%q is not there under the same bytes" , name ) }
	}
	if strings.Contains( fmt.Sprint( mergeNames( now ) ) , "\ufffd" ) { t.Error( "a name was changed to replacement characters" ) }
}

func mergeNames( all map[ string ]string ) ( names []string ) {
	for name := range all { names = append( names , name ) }
	sort.Strings( names )
	return
}

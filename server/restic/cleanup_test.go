package restic

import (
	json "encoding/json"
	fmt "fmt"
	os "os"
	exec "os/exec"
	filepath "path/filepath"
	slices "slices"
	sort "sort"
	strings "strings"
	testing "testing"
	time "time"

	repo "resticbrowser/server/repo"
)

// Removes snapshots from repos that restic makes here, and puts them back. They
// need restic, and are skipped without it.

const cleanupFirst = "2025-05-11 15:26:03"

type cleanupPlace struct {
	t       *testing.T
	place   *testPlace
	library *Library
}

// resticOf runs restic on a repo and answers its stdout and why it failed.
func resticOf( folder string , arguments ...string ) ( out string , err error ) {
	command := exec.Command( "restic" , append( []string{ "-q" , "--no-cache" , "-r" , folder } , arguments... )... )
	command.Env = append( os.Environ() , "RESTIC_PASSWORD=test-only" )
	raw , err := command.Output()
	out = string( raw )
	if err != nil {
		if exit , is_exit := err.( *exec.ExitError ); is_exit { err = fmt.Errorf( "restic %v: %s" , arguments , exit.Stderr ) }
	}
	return
}

func newCleanupPlace( t *testing.T ) ( own *cleanupPlace ) {
	t.Helper()
	needsRestic( t )
	place := newPlace( t )
	own = &cleanupPlace{ t: t , place: place }
	if err := os.MkdirAll( place.slot( "1" ) , 0o755 ); err != nil { t.Fatal( err ) }
	own.restic( "init" )
	for name , text := range map[ string ]string{ "a/one.txt": "one" , "a/two.txt": "two" , "b/deep/three.txt": "three" , "empty.txt": "" } { own.write( name , text ) }
	own.library = place.library( t )
	return
}

func ( own *cleanupPlace ) repo() ( folder string ) { return own.place.slot( "1/Main" ) }

func ( own *cleanupPlace ) source() ( folder string ) { return filepath.Join( own.place.folder , "source" ) }

func ( own *cleanupPlace ) write( name string , text string ) {
	own.t.Helper()
	file := filepath.Join( own.source() , name )
	must( own.t , os.MkdirAll( filepath.Dir( file ) , 0o755 ) )
	must( own.t , os.WriteFile( file , []byte( text ) , 0o644 ) )
}

func ( own *cleanupPlace ) restic( arguments ...string ) ( out string ) {
	own.t.Helper()
	out , err := resticOf( own.repo() , arguments... )
	must( own.t , err )
	return
}

// backup backs the source up as it is, without leave_out, and answers the id.
func ( own *cleanupPlace ) backup( time string , leave_out ...string ) ( id string ) {
	own.t.Helper()
	arguments := []string{ "backup" , "--json" , "--host" , "win11" , "--tag" , "Notes" , "--time" , time }
	for _ , name := range leave_out { arguments = append( arguments , "--exclude=" + own.source() + "/" + name ) }
	arguments = append( arguments , own.source() )
	lines := strings.Split( strings.TrimSpace( own.restic( arguments... ) ) , "\n" )
	var summary struct{ SnapshotID string `json:"snapshot_id"` }
	must( own.t , json.Unmarshal( []byte( lines[ len( lines ) - 1 ] ) , &summary ) )
	id = summary.SnapshotID
	return
}

func ( own *cleanupPlace ) open() ( opened *Repo ) {
	own.t.Helper()
	opened , err := own.library.Add( &NewRepo{ Name: "Main" , Path: "1/Main" , Password: "test-only" , View: "merged" , MissingFiles: "grey" } )
	must( own.t , err )
	own.scan( opened )
	return
}

func ( own *cleanupPlace ) scan( opened *Repo ) {
	own.t.Helper()
	outcome , err := own.library.Refresh( opened , quietly )
	must( own.t , err )
	if outcome == nil { own.t.Fatal( "the scan did not run" ) }
}

func ( own *cleanupPlace ) ids() ( ids []string ) {
	own.t.Helper()
	there , err := cleanupThere( repo.InFolder( own.repo() ) )
	must( own.t , err )
	for id := range there { ids = append( ids , id ) }
	sort.Strings( ids )
	return
}

type leftoverFound struct {
	snapshot string
	keep     string
	missing  uint64
}

func ( own *cleanupPlace ) found( opened *Repo ) ( found []leftoverFound ) {
	own.t.Helper()
	all , err := own.library.Leftovers( opened )
	must( own.t , err )
	for _ , one := range all { found = append( found , leftoverFound{ one.Snapshot.ID , one.Keep.ID , one.Missing } ) }
	return
}

func ( own *cleanupPlace ) isSound() ( sound bool ) {
	_ , err := resticOf( own.repo() , "check" , "--read-data" )
	sound = err == nil
	return
}

func ( own *cleanupPlace ) files( folder string ) ( count int ) {
	own.t.Helper()
	all , err := os.ReadDir( folder )
	must( own.t , err )
	count = len( all )
	return
}

func ( own *cleanupPlace ) has( ids ...string ) ( same bool ) {
	have := own.ids()
	want := slices.Clone( ids )
	sort.Strings( want )
	same = slices.Equal( have , want )
	return
}

func TestARetryMakesTheFirstTryNeedlessAndItCanComeBack( t *testing.T ) {
	t.Parallel()
	place := newCleanupPlace( t )
	less := place.backup( cleanupFirst , "a/two.txt" , "b/deep/three.txt" )
	whole := place.backup( cleanupFirst )
	later := place.backup( "2025-06-01 10:00:00" )
	opened := place.open()
	if found := place.found( opened ); slices.Equal( found , []leftoverFound{ { less , whole , 2 } } ) == false { t.Fatalf( "found %v" , found ) }
	before := place.restic( "ls" , "--long" , less )

	// Not the other way round, and not for one that is not there.
	library := place.library
	_ , err := library.RemoveSnapshot( "Main" , whole , Because{ Keep: less } )
	wantStatus( t , 409 , err )
	_ , err = library.RemoveSnapshot( "Main" , less , Because{ Keep: less } )
	wantStatus( t , 409 , err )
	_ , err = library.RemoveSnapshot( "Main" , strings.Repeat( "0" , 64 ) , Because{ Keep: whole } )
	wantStatus( t , 404 , err )
	_ , err = library.RemoveSnapshot( "Main" , less[ :8 ] , Because{ Keep: whole } )
	wantStatus( t , 404 , err )
	if len( place.ids() ) != 3 { t.Fatalf( "%d snapshots" , len( place.ids() ) ) }

	one , err := library.RemoveSnapshot( "Main" , less , Because{ Keep: whole } )
	must( t , err )
	if place.has( whole , later ) == false { t.Errorf( "snapshots %v" , place.ids() ) }
	// The index does not know yet, and still nothing offers it again.
	if found := place.found( opened ); len( found ) != 0 { t.Errorf( "found %v" , found ) }
	removed , err := library.RemovedSnapshots()
	must( t , err )
	if len( removed ) != 1 { t.Errorf( "%d removed" , len( removed ) ) }
	if count := place.files( filepath.Join( place.repo() , "locks" ) ); count != 0 { t.Errorf( "%d locks" , count ) }
	if place.isSound() == false { t.Error( "the repo is not sound" ) }
	place.scan( opened )
	if found := place.found( opened ); len( found ) != 0 { t.Errorf( "found %v" , found ) }

	_ , _ , err = library.PutBack( one.ID )
	must( t , err )
	if len( place.ids() ) != 3 { t.Errorf( "%d snapshots" , len( place.ids() ) ) }
	if after := place.restic( "ls" , "--long" , less ); after != before { t.Errorf( "the listing of the snapshot is not what it was" ) }
	removed , err = library.RemovedSnapshots()
	must( t , err )
	if len( removed ) != 0 { t.Errorf( "%d removed" , len( removed ) ) }
	_ , _ , err = library.PutBack( one.ID )
	wantStatus( t , 404 , err )
	if place.isSound() == false { t.Error( "the repo is not sound" ) }
	place.scan( opened )
	if found := place.found( opened ); slices.Equal( found , []leftoverFound{ { less , whole , 2 } } ) == false { t.Errorf( "found %v" , found ) }
}

func TestOneOfEqualOnesStays( t *testing.T ) {
	t.Parallel()
	place := newCleanupPlace( t )
	ids := []string{}
	for range 3 { ids = append( ids , place.backup( cleanupFirst ) ) }
	less := place.backup( cleanupFirst , "a/one.txt" )
	opened := place.open()
	found := place.found( opened )
	if len( found ) != 3 { t.Fatalf( "found %v" , found ) }
	kept := map[ string ]bool{}
	for _ , one := range found { kept[ one.keep ] = true }
	if len( kept ) != 1 { t.Errorf( "%d kept" , len( kept ) ) }
	for _ , one := range found {
		if kept[ one.snapshot ] { t.Errorf( "%s is kept and a leftover" , one.snapshot ) }
		want := uint64( 0 )
		if one.snapshot == less { want = 1 }
		if one.missing != want { t.Errorf( "%s misses %d" , one.snapshot , one.missing ) }
	}
	for _ , one := range found {
		_ , err := place.library.RemoveSnapshot( "Main" , one.snapshot , Because{ Keep: one.keep } )
		must( t , err )
	}
	left := place.ids()
	if len( left ) != 1 { t.Errorf( "%d snapshots" , len( left ) ) }
	if slices.ContainsFunc( ids , func( id string ) bool { return slices.Contains( left , id ) } ) == false { t.Errorf( "none of the equal ones is left" ) }
}

func TestOneWithAnythingOfItsOwnIsNoLeftover( t *testing.T ) {
	t.Parallel()
	place := newCleanupPlace( t )
	place.write( "a/own.txt" , "only here" )
	more := place.backup( cleanupFirst , "a/two.txt" )
	must( t , os.Remove( filepath.Join( place.source() , "a/own.txt" ) ) )
	whole := place.backup( cleanupFirst )
	place.write( "a/one.txt" , "one, changed" )
	changed := place.backup( cleanupFirst )
	opened := place.open()
	if found := place.found( opened ); len( found ) != 0 { t.Errorf( "found %v" , found ) }
	library := place.library
	for _ , pair := range [][2]string{ { more , whole } , { whole , changed } , { changed , whole } } {
		_ , err := library.RemoveSnapshot( "Main" , pair[ 0 ] , Because{ Keep: pair[ 1 ] } )
		wantStatus( t , 409 , err )
	}

	only , err := library.OnlyIn( "Main" , more )
	must( t , err )
	if only.Files != 1 || only.Bytes != 9 { t.Errorf( "only %d files, %d bytes" , only.Files , only.Bytes ) }
	if slices.Equal( only.Some , []string{ filepath.Join( place.source() , "a/own.txt" ) } ) == false { t.Errorf( "some %v" , only.Some ) }
	_ , err = library.RemoveSnapshot( "Main" , more , Because{ Accepted: 0 } )
	wantStatus( t , 409 , err )
	if len( place.ids() ) != 3 { t.Errorf( "%d snapshots" , len( place.ids() ) ) }
	_ , err = library.RemoveSnapshot( "Main" , more , Because{ Accepted: 1 } )
	must( t , err )
	if len( place.ids() ) != 2 { t.Errorf( "%d snapshots" , len( place.ids() ) ) }
	// one.txt as it was is in this one only, now that the other is gone.
	only , err = library.OnlyIn( "Main" , whole )
	must( t , err )
	if only.Files != 1 { t.Errorf( "only %d files" , only.Files ) }
}

func TestWhatWasMovedIsNotOnlyThere( t *testing.T ) {
	t.Parallel()
	place := newCleanupPlace( t )
	first := place.backup( cleanupFirst )
	must( t , os.Rename( filepath.Join( place.source() , "a" ) , filepath.Join( place.source() , "moved" ) ) )
	place.backup( "2025-06-01 10:00:00" )
	place.open()
	only , err := place.library.OnlyIn( "Main" , first )
	must( t , err )
	if only.Files != 0 || only.Bytes != 0 || len( only.Some ) != 0 { t.Errorf( "only %v" , only ) }
}

func TestNothingGoesWhileTheRepoIsInUseOrReadOnly( t *testing.T ) {
	t.Parallel()
	place := newCleanupPlace( t )
	less := place.backup( cleanupFirst , "a/two.txt" )
	whole := place.backup( cleanupFirst )
	opened := place.open()
	// A backup that waits for its input holds a lock.
	busy := exec.Command( "restic" , "-q" , "--no-cache" , "-r" , place.repo() , "backup" , "--stdin" )
	busy.Env = append( os.Environ() , "RESTIC_PASSWORD=test-only" )
	input , err := busy.StdinPipe()
	must( t , err )
	must( t , busy.Start() )
	defer input.Close()
	locks := filepath.Join( place.repo() , "locks" )
	// restic writes it under another name first.
	for range 200 {
		if CleanupProblem( opened ) != "" { break }
		time.Sleep( 50 * time.Millisecond )
	}
	if problem := CleanupProblem( opened ); problem != "in_use" { t.Fatalf( "problem %q" , problem ) }
	_ , err = place.library.RemoveSnapshot( "Main" , less , Because{ Keep: whole } )
	wantStatus( t , 409 , err )
	// restic itself refuses too, should the lock come after the look.
	files := opened.Folder()
	if files == nil { t.Fatal( "the repo is not there" ) }
	wantStatus( t , 409 , place.library.Runner.Forget( files , opened.Password() , less ) )
	if count := place.files( locks ); count != 1 { t.Errorf( "%d locks" , count ) }
	if len( place.ids() ) != 2 { t.Errorf( "%d snapshots" , len( place.ids() ) ) }
	must( t , busy.Process.Kill() )
	_ = busy.Wait()
	place.restic( "unlock" , "--remove-all" )
	if problem := CleanupProblem( opened ); problem != "" { t.Errorf( "problem %q" , problem ) }

	if os.Geteuid() == 0 { return }
	snapshots := filepath.Join( place.repo() , "snapshots" )
	must( t , os.Chmod( snapshots , 0o500 ) )
	_ , err = place.library.RemoveSnapshot( "Main" , less , Because{ Keep: whole } )
	if err == nil { t.Error( "a snapshot was removed from a folder that is not writable" ) }
	must( t , os.Chmod( snapshots , 0o700 ) )
	if len( place.ids() ) != 2 { t.Errorf( "%d snapshots" , len( place.ids() ) ) }
	removed , err := place.library.RemovedSnapshots()
	must( t , err )
	if len( removed ) != 0 { t.Errorf( "%d removed" , len( removed ) ) }
}

func TestAfterAPruneItStaysGone( t *testing.T ) {
	t.Parallel()
	place := newCleanupPlace( t )
	place.write( "a/own.txt" , "only here" )
	more := place.backup( cleanupFirst )
	must( t , os.Remove( filepath.Join( place.source() , "a/own.txt" ) ) )
	place.backup( "2025-06-01 10:00:00" )
	place.open()
	one , err := place.library.RemoveSnapshot( "Main" , more , Because{ Accepted: 1 } )
	must( t , err )
	place.restic( "prune" )
	_ , _ , err = place.library.PutBack( one.ID )
	wantStatus( t , 409 , err )
	if len( place.ids() ) != 1 { t.Errorf( "%d snapshots" , len( place.ids() ) ) }
	if place.isSound() == false { t.Error( "the repo is not sound" ) }
}

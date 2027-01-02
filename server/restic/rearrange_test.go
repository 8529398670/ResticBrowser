package restic

import (
	rand "crypto/rand"
	json "encoding/json"
	errors "errors"
	fmt "fmt"
	os "os"
	filepath "path/filepath"
	reflect "reflect"
	slices "slices"
	sort "sort"
	strings "strings"
	atomic "sync/atomic"
	syscall "syscall"
	testing "testing"

	db "resticbrowser/server/db"
	models "resticbrowser/server/models"
	refusal "resticbrowser/server/refusal"
)

// Moves of folders in repos that restic makes here, and that restic reads
// after. They need restic, and are skipped without it.

// fileFacts is a file or link with its mode, date and content.
type fileFacts struct {
	mode    uint32
	mtime   int64
	content string
}

type fileContents map[ string ]fileFacts

type rearrangePlace struct {
	t       *testing.T
	place   *testPlace
	library *Library
	repo    *Repo
}

// newRearrangePlace is a repo with three snapshots: two of source, which have
// the folder Misc, and one of other, which has not.
func newRearrangePlace( t *testing.T , version string ) ( own *rearrangePlace ) {
	t.Helper()
	needsRestic( t )
	place := newPlace( t )
	own = &rearrangePlace{ t: t , place: place }
	must( t , os.MkdirAll( place.slot( "1" ) , 0o755 ) )
	own.restic( "init" , "--repository-version" , version )
	own.write( "source/Misc/Notes/todo.txt" , []byte( "first" ) )
	own.write( "source/Misc/Notes/deep/r\u00e9sum\u00e9 \U0001f338 \"x\".txt" , []byte( "odd name" ) )
	own.write( "source/Misc/Notes/large.bin" , noise( 3_000_000 ) )
	own.write( "source/Misc/stays.txt" , []byte( "stays" ) )
	own.write( "source/School/WSU/a.txt" , []byte( "school" ) )
	must( t , os.Symlink( "todo.txt" , filepath.Join( place.folder , "source/Misc/Notes/link" ) ) )
	own.write( "other/b.txt" , []byte( "other" ) )
	own.backup( "2025-01-01 10:00:00" , "source" )
	own.write( "source/Misc/Notes/todo.txt" , []byte( "second" ) )
	own.backup( "2025-01-02 10:00:00" , "source" )
	own.backup( "2025-01-03 10:00:00" , "other" )
	own.library = place.library( t )
	opened , err := own.library.Add( &NewRepo{ Name: "Main" , Path: "1/Main" , Password: "test-only" , View: "merged" , MissingFiles: "grey" } )
	must( t , err )
	_ , err = own.library.Refresh( opened , quietly )
	must( t , err )
	own.repo = opened
	return
}

func ( own *rearrangePlace ) at( below string ) ( path string ) { return filepath.Join( own.place.folder , below ) }

// inside is the path in the snapshots of something in source.
func ( own *rearrangePlace ) inside( below string ) ( path string ) {
	real , err := filepath.EvalSymlinks( own.at( "source" ) )
	must( own.t , err )
	path = filepath.Join( real , below )
	return
}

func ( own *rearrangePlace ) restic( arguments ...string ) ( out string ) {
	own.t.Helper()
	out , err := resticOf( own.place.slot( "1/Main" ) , arguments... )
	must( own.t , err )
	return
}

func ( own *rearrangePlace ) write( name string , bytes []byte ) {
	own.t.Helper()
	file := own.at( name )
	must( own.t , os.MkdirAll( filepath.Dir( file ) , 0o755 ) )
	must( own.t , os.WriteFile( file , bytes , 0o644 ) )
}

func noise( size int ) ( bytes []byte ) {
	bytes = make( []byte , size )
	if _ , err := rand.Read( bytes ); err != nil { panic( err ) }
	return
}

func ( own *rearrangePlace ) backup( time string , folder string ) {
	own.t.Helper()
	real , err := filepath.EvalSymlinks( own.at( folder ) )
	must( own.t , err )
	own.restic( "backup" , "--host" , "win11" , "--tag" , "Daily" , "--time" , time , real )
}

func ( own *rearrangePlace ) begin( from string , to string ) ( id string ) {
	own.t.Helper()
	added , err := own.library.MoveFolder( "Main" , own.inside( from ) , own.inside( to ) )
	must( own.t , err )
	id = added.ID
	return
}

func ( own *rearrangePlace ) one( id string ) ( one *models.FolderMove ) {
	own.t.Helper()
	must( own.t , own.library.store.Read( func( tx *db.Tx ) ( err error ) {
		one , err = models.GetFolderMove( tx , id )
		return
	}))
	return
}

func ( own *rearrangePlace ) run( id string ) ( one *models.FolderMove ) {
	own.t.Helper()
	_ , _ = own.library.RunFolderMoves( quietly )
	one = own.one( id )
	return
}

func ( own *rearrangePlace ) moved( from string , to string ) ( one *models.FolderMove ) {
	own.t.Helper()
	one = own.run( own.begin( from , to ) )
	if one.State != models.StateDone || one.Problem != "" { own.t.Fatalf( "the move is %s: %s" , one.State.Name() , one.Problem ) }
	return
}

// snapshots are the snapshots by id, as restic has them.
func ( own *rearrangePlace ) snapshots() ( all map[ string ]map[ string ]any ) {
	own.t.Helper()
	list := []map[ string ]any{}
	must( own.t , json.Unmarshal( []byte( own.restic( "snapshots" , "--json" ) ) , &list ) )
	all = map[ string ]map[ string ]any{}
	for _ , one := range list { all[ one[ "id" ].( string ) ] = one }
	return
}

// restored is all that restic restores of a snapshot, by its path in it.
func ( own *rearrangePlace ) restored( id string ) ( restored fileContents ) {
	own.t.Helper()
	out := own.t.TempDir()
	own.restic( "restore" , id , "--target" , out )
	restored = factsOf( own.t , out )
	return
}

func ( own *rearrangePlace ) check() {
	own.t.Helper()
	own.restic( "check" , "--read-data" )
	locks , err := os.ReadDir( own.at( "slots/1/Main/locks" ) )
	must( own.t , err )
	if count := len( locks ); count != 0 { own.t.Errorf( "%d locks" , count ) }
}

func must2[ T any ]( t *testing.T ) func( value T , err error ) T {
	return func( value T , err error ) T {
		t.Helper()
		if err != nil { t.Fatal( err ) }
		return value
	}
}

func ( own *rearrangePlace ) data() ( total uint64 ) {
	for _ , file := range factsOf( own.t , own.at( "slots/1/Main/data" ) ) { total += uint64( len( file.content ) ) }
	return
}

// factsOf is every file and link with its mode, date and content.
func factsOf( t *testing.T , folder string ) ( all fileContents ) {
	t.Helper()
	all = fileContents{}
	left := []string{ folder }
	for len( left ) > 0 {
		at := left[ len( left ) - 1 ]
		left = left[ : len( left ) - 1 ]
		for _ , entry := range must2[ []os.DirEntry ]( t )( os.ReadDir( at ) ) {
			path := filepath.Join( at , entry.Name() )
			facts := must2[ os.FileInfo ]( t )( os.Lstat( path ) )
			own := "/" + must2[ string ]( t )( filepath.Rel( folder , path ) )
			switch {
			case facts.Mode() & os.ModeSymlink != 0:
				all[ own ] = fileFacts{ content: must2[ string ]( t )( os.Readlink( path ) ) }
			case facts.IsDir():
				left = append( left , path )
			default:
				all[ own ] = fileFacts{ mode: uint32( facts.Sys().( *syscall.Stat_t ).Mode ) , mtime: facts.ModTime().Unix() , content: string( must2[ []byte ]( t )( os.ReadFile( path ) ) ) }
			}
		}
	}
	return
}

func movedContents( files fileContents , from string , to string ) ( wanted fileContents ) {
	wanted = fileContents{}
	for path , file := range files { wanted[ folderNowAt( path , from , to ) ] = file }
	return
}

func pairsOf( one *models.FolderMove ) ( pairs map[ string ]string ) {
	pairs = map[ string ]string{}
	for _ , pair := range one.Snapshots { pairs[ pair.Old ] = pair.New }
	return
}

func movesInAllHistory( t *testing.T , version string ) {
	place := newRearrangePlace( t , version )
	before := place.snapshots()
	files := map[ string ]fileContents{}
	for id := range before { files[ id ] = place.restored( id ) }
	from , to := place.inside( "Misc/Notes" ) , place.inside( "School/New/Papers" )
	preview , err := place.library.PreviewFolderMove( "Main" , from , to )
	must( t , err )
	if preview.Snapshots != 2 || preview.Joined != 0 || preview.Files != 3 || len( preview.Clashes ) != 0 { t.Errorf( "preview %+v" , preview ) }
	if preview.Bytes < 3_000_000 { t.Errorf( "%d bytes" , preview.Bytes ) }
	if reflect.DeepEqual( place.snapshots() , before ) == false { t.Fatal( "the preview changed the repo" ) }

	data := place.data()
	one := place.moved( "Misc/Notes" , "School/New/Papers" )
	place.check()
	if added := place.data() - data; added >= 100_000 { t.Errorf( "%d bytes were added" , added ) }
	after := place.snapshots()
	if len( one.Snapshots ) != 2 || len( after ) != 3 { t.Fatalf( "%d pairs, %d snapshots" , len( one.Snapshots ) , len( after ) ) }
	pairs := pairsOf( one )
	for id , old := range before {
		new_id , has := pairs[ id ]
		if has == false {
			if reflect.DeepEqual( after[ id ] , old ) == false { t.Errorf( "%s changed" , id ) }
			continue
		}
		if _ , is_there := after[ id ]; is_there { t.Errorf( "%s is still there" , id ) }
		new := after[ new_id ]
		if new[ "original" ] != id { t.Errorf( "original %v, not %s" , new[ "original" ] , id ) }
		for _ , field := range []string{ "time" , "hostname" , "username" , "tags" , "paths" } {
			if reflect.DeepEqual( new[ field ] , old[ field ] ) == false { t.Errorf( "%s: %v, not %v" , field , new[ field ] , old[ field ] ) }
		}
		wanted := movedContents( files[ id ] , from , to )
		if reflect.DeepEqual( place.restored( new_id ) , wanted ) == false { t.Errorf( "the new snapshot of %s restores differently" , id ) }
		if slices.ContainsFunc( mapKeys( wanted ) , func( path string ) bool { return strings.HasPrefix( path , to ) } ) == false { t.Errorf( "nothing is at the new place" ) }
	}

	// The app shows it there, and nowhere else.
	kept := place.repo.Index
	has := func( path string ) ( found bool ) {
		must( t , kept.Store.Read( func( tx *db.Tx ) ( err error ) {
			children , err := kept.At( tx , path )
			for _ , child := range children {
				if len( child.Versions ) > 0 { found = true }
			}
			return
		}))
		return
	}
	if has( to ) == false || has( from ) { t.Errorf( "the index has the folder at %v and %v" , has( to ) , has( from ) ) }

	// The old ones can be put back.
	removed , err := place.library.RemovedSnapshots()
	must( t , err )
	if len( removed ) != 2 { t.Fatalf( "%d removed" , len( removed ) ) }
	for _ , each := range removed {
		_ , _ , err = place.library.PutBack( each.Snapshot.ID )
		must( t , err )
		if reflect.DeepEqual( place.restored( each.Snapshot.Snapshot ) , files[ each.Snapshot.Snapshot ] ) == false { t.Errorf( "%s does not restore as it did" , each.Snapshot.Snapshot ) }
	}
	place.check()
	// A second try finds the new ones, and makes none twice.
	again := place.moved( "Misc/Notes" , "School/New/Papers" )
	if reflect.DeepEqual( pairsOf( again ) , pairsOf( one ) ) == false { t.Errorf( "pairs %v, not %v" , pairsOf( again ) , pairsOf( one ) ) }
	if reflect.DeepEqual( place.snapshots() , after ) == false { t.Errorf( "the second try changed the snapshots" ) }
	place.check()
}

func mapKeys( files fileContents ) ( keys []string ) {
	for key := range files { keys = append( keys , key ) }
	sort.Strings( keys )
	return
}

func TestAFolderMovesInAllHistory( t *testing.T ) {
	t.Parallel()
	movesInAllHistory( t , "2" )
}

func TestAFolderMovesInARepoOfTheFirstVersion( t *testing.T ) {
	t.Parallel()
	movesInAllHistory( t , "1" )
}

func TestAFolderGoesThereAndBack( t *testing.T ) {
	t.Parallel()
	place := newRearrangePlace( t , "2" )
	trees := func() ( set []string ) {
		for _ , one := range place.snapshots() { set = append( set , one[ "tree" ].( string ) ) }
		sort.Strings( set )
		return slices.Compact( set )
	}
	before := trees()
	place.moved( "Misc/Notes" , "School/Notes" )
	if slices.Equal( trees() , before ) { t.Error( "the trees did not change" ) }
	place.moved( "School/Notes" , "Misc/Notes" )
	if slices.Equal( trees() , before ) == false { t.Error( "the trees did not come back" ) }
	// Out of what was backed up, so the snapshots name the new place as well.
	added , err := place.library.MoveFolder( "Main" , place.inside( "Misc/Notes" ) , "/Papers" )
	must( t , err )
	one := place.run( added.ID )
	if one.State != models.StateDone || one.Problem != "" { t.Fatalf( "the move is %s: %s" , one.State.Name() , one.Problem ) }
	for _ , pair := range one.Snapshots {
		if want := []any{ "/Papers" , strings.TrimRight( place.inside( "" ) , "/" ) }; reflect.DeepEqual( place.snapshots()[ pair.New ][ "paths" ] , want ) == false {
			t.Errorf( "paths %v, not %v" , place.snapshots()[ pair.New ][ "paths" ] , want )
		}
		if _ , has := place.restored( pair.New )[ "/Papers/todo.txt" ]; has == false { t.Errorf( "no /Papers/todo.txt" ) }
	}
	place.check()
}

func TestFilesThatDifferStopItBeforeAnythingIsWritten( t *testing.T ) {
	t.Parallel()
	place := newRearrangePlace( t , "2" )
	place.write( "source/School/Notes/todo.txt" , []byte( "another" ) )
	place.backup( "2025-01-04 10:00:00" , "source" )
	before := factsOf( t , place.at( "slots" ) )
	clash := place.inside( "School/Notes/todo.txt" )
	preview , err := place.library.PreviewFolderMove( "Main" , place.inside( "Misc/Notes" ) , place.inside( "School/Notes" ) )
	must( t , err )
	if preview.Snapshots != 3 || preview.Joined != 1 || slices.Equal( preview.Clashes , []string{ clash } ) == false { t.Errorf( "preview %+v" , preview ) }
	one := place.run( place.begin( "Misc/Notes" , "School/Notes" ) )
	if one.State != models.StateFailed || slices.Equal( one.Clashes , []string{ clash } ) == false { t.Errorf( "%s, clashes %v" , one.State.Name() , one.Clashes ) }
	if reflect.DeepEqual( factsOf( t , place.at( "slots" ) ) , before ) == false { t.Error( "the repo was changed" ) }
	// The repo is free again, and the record can go.
	must( t , place.library.store.Write( func( tx *db.Tx ) error { return models.RemoveFolderMove( tx , one.ID ) } ) )
	place.moved( "Misc/Notes" , "School/Other" )
	place.check()
}

// cutSlots keeps the runs that are cut off from all being at once.
var cutSlots = make( chan struct{} , 4 )

func TestOneThatWasCutOffGoesOnWithoutMakingAnyTwice( t *testing.T ) {
	t.Parallel()
	needsRestic( t )
	// Where it is stopped: at this many reports of the run.
	for stop_at := uint64( 1 ) ; stop_at < 15 ; stop_at++ {
		t.Run( fmt.Sprintf( "stopped at %d" , stop_at ) , func( t *testing.T ) {
			t.Parallel()
			cutSlots <- struct{}{}
			defer func() { <-cutSlots }()
			cutOffAt( t , stop_at )
		})
	}
}

func cutOffAt( t *testing.T , stop_at uint64 ) {
	place := newRearrangePlace( t , "2" )
	// A folder in one of its own name, as this is what can be moved twice.
	place.write( "source/School/School/School/x.txt" , []byte( "x" ) )
	place.backup( "2025-01-04 10:00:00" , "source" )
	place.backup( "2025-01-05 10:00:00" , "source" )
	files := map[ string ]fileContents{}
	for id := range place.snapshots() { files[ id ] = place.restored( id ) }
	id := place.begin( "School/School" , "School" )
	library := place.library
	seen := atomic.Uint64{}
	cut := func() {
		if seen.Add( 1 ) == stop_at { library.Rearranges.Stop() }
	}
	_ , _ = library.RunFolderMoves( cut )
	one := place.one( id )
	if one.State == models.StateDone { return }
	if one.State != models.StateRunning { t.Fatalf( "%d: %s: %s" , stop_at , one.State.Name() , one.Problem ) }
	wantStatus( t , 409 , library.Remove( "Main" ) )
	// As if it had ended before it could note the last snapshot that it made.
	current := place.snapshots()
	for at := len( one.Snapshots ) - 1 ; at >= 0 ; at-- {
		pair := &one.Snapshots[ at ]
		if _ , is_there := current[ pair.Old ]; pair.New != "" && is_there {
			pair.New = ""
			must( t , library.store.Write( func( tx *db.Tx ) error { return models.SaveFolderMove( tx , one ) } ) )
			break
		}
	}
	one = place.run( id )
	if one.State != models.StateDone || one.Problem != "" || len( one.Snapshots ) != 2 { t.Fatalf( "%d: %s, %q, %d pairs" , stop_at , one.State.Name() , one.Problem , len( one.Snapshots ) ) }
	after := place.snapshots()
	if len( after ) != 5 { t.Errorf( "%d: %d snapshots" , stop_at , len( after ) ) }
	from , to := place.inside( "School/School" ) , place.inside( "School" )
	for _ , pair := range one.Snapshots {
		if reflect.DeepEqual( place.restored( pair.New ) , movedContents( files[ pair.Old ] , from , to ) ) == false { t.Errorf( "%d: %s restores differently" , stop_at , pair.New ) }
	}
	place.check()
}

func TestWhatMakesNoSenseOrIsInUseIsRefusedOrWaits( t *testing.T ) {
	t.Parallel()
	place := newRearrangePlace( t , "2" )
	tryIt := func( from string , to string ) ( err error ) {
		_ , err = place.library.MoveFolder( "Main" , from , to )
		return
	}
	for _ , pair := range [][2]string{ { "/" , "/a" } , { "/a" , "/" } , { "/a" , "/a/" } , { "/a" , "/a/b" } , { "/a/../b" , "/c" } , { "" , "/c" } } {
		err := tryIt( pair[ 0 ] , pair[ 1 ] )
		if statusOf( err ) != 400 && statusOf( err ) != 422 { t.Errorf( "%s %s: %v" , pair[ 0 ] , pair[ 1 ] , err ) }
	}
	_ , err := place.library.PreviewFolderMove( "Main" , "/nothing" , "/b" )
	wantStatus( t , 404 , err )
	_ , err = place.library.MoveFolder( "None" , "/a" , "/b" )
	wantStatus( t , 404 , err )

	id := place.begin( "Misc/Notes" , "School/Notes" )
	wantStatus( t , 409 , tryIt( "/a" , "/b" ) )
	wantStatus( t , 409 , place.library.Remove( "Main" ) )
	place.repo.importing.Store( true )
	if state := place.run( id ).State; state != models.StateWaiting { t.Errorf( "state %s" , state.Name() ) }
	place.repo.importing.Store( false )
	if place.repo.IsClosing() { t.Error( "the repo is still closing" ) }
	must( t , place.library.StopFolderMove( id ) )
	if state := place.run( id ).State; state != models.StateStopped { t.Errorf( "state %s" , state.Name() ) }

	// A copy that is not done needs the snapshots as they are.
	copy := &models.Merge{ ID: "a" , Target: "Main" , State: models.StateFailed }
	must( t , place.library.store.Write( func( tx *db.Tx ) error { return tx.Put( db.BucketMerges , []byte( "a" ) , copy ) } ) )
	_ , err = place.library.ContinueFolderMove( id )
	wantStatus( t , 409 , err )
	copy.State = models.StateDone
	must( t , place.library.store.Write( func( tx *db.Tx ) error { return models.SaveMerge( tx , copy ) } ) )
	_ , err = place.library.ContinueFolderMove( id )
	must( t , err )

	must( t , os.Rename( place.at( "slots/1" ) , place.at( "away" ) ) )
	if state := place.run( id ).State; state != models.StateWaiting { t.Errorf( "state %s" , state.Name() ) }
	must( t , os.Rename( place.at( "away" ) , place.at( "slots/1" ) ) )
	one := place.run( id )
	if one.State != models.StateDone || one.Problem != "" { t.Errorf( "the move is %s: %s" , one.State.Name() , one.Problem ) }
	_ , err = place.library.ContinueFolderMove( id )
	wantStatus( t , 409 , err )
	place.check()
}

// statusOf is the status of a refusal, or 0.
func statusOf( err error ) ( status int ) {
	var refused *refusal.Refusal
	if errors.As( err , &refused ) { status = refused.Status }
	return
}

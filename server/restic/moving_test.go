package restic

// Moves of the repos scripts/make_test_repos.sh makes. They need restic, and
// skip when it or the repos are not there.

import (
	fmt "fmt"
	os "os"
	exec "os/exec"
	filepath "path/filepath"
	reflect "reflect"
	sort "sort"
	strings "strings"
	sync "sync"
	atomic "sync/atomic"
	testing "testing"
	time "time"

	db "resticbrowser/server/db"
	index "resticbrowser/server/index"
	models "resticbrowser/server/models"
	repo "resticbrowser/server/repo"
	repostore "resticbrowser/server/repostore"
	slots "resticbrowser/server/slots"
)

// movingSetup is two drives, and alpha on the first.
func movingSetup( t *testing.T ) ( place *testPlace , library *Library ) {
	t.Helper()
	needsRestic( t )
	place = newPlace( t )
	clonedRepo( t , "alpha" , place.slot( "1/RESTIC/Alpha" ) )
	must( t , os.MkdirAll( place.slot( "2/other" ) , 0o700 ) )
	library = place.library( t )
	added , err := library.Add( newTestRepo( "Alpha" , "1/RESTIC/Alpha" , "test-only" ) )
	must( t , err )
	_ , err = library.Refresh( added , quietly )
	must( t , err )
	return
}

func movingOne( t *testing.T , place *testPlace , id string ) ( one *models.RepoMove ) {
	t.Helper()
	must( t , place.store.Read( func( tx *db.Tx ) ( err error ) {
		one , err = models.GetRepoMove( tx , id )
		return
	}))
	return
}

func movingWanted( folder string , slot uint32 , keep_old bool ) ( wanted *WantedMove ) {
	wanted = &WantedMove{ Repo: "Alpha" , Slot: slot , Folder: folder , KeepOld: keep_old }
	return
}

func movingGo( library *Library ) ( done string , err error ) {
	done , err = library.RunMoves( quietly )
	return
}

// movingFiles is every file of a repo in order, by kind and name with its size.
func movingFiles( t *testing.T , folder string ) ( all []repo.Sized ) {
	t.Helper()
	all , err := repo.InFolder( folder ).All()
	must( t , err )
	return
}

// movingNames is the files of a repo as text, sorted.
func movingNames( t *testing.T , files *repo.Files ) ( names []string ) {
	t.Helper()
	all , err := files.All()
	must( t , err )
	names = []string{}
	for _ , one := range all { names = append( names , fmt.Sprintf( "%s %d" , moveLabel( one.Name ) , one.Size ) ) }
	sort.Strings( names )
	return
}

// movingPack is the first pack of a repo, by name.
func movingPack( t *testing.T , folder string ) ( path string ) {
	t.Helper()
	for _ , one := range movingFiles( t , folder ) {
		if one.Name.Kind == repostore.Data { return filepath.Join( folder , filepath.FromSlash( one.Name.Below() ) ) }
	}
	t.Fatal( "no pack" )
	return
}

// movingIsWhole has restic itself read every byte of it.
func movingIsWhole( folder string ) ( whole bool ) {
	command := exec.Command( "restic" , "-q" , "--no-cache" , "--no-lock" , "--password-command" , "echo test-only" , "-r" , folder , "check" , "--read-data" )
	whole = command.Run() == nil
	return
}

func movingAway( t *testing.T , place *testPlace , slot string ) {
	t.Helper()
	must( t , os.Rename( place.slot( slot ) , filepath.Join( place.folder , "away-" + slot ) ) )
}

func movingBack( t *testing.T , place *testPlace , slot string ) {
	t.Helper()
	must( t , os.Rename( filepath.Join( place.folder , "away-" + slot ) , place.slot( slot ) ) )
}

func movingExists( path string ) ( exists bool ) {
	_ , err := os.Stat( path )
	exists = err == nil
	return
}

func movingGetRepo( t *testing.T , library *Library ) ( own *Repo ) {
	t.Helper()
	own , err := library.Get( "Alpha" )
	must( t , err )
	return
}

func movingFolderIs( t *testing.T , own *Repo , wanted string ) {
	t.Helper()
	wantFolder( t , own , wanted )
}

func TestARepoMovesToAnotherDriveAndTheOldCopyGoes( t *testing.T ) {
	t.Parallel()
	place , library := movingSetup( t )
	before := movingNames( t , repo.InFolder( place.slot( "1/RESTIC/Alpha" ) ) )
	// Neither restic's, so neither is touched.
	must( t , os.WriteFile( place.slot( "1/RESTIC/Alpha/data/my notes.txt" ) , []byte( "mine" ) , 0o600 ) )
	must( t , os.WriteFile( place.slot( "1/RESTIC/other.txt" ) , []byte( "mine" ) , 0o600 ) )
	for _ , wanted := range []struct{ folder string ; slot uint32 ; code int }{ { "other" , 2 , 409 } , { "../x" , 2 , 400 } , { "/" , 2 , 400 } , { "a/b/c/d/e" , 2 , 400 } , { "x" , 3 , 503 } , { "RESTIC/Alpha/x" , 1 , 400 } } {
		_ , err := library.MoveRepo( movingWanted( wanted.folder , wanted.slot , false ) )
		if err == nil { t.Errorf( "%s was allowed" , wanted.folder ) } else { wantStatus( t , wanted.code , err ) }
	}

	added , err := library.MoveRepo( movingWanted( "backups/Alpha" , 2 , false ) )
	must( t , err )
	id := added.ID
	_ , err = library.MoveRepo( movingWanted( "x" , 2 , false ) )
	wantStatus( t , 409 , err )
	wantStatus( t , 409 , library.Remove( "Alpha" ) )
	_ , err = movingGo( library )
	must( t , err )
	one := movingOne( t , place , id )
	if one.State != models.StateDone || one.Left != 1 || one.Problem != "" { t.Errorf( "%v %d %q" , one.State , one.Left , one.Problem ) }

	own := movingGetRepo( t , library )
	now := place.slot( "2/backups/Alpha" )
	movingFolderIs( t , own , now )
	if after := movingNames( t , repo.InFolder( now ) ); reflect.DeepEqual( after , before ) == false { t.Error( "the files are not the same" ) }
	if movingIsWhole( now ) == false || len( own.Kept() ) != 0 || own.IsClosing() { t.Error( "it is not whole, or has old copies, or is closing" ) }
	if left := movingFiles( t , place.slot( "1/RESTIC/Alpha" ) ); len( left ) != 0 { t.Errorf( "%d files are left" , len( left ) ) }
	if movingExists( place.slot( "1/RESTIC/Alpha/config" ) ) || movingExists( place.slot( "1/RESTIC/Alpha/keys" ) ) { t.Error( "the old copy still has a config or keys" ) }
	text , err := os.ReadFile( place.slot( "1/RESTIC/Alpha/data/my notes.txt" ) )
	must( t , err )
	if string( text ) != "mine" { t.Error( "a file that is not restic's was changed" ) }
	if movingExists( place.slot( "1/RESTIC/other.txt" ) ) == false { t.Error( "a file that is not restic's is gone" ) }
	// Nothing has to be read again, and it is there after a restart.
	outcome , err := library.Refresh( own , quietly )
	must( t , err )
	if outcome == nil || *outcome != ( index.Outcome{} ) { t.Errorf( "%v" , outcome ) }
	library.Close()
	restarted := place.library( t )
	again , err := restarted.Get( "Alpha" )
	must( t , err )
	movingFolderIs( t , again , now )
}

func TestWithinADriveOnlyTheFolderIsRenamed( t *testing.T ) {
	t.Parallel()
	place , library := movingSetup( t )
	pack := movingPack( t , place.slot( "1/RESTIC/Alpha" ) )
	// A copy would not keep this date.
	old := time.Unix( 1_000_000_000 , 0 )
	must( t , os.Chmod( pack , 0o600 ) )
	must( t , os.Chtimes( pack , old , old ) )
	added , err := library.MoveRepo( movingWanted( "Photos/Alpha" , 1 , false ) )
	must( t , err )
	id := added.ID
	_ , err = movingGo( library )
	must( t , err )
	if movingOne( t , place , id ).State != models.StateDone { t.Error( "it is not done" ) }
	now := place.slot( "1/Photos/Alpha" )
	own := movingGetRepo( t , library )
	movingFolderIs( t , own , now )
	if movingExists( place.slot( "1/RESTIC/Alpha" ) ) || len( own.Kept() ) != 0 { t.Error( "the old folder is there, or kept" ) }
	facts , err := os.Stat( movingPack( t , now ) )
	must( t , err )
	if facts.ModTime().Equal( old ) == false { t.Errorf( "the date is %v" , facts.ModTime() ) }

	// It ends right after the rename, before that is written down.
	must( t , os.Rename( now , place.slot( "1/again" ) ) )
	one := movingOne( t , place , id )
	one.ID , one.State , one.Step , one.Renaming = "x" , models.StateRunning , models.StepCopying , true
	one.From.Path = "1/Photos/Alpha"
	one.To.Path = "1/again"
	must( t , place.store.Write( func( tx *db.Tx ) error { return models.SaveRepoMove( tx , one ) } ) )
	_ , err = movingGo( library )
	must( t , err )
	if movingOne( t , place , "x" ).State != models.StateDone { t.Error( "the second is not done" ) }
	movingFolderIs( t , own , place.slot( "1/again" ) )
	if len( own.Kept() ) != 0 { t.Error( "it has old copies" ) }
}

func TestADamagedFileStopsItAndNothingIsDeleted( t *testing.T ) {
	t.Parallel()
	place , library := movingSetup( t )
	source := place.slot( "1/RESTIC/Alpha" )
	pack := movingPack( t , source )
	must( t , os.Chmod( pack , 0o600 ) )
	good , err := os.ReadFile( pack )
	must( t , err )
	bad := append( []byte{} , good... )
	bad[ 10 ] ^= 1
	must( t , os.WriteFile( pack , bad , 0o600 ) )
	before := movingNames( t , repo.InFolder( source ) )

	added , err := library.MoveRepo( movingWanted( "Alpha" , 2 , false ) )
	must( t , err )
	id := added.ID
	if _ , err = movingGo( library ); err == nil { t.Error( "it went through" ) }
	one := movingOne( t , place , id )
	if one.State != models.StateFailed { t.Errorf( "state %v" , one.State ) }
	if strings.Contains( one.Problem , filepath.Base( pack ) ) == false { t.Errorf( "%s" , one.Problem ) }
	own := movingGetRepo( t , library )
	movingFolderIs( t , own , source )
	if reflect.DeepEqual( movingNames( t , repo.InFolder( source ) ) , before ) == false { t.Error( "the repo changed" ) }
	if movingExists( place.slot( "2/Alpha/config" ) ) || own.IsClosing() { t.Error( "a config was written, or it is closing" ) }

	// With the file good again it goes on, and does not begin again.
	must( t , os.WriteFile( pack , good , 0o600 ) )
	must( t , library.ContinueMove( id ) )
	_ , err = movingGo( library )
	must( t , err )
	if movingOne( t , place , id ).State != models.StateDone { t.Error( "it is not done" ) }
	if movingIsWhole( place.slot( "2/Alpha" ) ) == false { t.Error( "the new copy is not whole" ) }
}

func TestABadWriteIsNoticedAndWrittenAgain( t *testing.T ) {
	t.Parallel()
	place , library := movingSetup( t )
	added , err := library.MoveRepo( movingWanted( "Alpha" , 2 , false ) )
	must( t , err )
	id := added.ID
	target := place.slot( "2/Alpha" )
	var is_done atomic.Bool
	changed := func() {
		live , ok := library.Moves.Live( id )
		if ok && live.Phase() == MoveChecking && is_done.Swap( true ) == false {
			pack := movingPack( t , target )
			facts , stat_err := os.Stat( pack )
			if stat_err != nil { t.Error( stat_err ); return }
			if err := os.Chmod( pack , 0o600 ); err != nil { t.Error( err ); return }
			if err := os.WriteFile( pack , make( []byte , facts.Size() ) , 0o600 ); err != nil { t.Error( err ) }
		}
	}
	_ , err = library.RunMoves( changed )
	must( t , err )
	if movingOne( t , place , id ).State != models.StateDone { t.Error( "it is not done" ) }
	if movingIsWhole( target ) == false { t.Error( "the new copy is not whole" ) }
}

func TestItStopsGoesOnAndCanBeGivenUp( t *testing.T ) {
	t.Parallel()
	place , library := movingSetup( t )
	source := place.slot( "1/RESTIC/Alpha" )
	stopper := func( id string ) func() {
		return func() {
			if live , ok := library.Moves.Live( id ); ok && live.Phase() == MoveChecking { _ = library.StopMove( id ) }
		}
	}
	added , err := library.MoveRepo( movingWanted( "Alpha" , 2 , false ) )
	must( t , err )
	id := added.ID
	_ , err = library.RunMoves( stopper( id ) )
	must( t , err )
	if movingOne( t , place , id ).State != models.StateStopped { t.Error( "it is not stopped" ) }
	movingFolderIs( t , movingGetRepo( t , library ) , source )
	if _ , found := slots.Fingerprint( place.slot( "2/Alpha" ) ); found { t.Error( "the unfinished copy is a repo" ) }
	if facts , stat_err := os.Stat( place.slot( "2/Alpha/data" ) ); stat_err != nil || facts.IsDir() == false { t.Error( "there is no data folder" ) }

	// Given up: the unfinished copy goes, the repo stays.
	deletes , err := library.ForgetMove( id )
	must( t , err )
	if deletes == false { t.Error( "nothing is to be deleted" ) }
	_ , err = movingGo( library )
	must( t , err )
	gone := place.store.Read( func( tx *db.Tx ) ( err error ) {
		_ , err = models.GetRepoMove( tx , id )
		return
	})
	if gone == nil { t.Error( "the move is still listed" ) }
	if movingExists( place.slot( "2/Alpha" ) ) || movingIsWhole( source ) == false { t.Error( "the copy is there, or the repo is not whole" ) }

	added , err = library.MoveRepo( movingWanted( "Alpha" , 2 , true ) )
	must( t , err )
	id = added.ID
	_ , err = library.RunMoves( stopper( id ) )
	must( t , err )
	// A snapshot more, while it stood still.
	extra := filepath.Join( place.folder , "note.txt" )
	must( t , os.WriteFile( extra , []byte( "new" ) , 0o600 ) )
	runRestic( t , source , "backup" , extra )
	must( t , library.ContinueMove( id ) )
	_ , err = movingGo( library )
	must( t , err )
	if movingOne( t , place , id ).State != models.StateDone { t.Error( "it is not done" ) }
	if reflect.DeepEqual( movingNames( t , repo.InFolder( place.slot( "2/Alpha" ) ) ) , movingNames( t , repo.InFolder( source ) ) ) == false { t.Error( "the files differ" ) }
	if movingIsWhole( place.slot( "2/Alpha" ) ) == false { t.Error( "the new copy is not whole" ) }
}

func TestItWaitsForADrive( t *testing.T ) {
	t.Parallel()
	place , library := movingSetup( t )
	added , err := library.MoveRepo( movingWanted( "Alpha" , 2 , false ) )
	must( t , err )
	id := added.ID
	for _ , slot := range []string{ "1" , "2" } {
		movingAway( t , place , slot )
		_ , err = movingGo( library )
		must( t , err )
		one := movingOne( t , place , id )
		if one.State != models.StateWaiting { t.Errorf( "%s: state %v" , slot , one.State ) }
		if strings.Contains( one.Problem , "not connected" ) == false { t.Errorf( "%s" , one.Problem ) }
		movingBack( t , place , slot )
	}
	// It is unplugged in the middle.
	from , to := place.slot( "2" ) , filepath.Join( place.folder , "away-2" )
	_ , err = library.RunMoves( func() { _ = os.Rename( from , to ) } )
	must( t , err )
	if movingOne( t , place , id ).State != models.StateWaiting { t.Error( "it is not waiting" ) }
	if movingGetRepo( t , library ).IsConnected() == false { t.Error( "the repo is not connected" ) }
	movingBack( t , place , "2" )
	_ , err = movingGo( library )
	must( t , err )
	if movingOne( t , place , id ).State != models.StateDone { t.Error( "it is not done" ) }
	if movingIsWhole( place.slot( "2/Alpha" ) ) == false { t.Error( "the new copy is not whole" ) }
}

func TestAKeptCopyIsNeverTakenForTheRepo( t *testing.T ) {
	t.Parallel()
	place , library := movingSetup( t )
	_ , err := library.MoveRepo( movingWanted( "Alpha" , 2 , true ) )
	must( t , err )
	_ , err = movingGo( library )
	must( t , err )
	old , now := place.slot( "1/RESTIC/Alpha" ) , place.slot( "2/Alpha" )
	if movingIsWhole( old ) == false || movingIsWhole( now ) == false { t.Fatal( "a copy is not whole" ) }
	own := movingGetRepo( t , library )
	movingFolderIs( t , own , now )
	if own.IsKeptCopy( old ) == false || own.IsKeptCopy( now ) { t.Error( "the kept copy is not told from the repo" ) }

	movingAway( t , place , "2" )
	library.Drives()
	if own.IsConnected() { t.Error( "it is connected" ) }
	// The repo is needed to know that nothing is only in the old copy.
	deleting , err := library.DeleteKept( "Alpha" , "" , "1/RESTIC/Alpha" )
	must( t , err )
	id := deleting.ID
	_ , err = movingGo( library )
	must( t , err )
	if movingOne( t , place , id ).State != models.StateWaiting { t.Error( "it is not waiting" ) }
	if movingIsWhole( old ) == false { t.Error( "the old copy is not whole" ) }
	library.Close()
	library = place.library( t )
	library.Drives()
	restarted , err := library.Get( "Alpha" )
	must( t , err )
	if restarted.IsConnected() { t.Error( "it is connected after a restart" ) }
	movingBack( t , place , "2" )

	_ , err = library.DeleteKept( "Alpha" , "" , "2/Alpha" )
	wantStatus( t , 404 , err )
	_ , err = movingGo( library )
	must( t , err )
	if movingOne( t , place , id ).State != models.StateDone { t.Error( "it is not done" ) }
	own = movingGetRepo( t , library )
	if movingExists( old ) || movingIsWhole( now ) == false || len( own.Kept() ) != 0 { t.Error( "the old copy is there, or the new is not whole, or copies are kept" ) }
	movingFolderIs( t , own , now )
}

func TestWhatOnlyTheOldCopyHasIsNotDeleted( t *testing.T ) {
	t.Parallel()
	place , library := movingSetup( t )
	_ , err := library.MoveRepo( movingWanted( "Alpha" , 2 , true ) )
	must( t , err )
	_ , err = movingGo( library )
	must( t , err )
	old , now := place.slot( "1/RESTIC/Alpha" ) , place.slot( "2/Alpha" )
	pack := movingPack( t , now )
	must( t , os.Rename( pack , filepath.Join( place.folder , "pack" ) ) )
	deleting , err := library.DeleteKept( "Alpha" , "" , "1/RESTIC/Alpha" )
	must( t , err )
	id := deleting.ID
	if _ , err = movingGo( library ); err == nil { t.Error( "it went through" ) }
	if movingOne( t , place , id ).State != models.StateFailed { t.Error( "it did not fail" ) }
	if movingIsWhole( old ) == false { t.Error( "the old copy is not whole" ) }
	deletes , err := library.ForgetMove( id )
	must( t , err )
	if deletes { t.Error( "something is to be deleted" ) }
	if movingIsWhole( old ) == false { t.Error( "the old copy is not whole after" ) }
}

func TestABackupThatRunsEndsFirst( t *testing.T ) {
	t.Parallel()
	place , library := movingSetup( t )
	run := &models.ClientRun{ ID: "r" , Repo: "Alpha" }
	must( t , place.store.Write( func( tx *db.Tx ) error { return tx.Put( db.BucketClientRuns , []byte( "r" ) , run ) } ) )
	must( t , library.SetAcceptsBackups( "Alpha" , true ) )
	added , err := library.MoveRepo( movingWanted( "Alpha" , 2 , false ) )
	must( t , err )
	id := added.ID
	own := movingGetRepo( t , library )
	var moving sync.WaitGroup
	var moved error
	moving.Add( 1 )
	go func() {
		defer moving.Done()
		_ , moved = movingGo( library )
	}()
	until := time.Now().Add( 30 * time.Second )
	for {
		if live , ok := library.Moves.Live( id ); ok && live.Phase() == MoveWaiting { break }
		if time.Now().After( until ) { t.Fatal( "it did not wait" ) }
		time.Sleep( 20 * time.Millisecond )
	}
	// The one that runs can go on, and none can start.
	if _ , add_err := own.FolderToAddTo(); own.IsClosing() == false || add_err != nil { t.Errorf( "closing %v, %v" , own.IsClosing() , add_err ) }
	ended := time.Now().UTC()
	finished := &models.ClientRun{ ID: "r" , Repo: "Alpha" , EndedAt: &ended }
	must( t , place.store.Write( func( tx *db.Tx ) error { return tx.Put( db.BucketClientRuns , []byte( "r" ) , finished ) } ) )
	moving.Wait()
	must( t , moved )
	if movingOne( t , place , id ).State != models.StateDone { t.Error( "it is not done" ) }
	if own.IsClosing() { t.Error( "it is still closing" ) }
	files , err := own.FolderToAddTo()
	must( t , err )
	if folder , _ := files.Folder(); folder != place.slot( "2/Alpha" ) { t.Errorf( "adds to %s" , folder ) }
}

func TestItWaitsForWhatALinkedServerAdds( t *testing.T ) {
	t.Parallel()
	place , library := movingSetup( t )
	added , err := library.MoveRepo( movingWanted( "Alpha" , 2 , false ) )
	must( t , err )
	id := added.ID
	adding := movingGetRepo( t , library ).Adding()
	finished := make( chan error , 1 )
	go func() {
		_ , run_err := movingGo( library )
		finished <- run_err
	}()
	own := movingGetRepo( t , library )
	for own.IsClosing() == false { time.Sleep( 20 * time.Millisecond ) }
	time.Sleep( 1500 * time.Millisecond )
	select {
	case <- finished:
		t.Fatal( "it did not wait" )
	default:
	}
	if movingExists( place.slot( "1/RESTIC/Alpha/config" ) ) == false { t.Error( "the config is gone" ) }
	adding()
	must( t , <- finished )
	if movingOne( t , place , id ).State != models.StateDone { t.Error( "it is not done" ) }
}

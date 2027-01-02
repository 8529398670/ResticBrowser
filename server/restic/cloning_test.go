package restic

// Repos and clones on a WebDAV server that rclone itself plays, which can go
// away. They need restic and rclone, and skip when those or the test repos are
// not there.

import (
	bytes "bytes"
	fmt "fmt"
	net "net"
	os "os"
	exec "os/exec"
	filepath "path/filepath"
	reflect "reflect"
	sort "sort"
	strings "strings"
	testing "testing"
	time "time"

	db "resticbrowser/server/db"
	models "resticbrowser/server/models"
	remotes "resticbrowser/server/remotes"
	repo "resticbrowser/server/repo"
	repostore "resticbrowser/server/repostore"
)

// cloningSetup is two drives with alpha on the first, and a remote named nas.
type cloningSetup struct {
	t       *testing.T
	place   *testPlace
	library *Library
	port    int
	server  *exec.Cmd
}

func newCloningSetup( t *testing.T ) ( setup *cloningSetup ) {
	t.Helper()
	needsRestic( t )
	if _ , err := exec.LookPath( "rclone" ); err != nil { t.Skip( "rclone is not installed" ) }
	place := newPlace( t )
	for _ , one := range []string{ "slots/1" , "slots/2/other" , "remote" } { must( t , os.MkdirAll( filepath.Join( place.folder , one ) , 0o700 ) ) }
	clonedRepo( t , "alpha" , place.slot( "1/RESTIC/Alpha" ) )
	place.config.Docker.RcloneDir = filepath.Join( place.folder , "rclone" )
	library := place.library( t )
	added , err := library.Add( newTestRepo( "Alpha" , "1/RESTIC/Alpha" , "test-only" ) )
	must( t , err )
	_ , err = library.Refresh( added , quietly )
	must( t , err )
	listener , err := net.Listen( "tcp" , "127.0.0.1:0" )
	must( t , err )
	port := listener.Addr().( *net.TCPAddr ).Port
	must( t , listener.Close() )
	text := fmt.Sprintf( "[nas]\ntype = webdav\nvendor = rclone\nurl = http://127.0.0.1:%d\n" , port )
	sections , problem := remotes.ReadConfig( text )
	if problem != "" { t.Fatal( problem ) }
	must( t , library.Remotes.Save( sections , "" , true ) )
	setup = &cloningSetup{ t: t , place: place , library: library , port: port }
	t.Cleanup( func() {
		setup.unplug()
		library.Remotes.Stop()
	})
	setup.plug()
	return
}

func ( setup *cloningSetup ) plug() {
	setup.t.Helper()
	command := exec.Command( "rclone" , "serve" , "webdav" , "--config" , "/dev/null" , "--dir-cache-time" , "1s" , "--addr" , fmt.Sprintf( "127.0.0.1:%d" , setup.port ) , setup.remote( "" ) )
	must( setup.t , command.Start() )
	setup.server = command
	until := time.Now().Add( 15 * time.Second )
	for {
		connection , err := net.Dial( "tcp" , fmt.Sprintf( "127.0.0.1:%d" , setup.port ) )
		if err == nil {
			connection.Close()
			return
		}
		if time.Now().After( until ) { setup.t.Fatal( "rclone does not answer" ) }
		time.Sleep( 20 * time.Millisecond )
	}
}

func ( setup *cloningSetup ) unplug() {
	if setup.server == nil { return }
	_ = setup.server.Process.Kill()
	_ = setup.server.Wait()
	setup.server = nil
}

func ( setup *cloningSetup ) remote( below string ) ( folder string ) {
	folder = filepath.Join( setup.place.folder , "remote" , below )
	return
}

func ( setup *cloningSetup ) slot( below string ) ( folder string ) {
	folder = setup.place.slot( below )
	return
}

func ( setup *cloningSetup ) add( remote string , slot uint32 , folder string ) ( id string , err error ) {
	at := "03:00"
	added , err := setup.library.AddClone( &WantedClone{ Repo: "Alpha" , Remote: remote , Slot: slot , Folder: folder , At: &at , Zone: "UTC" } )
	if err == nil { id = added.ID }
	return
}

func ( setup *cloningSetup ) run() ( done string , err error ) {
	done , err = setup.library.RunClones( quietly )
	return
}

func ( setup *cloningSetup ) one( id string ) ( one *models.RepoClone ) {
	setup.t.Helper()
	must( setup.t , setup.place.store.Read( func( tx *db.Tx ) ( err error ) {
		one , err = models.GetClone( tx , id )
		return
	}))
	return
}

func ( setup *cloningSetup ) moves() {
	setup.t.Helper()
	_ , err := setup.library.RunMoves( quietly )
	must( setup.t , err )
}

// cloningNames is the files of a repo in a folder, with sizes, sorted.
func cloningNames( t *testing.T , folder string ) ( names []string ) {
	t.Helper()
	all , err := repo.InFolder( folder ).All()
	must( t , err )
	names = []string{}
	for _ , one := range all { names = append( names , fmt.Sprintf( "%s %d" , moveLabel( one.Name ) , one.Size ) ) }
	sort.Strings( names )
	return
}

func TestACloneOnARemoteIsMadeOnceAndThenGetsWhatIsNew( t *testing.T ) {
	t.Parallel()
	setup := newCloningSetup( t )
	source := setup.slot( "1/RESTIC/Alpha" )
	clone := setup.remote( "off site/Alpha" )
	for _ , wanted := range []struct{ remote string ; slot uint32 ; folder string ; code int }{ { "none" , 1 , "x" , 404 } , { "" , 2 , "other" , 409 } , { "" , 1 , "RESTIC/Alpha/x" , 400 } , { "nas" , 1 , "../x" , 400 } , { "nas" , 1 , "" , 400 } } {
		_ , err := setup.add( wanted.remote , wanted.slot , wanted.folder )
		if err == nil { t.Errorf( "%s %s was allowed" , wanted.remote , wanted.folder ) } else { wantStatus( t , wanted.code , err ) }
	}
	id , err := setup.add( "nas" , 1 , "off site/Alpha" )
	must( t , err )
	_ , err = setup.add( "nas" , 1 , "off site/Alpha" )
	wantStatus( t , 409 , err )
	_ , err = setup.run()
	must( t , err )
	one := setup.one( id )
	if one.State != models.StateDone || one.IsWhole == false || one.Problem != "" { t.Errorf( "%v %v %q" , one.State , one.IsWhole , one.Problem ) }
	if one.LastSuccess == nil || one.Next() == nil { t.Error( "no last success, or no next run" ) }
	if reflect.DeepEqual( cloningNames( t , source ) , cloningNames( t , clone ) ) == false { t.Error( "the files differ" ) }
	runRestic( t , clone , "check" , "--read-data" )
	// It is up to date, so there is nothing to do until tomorrow.
	done , err := setup.run()
	must( t , err )
	if done != "nothing to clone" { t.Errorf( "%q" , done ) }

	// Only what is new is sent.
	must( t , os.WriteFile( setup.slot( "2/new.txt" ) , []byte( "new" ) , 0o600 ) )
	runRestic( t , source , "backup" , setup.slot( "2/new.txt" ) )
	_ , err = setup.library.StartClone( id )
	must( t , err )
	_ , err = setup.run()
	must( t , err )
	one = setup.one( id )
	if one.State != models.StateDone { t.Errorf( "%v: %s" , one.State , one.Problem ) }
	if one.SentFiles < 3 || one.SentFiles > 4 { t.Errorf( "%d files were sent" , one.SentFiles ) }
	if reflect.DeepEqual( cloningNames( t , source ) , cloningNames( t , clone ) ) == false { t.Error( "the files differ after" ) }
	runRestic( t , clone , "check" , "--read-data" )

	// Without the remote it waits, and is not tried again at once.
	setup.unplug()
	_ , err = setup.library.StartClone( id )
	must( t , err )
	_ , err = setup.run()
	must( t , err )
	one = setup.one( id )
	if one.State != models.StateWaiting { t.Errorf( "%v: %s" , one.State , one.Problem ) }
	if one.RetryAt == nil || one.IsDue() { t.Error( "it is not held up" ) }
	setup.plug()
	_ , err = setup.library.StartClone( id )
	must( t , err )
	_ , err = setup.run()
	must( t , err )
	if setup.one( id ).State != models.StateDone { t.Error( "it is not done" ) }

	// A remote in use stays, and so does what is not restic's.
	check := func() ( err error ) {
		err = setup.place.store.Read( func( tx *db.Tx ) error { return models.CheckCloneRemoteFree( tx , "nas" ) } )
		return
	}
	wantStatus( t , 409 , check() )
	must( t , os.WriteFile( filepath.Join( clone , "mine.txt" ) , []byte( "mine" ) , 0o600 ) )
	deletes , err := setup.library.RemoveClone( id , true )
	must( t , err )
	if deletes == false { t.Error( "nothing is to be deleted" ) }
	setup.moves()
	alpha , err := setup.library.Get( "Alpha" )
	must( t , err )
	if check() != nil || len( alpha.Kept() ) != 0 { t.Error( "the remote is in use, or copies are kept" ) }
	if len( cloningNames( t , clone ) ) != 0 || movingExists( filepath.Join( clone , "mine.txt" ) ) == false || movingExists( filepath.Join( clone , "config" ) ) { t.Error( "what is not restic's was touched, or restic's stays" ) }
	if movingExists( filepath.Join( source , "config" ) ) == false { t.Error( "the repo lost its config" ) }
}

func TestACloneIsNeverTakenForTheRepoAndCanStay( t *testing.T ) {
	t.Parallel()
	setup := newCloningSetup( t )
	id , err := setup.add( "" , 2 , "clones/Alpha" )
	must( t , err )
	_ , err = setup.run()
	must( t , err )
	if setup.one( id ).State != models.StateDone { t.Error( "it is not done" ) }
	alpha , err := setup.library.Get( "Alpha" )
	must( t , err )
	must( t , os.Rename( setup.slot( "1" ) , filepath.Join( setup.place.folder , "away" ) ) )
	setup.library.Drives()
	if alpha.IsConnected() { t.Error( "it is connected with the drive away" ) }
	must( t , os.Rename( filepath.Join( setup.place.folder , "away" ) , setup.slot( "1" ) ) )
	setup.library.Drives()
	if alpha.IsConnected() == false { t.Error( "it is not connected with the drive back" ) }
	// A damaged file of the repo is said, and never cloned.
	var pack repostore.Name
	all , err := repo.InFolder( setup.slot( "1/RESTIC/Alpha" ) ).All()
	must( t , err )
	for _ , one := range all {
		if one.Name.Kind == repostore.Data {
			pack = one.Name
			break
		}
	}
	below := filepath.FromSlash( pack.Below() )
	here , there := filepath.Join( setup.slot( "1/RESTIC/Alpha" ) , below ) , filepath.Join( setup.slot( "2/clones/Alpha" ) , below )
	good , err := os.ReadFile( here )
	must( t , err )
	must( t , os.Remove( there ) )
	must( t , os.Remove( here ) )
	must( t , os.WriteFile( here , bytes.Repeat( []byte{ 0 } , len( good ) ) , 0o600 ) )
	_ , err = setup.library.StartClone( id )
	must( t , err )
	if _ , err = setup.run(); err == nil || strings.Contains( err.Error() , "damaged" ) == false { t.Errorf( "%v" , err ) }
	if movingExists( there ) { t.Error( "the damaged file was cloned" ) }
	must( t , os.WriteFile( here , good , 0o600 ) )
	_ , err = setup.library.StartClone( id )
	must( t , err )
	_ , err = setup.run()
	must( t , err )
	cloned , err := os.ReadFile( there )
	must( t , err )
	if bytes.Equal( cloned , good ) == false { t.Error( "the file was not cloned" ) }
	// Without its files being deleted, it is an old copy of the repo.
	deletes , err := setup.library.RemoveClone( id , false )
	must( t , err )
	if deletes { t.Error( "files are to be deleted" ) }
	if len( alpha.Kept() ) != 1 { t.Errorf( "%d copies are kept" , len( alpha.Kept() ) ) }
	_ , err = setup.library.DeleteKept( "Alpha" , "" , "2/clones/Alpha" )
	must( t , err )
	setup.moves()
	if movingExists( setup.slot( "2/clones/Alpha" ) ) || movingExists( setup.slot( "1/RESTIC/Alpha/config" ) ) == false { t.Error( "the copy is there, or the repo lost its config" ) }
}

func TestARepoLivesOnARemote( t *testing.T ) {
	t.Parallel()
	setup := newCloningSetup( t )
	library := setup.library
	must( t , os.MkdirAll( setup.slot( "2/Photos/in/there" ) , 0o700 ) )
	must( t , os.WriteFile( setup.slot( "2/Photos/in/there/a.bin" ) , bytes.Repeat( []byte{ 7 } , 3_000_000 ) , 0o600 ) )
	must( t , os.WriteFile( setup.slot( "2/Photos/b.txt" ) , []byte( "words" ) , 0o600 ) )
	fresh := func( name string ) *FreshRepo {
		return &FreshRepo{ Name: name , Remote: "nas" , Slot: 1 , Folder: "backups" , Password: "test-only" , AcceptsBackups: true }
	}
	far_repo , err := library.Create( fresh( "Far" ) )
	must( t , err )
	if far_repo.IsConnected() == false || far_repo.Far() == nil { t.Error( "the new repo is not on the remote" ) }
	_ , err = library.Create( fresh( "Far" ) )
	wantStatus( t , 409 , err )
	wanted := &WantedImport{ Name: "Test" , Remote: "" , Folder: "2/Photos" , Repo: "Far" , Put: "/p" , Excludes: []string{} , Skip: []string{} , Rename: true , At: nil , Zone: "UTC" }
	added , err := library.AddImport( wanted )
	must( t , err )
	done , err := library.RunImports( quietly )
	must( t , err )
	if strings.Contains( done , "done" ) == false { t.Errorf( "%q" , done ) }
	there := setup.remote( "backups/Far" )
	runRestic( t , there , "check" , "--read-data" )
	_ , err = library.Refresh( far_repo , quietly )
	must( t , err )
	if far_repo.Problem() != "" { t.Errorf( "problem: %q" , far_repo.Problem() ) }
	snapshots := func( name string ) ( count int ) {
		own , get_err := library.Get( name )
		must( t , get_err )
		must( t , own.Index.Store.Read( func( tx *db.Tx ) ( err error ) {
			all , err := own.Index.Snapshots( tx )
			count = len( all )
			return
		}))
		return
	}
	if snapshots( "Far" ) != 1 { t.Errorf( "%d snapshots" , snapshots( "Far" ) ) }

	made , err := library.MakeMap( far_repo , 3 , quietly )
	must( t , err )
	if made == nil { t.Error( "no map was made" ) }

	// It is away after two tries, and back by itself. After a restart it is
	// known again.
	setup.unplug()
	far := far_repo.Far()
	if far.Look() == nil || far_repo.IsConnected() == false { t.Error( "the first look: it is not there, or gone at once" ) }
	if far.Look() == nil || far_repo.IsConnected() { t.Error( "the second look: it is still there" ) }
	setup.plug()
	must( t , far.Look() )
	if far_repo.IsConnected() == false { t.Error( "it did not come back" ) }
	again := newTestRepo( "Again" , "backups/Far" , "test-only" )
	again.Remote = "nas"
	_ , err = library.Add( again )
	wantStatus( t , 409 , err )
	must( t , library.RemoveImport( added.ID ) )
	must( t , library.Remove( "Far" ) )
	missing := *again
	missing.Path = "backups/none"
	_ , err = library.Add( &missing )
	wantStatus( t , 409 , err )
	again_repo , err := library.Add( again )
	must( t , err )
	_ , err = library.Refresh( again_repo , quietly )
	must( t , err )
	if snapshots( "Again" ) != 1 { t.Errorf( "%d snapshots of Again" , snapshots( "Again" ) ) }

	// To a drive, and back.
	before := cloningNames( t , there )
	to := func( remote string , slot uint32 , folder string ) *WantedMove {
		return &WantedMove{ Repo: "Again" , Remote: remote , Slot: slot , Folder: folder }
	}
	_ , err = library.MoveRepo( to( "" , 2 , "moved/Again" ) )
	must( t , err )
	setup.moves()
	if reflect.DeepEqual( cloningNames( t , setup.slot( "2/moved/Again" ) ) , before ) == false { t.Error( "the files differ on the drive" ) }
	moved , err := library.Get( "Again" )
	must( t , err )
	if movingExists( there ) || moved.IsConnected() == false { t.Error( "the old folder is there, or the repo is not connected" ) }
	_ , err = library.MoveRepo( to( "nas" , 1 , "new/Again" ) )
	must( t , err )
	setup.moves()
	if reflect.DeepEqual( cloningNames( t , setup.remote( "new/Again" ) ) , before ) == false { t.Error( "the files differ on the remote" ) }
	if movingExists( setup.slot( "2/moved/Again" ) ) { t.Error( "the copy on the drive is still there" ) }
	moved , err = library.Get( "Again" )
	must( t , err )
	if moved.IsConnected() == false || moved.Far() == nil { t.Error( "it is not on the remote" ) }
	out := t.TempDir()
	runRestic( t , setup.remote( "new/Again" ) , "restore" , "latest" , "--target" , out )
	restored , err := os.ReadFile( filepath.Join( out , "p/in/there/a.bin" ) )
	must( t , err )
	if bytes.Equal( restored , bytes.Repeat( []byte{ 7 } , 3_000_000 ) ) == false { t.Error( "the restored file differs" ) }
}

func TestSnapshotsAreCopiedIntoARepoOnARemote( t *testing.T ) {
	t.Parallel()
	setup := newCloningSetup( t )
	library := setup.library
	_ , err := library.Create( &FreshRepo{ Name: "Far" , Remote: "nas" , Slot: 1 , Folder: "backups" , Password: "test-only" , AcceptsBackups: false } )
	must( t , err )
	alpha , err := library.Get( "Alpha" )
	must( t , err )
	plan , known , err := PlanCopy( alpha.Index , nil )
	must( t , err )
	count := len( plan )
	part := models.MergePart{ Repo: "Alpha" , Volume: "" , Snapshots: plan }
	copying := &models.Merge{ Kind: models.KindCopy , Target: "Far" , Check: true , Parts: []models.MergePart{ part } , Known: known }
	var id string
	must( t , library.store.Write( func( tx *db.Tx ) ( err error ) {
		added , err := models.AddMerge( tx , copying )
		if err == nil { id = added.ID }
		return
	}))
	_ , err = library.RunMerge( quietly )
	must( t , err )
	var finished *models.Merge
	must( t , library.store.Read( func( tx *db.Tx ) ( err error ) {
		finished , err = models.GetMerge( tx , id )
		return
	}))
	if finished.State != models.StateDone || finished.Problem != "" { t.Errorf( "%v %q" , finished.State , finished.Problem ) }
	for _ , one := range finished.Parts[ 0 ].Snapshots {
		if one.Checked == false || one.Made == "" { t.Error( "a snapshot was not made or checked" ) }
	}
	there := setup.remote( "backups/Far" )
	listed , err := os.ReadDir( filepath.Join( there , "snapshots" ) )
	must( t , err )
	if len( listed ) != count { t.Errorf( "%d snapshots, not %d" , len( listed ) , count ) }
	runRestic( t , there , "check" , "--read-data" )
}

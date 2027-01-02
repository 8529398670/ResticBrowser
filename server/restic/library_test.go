package restic

import (
	errors "errors"
	fmt "fmt"
	io "io"
	os "os"
	exec "os/exec"
	filepath "path/filepath"
	runtime "runtime"
	strings "strings"
	sync "sync"
	testing "testing"

	config "resticbrowser/server/config"
	db "resticbrowser/server/db"
	encryption "resticbrowser/server/encryption"
	index "resticbrowser/server/index"
	models "resticbrowser/server/models"
	refusal "resticbrowser/server/refusal"
	slots "resticbrowser/server/slots"
)

// testRepos is the folder scripts/make_test_repos.sh fills.
func testRepos( t *testing.T ) ( folder string ) {
	t.Helper()
	_ , own , _ , _ := runtime.Caller( 0 )
	folder = filepath.Join( filepath.Dir( own ) , ".." , ".." , ".run" , "test-repos" )
	if _ , err := os.Stat( filepath.Join( folder , "test.pass" ) ); err != nil { t.Skip( "scripts/make_test_repos.sh was not run" ) }
	return
}

func needsRestic( t *testing.T ) {
	t.Helper()
	if _ , err := exec.LookPath( "restic" ); err != nil { t.Skip( "restic is not installed" ) }
}

// clonedRepo copies a test repo to a new place.
func clonedRepo( t *testing.T , name string , to string ) {
	t.Helper()
	from := filepath.Join( testRepos( t ) , name )
	if err := os.MkdirAll( filepath.Dir( to ) , 0o700 ); err != nil { t.Fatal( err ) }
	if out , err := exec.Command( "cp" , "-R" , from , to ).CombinedOutput(); err != nil { t.Fatalf( "%v: %s" , err , out ) }
}

// runRestic runs restic on a repo whose password is that of the test repos.
func runRestic( t *testing.T , folder string , arguments ...string ) ( out string ) {
	t.Helper()
	needsRestic( t )
	command := exec.Command( "restic" , append( []string{ "--repo" , folder , "--no-cache" } , arguments... )... )
	command.Env = append( os.Environ() , "RESTIC_PASSWORD=test-only" )
	raw , err := command.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As( err , &exit ) { t.Fatalf( "restic %v: %s" , arguments , exit.Stderr ) }
		t.Fatal( err )
	}
	out = string( raw )
	return
}

// testPlace is an app of its own: a database, a config and slots.
type testPlace struct {
	folder string
	root   string
	store  *db.Store
	config *config.Config
}

func newPlace( t *testing.T ) ( place *testPlace ) {
	t.Helper()
	place = &testPlace{ folder: t.TempDir() , root: encryption.GenerateKeyHex() , config: &config.Config{ EncryptAtRest: true } }
	store , err := db.OpenPath( filepath.Join( place.folder , "control.db" ) , place.root , true )
	if err != nil { t.Fatal( err ) }
	t.Cleanup( func() { store.Close() } )
	place.store = store
	use_defaults.Do( func() {
		shipped , err := os.ReadFile( "../../config/defaults.yaml" )
		if err != nil { t.Fatal( err ) }
		config.UseEmbedded( shipped , nil )
	})
	defaults , err := config.Defaults()
	if err != nil { t.Fatal( err ) }
	place.config.Restic.Binary = defaults.Restic.Binary
	place.config.Restic.RcloneBinary = defaults.Restic.RcloneBinary
	place.config.Restic.MaxProcesses = defaults.Restic.MaxProcesses
	place.config.Docker.SlotsDir = filepath.Join( place.folder , "slots" )
	return
}

// slot is a path below the slots.
func ( place *testPlace ) slot( below string ) ( folder string ) {
	folder = filepath.Join( place.folder , "slots" , filepath.FromSlash( below ) )
	return
}

// library opens the app's library. It is closed at the end of the test, or
// before, to open it again.
func ( place *testPlace ) library( t *testing.T ) ( library *Library ) {
	t.Helper()
	library = OpenLibrary( place.config , filepath.Join( place.folder , "app" ) , place.root , place.store )
	t.Cleanup( library.Close )
	return
}

func newTestRepo( name string , path string , password string ) ( wanted *NewRepo ) {
	wanted = &NewRepo{ Name: name , Path: path , Password: password , View: "merged" , MissingFiles: "grey" }
	return
}

// wantStatus says the error is a refusal with this status.
func wantStatus( t *testing.T , status int , err error ) {
	t.Helper()
	var refused *refusal.Refusal
	if errors.As( err , &refused ) == false || refused.Status != status { t.Errorf( "got %v, not a %d" , err , status ) }
}

var use_defaults sync.Once

func must( t *testing.T , err error ) {
	t.Helper()
	if err != nil { t.Fatal( err ) }
}

func quietly() {}

func savedRepos( t *testing.T , place *testPlace ) ( count int ) {
	t.Helper()
	must( t , place.store.Read( func( tx *db.Tx ) ( err error ) {
		all , err := models.ListResticRepos( tx )
		count = len( all )
		return
	}))
	return
}

func TestARepoIsAddedFoundAgainAndRemoved( t *testing.T ) {
	t.Parallel()
	needsRestic( t )
	place := newPlace( t )
	clonedRepo( t , "beta" , place.slot( "1/RESTIC/Beta" ) )
	clonedRepo( t , "empty" , place.slot( "1/RESTIC/Empty" ) )
	library := place.library( t )
	if found := len( library.Drives().Repos ); found != 2 { t.Fatalf( "%d repos" , found ) }

	for _ , bad := range []*NewRepo{ newTestRepo( "Beta" , "1/RESTIC/Beta" , "wrong" ) , newTestRepo( "Beta" , "1/RESTIC/Beta" , "test-only\n" ) , newTestRepo( "a/b" , "1/RESTIC/Beta" , "test-only" ) } {
		_ , err := library.Add( bad )
		wantStatus( t , 400 , err )
	}
	for _ , path := range []string{ "1/RESTIC/../RESTIC/Beta" , "../slots/1/RESTIC/Beta" , "2" , "" } {
		_ , err := library.Add( newTestRepo( "Beta" , path , "test-only" ) )
		wantStatus( t , 404 , err )
	}
	if len( library.Repos() ) != 0 || savedRepos( t , place ) != 0 { t.Fatal( "a refused repo was added" ) }

	beta , err := library.Add( newTestRepo( "Beta" , "1/RESTIC/Beta" , "test-only" ) )
	must( t , err )
	_ , err = library.Add( newTestRepo( "beta" , "1/RESTIC/Empty" , "test-only" ) )
	wantStatus( t , 409 , err )
	_ , err = library.Add( newTestRepo( "Again" , "1/RESTIC/Beta" , "test-only" ) )
	wantStatus( t , 409 , err )
	if text := fmt.Sprintf( "%v %+v %#v" , beta.Password() , beta.Password() , beta.Password() ); strings.Contains( text , "test-only" ) { t.Error( "the password shows" ) }
	outcome , err := library.Refresh( beta , quietly )
	must( t , err )
	if outcome.Added != 1 { t.Errorf( "added %d" , outcome.Added ) }
	made , err := library.MakeMap( beta , 7 , quietly )
	must( t , err )
	if made == nil || library.NewestMap( beta ) == nil { t.Error( "no map was made" ) }

	// restic opens it with the typed password.
	var snapshots []index.Snapshot
	must( t , beta.Index.Store.Read( func( tx *db.Tx ) ( err error ) {
		snapshots , err = beta.Index.Snapshots( tx )
		return
	}))
	source , err := filepath.EvalSymlinks( filepath.Join( testRepos( t ) , "src/documents/notes/beta.txt" ) )
	must( t , err )
	dump , err := library.Runner.Dump( &Wanted{ Repo: beta.Folder() , Password: beta.Password() , Snapshot: snapshots[ 0 ].ID , Path: source } )
	must( t , err )
	text , err := io.ReadAll( dump )
	must( t , err )
	dump.Close()
	if string( text ) != "only in beta\n" { t.Errorf( "read %q" , text ) }

	// The drive moves to another slot, and another repo is where it was.
	must( t , os.MkdirAll( place.slot( "4" ) , 0o700 ) )
	must( t , os.Rename( place.slot( "1/RESTIC/Beta" ) , place.slot( "4/moved" ) ) )
	must( t , os.Rename( place.slot( "1/RESTIC/Empty" ) , place.slot( "1/RESTIC/Beta" ) ) )
	if beta.IsConnected() { t.Error( "another repo was taken for it" ) }
	library.Drives()
	wantFolder( t , beta , place.slot( "4/moved" ) )
	library.Close()

	// It is there after a restart, and an unplugged drive is no problem.
	library = place.library( t )
	beta , err = library.Get( "Beta" )
	must( t , err )
	wantFolder( t , beta , place.slot( "4/moved" ) )
	_ , err = library.SetPassword( "Beta" , "wrong" )
	wantStatus( t , 400 , err )
	_ , err = library.SetPassword( "Beta" , "test-only" )
	must( t , err )
	must( t , os.Rename( place.slot( "4" ) , filepath.Join( place.folder , "unplugged" ) ) )
	done , err := library.RefreshAll( quietly )
	must( t , err )
	if done != "nothing new" || beta.Problem() != "" { t.Errorf( "%q, %q" , done , beta.Problem() ) }
	_ , err = library.SetPassword( "Beta" , "test-only" )
	wantStatus( t , 503 , err )

	must( t , library.Remove( "Beta" ) )
	if len( library.Repos() ) != 0 || savedRepos( t , place ) != 0 { t.Error( "it is still there" ) }
	if _ , err = os.Stat( library.indexFile( "Beta" ) ); err == nil { t.Error( "its index is still there" ) }
	if count := len( library.Maps.List() ); count != 1 { t.Errorf( "%d maps" , count ) }
	wantStatus( t , 404 , library.Remove( "Beta" ) )
}

func wantFolder( t *testing.T , own *Repo , wanted string ) {
	t.Helper()
	files := own.Folder()
	if files == nil {
		t.Errorf( "it is not there, and not at %s" , wanted )
		return
	}
	if folder , _ := files.Folder(); folder != wanted { t.Errorf( "it is at %s, not %s" , folder , wanted ) }
}

func TestARepoOfTheConfigIsChangedThereOnly( t *testing.T ) {
	t.Parallel()
	place := newPlace( t )
	folder := testRepos( t )
	place.config.Restic.Repos = []string{ fmt.Sprintf( `{"name":"Empty","path":%q,"password_file":%q}` , filepath.Join( folder , "empty" ) , filepath.Join( folder , "test.pass" ) ) }
	library := place.library( t )
	if len( library.Repos() ) != 1 { t.Fatalf( "%d repos" , len( library.Repos() ) ) }
	wantStatus( t , 409 , library.Remove( "Empty" ) )
	_ , err := library.SetPassword( "Empty" , "x" )
	wantStatus( t , 409 , err )
	for _ , wanted := range []struct{ hours int64 ; begins string }{ { 24 , "Empty: " } , { 24 , "nothing new" } , { 0 , "off" } } {
		done , err := library.MakeDueMaps( wanted.hours , 7 , quietly )
		must( t , err )
		if strings.HasPrefix( done , wanted.begins ) == false { t.Errorf( "%q does not begin with %q" , done , wanted.begins ) }
	}
}

func TestANewRepoIsMadeOnADriveAndAcceptsBackups( t *testing.T ) {
	t.Parallel()
	needsRestic( t )
	place := newPlace( t )
	must( t , os.MkdirAll( place.slot( "2/Other" ) , 0o700 ) )
	must( t , os.WriteFile( place.slot( "2/file" ) , nil , 0o600 ) )
	library := place.library( t )
	create := func( name string , slot uint32 , folder string ) ( own *Repo , err error ) {
		own , err = library.Create( &FreshRepo{ Name: name , Slot: slot , Folder: folder , Password: "made here" , AcceptsBackups: true } )
		return
	}
	refused := func( status int , name string , slot uint32 , folder string ) {
		t.Helper()
		_ , err := create( name , slot , folder )
		wantStatus( t , status , err )
	}
	refused( 503 , "Desk" , 3 , "" )
	for _ , folder := range []string{ "../1" , ".hidden" , "a/b/c/d" , "file" } { refused( 400 , "Desk" , 2 , folder ) }
	refused( 409 , "Other" , 2 , "" )
	refused( 400 , "a/b" , 2 , "" )
	if runtime.GOOS != "windows" {
		must( t , os.Symlink( place.folder , place.slot( "2/link" ) ) )
		refused( 400 , "Desk" , 2 , "link" )
	}

	desk , err := create( "Desk" , 2 , "backups/computers" )
	must( t , err )
	files , err := desk.FolderToAddTo()
	must( t , err )
	if folder , _ := files.Folder(); folder != place.slot( "2/backups/computers/Desk" ) { t.Errorf( "it is at %s" , folder ) }
	refused( 409 , "desk" , 2 , "" )
	outcome , err := library.Refresh( desk , quietly )
	must( t , err )
	if outcome == nil { t.Error( "it was not scanned" ) }
	must( t , library.SetAcceptsBackups( "Desk" , false ) )
	_ , err = desk.FolderToAddTo()
	wantStatus( t , 409 , err )
	must( t , library.SetAcceptsBackups( "Desk" , true ) )
	library.Close()

	// After a restart it is as it was.
	library = place.library( t )
	desk , err = library.Get( "Desk" )
	must( t , err )
	if desk.AcceptsBackups() == false || slots.Look( place.slot( "" ) ).Slots[ 0 ].TakesRepos == false { t.Error( "it takes no backups after a restart" ) }
}

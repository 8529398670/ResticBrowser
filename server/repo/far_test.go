package repo

import (
	bytes "bytes"
	errors "errors"
	io "io"
	net_http "net/http"
	os "os"
	exec "os/exec"
	filepath "path/filepath"
	strings "strings"
	sync "sync"
	testing "testing"
	time "time"

	encryption "resticbrowser/server/encryption"
	linkmsg "resticbrowser/server/linkmsg"
	refusal "resticbrowser/server/refusal"
	remote "resticbrowser/server/remote"
	repostore "resticbrowser/server/repostore"
)

const farFolder = "backups/mine"

// newFar is a Far over a fake remote, with this app's own folder in a temp one.
func newFar( t *testing.T ) ( far *Far , fake *fakeRemote , own string ) {
	t.Helper()
	fake = newFake( t )
	own = t.TempDir()
	far = NewFar( fake , "remote1" , farFolder , own )
	return
}

// withRepo puts a config on the remote, and has the Far look at it.
func withRepo( t *testing.T , far *Far , fake *fakeRemote ) {
	t.Helper()
	fake.put( t , farFolder + "/config" , []byte( "sealed config" ) )
	if err := far.Look() ; err != nil { t.Fatal( err ) }
}

func refusalOf( err error ) ( refused *refusal.Refusal ) {
	errors.As( err , &refused )
	return
}

func expectStatus( t *testing.T , err error , status int ) {
	t.Helper()
	if refused := refusalOf( err ) ; refused == nil || refused.Status != status { t.Errorf( "wanted a %d, got %v" , status , err ) }
}

func TestFarIsNamedByItsRemoteAndFolder( t *testing.T ) {
	far , _ , _ := newFar( t )
	if far.String() != "remote1:backups/mine" { t.Errorf( "got %q" , far.String() ) }
	if far.Cache() == "" || strings.HasSuffix( far.Cache() , "cache" ) == false { t.Errorf( "cache %q" , far.Cache() ) }
}

func TestAddHoldsEntersLooksAllowsAndSendsInThatOrder( t *testing.T ) {
	far , fake , own := newFar( t )
	withRepo( t , far , fake )
	content := []byte( "some pack" )
	name := nameFor( t , "data" , content )
	var events []string
	fake.before = func( call string ) {
		if call == "stat" {
			// The file is held here, whole, before the remote is asked about it.
			held , _ := os.ReadDir( filepath.Join( own , "sending" ) )
			if len( held ) != 1 { t.Errorf( "%d files held at the stat" , len( held ) ) }
		}
		if call == "stat" || call == "send" { events = append( events , call ) }
	}
	added , err := far.Add( name , bytes.NewReader( content ) , func() error { events = append( events , "allow" ) ; return nil } )
	if err != nil { t.Fatal( err ) }
	if added.Known || added.Size != uint64( len( content ) ) { t.Errorf( "added %+v" , added )  }
	if strings.Join( events , "," ) != "stat,allow,send" { t.Errorf( "order %v" , events ) }
	if got , _ := os.ReadFile( fake.path( farFolder + "/" + name.Below() ) ) ; bytes.Equal( got , content ) == false { t.Errorf( "the remote has %q" , got ) }
	// What was held is gone.
	if held , _ := os.ReadDir( filepath.Join( own , "sending" ) ) ; len( held ) != 0 { t.Errorf( "%d files left held" , len( held ) ) }
}

func TestAFileOfTheSameSizeIsKnownAndNotAllowedOrSentAgain( t *testing.T ) {
	far , fake , _ := newFar( t )
	withRepo( t , far , fake )
	content := []byte( "some pack" )
	name := nameFor( t , "data" , content )
	fake.put( t , farFolder + "/" + name.Below() , content )
	allowed := false
	added , err := far.Add( name , bytes.NewReader( content ) , func() error { allowed = true ; return nil } )
	if err != nil { t.Fatal( err ) }
	if added.Known == false || added.Size != 0 { t.Errorf( "added %+v" , added ) }
	if allowed || fake.count( "send" ) != 0 { t.Error( "a known file was allowed or sent" ) }
}

func TestAFileOfAnotherSizeIsAConflictAndNotAllowedOrSent( t *testing.T ) {
	far , fake , _ := newFar( t )
	withRepo( t , far , fake )
	content := []byte( "some pack" )
	name := nameFor( t , "data" , content )
	fake.put( t , farFolder + "/" + name.Below() , []byte( "other" ) )
	allowed := false
	_ , err := far.Add( name , bytes.NewReader( content ) , func() error { allowed = true ; return nil } )
	expectStatus( t , err , 409 )
	if err == nil || err.Error() != "the repo has another file by this name" { t.Errorf( "got %v" , err ) }
	if allowed || fake.count( "send" ) != 0 { t.Error( "a conflicting file was allowed or sent" ) }
}

func TestAFileThatAllowRefusesIsNotSent( t *testing.T ) {
	far , fake , own := newFar( t )
	withRepo( t , far , fake )
	content := []byte( "some pack" )
	name := nameFor( t , "index" , content )
	_ , err := far.Add( name , bytes.NewReader( content ) , func() error { return refusal.Conflict( "not now" ) } )
	expectStatus( t , err , 409 )
	if fake.count( "send" ) != 0 { t.Error( "it was sent" ) }
	if held , _ := os.ReadDir( filepath.Join( own , "sending" ) ) ; len( held ) != 0 { t.Errorf( "%d files left held" , len( held ) ) }
}

func TestAFileWithoutTheHashOfItsNameIsNotSent( t *testing.T ) {
	far , fake , _ := newFar( t )
	withRepo( t , far , fake )
	name := nameFor( t , "data" , []byte( "one thing" ) )
	_ , err := far.Add( name , strings.NewReader( "another thing" ) , func() error { return nil } )
	if err == nil { t.Fatal( "a file with the wrong hash was taken" ) }
	if fake.count( "stat" ) != 0 || fake.count( "send" ) != 0 { t.Error( "the remote was asked about it" ) }
}

func TestAddRefusesWhatItShould( t *testing.T ) {
	far , fake , _ := newFar( t )
	content := []byte( "a key" )
	// Not connected: no repo has been seen there.
	_ , err := far.Add( nameFor( t , "data" , content ) , bytes.NewReader( content ) , func() error { return nil } )
	expectStatus( t , err , 503 )
	withRepo( t , far , fake )
	// A key is another way into the repo.
	_ , err = far.Add( nameFor( t , "keys" , content ) , bytes.NewReader( content ) , func() error { return nil } )
	expectStatus( t , err , 400 )
	// Almost full: everything but a lock.
	low := uint64( 1 << 20 )
	fake.free , fake.total = &low , &low
	far.lock.Lock() ; far.seen.free = &low ; far.lock.Unlock()
	_ , err = far.Add( nameFor( t , "data" , content ) , bytes.NewReader( content ) , func() error { return nil } )
	expectStatus( t , err , 413 )
	if err.Error() != "remote1 is almost full" { t.Errorf( "got %v" , err ) }
	if _ , err = far.Add( nameFor( t , "locks" , content ) , bytes.NewReader( content ) , func() error { return nil } ) ; err != nil { t.Errorf( "a lock was refused: %v" , err ) }
}

func TestTwoAddsOfOneFileSendItOnce( t *testing.T ) {
	far , fake , _ := newFar( t )
	withRepo( t , far , fake )
	fake.slow = 50 * time.Millisecond
	content := []byte( "one pack, twice" )
	name := nameFor( t , "data" , content )
	var group sync.WaitGroup
	results := make( []repostore.Added , 2 )
	for index := range results {
		group.Add( 1 )
		go func() {
			defer group.Done()
			added , err := far.Add( name , bytes.NewReader( content ) , func() error { return nil } )
			if err != nil { t.Error( err ) }
			results[ index ] = added
		}()
	}
	group.Wait()
	if fake.count( "send" ) != 1 { t.Errorf( "sent %d times" , fake.count( "send" ) ) }
	if results[ 0 ].Known == results[ 1 ].Known { t.Errorf( "results %+v" , results ) }
}

func TestACallIsTriedAgainAfterAPause( t *testing.T ) {
	slept := noSleep( t )
	far , fake , _ := newFar( t )
	fake.put( t , farFolder + "/keys/" + strings.Repeat( "a" , 64 ) , []byte( "x" ) )
	fake.fail = 2
	found , err := far.List( repostore.Key )
	if err != nil || len( found ) != 1 { t.Fatalf( "got %v , %v" , found , err ) }
	if len( *slept ) != 2 || ( *slept )[ 0 ] != 2 * time.Second || ( *slept )[ 1 ] != 8 * time.Second { t.Errorf( "pauses %v" , *slept ) }
}

func TestACallThatKeepsFailingIsUnavailable( t *testing.T ) {
	slept := noSleep( t )
	far , fake , _ := newFar( t )
	fake.fail = 100
	_ , err := far.Size( nameFor( t , "data" , []byte( "x" ) ) )
	expectStatus( t , err , 503 )
	if err.Error() != "the remote failed: connection broke" { t.Errorf( "got %v" , err ) }
	// Three tries, two pauses.
	if fake.count( "stat" ) != 3 || len( *slept ) != 2 { t.Errorf( "%d tries, pauses %v" , fake.count( "stat" ) , *slept ) }
}

func TestAMissingFileIsNotTriedAgain( t *testing.T ) {
	slept := noSleep( t )
	far , fake , _ := newFar( t )
	fake.gone = true
	_ , err := far.ReadAll( nameFor( t , "data" , []byte( "x" ) ) )
	expectStatus( t , err , 404 )
	if err.Error() != "the repo has no such file" { t.Errorf( "got %v" , err ) }
	if fake.count( "open" ) != 1 || len( *slept ) != 0 { t.Errorf( "%d tries, pauses %v" , fake.count( "open" ) , *slept ) }
}

func TestSizeOfAFileThatIsNotThereIsNotFound( t *testing.T ) {
	far , _ , _ := newFar( t )
	_ , err := far.Size( nameFor( t , "data" , []byte( "x" ) ) )
	expectStatus( t , err , 404 )
}

func TestListGivesIdsByNameWithoutDoublesOrOtherFiles( t *testing.T ) {
	far , fake , _ := newFar( t )
	b , a := strings.Repeat( "b" , 64 ) , strings.Repeat( "a" , 64 )
	fake.put( t , farFolder + "/data/bb/" + b , []byte( "12" ) )
	fake.put( t , farFolder + "/data/aa/" + a , []byte( "1" ) )
	fake.put( t , farFolder + "/data/aa/" + a + ".partial" , []byte( "1" ) )
	fake.put( t , farFolder + "/data/readme.txt" , []byte( "1" ) )
	// Another of one name: Google Drive can have two.
	fake.put( t , farFolder + "/data/cc/" + a , []byte( "123" ) )
	found , err := far.List( repostore.Data )
	if err != nil { t.Fatal( err ) }
	if len( found ) != 2 || found[ 0 ].Name != a || found[ 0 ].Size != 1 || found[ 1 ].Name != b || found[ 1 ].Size != 2 { t.Errorf( "got %v" , found ) }
	// A folder that is not there lists nothing.
	empty , err := far.List( repostore.Snapshot )
	if err != nil || empty == nil || len( empty ) != 0 { t.Errorf( "got %v , %v" , empty , err ) }
	_ , err = far.List( repostore.Config )
	expectStatus( t , err , 400 )
}

func TestReadGivesAPartOfAFile( t *testing.T ) {
	far , fake , _ := newFar( t )
	content := []byte( "0123456789" )
	name := nameFor( t , "data" , content )
	fake.put( t , farFolder + "/" + name.Below() , content )
	from := func( offset uint64 , length *uint64 ) ( text string , size uint64 ) {
		part , err := far.Read( name , offset , length )
		if err != nil { t.Fatal( err ) }
		defer part.Close()
		got , err := io.ReadAll( part )
		if err != nil { t.Fatal( err ) }
		return string( got ) , part.Size
	}
	three := uint64( 3 )
	if text , size := from( 2 , &three ) ; text != "234" || size != 3 { t.Errorf( "got %q %d" , text , size ) }
	if text , size := from( 4 , nil ) ; text != "456789" || size != 6 { t.Errorf( "got %q %d" , text , size ) }
	if text , size := from( 10 , nil ) ; text != "" || size != 0 { t.Errorf( "got %q %d" , text , size ) }
	_ , err := far.Read( name , 11 , nil )
	expectStatus( t , err , 400 )
	// Nothing to read asks nothing of the remote.
	before := fake.count( "open" )
	zero := uint64( 0 )
	from( 3 , &zero )
	if fake.count( "open" ) != before { t.Error( "an empty part was opened" ) }
}

func TestAPartWhoseSourceEndsEarlyIsAnError( t *testing.T ) {
	far , fake , _ := newFar( t )
	name := nameFor( t , "data" , []byte( "x" ) )
	fake.put( t , farFolder + "/" + name.Below() , []byte( "0123456789" ) )
	twenty := uint64( 20 )
	part , err := far.Read( name , 0 , &twenty )
	if err != nil { t.Fatal( err ) }
	defer part.Close()
	got , err := io.ReadAll( part )
	if string( got ) != "0123456789" || errors.Is( err , io.ErrUnexpectedEOF ) == false { t.Errorf( "got %q , %v" , got , err ) }
	// Whole, it is no error.
	ten := uint64( 10 )
	whole , _ := far.Read( name , 0 , &ten )
	if got , err = io.ReadAll( whole ) ; err != nil || len( got ) != 10 { t.Errorf( "got %q , %v" , got , err ) }
}

func TestAPartNeverGivesMoreThanItsSize( t *testing.T ) {
	part := newPart( 4 , strings.NewReader( "0123456789" ) , nil )
	got , err := io.ReadAll( part )
	if string( got ) != "0123" || err != nil { t.Errorf( "got %q , %v" , got , err ) }
	short := newPart( 4 , strings.NewReader( "01" ) , nil )
	got , err = io.ReadAll( short )
	if string( got ) != "01" || err != io.ErrUnexpectedEOF { t.Errorf( "got %q , %v" , got , err ) }
	if count , err := newPart( 4 , strings.NewReader( "01" ) , nil ).Read( nil ) ; count != 0 || err != nil { t.Errorf( "empty read: %d %v" , count , err ) }
}

func TestWholeGivesContentOnlyWithTheHashOfItsName( t *testing.T ) {
	far , fake , _ := newFar( t )
	content := []byte( "a snapshot" )
	name := nameFor( t , "snapshots" , content )
	fake.put( t , farFolder + "/" + name.Below() , content )
	got , err := far.Whole( name )
	if err != nil || bytes.Equal( got , content ) == false { t.Errorf( "got %q , %v" , got , err ) }
	if sound , err := far.IsSound( name ) ; sound == false || err != nil { t.Errorf( "sound %v , %v" , sound , err ) }
	fake.put( t , farFolder + "/" + name.Below() , []byte( "damaged" ) )
	got , err = far.Whole( name )
	if got != nil || err != nil { t.Errorf( "got %q , %v" , got , err ) }
	if sound , _ := far.IsSound( name ) ; sound { t.Error( "a damaged file is sound" ) }
}

func TestLookSeesTheRepoAndItsSpace( t *testing.T ) {
	far , fake , _ := newFar( t )
	total , free := uint64( 100 << 30 ) , uint64( 40 << 30 )
	fake.total , fake.free = &total , &free
	if _ , there := far.Fingerprint() ; there { t.Error( "a repo was there before any look" ) }
	withRepo( t , far , fake )
	if got , there := far.Fingerprint() ; there == false || got != encryption.Sha256Hex( "sealed config" ) { t.Errorf( "fingerprint %q" , got ) }
	if far.Problem() != "" { t.Errorf( "problem %q" , far.Problem() ) }
	if got , left := far.Space() ; got == nil || *got != total || left == nil || *left != free { t.Errorf( "space %v %v" , got , left ) }
	// The space is asked for only every ten minutes.
	far.Look()
	if fake.count( "space" ) != 1 { t.Errorf( "asked %d times" , fake.count( "space" ) ) }
}

func TestALookWithNoConfigMeansNoRepo( t *testing.T ) {
	far , fake , _ := newFar( t )
	withRepo( t , far , fake )
	os.Remove( fake.path( farFolder + "/config" ) )
	err := far.Look()
	if !remote.IsMissing( err ) { t.Errorf( "got %v" , err ) }
	if _ , there := far.Fingerprint() ; there { t.Error( "the repo is still there" ) }
	if far.Problem() != "there is no repo in that folder" { t.Errorf( "problem %q" , far.Problem() ) }
	// An empty or huge config is no config.
	fake.put( t , farFolder + "/config" , nil )
	if err = far.Look() ; remote.IsMissing( err ) == false { t.Errorf( "empty: %v" , err ) }
	fake.put( t , farFolder + "/config" , make( []byte , configLimit + 1 ) )
	if err = far.Look() ; remote.IsMissing( err ) == false { t.Errorf( "huge: %v" , err ) }
}

func TestARepoIsKeptThroughOneFailureButNotTwo( t *testing.T ) {
	far , fake , _ := newFar( t )
	withRepo( t , far , fake )
	fake.lock.Lock() ; fake.fail = 1 ; fake.lock.Unlock()
	if err := far.Look() ; err == nil { t.Fatal( "no failure" ) }
	if _ , there := far.Fingerprint() ; there == false { t.Error( "one failure lost the repo" ) }
	if far.Problem() != "connection broke" { t.Errorf( "problem %q" , far.Problem() ) }
	fake.lock.Lock() ; fake.fail = 1 ; fake.lock.Unlock()
	far.Look()
	if _ , there := far.Fingerprint() ; there { t.Error( "two failures kept the repo" ) }
	// It is seen again once the remote answers, and the failures start over.
	if err := far.Look() ; err != nil { t.Fatal( err ) }
	if _ , there := far.Fingerprint() ; there == false { t.Error( "the repo did not come back" ) }
}

func TestLookIfDueAsksLessOftenOfARemoteThatDoesNotAnswer( t *testing.T ) {
	far , fake , _ := newFar( t )
	far.LookIfDue()
	if fake.count( "open" ) != 1 { t.Fatalf( "asked %d times" , fake.count( "open" ) ) }
	// One failure: asked again at once. Two: wait a minute.
	far.LookIfDue()
	if fake.count( "open" ) != 2 { t.Errorf( "asked %d times" , fake.count( "open" ) ) }
	far.LookIfDue()
	if fake.count( "open" ) != 2 { t.Errorf( "asked %d times after the pause began" , fake.count( "open" ) ) }
}

func TestLookForRepoTakesNoRepoForAnAnswer( t *testing.T ) {
	slept := noSleep( t )
	far , fake , _ := newFar( t )
	if err := far.LookForRepo() ; err != nil { t.Errorf( "got %v" , err ) }
	fake.put( t , farFolder + "/config" , []byte( "c" ) )
	if err := far.LookForRepo() ; err != nil { t.Errorf( "got %v" , err ) }
	if _ , there := far.Fingerprint() ; there == false { t.Error( "not seen" ) }
	fake.lock.Lock() ; fake.fail = 1 ; fake.lock.Unlock()
	if err := far.LookForRepo() ; err != nil || len( *slept ) != 1 { t.Errorf( "got %v , pauses %v" , err , *slept ) }
}

func TestExistsSaysSomethingIsInTheFolder( t *testing.T ) {
	far , fake , _ := newFar( t )
	if there , err := far.Exists() ; there || err != nil { t.Errorf( "got %v , %v" , there , err ) }
	fake.put( t , farFolder + "/x" , []byte( "x" ) )
	if there , err := far.Exists() ; there == false || err != nil { t.Errorf( "got %v , %v" , there , err ) }
	slept := noSleep( t )
	fake.lock.Lock() ; fake.fail = 100 ; fake.lock.Unlock()
	if _ , err := far.Exists() ; err == nil || len( *slept ) != 2 { t.Errorf( "got %v" , err ) }
}

func TestRemoveLockRemovesOnlyLocks( t *testing.T ) {
	far , fake , _ := newFar( t )
	lock := nameFor( t , "locks" , []byte( "lock" ) )
	fake.put( t , farFolder + "/" + lock.Below() , []byte( "lock" ) )
	data := nameFor( t , "data" , []byte( "data" ) )
	fake.put( t , farFolder + "/" + data.Below() , []byte( "data" ) )
	expectStatus( t , far.RemoveLock( data ) , 400 )
	if err := far.RemoveLock( lock ) ; err != nil { t.Fatal( err ) }
	if _ , err := os.Stat( fake.path( farFolder + "/" + lock.Below() ) ) ; err == nil { t.Error( "the lock is still there" ) }
	if _ , err := os.Stat( fake.path( farFolder + "/" + data.Below() ) ) ; err != nil { t.Error( "the data went" ) }
}

func TestRemoveFoldersRemovesWhatRcloneCallsAFileUntilItIsWhole( t *testing.T ) {
	far , fake , _ := newFar( t )
	id := strings.Repeat( "c" , 64 )
	fake.put( t , farFolder + "/data/cc/" + id + ".partial" , []byte( "half" ) )
	fake.put( t , farFolder + "/config.partial" , []byte( "half" ) )
	fake.put( t , farFolder + "/data/cc/" + id + ".2" + ".partial" , []byte( "half" ) )
	fake.put( t , farFolder + "/notes.partial" , []byte( "not restic's" ) )
	fake.put( t , farFolder + "/readme.txt" , []byte( "not restic's" ) )
	os.MkdirAll( fake.path( farFolder + "/index/empty" ) , 0o755 )
	left , err := far.RemoveFolders()
	if err != nil { t.Fatal( err ) }
	if left != 2 { t.Errorf( "%d left" , left ) }
	for _ , gone := range [ ]string{ "/data" , "/config.partial" , "/index" } {
		if _ , err := os.Stat( fake.path( farFolder + gone ) ) ; err == nil { t.Errorf( "%s is still there" , gone ) }
	}
	for _ , kept := range [ ]string{ "/notes.partial" , "/readme.txt" } {
		if _ , err := os.Stat( fake.path( farFolder + kept ) ) ; err != nil { t.Errorf( "%s went" , kept ) }
	}
	// Where the folder is gone already, nothing is left.
	os.RemoveAll( fake.path( farFolder ) )
	if left , err = far.RemoveFolders() ; left != 0 || err != nil { t.Errorf( "got %d , %v" , left , err ) }
}

func TestACopyIsMadeOfFilesThenAConfig( t *testing.T ) {
	far , fake , _ := newFar( t )
	content := []byte( "copied" )
	name := nameFor( t , "data" , content )
	if err := far.AddToCopy( name , content ) ; err != nil { t.Fatal( err ) }
	if got , _ := os.ReadFile( fake.path( farFolder + "/" + name.Below() ) ) ; bytes.Equal( got , content ) == false { t.Errorf( "got %q" , got ) }
	// A file that is there with another size stops the copy.
	fake.put( t , farFolder + "/" + name.Below() , []byte( "other" ) )
	expectStatus( t , far.AddToCopy( name , content ) , 409 )
	if err := far.RemoveFromCopy( name ) ; err != nil { t.Fatal( err ) }
	if err := far.AddConfig( []byte( "the config" ) ) ; err != nil { t.Fatal( err ) }
	if got , _ := os.ReadFile( fake.path( farFolder + "/config" ) ) ; string( got ) != "the config" { t.Errorf( "config %q" , got ) }
	if _ , there := far.Fingerprint() ; there == false { t.Error( "the repo was not looked at once it was whole" ) }
}

func TestAddConfigNotesAConfigThatDoesNotReadBack( t *testing.T ) {
	far , fake , own := newFar( t )
	fake.before = func( call string ) {
		// The remote changes what it was sent.
		if call == "open" { os.WriteFile( fake.path( farFolder + "/config" ) , []byte( "changed" ) , 0o644 ) }
	}
	err := far.AddConfig( []byte( "the config" ) )
	if err == nil || err.Error() != "the config did not read back as it was written" { t.Errorf( "got %v" , err ) }
	if held , _ := os.ReadDir( filepath.Join( own , "sending" ) ) ; len( held ) != 0 { t.Errorf( "%d files left held" , len( held ) ) }
}

func TestAFarRepoIsReadOnlyWhenItsLinkSharesItSo( t *testing.T ) {
	fake := newFake( t )
	far := NewFar( fake , linkmsg.Prefix + "abc" , "repo" , t.TempDir() )
	fake.linked = "My Other Server"
	fake.shared = &linkmsg.Shared{ Repo: "repo" , CanAdd: false }
	err := far.CheckWritable()
	expectStatus( t , err , 409 )
	if err.Error() != "My Other Server shares this repo to read only" { t.Errorf( "got %v" , err ) }
	fake.shared = nil
	expectStatus( t , far.CheckWritable() , 409 )
	fake.shared = &linkmsg.Shared{ Repo: "repo" , CanAdd: true }
	if err = far.CheckWritable() ; err != nil { t.Errorf( "got %v" , err ) }
	// A remote of the owner's own is no link.
	own , _ , _ := newFar( t )
	if err = own.CheckWritable() ; err != nil { t.Errorf( "got %v" , err ) }
	if far.IsLinked() == false || own.IsLinked() { t.Error( "links are not told from other remotes" ) }
	if far.RemoteName() != "My Other Server" || own.RemoteName() != "remote1" { t.Errorf( "names %q %q" , far.RemoteName() , own.RemoteName() ) }
}

func TestFarsOverlapWhenOneIsInTheOther( t *testing.T ) {
	fake := newFake( t )
	make_far := func( remote string , folder string ) *Far { return NewFar( fake , remote , folder , "" ) }
	a := make_far( "r" , "backups/mine" )
	if a.Is( make_far( "r" , "backups/mine" ) ) == false || a.Is( make_far( "s" , "backups/mine" ) ) || a.Is( make_far( "r" , "backups" ) ) { t.Error( "Is" ) }
	for _ , test := range [ ]struct{ remote string ; folder string ; overlaps bool }{
		{ "r" , "backups/mine" , true } , { "r" , "backups" , true } , { "r" , "backups/mine/more" , true } ,
		{ "r" , "backups/min" , false } , { "r" , "other" , false } , { "s" , "backups/mine" , false } ,
	} {
		if got := a.Overlaps( make_far( test.remote , test.folder ) ) ; got != test.overlaps { t.Errorf( "%s:%s is %v" , test.remote , test.folder , got ) }
	}
}

func TestSweepFarRemovesWhatWasOnItsWay( t *testing.T ) {
	own := t.TempDir()
	os.MkdirAll( filepath.Join( own , "sending" ) , 0o755 )
	os.WriteFile( filepath.Join( own , "sending" , "left" ) , []byte( "x" ) , 0o644 )
	os.MkdirAll( filepath.Join( own , "cache" ) , 0o755 )
	SweepFar( own )
	if _ , err := os.Stat( filepath.Join( own , "sending" ) ) ; err == nil { t.Error( "sending is still there" ) }
	if _ , err := os.Stat( filepath.Join( own , "cache" ) ) ; err != nil { t.Error( "the cache went" ) }
}

func TestTellResticGoesToTheRemotes( t *testing.T ) {
	far , _ , _ := newFar( t )
	command := exec.Command( "restic" )
	if err := far.TellRestic( command ) ; err != nil || command.Args[ len( command.Args ) - 1 ] != "rclone:remote1:backups/mine" { t.Errorf( "got %v , %v" , command.Args , err ) }
}

func TestAWordedErrorIsNotFoundOrUnavailable( t *testing.T ) {
	expectStatus( t , worded( &remote.Failed{ Message: "x" , IsMissing: true } ) , net_http.StatusNotFound )
	expectStatus( t , worded( &remote.Failed{ Message: "x" } ) , net_http.StatusServiceUnavailable )
	other := errors.New( "other" )
	if worded( other ) != other || worded( nil ) != nil { t.Error( "another error was changed" ) }
}

package routes

import (
	bufio "bufio"
	tls "crypto/tls"
	errors "errors"
	fmt "fmt"
	io "io"
	net "net"
	http "net/http"
	os "os"
	exec "os/exec"
	filepath "path/filepath"
	strings "strings"
	testing "testing"
	fstest "testing/fstest"
	time "time"

	fiber "github.com/gofiber/fiber/v3"

	changes "resticbrowser/server/changes"
	clients "resticbrowser/server/clients"
	config "resticbrowser/server/config"
	db "resticbrowser/server/db"
	encryption "resticbrowser/server/encryption"
	language "resticbrowser/server/language"
	linkmsg "resticbrowser/server/linkmsg"
	linkport "resticbrowser/server/linkport"
	middleware "resticbrowser/server/middleware"
	models "resticbrowser/server/models"
	refusals "resticbrowser/server/refusal"
	remotes "resticbrowser/server/remotes"
	repostore "resticbrowser/server/repostore"
	restic "resticbrowser/server/restic"
	security "resticbrowser/server/security"
	static "resticbrowser/server/static"
)

// Two servers, each with its own link port and its own data, on this computer.

type linkedServer struct {
	t       *testing.T
	folder  string
	library *restic.Library
	store   *db.Store
	port    *linkport.Port
	app     *fiber.App
}

func newLinkedServer( t *testing.T ) ( server *linkedServer ) {
	t.Helper()
	free , err := net.Listen( "tcp" , "127.0.0.1:0" )
	if err != nil { t.Fatal( err ) }
	number := free.Addr().( *net.TCPAddr ).Port
	free.Close()
	server = &linkedServer{ t: t , folder: t.TempDir() }
	defaults := testDefaults( t )
	cfg := &config.Config{
		ProjectName: "Test" , DatabasePath: filepath.Join( server.folder , "state" , "test.db" ) , AppDir: filepath.Join( server.folder , "state" ),
		SecretKey: strings.Repeat( "ab" , 32 ) , CookieName: "session" , SessionTTL: time.Hour , EncryptAtRest: true , BodyLimit: 1 << 20,
		RateLimitMax: 10000 , RateLimitClientMax: 10000 , RateLimitWindow: time.Minute,
	}
	cfg.Restic.Binary , cfg.Restic.RcloneBinary , cfg.Restic.MaxProcesses = defaults.Restic.Binary , defaults.Restic.RcloneBinary , defaults.Restic.MaxProcesses
	cfg.Docker = config.DockerConfig{ SlotsDir: filepath.Join( server.folder , "slots" ) , LinkAddress: "127.0.0.1" , LinkPort: number }
	for _ , one := range []string{ "state" , "slots/1" } {
		if err := os.MkdirAll( filepath.Join( server.folder , one ) , 0o700 ); err != nil { t.Fatal( err ) }
	}
	manager , _ , _ := testInstance( t , cfg )
	static_server , _ := static.New( fstest.MapFS{ "index.html": { Data: []byte( "index" ) } } )
	settings := config.NewStaticHolder( cfg )
	lang , err := language.Parse( readConfig( t , "language.yaml" ) )
	if err != nil { t.Fatal( err ) }
	handlers := New( manager , settings , security.New( manager , settings ) , lang , static_server , "test" )
	handlers.Changes = changes.New( 8 )
	server.store = manager.Control()
	server.library = restic.OpenLibrary( cfg , cfg.AppDir , cfg.SecretKey , server.store )
	t.Cleanup( server.library.Close )
	handlers.Library , handlers.Clients = server.library , clients.NewHub()
	handlers.Runs = &clients.Runs{ Hub: handlers.Clients , Store: server.store , Library: server.library , ReposChanged: func() {} , ClientsChanged: func() {} }
	server.app = fiber.New( fiber.Config{ BodyLimit: cfg.BodyLimit , StreamRequestBody: true , DisablePreParseMultipartForm: true } )
	server.app.Use( middleware.BodyLimit( cfg.BodyLimit ) )
	handlers.Register( server.app )
	server.port , err = linkport.Open( settings , server.links() , server.store , server.app.Handler() )
	if err != nil { t.Fatal( err ) }
	t.Cleanup( server.port.Close )
	return
}

func testDefaults( t *testing.T ) ( defaults *config.File ) {
	t.Helper()
	config.UseEmbedded( readConfig( t , "defaults.yaml" ) , nil )
	defaults , err := config.Defaults()
	if err != nil { t.Fatal( err ) }
	return
}

func ( server *linkedServer ) links() ( links *remotes.Links ) { return server.library.Remotes.Links }

func ( server *linkedServer ) id() ( id string ) {
	own , err := server.links().Own()
	if err != nil { server.t.Fatal( err ) }
	return own.ID
}

// place is what this one calls the repos of that one.
func ( server *linkedServer ) place() ( place string ) { return linkmsg.Prefix + server.id() }

func ( server *linkedServer ) slot( below string ) ( path string ) { return filepath.Join( server.folder , "slots" , "1" , below ) }

func ( server *linkedServer ) ok( err error ) {
	server.t.Helper()
	if err != nil { server.t.Fatal( err ) }
}

// addTestRepo adds a repo with the snapshots of a test repo.
func ( server *linkedServer ) addTestRepo( of string , name string ) {
	server.t.Helper()
	cloneTestRepo( server.t , of , server.slot( name ) )
	_ , err := server.library.Add( &restic.NewRepo{ Name: name , Path: "1/" + name , Password: "test-only" , View: "merged" , MissingFiles: "grey" } )
	server.ok( err )
}

func cloneTestRepo( t *testing.T , of string , to string ) {
	t.Helper()
	from := filepath.Join( "../../.run/test-repos" , of )
	if _ , err := os.Stat( from ); err != nil { t.Skip( "scripts/make_test_repos.sh was not run" ) }
	if _ , err := exec.LookPath( "restic" ); err != nil { t.Skip( "restic is not installed" ) }
	if out , err := exec.Command( "cp" , "-R" , from , to ).CombinedOutput(); err != nil { t.Fatalf( "%v: %s" , err , out ) }
}

func onTestRepo( t *testing.T , folder string , arguments ...string ) {
	t.Helper()
	command := exec.Command( "restic" , append( []string{ "--repo" , folder , "--no-cache" } , arguments... )... )
	command.Env = append( os.Environ() , "RESTIC_PASSWORD=test-only" )
	if out , err := command.CombinedOutput(); err != nil { t.Fatalf( "restic %v: %s" , arguments , out ) }
}

func ( server *linkedServer ) share( with *linkedServer , name string , can_add bool ) {
	server.t.Helper()
	share , err := server.library.Share( name , can_add )
	server.ok( err )
	server.ok( server.store.Write( func( tx *db.Tx ) error { return models.SetLinkShares( tx , with.id() , []models.Share{ share } ) } ) )
	server.ok( with.links().Connect( server.id() , nil ) )
}

// take adds a repo of another server, as the Servers screen does.
func ( server *linkedServer ) take( from *linkedServer , shared string , name string ) {
	server.t.Helper()
	password , err := server.links().Password( from.place() , shared )
	server.ok( err )
	_ , err = server.library.Add( &restic.NewRepo{ Name: name , Remote: from.place() , Path: shared , Password: password , View: "merged" , MissingFiles: "grey" } )
	server.ok( err )
}

func ( server *linkedServer ) copy( from string , into string ) ( id string ) {
	server.t.Helper()
	at := "03:00"
	server.ok( server.store.Write( func( tx *db.Tx ) ( err error ) {
		added , err := models.AddMerge( tx , &models.Merge{ Kind: models.KindCopy , Target: into , Parts: []models.MergePart{ { Repo: from } } , At: &at , Zone: "UTC" } )
		if err != nil { return }
		id = added.ID
		_ , err = models.ChangeMerge( tx , id , func( copy *models.Merge ) error {
			copy.State , copy.RetryAt = models.StateDone , copy.StartedAt
			return nil
		})
		return
	}) )
	return
}

func ( server *linkedServer ) merge( id string ) ( merge *models.Merge ) {
	server.t.Helper()
	server.ok( server.store.Read( func( tx *db.Tx ) ( err error ) {
		merge , err = models.GetMerge( tx , id )
		return
	}) )
	return
}

func ( server *linkedServer ) makeDue( id string ) {
	server.t.Helper()
	server.ok( server.store.Write( func( tx *db.Tx ) ( err error ) {
		_ , err = models.ChangeMerge( tx , id , func( copy *models.Merge ) error {
			copy.RetryAt = copy.StartedAt
			return nil
		})
		return
	}) )
}

func ( server *linkedServer ) run() ( state models.JobState ) {
	server.t.Helper()
	state , err := server.library.RunMerge( func() {} )
	server.ok( err )
	return
}

func twoLinkedServers( t *testing.T ) ( a *linkedServer , b *linkedServer ) {
	t.Helper()
	a , b = newLinkedServer( t ) , newLinkedServer( t )
	code , _ , err := a.links().MakeCode()
	if err != nil { t.Fatal( err ) }
	if _ , err = b.links().Join( code , "" ); err != nil { t.Fatal( err ) }
	return
}

func wantLinkedStatus( t *testing.T , status int , err error ) {
	t.Helper()
	var refused *refusals.Refusal
	if errors.As( err , &refused ) == false || refused.Status != status { t.Errorf( "got %v, not a %d" , err , status ) }
}

func snapshotsIn( t *testing.T , folder string ) ( count int ) {
	t.Helper()
	all , err := os.ReadDir( filepath.Join( folder , "snapshots" ) )
	if err != nil { t.Fatal( err ) }
	return len( all )
}

// tokenOf is what b sends to a.
func tokenOf( t *testing.T , b *linkedServer , a *linkedServer ) ( token string ) {
	t.Helper()
	b.ok( b.store.Read( func( tx *db.Tx ) ( err error ) {
		link , err := models.OpenedLink( tx , a.id() )
		if err == nil { token = link.Token }
		return
	}) )
	return
}

func TestTheLinkPortServesNothingButLinkedServers( t *testing.T ) {
	a , b := twoLinkedServers( t )
	client := &http.Client{ Transport: &http.Transport{ TLSClientConfig: &tls.Config{ InsecureSkipVerify: true } } }
	defer client.CloseIdleConnections()
	get := func( path string , token string ) ( status int , body string ) {
		request , err := http.NewRequest( "GET" , "https://" + a.port.Address , nil )
		if err != nil { t.Fatal( err ) }
		request.URL.Opaque = "//" + a.port.Address + path
		request.Header.Set( linkmsg.PeerHeader , token )
		request.Header.Set( "cf-connecting-ip" , "1.2.3.4" )
		answer , err := client.Do( request )
		if err != nil { t.Fatal( path , err ) }
		defer answer.Body.Close()
		raw , _ := io.ReadAll( answer.Body )
		return answer.StatusCode , string( raw )
	}
	if status , body := get( linkmsg.HelloPath , "" ); status != 200 || strings.Contains( body , "address" ) { t.Errorf( "hello: %d %s" , status , body ) }
	for _ , path := range []string{ "/" , "/index.html" , "/api/session" , "/api/owner/servers" , "/api/client/poll" , "//api/owner/servers" , "/api/health" } {
		if status , _ := get( path , "" ); status != 404 { t.Errorf( "%s: %d" , path , status ) }
	}
	token := tokenOf( t , b , a )
	// Another way to write a path that is not there leads nowhere else, for the
	// server that is linked either.
	for _ , path := range []string{ "/api/peer/../owner/servers" , "/api/peer/%2e%2e/owner/servers" , "/api/peer/..%2fowner/servers" } {
		if status , _ := get( path , "" ); status != 404 && status != 401 { t.Errorf( "%s: %d" , path , status ) }
		if status , _ := get( path , token ); status != 404 && status != 403 { t.Errorf( "%s with a token: %d" , path , status ) }
	}
	for _ , wrong := range []string{ "" , "wrong" , "wrong.token" } {
		if status , _ := get( "/api/peer/repos/Alpha" , wrong ); status != 401 { t.Errorf( "%q: %d" , wrong , status ) }
	}
	// What b sends, and nothing is shared with it.
	if status , body := get( "/api/peer/repos/Alpha" , token ); status != 403 { t.Errorf( "%d %s" , status , body ) }
}

func TestAShareSaysWhatALinkedServerMayDo( t *testing.T ) {
	a , b := twoLinkedServers( t )
	a.addTestRepo( "alpha" , "Alpha" )
	place := a.place()
	_ , err := b.links().Password( place , "Alpha" )
	wantLinkedStatus( t , 409 , err )
	a.share( b , "Alpha" , false )
	b.take( a , "Alpha" , "FromA" )
	own , err := b.library.Get( "FromA" )
	b.ok( err )
	outcome , err := b.library.Refresh( own , func() {} )
	b.ok( err )
	if outcome == nil || own.IsLinked() == false || own.IsConnected() == false { t.Error( "the repo of the other server was not read" ) }

	// To read only.
	content := []byte( "some file" )
	name , err := repostore.NewName( "index" , encryption.Sha256Hex( string( content ) ) )
	b.ok( err )
	file := filepath.Join( b.folder , "file" )
	add := func( content string , to string ) error {
		b.ok( os.WriteFile( file , []byte( content ) , 0o600 ) )
		return b.links().Send( file , place , to )
	}
	below := "Alpha/" + name.Below()
	if own.Folder().CheckWritable() == nil { t.Error( "a repo that is shared to read can be added to" ) }
	wantLinkedStatus( t , 409 , add( "some file" , below ) )
	a.share( b , "Alpha" , true )
	b.ok( own.Folder().CheckWritable() )
	// A file is what its name says, and is never replaced or deleted.
	if add( "something else" , below ) == nil { t.Error( "a file with another content was taken" ) }
	there := filepath.Join( a.slot( "Alpha" ) , name.Below() )
	if _ , err = os.Stat( there ); err == nil { t.Error( "it is there" ) }
	b.ok( add( "some file" , below ) )
	_ = add( "something else" , below )
	if raw , _ := os.ReadFile( there ); string( raw ) != "some file" { t.Errorf( "it is %q" , raw ) }
	wantLinkedStatus( t , 409 , b.library.Remotes.Delete( place , below ) )
	wantLinkedStatus( t , 409 , add( "some file" , "Alpha/locks/" + name.ID() ) )
	if add( "some file" , "Alpha/config" ) == nil { t.Error( "a config was added" ) }
	// Only a repo of its own can be shared on.
	_ , err = b.library.Share( "FromA" , false )
	wantLinkedStatus( t , 409 , err )

	// Another repo is there now.
	a.ok( os.Rename( a.slot( "Alpha" ) , a.slot( "gone" ) ) )
	cloneTestRepo( t , "beta" , a.slot( "Alpha" ) )
	a.ok( a.links().Connect( b.id() , nil ) )
	if _ , err = b.links().Walk( place , "Alpha/snapshots" ); err == nil { t.Error( "another repo is served under the old share" ) }
	a.ok( os.RemoveAll( a.slot( "Alpha" ) ) )
	a.ok( os.Rename( a.slot( "gone" ) , a.slot( "Alpha" ) ) )
	_ , err = a.library.FollowMounts( func() {} )
	a.ok( err )
	_ , err = b.links().Walk( place , "Alpha/snapshots" )
	b.ok( err )
	// No link, no files.
	_ , err = a.links().Forget( b.id() )
	a.ok( err )
	_ , err = b.links().Walk( place , "Alpha/snapshots" )
	wantLinkedStatus( t , 409 , err )
}

func TestDailyCopiesBothWaysTakeTurnsAndMakeNothingTwice( t *testing.T ) {
	a , b := twoLinkedServers( t )
	a.addTestRepo( "alpha" , "Alpha" )
	b.addTestRepo( "beta" , "Beta" )
	a.share( b , "Alpha" , true )
	b.take( a , "Alpha" , "FromA" )
	all := snapshotsIn( t , a.slot( "Alpha" ) ) + snapshotsIn( t , b.slot( "Beta" ) )
	there , back := b.copy( "FromA" , "Beta" ) , b.copy( "Beta" , "FromA" )
	done := func() ( count int ) {
		for _ , id := range []string{ there , back } {
			if b.merge( id ).LastSuccess != nil { count++ }
		}
		return
	}
	// One goes, and the other waits for its turn.
	if state := b.run(); state != models.StateDone || done() != 1 { t.Fatalf( "%s, %d done: %s %s" , state.Name() , done() , b.merge( there ).Problem , b.merge( back ).Problem ) }
	if state := b.run(); state != models.StateDone || done() != 2 { t.Fatalf( "%s, %d done: %s %s" , state.Name() , done() , b.merge( there ).Problem , b.merge( back ).Problem ) }
	want := func( count int ) {
		t.Helper()
		if in_a , in_b := snapshotsIn( t , a.slot( "Alpha" ) ) , snapshotsIn( t , b.slot( "Beta" ) ); in_a != count || in_b != count { t.Fatalf( "%d and %d snapshots, not %d" , in_a , in_b , count ) }
	}
	for range 2 {
		want( all )
		for _ , id := range []string{ there , back } {
			b.makeDue( id )
			b.run()
			if one := b.merge( id ); one.State != models.StateDone || one.Problem != "" { t.Fatalf( "%s: %s" , one.State.Name() , one.Problem ) }
		}
	}
	if touched := a.links().TakeTouched(); len( touched ) != 1 { t.Errorf( "touched: %v" , touched ) }

	// A new snapshot comes over, and only that.
	a.ok( os.WriteFile( filepath.Join( a.folder , "note" ) , []byte( "new" ) , 0o600 ) )
	onTestRepo( t , a.slot( "Alpha" ) , "backup" , "--host" , "a" , filepath.Join( a.folder , "note" ) )
	for _ , id := range []string{ there , back } {
		b.makeDue( id )
		b.run()
	}
	want( all + 1 )
	for _ , folder := range []string{ a.slot( "Alpha" ) , b.slot( "Beta" ) } { onTestRepo( t , folder , "check" , "--read-data" ) }
	// Its time of the day comes again tomorrow.
	if one := b.merge( there ); one.IsDue() || one.Next() == nil { t.Error( "it is due again, or never" ) }
}

func TestADailyCopyTriesAgainAndLetsOthersGoFirst( t *testing.T ) {
	a , b := twoLinkedServers( t )
	a.addTestRepo( "alpha" , "Alpha" )
	b.addTestRepo( "beta" , "Beta" )
	_ , err := b.library.Create( &restic.FreshRepo{ Name: "Own" , Slot: 1 , Password: "test-only" } )
	b.ok( err )
	a.share( b , "Alpha" , false )
	b.take( a , "Alpha" , "FromA" )
	far := b.copy( "FromA" , "Own" )
	// The other server goes away.
	a.port.Close()
	_ , err = a.links().Forget( b.id() )
	a.ok( err )
	b.run()
	one := b.merge( far )
	if one.State != models.StateFailed || one.RetryAt == nil || one.IsDue() { t.Errorf( "%s: %s" , one.State.Name() , one.Problem ) }
	// It does not hold up what needs its repos.
	near := b.copy( "Beta" , "Own" )
	if state := b.run(); state != models.StateDone || b.merge( near ).LastSuccess == nil { t.Errorf( "%s: %s" , state.Name() , b.merge( near ).Problem ) }
	b.ok( b.library.Remove( "FromA" ) )
	if b.merge( far ).At != nil { t.Error( "a copy of a repo that is gone still runs daily" ) }
}

func TestAStrangerIsAnsweredBeforeTheBodyIsThere( t *testing.T ) {
	a , b := twoLinkedServers( t )
	ask := func( token string , patience time.Duration ) ( answer string ) {
		connection , err := tls.Dial( "tcp" , a.port.Address , &tls.Config{ InsecureSkipVerify: true } )
		if err != nil { t.Fatal( err ) }
		defer connection.Close()
		// The first 8 KiB of a body are read with the head.
		fmt.Fprintf( connection , "POST /api/peer/greet HTTP/1.1\r\nhost: a\r\n%s: %s\r\ncontent-length: 1000000\r\n\r\n%s" , linkmsg.PeerHeader , token , strings.Repeat( "a" , 8 << 10 ) )
		connection.SetReadDeadline( time.Now().Add( patience ) )
		answer , _ = bufio.NewReader( connection ).ReadString( '\n' )
		return
	}
	if answer := ask( "wrong.token" , 10 * time.Second ); strings.HasPrefix( answer , "HTTP/1.1 401" ) == false { t.Errorf( "%q" , answer ) }
	// The one that is linked is waited for.
	if answer := ask( tokenOf( t , b , a ) , 2 * time.Second ); answer != "" { t.Errorf( "%q" , answer ) }
}

func TestOneAddressDoesNotTakeEveryConnection( t *testing.T ) {
	a , b := twoLinkedServers( t )
	held := []net.Conn{}
	for range 80 {
		connection , err := net.Dial( "tcp" , a.port.Address )
		if err != nil { t.Fatal( err ) }
		held = append( held , connection )
	}
	if b.links().Connect( a.id() , nil ) == nil { t.Error( "it got in" ) }
	for _ , connection := range held { connection.Close() }
	until := time.Now().Add( 15 * time.Second )
	for b.links().Connect( a.id() , nil ) != nil {
		if time.Now().After( until ) { t.Fatal( "it does not get in again" ) }
		time.Sleep( 200 * time.Millisecond )
	}
}

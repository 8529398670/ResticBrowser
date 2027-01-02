package remotes

import (
	context "context"
	encoding "encoding/json"
	errors "errors"
	io "io"
	http "net/http"
	httptest "net/http/httptest"
	os "os"
	filepath "path/filepath"
	strconv "strconv"
	strings "strings"
	sync "sync"
	atomic "sync/atomic"
	testing "testing"
	time "time"

	config "resticbrowser/server/config"
	db "resticbrowser/server/db"
	linkmsg "resticbrowser/server/linkmsg"
	models "resticbrowser/server/models"
	refusal "resticbrowser/server/refusal"
	remote "resticbrowser/server/remote"
)

func testStore( t *testing.T ) ( store *db.Store ) {
	t.Helper()
	store , err := db.OpenPath( filepath.Join( t.TempDir() , "test.db" ) , strings.Repeat( "ab" , 32 ) , true )
	if err != nil { t.Fatal( err ) }
	t.Cleanup( func() { store.Close() } )
	return
}

// newTestLinks is the links of a server with a link port that is not opened.
func newTestLinks( t *testing.T , address string , port int ) ( links *Links ) {
	t.Helper()
	cfg := &config.Config{ Docker: config.DockerConfig{ LinkAddress: address , LinkPort: port } }
	links = NewLinks( cfg , t.TempDir() , testStore( t ) )
	t.Cleanup( links.Close )
	return
}

// peer is a server with its link port, which answers as routes/peer.rs does,
// but for the files of repos, which a test gives.
type peer struct {
	t      *testing.T
	links  *Links
	server *httptest.Server
	// files answers the calls for files, when the caller is a linked server.
	files func( w http.ResponseWriter , r *http.Request )
}

func newPeer( t *testing.T ) ( one *peer ) {
	t.Helper()
	server := httptest.NewUnstartedServer( nil )
	port , err := strconv.Atoi( server.Listener.Addr().String()[ strings.LastIndex( server.Listener.Addr().String() , ":" ) + 1 : ] )
	if err != nil { t.Fatal( err ) }
	one = &peer{ t: t , links: newTestLinks( t , "127.0.0.1" , port ) , server: server }
	own , err := one.links.Own()
	if err != nil { t.Fatal( err ) }
	if server.TLS , err = ServerTLS( own ) ; err != nil { t.Fatal( err ) }
	server.Config.Handler = http.HandlerFunc( one.serve )
	server.StartTLS()
	t.Cleanup( server.Close )
	return
}

func ( one *peer ) id() ( id string ) {
	own , err := one.links.Own()
	if err != nil { one.t.Fatal( err ) }
	id = own.ID
	return
}

// address is where the link port is.
func ( one *peer ) address() ( address string ) {
	address = strings.TrimPrefix( one.server.URL , "https://" )
	return
}

// place is what another server calls the repos of this one.
func ( one *peer ) place() ( place string ) {
	place = linkmsg.Prefix + one.id()
	return
}

func said_( w http.ResponseWriter , status int , message string ) {
	w.Header().Set( "Content-Type" , "application/json" )
	w.WriteHeader( status )
	encoding.NewEncoder( w ).Encode( map[ string ]string{ "error": message } )
}

func ( one *peer ) serve( w http.ResponseWriter , r *http.Request ) {
	token := r.Header.Get( linkmsg.PeerHeader )
	answer := func( err error ) {
		if found , ok := err.( *refusal.Refusal ) ; ok { said_( w , found.Status , found.Message ) } else { said_( w , 500 , err.Error() ) }
	}
	switch r.URL.Path {
	case linkmsg.HelloPath:
		own , _ := one.links.Own()
		encoding.NewEncoder( w ).Encode( linkmsg.Hello{ App: linkmsg.App , ID: own.ID , Name: "Peer" } )
		return
	case linkmsg.LinkPath:
		sent := linkmsg.Join{}
		if encoding.NewDecoder( r.Body ).Decode( &sent ) != nil { said_( w , 400 , "no" ) ; return }
		_ , made , err := one.links.Accept( token , &sent )
		if err != nil { answer( err ) ; return }
		encoding.NewEncoder( w ).Encode( made )
		return
	}
	var link *models.Link
	err := one.links.store.Read( func( tx *db.Tx ) ( err error ) {
		link , err = models.AuthenticateLink( tx , token )
		return
	})
	if err != nil { answer( err ) ; return }
	switch {
	case r.URL.Path == "/api/peer/greet":
		heard := linkmsg.Greeting{}
		encoding.NewDecoder( r.Body ).Decode( &heard )
		reach , _ := one.links.Reach()
		shared := []linkmsg.Shared{ { Repo: "Alpha" , CanAdd: true , IsThere: true } }
		encoding.NewEncoder( w ).Encode( linkmsg.Greeting{ Reach: reach , Shared: &shared } )
	case r.URL.Path == "/api/peer/leave":
		one.links.store.Write( func( tx *db.Tx ) ( err error ) { _ , err = models.RemoveLink( tx , link.ID ) ; return } )
		w.Write( []byte( "{}" ) )
	case one.files != nil:
		one.files( w , r )
	default:
		said_( w , 404 , "no such route" )
	}
}

// linkPeers links the two, as the owners do with a code.
func linkPeers( t *testing.T , from *peer , to *peer ) {
	t.Helper()
	code , _ , err := from.links.MakeCode()
	if err != nil { t.Fatal( err ) }
	if _ , err = to.links.Join( code , "" ) ; err != nil { t.Fatal( err ) }
}

func statusOf( err error ) ( status int ) {
	var found *refusal.Refusal
	if errors.As( err , &found ) { status = found.Status }
	return
}

func TestACodeLinksTwoServersOnce( t *testing.T ) {
	a , b := newPeer( t ) , newPeer( t )
	code , _ , err := a.links.MakeCode()
	if err != nil { t.Fatal( err ) }
	if _ , err = a.links.Join( code , "" ) ; statusOf( err ) != 400 { t.Errorf( "a code of this very server gave %v" , err ) }
	if _ , err = b.links.Join( code , "" ) ; err != nil { t.Fatal( err ) }
	if got := b.links.Status( a.id() ).Through ; got != Lan { t.Errorf( "through %q" , got ) }
	if err = a.links.Connect( b.id() , nil ) ; err != nil { t.Fatal( err ) }
	if got := a.links.Status( b.id() ).Address ; got != b.address() { t.Errorf( "address is %q, not %q" , got , b.address() ) }
	if shared := b.links.Shared( a.place() , "Alpha" ) ; shared == nil || shared.CanAdd == false { t.Errorf( "shared is %+v" , shared ) }
	if name , is_linked := b.links.NameOf( a.place() ) ; is_linked == false || name == "" { t.Errorf( "name is %q" , name ) }
	if _ , is_linked := b.links.NameOf( "slot" ) ; is_linked { t.Error( "a place that is no server's has a name" ) }
	// Another one with the same code, and the same one again with a new code.
	c := newPeer( t )
	if _ , err = c.links.Join( code , "" ) ; statusOf( err ) != 409 { t.Errorf( "a code used twice gave %v" , err ) }
	c.links.store.Read( func( tx *db.Tx ) error {
		all , _ := models.ListLinks( tx )
		if len( all ) != 0 { t.Errorf( "%d links" , len( all ) ) }
		return nil
	})
	again , _ , _ := a.links.MakeCode()
	if _ , err = b.links.Join( again , "" ) ; statusOf( err ) != 409 { t.Errorf( "linked twice gave %v" , err ) }
	// Ended by one, it is ended on both.
	if _ , err = b.links.Unlink( a.id() ) ; err != nil { t.Fatal( err ) }
	a.links.store.Read( func( tx *db.Tx ) error {
		all , _ := models.ListLinks( tx )
		if len( all ) != 0 { t.Errorf( "a has %d links" , len( all ) ) }
		return nil
	})
	if a.links.Connect( b.id() , nil ) == nil { t.Error( "a link that was ended connects" ) }
}

func TestAServerWithAnotherCertificateIsNotBelieved( t *testing.T ) {
	a , b , c := newPeer( t ) , newPeer( t ) , newPeer( t )
	code , _ , err := a.links.MakeCode()
	if err != nil { t.Fatal( err ) }
	join := *mustFromCode( t , code )
	// Somebody else sits at the address of the code.
	join.Reach.Addresses = []string{ c.address() }
	if _ , err = b.links.Join( join.Code() , "" ) ; statusOf( err ) != 503 { t.Errorf( "got %v" , err ) }
	// The code still works, at the right one.
	if _ , err = b.links.Join( code , "" ) ; err != nil { t.Fatal( err ) }
}

func mustFromCode( t *testing.T , code string ) ( join *linkmsg.Join ) {
	t.Helper()
	join , ok := linkmsg.FromCode( code )
	if ok == false { t.Fatal( "no code" ) }
	return
}

func TestAnotherAddressIsUsedWhenOneDoesNotAnswer( t *testing.T ) {
	a , b := newPeer( t ) , newPeer( t )
	code , _ , _ := a.links.MakeCode()
	join := *mustFromCode( t , code )
	join.Reach.Addresses = append( []string{ "127.0.0.1:9" } , join.Reach.Addresses... )
	if _ , err := b.links.Join( join.Code() , "" ) ; err != nil { t.Fatal( err ) }
	if got := b.links.Status( a.id() ).Address ; got != a.address() { t.Errorf( "address is %q" , got ) }
	// One that was typed comes first, and has to be the same server.
	c := newPeer( t )
	code , _ , _ = a.links.MakeCode()
	if _ , err := c.links.Join( code , "somewhere" ) ; statusOf( err ) != 400 { t.Errorf( "a typed address that is none gave %v" , err ) }
	if _ , err := c.links.Join( code , a.address() ) ; err != nil { t.Fatal( err ) }
	// It is kept, whatever the other server says of itself.
	reach , _ := a.links.Reach()
	reach.Addresses = []string{ "127.0.0.1:9" }
	c.links.store.Write( func( tx *db.Tx ) error { return models.LinkHeard( tx , a.id() , reach ) } )
	if err := c.links.Connect( a.id() , nil ) ; err != nil { t.Fatal( err ) }
	if got := c.links.Status( a.id() ).Address ; got != a.address() { t.Errorf( "address is %q" , got ) }
}

func TestAServerThatIsNotAnsweringLeavesAProblem( t *testing.T ) {
	a , b := newPeer( t ) , newPeer( t )
	linkPeers( t , a , b )
	a.server.Close()
	if err := b.links.Connect( a.id() , nil ) ; err == nil { t.Fatal( "it connected" ) }
	status := b.links.Status( a.id() )
	if status.Through != "" || status.Problem == "" || strings.Contains( status.Problem , "https://" ) { t.Errorf( "status %+v" , status )  }
	if _ , err := b.links.Walk( a.place() , "Alpha/snapshots" ) ; remote.AsFailed( err ) == nil { t.Errorf( "got %v" , err ) }
}

func TestALinkedServerGetsSoManyAnswersAtOnce( t *testing.T ) {
	links := newTestLinks( t , "" , 0 )
	held := []*Turn{}
	for range mostTurns {
		turn := links.Turns.Take( "b" )
		if turn == nil { t.Fatal( "no turn" ) }
		held = append( held , turn )
	}
	if links.Turns.Take( "b" ) != nil { t.Error( "one more than it may" ) }
	if links.Turns.Take( "another" ) == nil { t.Error( "another server has no turn" ) }
	held[ len( held ) - 1 ].Release()
	held[ len( held ) - 1 ].Release()
	again := links.Turns.Take( "b" )
	if again == nil { t.Fatal( "a turn that was given back is not there" ) }
	again.Release()
	for _ , turn := range held[ : len( held ) - 1 ] { turn.Release() }
	links.Turns.lock.Lock()
	left := len( links.Turns.taken )
	links.Turns.lock.Unlock()
	if left != 1 { t.Errorf( "%d are left" , left ) }
}

func TestTheRepoThatWasTouchedIsToldOnce( t *testing.T ) {
	links := newTestLinks( t , "" , 0 )
	links.Touch( "b" )
	links.Touch( "a" )
	links.Touch( "a" )
	if got := links.TakeTouched() ; strings.Join( got , "," ) != "a,b" { t.Errorf( "got %v" , got ) }
	if got := links.TakeTouched() ; len( got ) != 0 { t.Errorf( "got %v" , got ) }
}

func TestNoCodeWithoutAWayToReachThisServer( t *testing.T ) {
	links := newTestLinks( t , "" , 0 )
	if _ , _ , err := links.MakeCode() ; statusOf( err ) != 409 { t.Errorf( "got %v" , err ) }
}

func TestATypedAddressGetsItsPort( t *testing.T ) {
	for text , want := range map[ string ]string{
		"" : "" , " https://192.168.1.5/ ": "192.168.1.5:32653" , "192.168.1.5": "192.168.1.5:32653" ,
		"192.168.1.5:4000": "192.168.1.5:4000" , "fe80::1": "[fe80::1]:32653" , "[fe80::1]:9": "[fe80::1]:9" ,
	} {
		got , err := addressOf( text , 32653 )
		if err != nil || got != want { t.Errorf( "%q is %q, %v" , text , got , err ) }
	}
	if _ , err := addressOf( "box.local" , 32653 ) ; statusOf( err ) != 400 { t.Errorf( "got %v" , err ) }
}

func TestTheBestWayIsTriedFirst( t *testing.T ) {
	reach := linkmsg.Reach{ Addresses: []string{ "100.100.1.1:1" , "192.168.1.5:2" } , URL: "https://pub.example" , Certificate: strings.Repeat( "a" , 64 ) }
	got := ways( reach )
	want := []route{ { "https://192.168.1.5:2" , Lan } , { "https://100.100.1.1:1" , Tailscale } , { "https://pub.example" , Public } }
	if len( got ) != 3 || got[ 0 ] != want[ 0 ] || got[ 1 ] != want[ 1 ] || got[ 2 ] != want[ 2 ] { t.Errorf( "got %v" , got ) }
	// Without its certificate, nobody could tell that it is the one.
	reach.Certificate = ""
	if got = ways( reach ) ; len( got ) != 1 || got[ 0 ].through != Public { t.Errorf( "got %v" , got ) }
}

func TestThePathsOfARepoThereAreReadByKind( t *testing.T ) {
	for path , want := range map[ string ]string{
		"Alpha/config": "/api/peer/repos/Alpha/files/config/config" ,
		"Alpha/data/ab/ab12": "/api/peer/repos/Alpha/files/data/ab12" ,
		"Alpha/index/ff00": "/api/peer/repos/Alpha/files/index/ff00" ,
	} {
		found , err := parseSpot( path )
		if err != nil { t.Errorf( "%s: %v" , path , err ) ; continue }
		if file , _ := found.file() ; file != want { t.Errorf( "%s is %s" , path , file ) }
	}
	for _ , path := range []string{ "" , "Alpha" , "Alpha/nothing" , "a b/data" , "-x/data" , "Alpha/data/a/b/c" } {
		if _ , err := parseSpot( path ) ; statusOf( err ) != 400 { t.Errorf( "%q gave %v" , path , err ) }
	}
	if _ , err := ( spot{ repo: "Alpha" , has_id: false } ).file() ; statusOf( err ) != 400 { t.Errorf( "a folder is no file: %v" , err ) }
}

// ---------------------------------------------------------------------------
// The files of their repos

// twoLinked is the server that calls, and the one that answers for files.
func twoLinked( t *testing.T , files func( w http.ResponseWriter , r *http.Request ) ) ( caller *Links , answering *peer ) {
	t.Helper()
	answering , other := newPeer( t ) , newPeer( t )
	answering.files = files
	linkPeers( t , answering , other )
	caller = other.links
	return
}

func TestTheFilesOfARepoThereAreListedAndSized( t *testing.T ) {
	calls := []string{}
	var lock sync.Mutex
	caller , far := twoLinked( t , func( w http.ResponseWriter , r *http.Request ) {
		lock.Lock()
		calls = append( calls , r.Method + " " + r.URL.RequestURI() )
		lock.Unlock()
		switch {
		case r.URL.Path == "/api/peer/repos/Alpha/files/snapshots":
			w.Write( []byte( `[{"name":"ab12","size":7},{"name":"cd34","size":9}]` ) )
		case r.URL.Path == "/api/peer/repos/Alpha/files/config/config" && r.Method == "HEAD":
			w.Header().Set( "x-file-size" , "155" )
		case r.URL.Path == "/api/peer/repos/Alpha":
			w.Write( []byte( `{"repo":"Alpha","can_add":true,"is_there":true,"total_bytes":1000,"free_bytes":400}` ) )
		case r.URL.Path == "/api/peer/repos/Alpha/files/data/ffff":
			said_( w , 404 , "gone" )
		case r.URL.Path == "/api/peer/repos/Alpha/files/data/ab12" && r.Method == "GET":
			w.Write( []byte( "0123456789"[ 2 : ] ) )
		default:
			said_( w , 404 , "no" )
		}
	})
	place := far.place()
	found , err := caller.Walk( place , "Alpha/snapshots" )
	if err != nil || len( found ) != 2 || found[ 1 ].Path != "cd34" || found[ 1 ].Size != 9 { t.Errorf( "walk gave %v, %v" , found , err ) }
	if _ , err = caller.Walk( place , "Alpha/snapshots/ab12" ) ; statusOf( err ) != 400 { t.Errorf( "walk of a file gave %v" , err ) }
	size , err := caller.Stat( place , "Alpha/config" )
	if err != nil || size == nil || *size != 155 { t.Errorf( "stat gave %v, %v" , size , err ) }
	if size , err = caller.Stat( place , "Alpha/data/ff/ffff" ) ; err != nil || size != nil { t.Errorf( "a missing file gave %v, %v" , size , err ) }
	listed , err := caller.List( place , "Alpha" )
	if err != nil || len( listed ) != 1 || listed[ 0 ].Name != "config" || *listed[ 0 ].Size != 155 { t.Errorf( "list gave %v, %v" , listed , err ) }
	total , free , err := caller.Space( place , "Alpha" )
	if err != nil || total == nil || *total != 1000 || *free != 400 { t.Errorf( "space gave %v %v, %v" , total , free , err ) }
	if shared := caller.Shared( place , "Alpha" ) ; shared == nil || *shared.FreeBytes != 400 { t.Errorf( "shared is %+v" , shared ) }
	reading , err := caller.OpenPart( place , "Alpha/data/ab/ab12" , 2 , nil )
	if err != nil { t.Fatal( err ) }
	text , err := io.ReadAll( reading )
	reading.Close()
	if err != nil || string( text ) != "23456789" { t.Errorf( "read %q, %v" , text , err ) }
	if _ , err = caller.OpenPart( place , "Alpha/data/ff/ffff" , 0 , nil ) ; remote.IsMissing( err ) == false { t.Errorf( "a missing file gave %v" , err ) }
	lock.Lock()
	defer lock.Unlock()
	want := "GET /api/peer/repos/Alpha/files/data/ab12?offset=2"
	has := false
	for _ , call := range calls { has = has || call == want }
	if has == false { t.Errorf( "no %q in %v" , want , calls ) }
	if _ , err = caller.Walk( "server:nobody" , "Alpha/snapshots" ) ; statusOf( err ) != 409 { t.Errorf( "no link gave %v" , err ) }
}

func TestWhatTheOtherServerRefusesIsToldWithItsWords( t *testing.T ) {
	status := 0
	caller , far := twoLinked( t , func( w http.ResponseWriter , r *http.Request ) {
		if status == 0 { w.WriteHeader( 502 ) ; return }
		said_( w , status , "this repo is shared to read only" )
	})
	for code , want := range map[ int ]int{ 400: 409 , 403: 409 , 409: 409 , 410: 409 , 413: 413 } {
		status = code
		_ , err := caller.Walk( far.place() , "Alpha/snapshots" )
		if statusOf( err ) != want || err.Error() != "the other server says: this repo is shared to read only" { t.Errorf( "%d gave %v" , code , err ) }
	}
	status = 500
	if _ , err := caller.Walk( far.place() , "Alpha/snapshots" ) ; remote.AsFailed( err ) == nil || err.Error() != "the other server failed: this repo is shared to read only" { t.Errorf( "got %v" , err ) }
	// A page of a proxy in between is no word of the other server.
	status = 0
	_ , err := caller.Walk( far.place() , "Alpha/snapshots" )
	if failed := remote.AsFailed( err ) ; failed == nil || failed.IsMissing || err.Error() != "the other server failed: status 502" { t.Errorf( "got %v" , err ) }
	// It is looked for again after that.
	if caller.Status( strings.TrimPrefix( far.place() , linkmsg.Prefix ) ).Through != "" { t.Error( "the way was kept after a page of a proxy" ) }
	status = 401
	if _ , err = caller.Walk( far.place() , "Alpha/snapshots" ) ; statusOf( err ) != 409 { t.Errorf( "got %v" , err ) }
}

func TestAServerThatEndedTheLinkIsTold( t *testing.T ) {
	caller , far := twoLinked( t , func( w http.ResponseWriter , r *http.Request ) { w.Write( []byte( "[]" ) ) } )
	if _ , err := caller.Walk( far.place() , "Alpha/snapshots" ) ; err != nil { t.Fatal( err ) }
	far.links.store.Write( func( tx *db.Tx ) error {
		all , _ := models.ListLinks( tx )
		for _ , one := range all { models.RemoveLink( tx , one.ID ) }
		return nil
	})
	_ , err := caller.Walk( far.place() , "Alpha/snapshots" )
	if statusOf( err ) != 409 || err.Error() != "the other server ended this link" { t.Errorf( "got %v" , err ) }
	// And what it says when it is looked for again.
	err = caller.Connect( strings.TrimPrefix( far.place() , linkmsg.Prefix ) , nil )
	if statusOf( err ) != 409 || strings.Contains( err.Error() , "unlink it here too" ) == false { t.Errorf( "got %v" , err ) }
}

func TestTooManyRequestsWaitAndAreAskedAgain( t *testing.T ) {
	tries := 0
	caller , far := twoLinked( t , func( w http.ResponseWriter , r *http.Request ) {
		tries++
		if tries < 3 {
			w.Header().Set( "Retry-After" , "400" )
			w.WriteHeader( 429 )
			return
		}
		w.Header().Set( "x-file-size" , "5" )
	})
	waited := []time.Duration{}
	caller.sleep = func( wait time.Duration ) { waited = append( waited , wait ) }
	size , err := caller.Stat( far.place() , "Alpha/config" )
	if err != nil || size == nil || *size != 5 { t.Fatalf( "got %v, %v" , size , err ) }
	if len( waited ) != 2 || waited[ 0 ] != 60 * time.Second { t.Errorf( "waited %v" , waited ) }
	tries = -1000
	if _ , err = caller.Stat( far.place() , "Alpha/config" ) ; remote.AsFailed( err ) == nil || err.Error() != "the other server had too many requests" { t.Errorf( "got %v" , err ) }
}

func TestAnAnswerThatIsTooLongIsNotRead( t *testing.T ) {
	caller , far := twoLinked( t , func( w http.ResponseWriter , r *http.Request ) {
		w.Write( []byte( "[" + strings.Repeat( " " , 1 << 20 ) ) )
		w.Write( []byte( "]" ) )
	})
	// The limit of a listing is large, so test the limit with a smaller one.
	answer , err := caller.call( far.place() , time.Minute , func( ctx context.Context , found *way ) ( *http.Request , error ) {
		return newRequest( ctx , http.MethodGet , found.base + "/api/peer/repos/Alpha/files/snapshots" , nil )
	})
	if err != nil { t.Fatal( err ) }
	defer answer.close()
	if _ , err = caller.whole( answer , 1 << 10 ) ; err == nil || err.Error() != "the answer is too long" { t.Errorf( "got %v" , err ) }
}

// ---------------------------------------------------------------------------
// Uploads

// sizeOfBody counts what comes, as slowly as it is told.
func drain( r *http.Request , piece int , pause time.Duration ) ( got int ) {
	buffer := make( []byte , piece )
	for {
		n , err := r.Body.Read( buffer )
		got += n
		if err != nil { return }
		time.Sleep( pause )
	}
}

func TestALongUploadDoesNotRunOutTheWaitForItsAnswer( t *testing.T ) {
	var received atomic.Int64
	caller , far := twoLinked( t , func( w http.ResponseWriter , r *http.Request ) {
		received.Store( int64( drain( r , 64 << 10 , 15 * time.Millisecond ) ) )
		w.Write( []byte( "{}" ) )
	})
	// The wait for an answer is a fifth of what the file takes to send.
	caller.timings.read = 200 * time.Millisecond
	caller.timings.answer = 200 * time.Millisecond
	file := filepath.Join( t.TempDir() , "pack" )
	os.WriteFile( file , make( []byte , 4 << 20 ) , 0o600 )
	since := time.Now()
	if err := caller.Send( file , far.place() , "Alpha/data/ab/ab12" ) ; err != nil { t.Fatal( err ) }
	if took := time.Since( since ) ; took < 800 * time.Millisecond { t.Fatalf( "the upload took only %v: the test shows nothing" , took ) }
	if received.Load() != 4 << 20 { t.Errorf( "the other server got %d bytes" , received.Load() ) }
}

func TestAnUploadThatTakesLongerThanItsPatienceIsStopped( t *testing.T ) {
	caller , far := twoLinked( t , func( w http.ResponseWriter , r *http.Request ) {
		drain( r , 64 << 10 , 15 * time.Millisecond )
		w.Write( []byte( "{}" ) )
	})
	caller.timings.send = 300 * time.Millisecond
	file := filepath.Join( t.TempDir() , "pack" )
	os.WriteFile( file , make( []byte , 4 << 20 ) , 0o600 )
	err := caller.Send( file , far.place() , "Alpha/data/ab/ab12" )
	if remote.AsFailed( err ) == nil || err.Error() != "the other server did not answer in time" { t.Errorf( "got %v" , err ) }
}

func TestAServerThatRefusesInTheMiddleOfAnUploadIsHeard( t *testing.T ) {
	caller , far := twoLinked( t , func( w http.ResponseWriter , r *http.Request ) {
		control := http.NewResponseController( w )
		control.EnableFullDuplex()
		buffer := make( []byte , 8 << 10 )
		r.Body.Read( buffer )
		said_( w , 413 , "the drive with this repo is almost full" )
		control.Flush()
	})
	file := filepath.Join( t.TempDir() , "pack" )
	os.WriteFile( file , make( []byte , 16 << 20 ) , 0o600 )
	err := caller.Send( file , far.place() , "Alpha/data/ab/ab12" )
	if statusOf( err ) != 413 || err.Error() != "the other server says: the drive with this repo is almost full" { t.Errorf( "got %v" , err ) }
}

func TestAServerThatRefusesBeforeTheBodyIsReadIsHeard( t *testing.T ) {
	caller , far := twoLinked( t , func( w http.ResponseWriter , r *http.Request ) {
		said_( w , 409 , "this repo is shared to read only" )
	})
	file := filepath.Join( t.TempDir() , "pack" )
	os.WriteFile( file , make( []byte , 16 << 20 ) , 0o600 )
	err := caller.Send( file , far.place() , "Alpha/data/ab/ab12" )
	if statusOf( err ) != 409 || err.Error() != "the other server says: this repo is shared to read only" { t.Errorf( "got %v" , err ) }
}

func TestAFileIsSentWholeAndAnEmptyOneToo( t *testing.T ) {
	got := map[ string ]string{}
	var lock sync.Mutex
	caller , far := twoLinked( t , func( w http.ResponseWriter , r *http.Request ) {
		body , _ := io.ReadAll( r.Body )
		lock.Lock()
		got[ r.URL.Path ] = string( body ) + "|" + r.Header.Get( "Content-Type" ) + "|" + r.Header.Get( "Content-Length" ) + "|" + r.Header.Get( "User-Agent" )
		lock.Unlock()
		w.Write( []byte( "{}" ) )
	})
	folder := t.TempDir()
	os.WriteFile( filepath.Join( folder , "a" ) , []byte( "hello" ) , 0o600 )
	os.WriteFile( filepath.Join( folder , "empty" ) , nil , 0o600 )
	if err := caller.Send( filepath.Join( folder , "a" ) , far.place() , "Alpha/index/ab12" ) ; err != nil { t.Fatal( err ) }
	if err := caller.Send( filepath.Join( folder , "empty" ) , far.place() , "Alpha/snapshots/cd34" ) ; err != nil { t.Fatal( err ) }
	lock.Lock()
	defer lock.Unlock()
	if got[ "/api/peer/repos/Alpha/files/index/ab12" ] != "hello|application/octet-stream|5|restic-browser" { t.Errorf( "got %q" , got[ "/api/peer/repos/Alpha/files/index/ab12" ] ) }
	if got[ "/api/peer/repos/Alpha/files/snapshots/cd34" ] != "|application/octet-stream|0|restic-browser" { t.Errorf( "got %q" , got[ "/api/peer/repos/Alpha/files/snapshots/cd34" ] ) }
	if err := caller.Send( filepath.Join( folder , "none" ) , far.place() , "Alpha/index/ab12" ) ; err == nil { t.Error( "a file that is not there was sent" ) }
}

func TestThePasswordOfARepoIsAskedWithAnEmptyMessage( t *testing.T ) {
	caller , far := twoLinked( t , func( w http.ResponseWriter , r *http.Request ) {
		body , _ := io.ReadAll( r.Body )
		if r.Method != "POST" || r.URL.Path != "/api/peer/repos/Alpha/open" || string( body ) != "{}" { said_( w , 400 , "no" ) ; return }
		w.Write( []byte( `{"password":"the-secret"}` ) )
	})
	password , err := caller.Password( far.place() , "Alpha" )
	if err != nil || password != "the-secret" { t.Errorf( "got %q, %v" , password , err ) }
}

// ---------------------------------------------------------------------------
// What is read is cut off, or too slow, or stands still

func TestAReadThatStandsStillEndsWithATimeout( t *testing.T ) {
	release := make( chan struct{} )
	caller , far := twoLinked( t , func( w http.ResponseWriter , r *http.Request ) {
		w.Header().Set( "Content-Length" , "100" )
		w.Write( []byte( "abc" ) )
		w.( http.Flusher ).Flush()
		<-release
	})
	defer close( release )
	caller.timings.read = 200 * time.Millisecond
	reading , err := caller.OpenPart( far.place() , "Alpha/data/ab/ab12" , 0 , nil )
	if err != nil { t.Fatal( err ) }
	defer reading.Close()
	buffer := make( []byte , 10 )
	if n , err := reading.Read( buffer ) ; err != nil || n != 3 { t.Fatalf( "first read %d, %v" , n , err ) }
	_ , err = reading.Read( buffer )
	var timeout interface{ Timeout() bool }
	if errors.As( err , &timeout ) == false || err.Error() != "the remote stopped sending" { t.Errorf( "got %v" , err ) }
}

func TestAFileThatIsCutOffIsAnError( t *testing.T ) {
	caller , far := twoLinked( t , func( w http.ResponseWriter , r *http.Request ) {
		w.Header().Set( "Content-Length" , "100" )
		w.Write( []byte( "abc" ) )
	})
	reading , err := caller.OpenPart( far.place() , "Alpha/data/ab/ab12" , 0 , nil )
	if err != nil { t.Fatal( err ) }
	defer reading.Close()
	_ , err = io.ReadAll( reading )
	if err == nil || strings.HasPrefix( err.Error() , "the file was cut off: " ) == false { t.Errorf( "got %v" , err ) }
}

func TestAServerThatSendsTooSlowlyIsLetGo( t *testing.T ) {
	if isTooSlow( 0 , 299 * time.Second ) || isTooSlow( 302 << 10 , 301 * time.Second ) { t.Error( "a fast or a young one is too slow" ) }
	if isTooSlow( 0 , 301 * time.Second ) == false || isTooSlow( 1000 , 400 * time.Second ) == false { t.Error( "a slow one is not" ) }
	if isTooSlow( 400 << 10 , 400 * time.Second ) { t.Error( "exactly 1 KB a second is slow" ) }
}

package main

import (
	bytes "bytes"
	io "io"
	http "net/http"
	httptest "net/http/httptest"
	strconv "strconv"
	strings "strings"
	sync "sync"
	testing "testing"

	wire "resticbrowser/server/wire"
)

func TestResticCanReadAndAddAndRemoveOnlyLocks( t *testing.T ) {
	for _ , one := range []struct{ method string ; url string ; want wish }{
		{ "POST" , "/data/ab12" , wish{ wishAdd , "data" , "ab12" } } ,
		{ "GET" , "/config" , wish{ wishRead , "config" , "config" } } ,
		{ "HEAD" , "/config" , wish{ wishSize , "config" , "config" } } ,
		{ "GET" , "/keys/" , wish{ wishList , "keys" , "" } } ,
		{ "DELETE" , "/locks/ab" , wish{ wishRemoveLock , "ab" , "" } } ,
		{ "DELETE" , "/data/ab" , wish{} } ,
		{ "DELETE" , "/snapshots/ab" , wish{} } ,
		{ "DELETE" , "/" , wish{} } ,
		{ "POST" , "/config" , wish{} } ,
		{ "POST" , "/?create=true" , wish{} } ,
		{ "GET" , "/data/../config" , wish{} } ,
		{ "GET" , "/data/a%2Fb" , wish{} } ,
	} {
		if got := wishOf( one.method , one.url ); got != one.want { t.Errorf( "%s %s: got %+v" , one.method , one.url , got ) }
	}
}

func TestARangeIsAnOffsetAndALength( t *testing.T ) {
	if got , ok := rangeOf( "bytes=5-9" ); ok == false || got != ( byteRange{ 5 , 5 , true } ) { t.Errorf( "got %+v %v" , got , ok ) }
	if got , ok := rangeOf( "bytes=5-" ); ok == false || got.from != 5 || got.hasLength { t.Errorf( "got %+v %v" , got , ok ) }
	for _ , bad := range []string{ "bytes=9-5" , "bytes=-5" , "" , "5-9" , "bytes=a-b" } {
		if _ , ok := rangeOf( bad ); ok { t.Errorf( "%q was taken for a range" , bad ) }
	}
}

// fakeServer is the server's side of a run.
type fakeServer struct {
	lock    sync.Mutex
	stored  map[ string ][]byte
	deleted []string
	refuse  int
}

func ( fake *fakeServer ) ServeHTTP( w http.ResponseWriter , r *http.Request ) {
	fake.lock.Lock()
	defer fake.lock.Unlock()
	if r.Header.Get( wire.TokenHeader ) != "tok" {
		w.WriteHeader( 401 )
		w.Write( []byte( `{"error":"unknown computer"}` ) )
		return
	}
	if fake.refuse != 0 {
		w.WriteHeader( fake.refuse )
		w.Write( []byte( `{"error":"this run is over"}` ) )
		return
	}
	const files = "/api/client/runs/r1/files/"
	switch {
	case r.Method == "POST" && strings.HasPrefix( r.URL.Path , files ):
		raw , _ := io.ReadAll( r.Body )
		fake.stored[ strings.TrimPrefix( r.URL.Path , files ) ] = raw
	case r.Method == "POST" && strings.HasSuffix( r.URL.Path , "/delete" ):
		fake.deleted = append( fake.deleted , r.URL.Path )
	case r.Method == "GET" && r.URL.Path == "/api/client/runs/r1/files/keys":
		w.Write( []byte( `[{"name":"k1","size":12}]` ) )
	case strings.HasPrefix( r.URL.Path , files ):
		raw , found := fake.stored[ strings.TrimPrefix( r.URL.Path , files ) ]
		if found == false {
			w.WriteHeader( 404 )
			w.Write( []byte( `{"error":"no such file"}` ) )
			return
		}
		if offset := r.URL.Query().Get( "offset" ); offset != "" {
			from , _ := strconv.Atoi( offset )
			raw = raw[ from : ]
			if length := r.URL.Query().Get( "length" ); length != "" {
				size , _ := strconv.Atoi( length )
				raw = raw[ : size ]
			}
		}
		w.Header().Set( wire.SizeHeader , strconv.Itoa( len( raw ) ) )
		if r.Method == "GET" { w.Write( raw ) }
	}
}

func newProxy( t *testing.T ) ( proxy *Proxy , fake *fakeServer , base string ) {
	fake = &fakeServer{ stored: map[ string ][]byte{} }
	server := httptest.NewServer( fake )
	t.Cleanup( server.Close )
	proxy , err := StartProxy( NewLink( &Settings{ Server: server.URL , Token: "tok" } ) , "r1" )
	if err != nil { t.Fatal( err ) }
	t.Cleanup( proxy.Close )
	base = "http://127.0.0.1:" + strconv.Itoa( int( proxy.Port ) )
	return
}

func call( t *testing.T , proxy *Proxy , method string , url string , body []byte , headers map[ string ]string ) ( status int , text []byte , header http.Header ) {
	t.Helper()
	request , _ := http.NewRequest( method , url , bytes.NewReader( body ) )
	request.SetBasicAuth( "restic" , strings.TrimPrefix( proxy.Environment()[ 1 ] , "RESTIC_REST_PASSWORD=" ) )
	for name , value := range headers { request.Header.Set( name , value ) }
	answer , err := http.DefaultClient.Do( request )
	if err != nil { t.Fatal( err ) }
	defer answer.Body.Close()
	text , _ = io.ReadAll( answer.Body )
	return answer.StatusCode , text , answer.Header
}

func TestTheProxyCarriesFilesBothWays( t *testing.T ) {
	proxy , fake , base := newProxy( t )
	pack := bytes.Repeat( []byte( "0123456789" ) , 100_000 )
	if status , _ , _ := call( t , proxy , "POST" , base + "/data/ab12" , pack , nil ); status != 200 { t.Errorf( "add answered %d" , status ) }
	if bytes.Equal( fake.stored[ "data/ab12" ] , pack ) == false { t.Error( "the server did not get the pack" ) }
	status , got , header := call( t , proxy , "GET" , base + "/data/ab12" , nil , nil )
	if status != 200 || bytes.Equal( got , pack ) == false || header.Get( "Content-Length" ) != strconv.Itoa( len( pack ) ) { t.Errorf( "read answered %d with %d bytes" , status , len( got ) ) }
	status , got , _ = call( t , proxy , "GET" , base + "/data/ab12" , nil , map[ string ]string{ "Range": "bytes=5-9" } )
	if status != 206 || string( got ) != "56789" { t.Errorf( "range answered %d %q" , status , got ) }
	status , got , _ = call( t , proxy , "GET" , base + "/data/ab12" , nil , map[ string ]string{ "Range": "bytes=999995-" } )
	if status != 206 || string( got ) != "56789" { t.Errorf( "open range answered %d %q" , status , got ) }
	status , got , header = call( t , proxy , "HEAD" , base + "/data/ab12" , nil , nil )
	if status != 200 || len( got ) != 0 || header.Get( "Content-Length" ) != strconv.Itoa( len( pack ) ) { t.Errorf( "size answered %d %v" , status , header ) }
	status , got , header = call( t , proxy , "GET" , base + "/keys/" , nil , nil )
	if status != 200 || string( got ) != `[{"name":"k1","size":12}]` || header.Get( "Content-Type" ) != listType { t.Errorf( "list answered %d %q %q" , status , got , header.Get( "Content-Type" ) ) }
	if status , _ , _ = call( t , proxy , "DELETE" , base + "/locks/ab" , nil , nil ); status != 200 || len( fake.deleted ) != 1 || fake.deleted[ 0 ] != "/api/client/runs/r1/locks/ab/delete" { t.Errorf( "lock answered %d %v" , status , fake.deleted ) }
	if status , _ , _ = call( t , proxy , "DELETE" , base + "/data/ab12" , nil , nil ); status != 403 { t.Errorf( "a delete of data answered %d" , status ) }
	if status , _ , _ = call( t , proxy , "GET" , base + "/data/none" , nil , nil ); status != 404 { t.Errorf( "a missing file answered %d" , status ) }
	if proxy.Over() != "" { t.Errorf( "over for %q" , proxy.Over() ) }
}

func TestTheProxyLetsNoOneInWithoutItsKey( t *testing.T ) {
	proxy , _ , base := newProxy( t )
	for _ , auth := range []string{ "" , "Basic " + "wrong" , "Bearer x" } {
		request , _ := http.NewRequest( "GET" , base + "/config" , nil )
		if auth != "" { request.Header.Set( "Authorization" , auth ) }
		answer , err := http.DefaultClient.Do( request )
		if err != nil { t.Fatal( err ) }
		answer.Body.Close()
		if answer.StatusCode != 401 { t.Errorf( "%q answered %d" , auth , answer.StatusCode ) }
	}
	_ = proxy
}

func TestTheProxyIsOnlyOnThisComputerAndItsKeyIsNotInTheArguments( t *testing.T ) {
	proxy , _ , _ := newProxy( t )
	if proxy.server.Addr != "" || proxy.Port == 0 { t.Error( "no port" ) }
	env := proxy.Environment()
	if len( env ) != 2 || env[ 0 ] != "RESTIC_REST_USERNAME=restic" || len( env[ 1 ] ) != len( "RESTIC_REST_PASSWORD=" ) + 48 { t.Errorf( "got %v" , env ) }
}

func TestWhatTheServerSaysForGoodEndsTheRun( t *testing.T ) {
	proxy , fake , base := newProxy( t )
	fake.refuse = 409
	if status , _ , _ := call( t , proxy , "GET" , base + "/config" , nil , nil ); status != 409 { t.Errorf( "answered %d" , status ) }
	if proxy.Over() != "this run is over" { t.Errorf( "over for %q" , proxy.Over() ) }
	fake.refuse = 401
	call( t , proxy , "GET" , base + "/config" , nil , nil )
	if proxy.Over() != "this run is over" { t.Errorf( "the first reason was replaced by %q" , proxy.Over() ) }
	other , otherFake , otherBase := newProxy( t )
	otherFake.refuse = 500
	if status , _ , _ := call( t , other , "GET" , otherBase + "/config" , nil , nil ); status != 500 || other.Over() != "" { t.Errorf( "answered %d, over for %q" , status , other.Over() ) }
}

func TestAServerThatIsNotThereIsABadGateway( t *testing.T ) {
	proxy , err := StartProxy( NewLink( &Settings{ Server: "http://127.0.0.1:1" , Token: "tok" } ) , "r1" )
	if err != nil { t.Fatal( err ) }
	defer proxy.Close()
	if status , _ , _ := call( t , proxy , "GET" , "http://127.0.0.1:" + strconv.Itoa( int( proxy.Port ) ) + "/config" , nil , nil ); status != 502 { t.Errorf( "answered %d" , status ) }
}

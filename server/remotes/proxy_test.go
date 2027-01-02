package remotes

import (
	io "io"
	http "net/http"
	exec "os/exec"
	strings "strings"
	sync "sync"
	testing "testing"

)

func TestResticGetsOnlyTheFilesOfARepo( t *testing.T ) {
	of := func( path string ) ( wanted string , is_list bool , found bool ) {
		one := wishOf( path )
		if one == nil { return }
		return one.path , one.is_list , true
	}
	if got , _ , ok := of( "/s1/photos/config" ) ; ok == false || got != "/api/peer/repos/photos/files/config/config" { t.Errorf( "config is %q" , got ) }
	if got , is_list , ok := of( "/s1/photos/data/" ) ; ok == false || is_list == false || got != "/api/peer/repos/photos/files/data" { t.Errorf( "list is %q" , got ) }
	if got , is_list , ok := of( "/s1/photos/data/ab12" ) ; ok == false || is_list || got != "/api/peer/repos/photos/files/data/ab12" { t.Errorf( "file is %q" , got ) }
	for _ , path := range []string{ "/" , "/s1/photos/" , "/s1/../config" , "/s1/photos/other/ab" , "/s1/photos/data/../x" , "/s1/photos/data/a%2f" , "/s1/photos/data/ab/cd" } {
		if _ , _ , ok := of( path ) ; ok { t.Errorf( "%s was let through" , path ) }
	}
}

func TestARangeBecomesAnOffsetAndALength( t *testing.T ) {
	for text , want := range map[ string ]string{
		"bytes=5-9": "?offset=5&length=5" , "bytes=5-": "?offset=5" , "bytes=9-5": "" , "bytes=-5": "" , "chars=1-2": "" , "": "" ,
		"bytes=0-18446744073709551615": "" , "bytes=1-18446744073709551615": "?offset=1&length=18446744073709551615" ,
	} {
		if got := rangeQuery( text ) ; got != want { t.Errorf( "%q is %q, not %q" , text , got , want ) }
	}
}

// through is what restic is given to read a repo of a linked server: the
// address of the server on this computer, and what it needs to be let in.
func through( t *testing.T , caller *Links , place string ) ( base string , user string , password string ) {
	t.Helper()
	command := exec.Command( "restic" , "snapshots" )
	if err := caller.TellRestic( command , place , "Alpha" ) ; err != nil { t.Fatal( err ) }
	for index , each := range command.Args {
		if each == "--repo" { base = strings.TrimSuffix( strings.TrimPrefix( command.Args[ index + 1 ] , "rest:" ) , "/" ) }
	}
	for _ , each := range command.Env {
		if value , ok := strings.CutPrefix( each , "RESTIC_REST_USERNAME=" ) ; ok { user = value }
		if value , ok := strings.CutPrefix( each , "RESTIC_REST_PASSWORD=" ) ; ok { password = value }
	}
	for _ , each := range command.Args {
		if password != "" && strings.Contains( each , password ) { t.Error( "the password is in an argument" ) }
	}
	return
}

func TestResticReadsARepoThroughAServerOnThisComputerOnly( t *testing.T ) {
	var lock sync.Mutex
	asked := []string{}
	caller , far := twoLinked( t , func( w http.ResponseWriter , r *http.Request ) {
		lock.Lock()
		asked = append( asked , r.Method + " " + r.URL.RequestURI() )
		lock.Unlock()
		switch r.URL.Path {
		case "/api/peer/repos/Alpha/files/data/ab12":
			w.Header().Set( "x-file-size" , "8" )
			w.Write( []byte( "01234567" ) )
		case "/api/peer/repos/Alpha/files/data":
			w.Write( []byte( `[{"name":"ab12","size":8}]` ) )
		default:
			said_( w , 404 , "no" )
		}
	})
	base , user , password := through( t , caller , far.place() )
	if user != "restic" || len( password ) < 30 || strings.HasPrefix( base , "http://127.0.0.1:" ) == false || strings.HasSuffix( base , "/" + far.id() + "/Alpha" ) == false { t.Fatalf( "base %q user %q" , base , user ) }
	server := strings.TrimSuffix( base , "/" + far.id() + "/Alpha" )
	if again , _ , same := through( t , caller , far.place() ) ; strings.HasPrefix( again , server ) == false || same != password { t.Error( "a second repo got another server" ) }
	do := func( method string , path string , user string , password string , header map[ string ]string ) ( *http.Response , string ) {
		request , _ := http.NewRequest( method , server + path , strings.NewReader( "" ) )
		if user != "" { request.SetBasicAuth( user , password ) }
		for key , value := range header { request.Header.Set( key , value ) }
		response , err := http.DefaultClient.Do( request )
		if err != nil { t.Fatal( err ) }
		defer response.Body.Close()
		text , _ := io.ReadAll( response.Body )
		return response , string( text )
	}
	prefix := "/" + far.id() + "/Alpha"
	if response , _ := do( "GET" , prefix + "/data/ab12" , "" , "" , nil ) ; response.StatusCode != 401 { t.Errorf( "no password gave %d" , response.StatusCode ) }
	if response , _ := do( "GET" , prefix + "/data/ab12" , "restic" , "wrong" , nil ) ; response.StatusCode != 401 { t.Errorf( "a wrong password gave %d" , response.StatusCode ) }
	if response , _ := do( "POST" , prefix + "/data/ab12" , user , password , nil ) ; response.StatusCode != 403 { t.Errorf( "a POST gave %d" , response.StatusCode ) }
	if response , _ := do( "DELETE" , prefix + "/data/ab12" , user , password , nil ) ; response.StatusCode != 403 { t.Errorf( "a DELETE gave %d" , response.StatusCode ) }
	if response , _ := do( "GET" , prefix + "/keys/x_y" , user , password , nil ) ; response.StatusCode != 404 { t.Errorf( "a name that is none gave %d" , response.StatusCode ) }
	response , text := do( "GET" , prefix + "/data/ab12" , user , password , nil )
	if response.StatusCode != 200 || text != "01234567" || response.Header.Get( "Content-Type" ) != "application/octet-stream" { t.Errorf( "got %d %q %q" , response.StatusCode , text , response.Header.Get( "Content-Type" ) ) }
	response , text = do( "GET" , prefix + "/data/ab12" , user , password , map[ string ]string{ "Range": "bytes=2-4" } )
	if response.StatusCode != 206 { t.Errorf( "a range gave %d %q" , response.StatusCode , text ) }
	response , _ = do( "HEAD" , prefix + "/data/ab12" , user , password , nil )
	if response.StatusCode != 200 || response.Header.Get( "Content-Length" ) != "8" { t.Errorf( "head gave %d, length %q" , response.StatusCode , response.Header.Get( "Content-Length" ) ) }
	response , text = do( "GET" , prefix + "/data/" , user , password , nil )
	if response.Header.Get( "Content-Type" ) != "application/vnd.x.restic.rest.v2" || strings.Contains( text , "ab12" ) == false { t.Errorf( "list gave %q %q" , response.Header.Get( "Content-Type" ) , text ) }
	if response , _ = do( "GET" , prefix + "/data/ffff" , user , password , nil ) ; response.StatusCode != 404 { t.Errorf( "a file that is not there gave %d" , response.StatusCode ) }
	if response , _ = do( "GET" , "/nobody/Alpha/data/ab12" , user , password , nil ) ; response.StatusCode != 502 { t.Errorf( "a server that is not linked gave %d" , response.StatusCode ) }
	lock.Lock()
	defer lock.Unlock()
	has := false
	for _ , one := range asked { has = has || one == "GET /api/peer/repos/Alpha/files/data/ab12?offset=2&length=3" }
	if has == false { t.Errorf( "the range was not passed on: %v" , asked ) }
	for _ , one := range asked {
		if strings.HasPrefix( one , "POST" ) || strings.HasPrefix( one , "DELETE" ) { t.Errorf( "%s went to the other server" , one ) }
	}
}

func TestTheServerOnThisComputerListensOnLoopbackOnly( t *testing.T ) {
	links := newTestLinks( t , "" , 0 )
	started , err := startProxy( links )
	if err != nil { t.Fatal( err ) }
	defer started.close()
	if started.port == 0 || len( started.password ) < 30 { t.Errorf( "port %d" , started.port ) }
	if strings.HasPrefix( started.address , "127.0.0.1:" ) == false { t.Errorf( "it listens at %s" , started.address ) }
	response , err := http.Get( "http://" + started.address + "/" )
	if err != nil { t.Fatal( err ) }
	response.Body.Close()
	if response.StatusCode != 401 { t.Errorf( "got %d" , response.StatusCode ) }
}

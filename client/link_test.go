package main

import (
	json "encoding/json"
	http "net/http"
	httptest "net/http/httptest"
	strings "strings"
	testing "testing"

	wire "resticbrowser/server/wire"
)

func TestATokenOnlyGoesWhereNobodyCanReadIt( t *testing.T ) {
	for _ , good := range []string{ "https://a.example" , "https://a.example:8443/" , "http://localhost:3000" , "http://127.0.0.1:1" , "http://[::1]:3000" } {
		checked , err := CheckServer( good )
		if err != nil || checked != strings.TrimRight( good , "/" ) { t.Errorf( "%s: got %q %v" , good , checked , err ) }
	}
	for _ , bad := range []string{ "http://a.example" , "http://localhost.evil.example" , "https://a.example/x" , "ftp://a" , "a.example" , "" , "https://a.example?x=1" , "https://a.example/#x" } {
		if _ , err := CheckServer( bad ); err == nil { t.Errorf( "%q was let through" , bad ) }
	}
}

func TestTheTokenGoesInItsHeaderAndARedirectIsNotFollowed( t *testing.T ) {
	server := httptest.NewServer( http.HandlerFunc( func( w http.ResponseWriter , r *http.Request ) {
		switch r.URL.Path {
		case "/api/client/poll":
			if r.Header.Get( wire.TokenHeader ) != "secret" || r.Header.Get( "Content-Type" ) != "application/json" || r.Header.Get( "User-Agent" ) != "restic-client" {
				w.WriteHeader( 401 )
				w.Write( []byte( `{"error":"no"}` ) )
				return
			}
			w.Write( []byte( `{"now":7,"seen":3,"tasks":[]}` ) )
		case "/moved":
			http.Redirect( w , r , "https://elsewhere.example/" , 302 )
		case "/refuse":
			w.WriteHeader( 409 )
			w.Write( []byte( `{"error":"this run is over"}` ) )
		default:
			w.WriteHeader( 502 )
			w.Write( []byte( "<html>bad gateway</html>" ) )
		}
	} ) )
	defer server.Close()
	link := NewLink( &Settings{ Server: server.URL , Token: "secret" } )
	var orders wire.Orders
	if err := link.Ask( "/api/client/poll" , &wire.Poll{} , &orders ); err != nil || orders.Seen != 3 || orders.Now != 7 { t.Errorf( "got %+v %v" , orders , err ) }
	bad := NewLink( &Settings{ Server: server.URL , Token: "wrong" } )
	if err := bad.Ask( "/api/client/poll" , &wire.Poll{} , &orders ); statusOf( err ) != 401 || err.Error() != "no" { t.Errorf( "got %v" , err ) }
	if _ , err := link.Post( "/refuse" , map[ string ]any{} ); statusOf( err ) != 409 || err.Error() != "this run is over" { t.Errorf( "got %v" , err ) }
	if _ , err := link.Post( "/moved" , map[ string ]any{} ); statusOf( err ) != 0 || err.Error() != "the server cannot be reached: it answered 302" { t.Errorf( "got %v" , err ) }
	// A page of a proxy in between is no word of the server.
	if _ , err := link.Get( "/other" ); statusOf( err ) != 0 || strings.Contains( err.Error() , "bad gateway" ) { t.Errorf( "got %v" , err ) }
	if err := link.Ask( "/api/client/nothing" , &wire.Poll{} , &orders ); err == nil { t.Error( "an error page was taken for an answer" ) }
}

func TestAnAnswerThatMakesNoSenseIsNoAnswer( t *testing.T ) {
	server := httptest.NewServer( http.HandlerFunc( func( w http.ResponseWriter , r *http.Request ) { w.Write( []byte( "[1,2" ) ) } ) )
	defer server.Close()
	var orders wire.Orders
	err := NewLink( &Settings{ Server: server.URL } ).Ask( "/x" , map[ string ]any{} , &orders )
	if err == nil || strings.HasPrefix( err.Error() , "the server cannot be reached: its answer makes no sense: " ) == false { t.Errorf( "got %v" , err ) }
	raw , _ := json.Marshal( map[ string ]any{} )
	if string( raw ) != "{}" { t.Error( "an empty message is {}" ) }
}

package remotes

import (
	encoding "encoding/json"
	fmt "fmt"
	tls "crypto/tls"
	http "net/http"
	httptest "net/http/httptest"
	netip "net/netip"
	reflect "reflect"
	strings "strings"
	testing "testing"

	linkmsg "resticbrowser/server/linkmsg"
)

func network( address string , bits uint8 ) ( one Network ) {
	one = Network{ netip.MustParseAddr( address ) , bits }
	return
}

func TestTheUsualPortsAreAskedFromAnyPort( t *testing.T ) {
	if got := portsOf( 32655 ) ; reflect.DeepEqual( got , usualPorts ) == false { t.Errorf( "got %v" , got ) }
	if got := portsOf( 0 ) ; reflect.DeepEqual( got , usualPorts ) == false { t.Errorf( "got %v" , got ) }
	if got := portsOf( 4000 ) ; reflect.DeepEqual( got , []uint16{ 32653 , 32654 , 32655 , 4000 } ) == false { t.Errorf( "got %v" , got ) }
}

func TestOnlyTheLanIsAskedAndNeverTooMuchOfIt( t *testing.T ) {
	lan := lanAddresses( []Network{ network( "192.168.4.22" , 22 ) , network( "100.117.81.50" , 32 ) , network( "8.8.8.8" , 24 ) } )
	if len( lan ) != 1024 { t.Fatalf( "%d addresses" , len( lan ) ) }
	if lan[ 0 ].String() != "192.168.4.0" || lan[ 1023 ].String() != "192.168.7.255" { t.Errorf( "from %v to %v" , lan[ 0 ] , lan[ 1023 ] ) }
	large := lanAddresses( []Network{ network( "10.1.2.3" , 8 ) , network( "192.168.1.2" , 24 ) } )
	if len( large ) != mostAddresses { t.Fatalf( "%d addresses" , len( large ) ) }
	has := false
	for _ , one := range large {
		if one.String() == "10.1.2.3" { has = true }
	}
	if has == false { t.Error( "the address of this computer is not asked" ) }
}

// hello is a server that says who it is, on a port of its own.
func hello( t *testing.T , app string , id string , name string ) ( server *httptest.Server ) {
	t.Helper()
	server = httptest.NewUnstartedServer( http.HandlerFunc( func( w http.ResponseWriter , r *http.Request ) {
		if r.URL.Path != linkmsg.HelloPath { w.WriteHeader( 404 ) ; return }
		encoding.NewEncoder( w ).Encode( linkmsg.Hello{ App: app , ID: id , Name: name } )
	}))
	server.TLS = &tls.Config{ MinVersion: tls.VersionTLS13 }
	server.StartTLS()
	t.Cleanup( server.Close )
	return
}

func TestWhoAnswersAtTheLinkPortIsAskedItsNameOnly( t *testing.T ) {
	links := newTestLinks( t , "" , 0 )
	client := &http.Client{ Transport: &http.Transport{ TLSClientConfig: anyone() } }
	real := hello( t , linkmsg.App , "abcdefgh12" , "Box\x07 of " + strings.Repeat( "x" , 100 ) )
	found := links.askHello( client , strings.TrimPrefix( real.URL , "https://" ) )
	if found == nil || found.ID != "abcdefgh12" || found.Name != "Box of " + strings.Repeat( "x" , 53 ) { t.Errorf( "got %+v" , found )  }
	if other := links.askHello( client , strings.TrimPrefix( hello( t , "another-app" , "x" , "y" ).URL , "https://" ) ) ; other != nil { t.Errorf( "another app was taken for this one: %+v" , other ) }
	long := httptest.NewTLSServer( http.HandlerFunc( func( w http.ResponseWriter , r *http.Request ) { fmt.Fprint( w , strings.Repeat( "a" , 10000 ) ) } ) )
	defer long.Close()
	if big := links.askHello( client , strings.TrimPrefix( long.URL , "https://" ) ) ; big != nil { t.Error( "a long answer was read" ) }
}

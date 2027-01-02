package main

import (
	io "io"
	net "net"
	http "net/http"
	httptest "net/http/httptest"
	testing "testing"
	time "time"
)

// stuck gives some bytes, and no more until the test ends.
type stuck struct {
	left int
	ends chan struct{}
}

func ( body *stuck ) Read( buffer []byte ) ( read int , err error ) {
	if body.left == 0 {
		<-body.ends
		err = io.ErrUnexpectedEOF
		return
	}
	read = min( body.left , len( buffer ) )
	body.left -= read
	return
}

func TestANoInTheMiddleOfAnUploadEndsTheRun( t *testing.T ) {
	server := httptest.NewServer( http.HandlerFunc( func( w http.ResponseWriter , r *http.Request ) {
		control := http.NewResponseController( w )
		control.EnableFullDuplex()
		w.WriteHeader( 413 )
		w.Write( []byte( `{"error":"the drive with this repo is almost full"}` ) )
		control.Flush()
	} ) )
	defer server.Close()
	proxy , err := StartProxy( NewLink( &Settings{ Server: server.URL , Token: "t" } ) , "run" )
	if err != nil { t.Fatal( err ) }
	defer proxy.Close()
	body := &stuck{ left: 1 << 16 , ends: make( chan struct{} ) }
	defer close( body.ends )
	request := httptest.NewRequest( "POST" , "/data/ab12" , body )
	request.ContentLength = 1 << 20
	if made := proxy.serve( request ); made.status != 413 { t.Errorf( "restic got %d" , made.status ) }
	if proxy.Over() != "the drive with this repo is almost full" { t.Errorf( "over is %q" , proxy.Over() ) }
}

func TestALongUploadDoesNotRunOutTheWaitForItsAnswer( t *testing.T ) {
	listener , err := net.Listen( "tcp4" , "127.0.0.1:0" )
	if err != nil { t.Fatal( err ) }
	defer listener.Close()
	go func() {
		far , err := listener.Accept()
		if err == nil { io.Copy( io.Discard , far ) }
	}()
	plain , err := net.Dial( "tcp4" , listener.Addr().String() )
	if err != nil { t.Fatal( err ) }
	defer plain.Close()
	conn := idleConn{ plain , 400 * time.Millisecond }
	ended := make( chan time.Time , 1 )
	go func() {
		conn.Read( make( []byte , 1 ) )
		ended <- time.Now()
	}()
	var last time.Time
	for range 12 {
		time.Sleep( 100 * time.Millisecond )
		last = time.Now()
		if _ , err = conn.Write( []byte( "x" ) ); err != nil { t.Fatal( err ) }
	}
	select {
	case at := <-ended:
		if at.Before( last ) { t.Error( "the wait for the answer ran out during the upload" ) }
	case <-time.After( 5 * time.Second ):
		t.Error( "the wait for the answer never ends" )
	}
}

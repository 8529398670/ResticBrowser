package remotes

import (
	tls "crypto/tls"
	x509 "crypto/x509"
	base64 "encoding/base64"
	io "io"
	net "net"
	strings "strings"
	testing "testing"
	time "time"

	models "resticbrowser/server/models"
)

// handshake is the two sides of a connection meeting, over the loopback.
func handshake( server *tls.Config , client *tls.Config ) ( client_err error , server_err error ) {
	listener , err := net.Listen( "tcp" , "127.0.0.1:0" )
	if err != nil { return }
	defer listener.Close()
	ended := make( chan error , 1 )
	go func() {
		far , err := listener.Accept()
		if err != nil { ended <- err ; return }
		defer far.Close()
		far.SetDeadline( time.Now().Add( 10 * time.Second ) )
		ended <- tls.Server( far , server ).Handshake()
	}()
	near , err := net.Dial( "tcp" , listener.Addr().String() )
	if err != nil { client_err = err ; return }
	defer near.Close()
	near.SetDeadline( time.Now().Add( 10 * time.Second ) )
	client_err = tls.Client( near , client ).Handshake()
	near.Close()
	server_err = <-ended
	return
}

func newOwn( t *testing.T ) ( own *models.LinkOwn ) {
	t.Helper()
	certificate , key , err := makeCertificate()
	if err != nil { t.Fatal( err ) }
	own = &models.LinkOwn{ ID: "abcdefgh1" , Certificate: certificate , Key: key }
	return
}

func TestACertificateIsMadeAndSpokenWith( t *testing.T ) {
	own := newOwn( t )
	fingerprint , err := Fingerprint( own )
	if err != nil || len( fingerprint ) != 64 || strings.ToLower( fingerprint ) != fingerprint { t.Fatalf( "fingerprint %q, %v" , fingerprint , err ) }
	der , _ := base64.StdEncoding.DecodeString( own.Certificate )
	parsed , err := x509.ParseCertificate( der )
	if err != nil { t.Fatal( err ) }
	if parsed.NotAfter.Year() != 4096 || parsed.NotBefore.Year() != 1975 || len( parsed.DNSNames ) != 1 || parsed.DNSNames[ 0 ] != "restic-browser" { t.Errorf( "certificate %v %v %v" , parsed.NotBefore , parsed.NotAfter , parsed.DNSNames ) }
	server , err := ServerTLS( own )
	if err != nil { t.Fatal( err ) }
	client , err := pinned( fingerprint )
	if err != nil { t.Fatal( err ) }
	if client_err , server_err := handshake( server , client ) ; client_err != nil || server_err != nil { t.Errorf( "the right certificate was refused: %v, %v" , client_err , server_err ) }
	// Two made are not the same.
	if other := newOwn( t ) ; other.Certificate == own.Certificate || other.Key == own.Key { t.Error( "the same certificate was made twice" ) }
}

func TestAnotherCertificateIsNotBelieved( t *testing.T ) {
	own , other := newOwn( t ) , newOwn( t )
	fingerprint , _ := Fingerprint( own )
	server , _ := ServerTLS( other )
	client , _ := pinned( fingerprint )
	client_err , _ := handshake( server , client )
	if client_err == nil { t.Fatal( "a certificate with another hash was taken" ) }
	if strings.Contains( client_err.Error() , "not the one this server was linked with" ) == false { t.Errorf( "got %v" , client_err ) }
}

func TestTheCertificateWithoutItsKeyIsNotBelieved( t *testing.T ) {
	own , other := newOwn( t ) , newOwn( t )
	fingerprint , _ := Fingerprint( own )
	// Whoever has read the certificate, which is public, but has a key of its own.
	mixed := &models.LinkOwn{ Certificate: own.Certificate , Key: other.Key }
	server , err := ServerTLS( mixed )
	if err != nil { t.Fatal( err ) }
	client , _ := pinned( fingerprint )
	if client_err , _ := handshake( server , client ) ; client_err == nil { t.Error( "the hash matched, and the signature was not checked" ) }
}

func TestNoCertificateToKnowTheServerByIsNoCertificate( t *testing.T ) {
	for _ , text := range []string{ "" , "abc" , strings.Repeat( "a" , 63 ) , strings.Repeat( "a" , 65 ) } {
		if _ , err := pinned( text ) ; err == nil || err.Error() != "there is no certificate to know the other server by" { t.Errorf( "%q gave %v" , text , err ) }
	}
}

func TestOnlyTLS13IsSpoken( t *testing.T ) {
	own := newOwn( t )
	fingerprint , _ := Fingerprint( own )
	client , _ := pinned( fingerprint )
	old := &tls.Config{ MinVersion: tls.VersionTLS12 , MaxVersion: tls.VersionTLS12 }
	server , _ := ServerTLS( own )
	if client_err , _ := handshake( server , old ) ; client_err == nil { t.Error( "a client of TLS 1.2 was let in" ) }
	server12 := &tls.Config{ MinVersion: tls.VersionTLS12 , MaxVersion: tls.VersionTLS12 , Certificates: server.Certificates }
	if client_err , _ := handshake( server12 , client ) ; client_err == nil { t.Error( "a server of TLS 1.2 was believed" ) }
}

func TestAResumedConnectionIsCheckedToo( t *testing.T ) {
	own := newOwn( t )
	fingerprint , _ := Fingerprint( own )
	server , _ := ServerTLS( own )
	listener , err := net.Listen( "tcp" , "127.0.0.1:0" )
	if err != nil { t.Fatal( err ) }
	defer listener.Close()
	go func() {
		for {
			far , err := listener.Accept()
			if err != nil { return }
			go func() {
				defer far.Close()
				far.SetDeadline( time.Now().Add( 5 * time.Second ) )
				side := tls.Server( far , server )
				if side.Handshake() == nil { side.Write( []byte( "x" ) ) ; io.Copy( io.Discard , side ) }
			}()
		}
	}()
	cache := tls.NewLRUClientSessionCache( 4 )
	meet := func( known string ) ( resumed bool , err error ) {
		config , _ := pinned( known )
		config.ClientSessionCache , config.ServerName = cache , "restic-browser"
		near , err := net.Dial( "tcp" , listener.Addr().String() )
		if err != nil { return }
		defer near.Close()
		near.SetDeadline( time.Now().Add( 5 * time.Second ) )
		connection := tls.Client( near , config )
		if err = connection.Handshake() ; err != nil { return }
		// The ticket of the session is read with what the server writes.
		connection.Read( make( []byte , 1 ) )
		resumed = connection.ConnectionState().DidResume
		return
	}
	if _ , err = meet( fingerprint ) ; err != nil { t.Fatal( err ) }
	resumed , err := meet( fingerprint )
	if err != nil || resumed == false { t.Fatalf( "the second meeting did not resume the session: %v, %v" , resumed , err ) }
	// Asked again with a hash that is not the one, the session is not a way round it.
	if _ , err = meet( strings.Repeat( "b" , 64 ) ) ; err == nil { t.Error( "a session with another hash was taken" ) }
}

func TestAnyoneIsAcceptedOnlyToAskWhoIsThere( t *testing.T ) {
	own := newOwn( t )
	server , _ := ServerTLS( own )
	if client_err , server_err := handshake( server , anyone() ) ; client_err != nil || server_err != nil { t.Errorf( "got %v, %v" , client_err , server_err ) }
}

func TestACertificateThatDoesNotReadIsSaid( t *testing.T ) {
	if _ , err := Fingerprint( &models.LinkOwn{ Certificate: "not base64 !" } ) ; err == nil || err.Error() != "the certificate of the link port does not read" { t.Errorf( "got %v" , err ) }
	if _ , err := ServerTLS( &models.LinkOwn{ Certificate: "AAAA" , Key: "AAAA" } ) ; err == nil { t.Error( "a key that is none was taken" ) }
}

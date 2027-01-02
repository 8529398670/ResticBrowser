package main

import (
	context "context"
	tls "crypto/tls"
	json "encoding/json"
	errors "errors"
	fmt "fmt"
	io "io"
	net "net"
	http "net/http"
	url "net/url"
	strings "strings"
	sync "sync"
	time "time"

	wire "resticbrowser/server/wire"
)

const (
	// patience is how long a read or a write may wait: the server holds an
	// answer back for up to 25 seconds.
	patience = 70 * time.Second
	// connectWait is how long a connection may take to open.
	connectWait = 20 * time.Second
	// transferWait is a large file on a slow line.
	transferWait = 60 * time.Minute
	// mostBytes is the most of an answer that is read: the largest file of a
	// repo is 144 MiB, and so is no program.
	mostBytes = 200 << 20
)

// Fault is why a request came to nothing: the server said no, or could not be
// reached.
type Fault struct {
	// status is what the server answered, and 0 when it did not.
	status int
	text   string
}

func ( fault *Fault ) Error() ( text string ) {
	text = fault.text
	return
}

// Status is the server's answer, or 0 when there was none.
func ( fault *Fault ) Status() ( status int ) {
	status = fault.status
	return
}

// refused is what the server said, with its status.
func refused( status int , said string ) ( fault *Fault ) {
	fault = &Fault{ status: status , text: said }
	return
}

// away is a request that did not get there, or an answer that makes no sense.
func away( text string ) ( fault *Fault ) {
	fault = &Fault{ text: "the server cannot be reached: " + text }
	return
}

// statusOf is the server's answer in a fault, or 0 when it is none.
func statusOf( err error ) ( status int ) {
	var fault *Fault
	if errors.As( err , &fault ) { status = fault.status }
	return
}

// idleConn gives each read and each write its own time. The transport waits for
// an answer from the moment it begins to send, so a write gives that read more
// time too: a large file on a slow line takes longer than one wait.
type idleConn struct {
	net.Conn
	wait time.Duration
}

func ( conn idleConn ) Read( buffer []byte ) ( read int , err error ) {
	conn.Conn.SetReadDeadline( time.Now().Add( conn.wait ) )
	read , err = conn.Conn.Read( buffer )
	return
}

func ( conn idleConn ) Write( buffer []byte ) ( written int , err error ) {
	conn.Conn.SetDeadline( time.Now().Add( conn.wait ) )
	written , err = conn.Conn.Write( buffer )
	conn.Conn.SetReadDeadline( time.Now().Add( conn.wait ) )
	return
}

// newClient is an HTTP/1.1 client that does not follow a redirect, and
// verifies certificates against the roots of this system.
func newClient() ( client *http.Client ) {
	dialer := &net.Dialer{ Timeout: connectWait , KeepAlive: 30 * time.Second }
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: func( ctx context.Context , network string , address string ) ( conn net.Conn , err error ) {
			plain , err := dialer.DialContext( ctx , network , address )
			if err != nil { return }
			conn = idleConn{ plain , patience }
			return
		},
		// A map with nothing in it keeps it to HTTP/1.1.
		TLSNextProto:       map[ string ]func( string , *tls.Conn ) http.RoundTripper{},
		DisableCompression: true,
		MaxIdleConns:       4,
		IdleConnTimeout:    30 * time.Second,
	}
	client = &http.Client{
		Transport: transport,
		Timeout:   transferWait,
		CheckRedirect: func( *http.Request , []*http.Request ) ( err error ) {
			err = http.ErrUseLastResponse
			return
		},
	}
	return
}

// Link is the way to the server: over the SSH tunnel while there is one, else
// HTTPS. Both lead to the same routes.
type Link struct {
	server string
	token  string
	client *http.Client

	lock   sync.Mutex
	tunnel *Tunnel
}

// CheckServer says which address the token may be sent to: HTTPS, or this very
// computer.
func CheckServer( server string ) ( checked string , err error ) {
	server = strings.TrimRight( strings.TrimSpace( server ) , "/" )
	parsed , err := url.Parse( server )
	if err != nil || strings.Contains( server , "#" ) {
		if err == nil { err = errors.New( "invalid uri character" ) }
		return
	}
	host := parsed.Hostname()
	is_local := host == "localhost" || host == "127.0.0.1" || host == "::1"
	is_plain := strings.TrimRight( parsed.Path , "/" ) == "" && parsed.RawQuery == "" && parsed.ForceQuery == false
	switch {
	case parsed.Scheme == "https" && is_plain && host != "":
		checked = server
	case parsed.Scheme == "http" && is_plain && is_local:
		checked = server
	case parsed.Scheme == "http":
		err = fmt.Errorf( "%s is not HTTPS: anyone on the way could read this computer's token" , server )
	default:
		err = fmt.Errorf( "%s is not the address of a server" , server )
	}
	return
}

// NewLink is the way to the server the settings name.
func NewLink( settings *Settings ) ( link *Link ) {
	link = &Link{ server: settings.Server , token: settings.Token , client: newClient() }
	return
}

// openTunnel is the tunnel when there is one and it is up.
func ( link *Link ) openTunnel() ( tunnel *Tunnel ) {
	link.lock.Lock()
	defer link.lock.Unlock()
	if link.tunnel != nil && link.tunnel.IsUp() { tunnel = link.tunnel }
	return
}

// CloseTunnel ends the tunnel, if there is one.
func ( link *Link ) CloseTunnel() {
	link.putTunnel( nil )
}

// putTunnel replaces the tunnel, and ends the one it replaces.
func ( link *Link ) putTunnel( tunnel *Tunnel ) {
	link.lock.Lock()
	old := link.tunnel
	link.tunnel = tunnel
	link.lock.Unlock()
	if old != nil { old.Close() }
}

func ( link *Link ) knownTunnel() ( tunnel *Tunnel ) {
	link.lock.Lock()
	defer link.lock.Unlock()
	tunnel = link.tunnel
	return
}

// Via says which way the server is reached now.
func ( link *Link ) Via() ( via wire.Via ) {
	via = wire.Https
	if link.openTunnel() != nil { via = wire.Ssh }
	return
}

func ( link *Link ) address( path string ) ( address string ) {
	if tunnel := link.openTunnel(); tunnel != nil {
		address = fmt.Sprintf( "http://127.0.0.1:%d%s" , tunnel.Port , path )
		return
	}
	address = link.server + path
	return
}

// send makes a request with the token, and answers what came back if the
// server said yes.
func ( link *Link ) send( method string , path string , kind string , body io.Reader , length int64 ) ( answer *http.Response , err error ) {
	if length == 0 { body = http.NoBody }
	request , err := http.NewRequest( method , link.address( path ) , body )
	if err != nil {
		err = away( err.Error() )
		return
	}
	request.ContentLength = length
	request.Header.Set( "User-Agent" , "restic-client" )
	request.Header.Set( wire.TokenHeader , link.token )
	if kind != "" { request.Header.Set( "Content-Type" , kind ) }
	got , err := link.client.Do( request )
	if err != nil {
		var inner *url.Error
		if errors.As( err , &inner ) { err = inner.Err }
		err = away( err.Error() )
		return
	}
	answer , err = checked( got )
	return
}

// Get asks for a file. The body is the caller's to close.
func ( link *Link ) Get( path string ) ( answer *http.Response , err error ) {
	answer , err = link.send( http.MethodGet , path , "" , nil , 0 )
	return
}

func ( link *Link ) Head( path string ) ( answer *http.Response , err error ) {
	answer , err = link.send( http.MethodHead , path , "" , nil , 0 )
	return
}

// PostBytes sends a body of the length given, as it comes. The body of the
// answer is the caller's to close.
func ( link *Link ) PostBytes( path string , kind string , body io.Reader , length int64 ) ( answer *http.Response , err error ) {
	answer , err = link.send( http.MethodPost , path , kind , body , length )
	return
}

// Post sends a message and answers what came back, whole.
func ( link *Link ) Post( path string , message any ) ( reply []byte , err error ) {
	text , err := json.Marshal( message )
	if err != nil {
		err = away( err.Error() )
		return
	}
	answer , err := link.PostBytes( path , "application/json" , strings.NewReader( string( text ) ) , int64( len( text ) ) )
	if err != nil { return }
	reply , err = Read( answer )
	return
}

// Ask sends a message and reads the answer into out.
func ( link *Link ) Ask( path string , message any , out any ) ( err error ) {
	reply , err := link.Post( path , message )
	if err != nil { return }
	if err = json.Unmarshal( reply , out ); err != nil {
		err = away( "its answer makes no sense: " + err.Error() )
	}
	return
}

// Read is the whole body of an answer, which it closes.
func Read( answer *http.Response ) ( body []byte , err error ) {
	defer answer.Body.Close()
	body , err = io.ReadAll( io.LimitReader( answer.Body , mostBytes + 1 ) )
	if err == nil && len( body ) > mostBytes { err = errors.New( "the body is over the limit" ) }
	if err != nil {
		body = nil
		err = away( err.Error() )
	}
	return
}

// checked lets an answer through when the server said yes.
func checked( answer *http.Response ) ( same *http.Response , err error ) {
	if answer.StatusCode >= 200 && answer.StatusCode < 300 {
		same = answer
		return
	}
	defer answer.Body.Close()
	text , _ := io.ReadAll( io.LimitReader( answer.Body , 64 << 10 ) )
	var said struct { Error any `json:"error"` }
	json.Unmarshal( text , &said )
	// A proxy in between has pages of its own for a server that is not there.
	if words , ok := said.Error.( string ); ok {
		err = refused( answer.StatusCode , words )
		return
	}
	err = away( fmt.Sprintf( "it answered %d" , answer.StatusCode ) )
	return
}

// KeepTunnel keeps the tunnel as the server wants it. It answers why it does
// not work, and nothing when it does.
func KeepTunnel( link *Link , place *Place , host string , port uint16 ) ( problem string ) {
	known := link.knownTunnel()
	if known != nil && known.Host == host && known.IsUp() { return }
	link.putTunnel( nil )
	if host == "" || port == 0 { return }
	tunnel , problem := OpenTunnel( host , port , place )
	if problem != "" { return }
	link.putTunnel( tunnel )
	return
}

// pathPart is a piece of a path, as it goes into an address.
func pathPart( part string ) ( escaped string ) {
	escaped = url.PathEscape( part )
	return
}

package remotes

import (
	context "context"
	base64 "encoding/base64"
	io "io"
	net "net"
	http "net/http"
	strconv "strconv"
	strings "strings"

	encryption "resticbrowser/server/encryption"
	linkmsg "resticbrowser/server/linkmsg"
	repostore "resticbrowser/server/repostore"
	reposettings "resticbrowser/server/reposettings"
	wire "resticbrowser/server/wire"
)

// What restic takes for the repo of a linked server: a server on this computer
// only, that speaks restic's REST protocol and carries each file from the real
// one. It only reads.

const (
	listType  = "application/vnd.x.restic.rest.v2"
	proxyUser = "restic"
)

// proxy is the server on this computer.
type proxy struct {
	port     int
	address  string
	password string
	server   *http.Server
}

// startProxy listens on 127.0.0.1 only, at a port of the system's choosing.
func startProxy( links *Links ) ( started *proxy , err error ) {
	password := encryption.GenerateURLToken( 24 )
	key := "Basic " + base64.StdEncoding.EncodeToString( []byte( proxyUser + ":" + password ) )
	listener , err := net.Listen( "tcp4" , "127.0.0.1:0" )
	if err != nil { return }
	server := &http.Server{ Handler: &inside{ links: links , key: key } }
	started = &proxy{ port: listener.Addr().( *net.TCPAddr ).Port , address: listener.Addr().String() , password: password , server: server }
	go server.Serve( listener )
	return
}

// close ends the server, and what it is carrying.
func ( one *proxy ) close() {
	one.server.Close()
}

// inside is the handler of the server.
type inside struct {
	links *Links
	// key is the `Authorization` restic sends: others on this computer do not know it.
	key string
}

// wish is what of which server restic wants.
type wish struct {
	server  string
	path    string
	is_list bool
}

// wishOf reads the path of a request of restic's.
func wishOf( path string ) ( found *wish ) {
	parts := strings.Split( strings.TrimLeft( path , "/" ) , "/" )
	var server , repo , kind , name string
	switch {
	case len( parts ) == 3 && parts[ 2 ] == "config":
		server , repo , kind , name = parts[ 0 ] , parts[ 1 ] , "config" , "config"
	case len( parts ) == 4:
		server , repo , kind , name = parts[ 0 ] , parts[ 1 ] , parts[ 2 ] , parts[ 3 ]
	default:
		return
	}
	is_name := true
	for index := 0; index < len( name ); index++ {
		each := name[ index ]
		if each >= 'a' && each <= 'z' || each >= 'A' && each <= 'Z' || each >= '0' && each <= '9' { continue }
		is_name = false
	}
	if _ , known := repostore.ParseKind( kind ) ; reposettings.ValidName( repo ) == false || is_name == false || known == false { return }
	wanted := "/api/peer/repos/" + repo + "/files/" + kind
	if name != "" { wanted += "/" + name }
	found = &wish{ server: server , path: wanted , is_list: name == "" }
	return
}

// rangeQuery is `bytes=5-9` as the query for an offset and a length. Empty when
// it is none.
func rangeQuery( header string ) ( query string ) {
	spec , ok := strings.CutPrefix( strings.TrimSpace( header ) , "bytes=" )
	if ok == false { return }
	from_text , to_text , ok := strings.Cut( spec , "-" )
	if ok == false { return }
	from , err := strconv.ParseUint( from_text , 10 , 64 )
	if err != nil { return }
	if to_text == "" {
		query = "?offset=" + strconv.FormatUint( from , 10 )
		return
	}
	to , err := strconv.ParseUint( to_text , 10 , 64 )
	if err != nil || to < from || to - from == ^uint64( 0 ) { return }
	query = "?offset=" + strconv.FormatUint( from , 10 ) + "&length=" + strconv.FormatUint( to - from + 1 , 10 )
	return
}

func ( handler *inside ) ServeHTTP( writer http.ResponseWriter , request *http.Request ) {
	if encryption.ConstantTimeEqual( request.Header.Get( "Authorization" ) , handler.key ) == false {
		writer.WriteHeader( http.StatusUnauthorized )
		return
	}
	is_head := request.Method == http.MethodHead
	if is_head == false && request.Method != http.MethodGet {
		writer.WriteHeader( http.StatusForbidden )
		return
	}
	wanted := wishOf( request.URL.EscapedPath() )
	if wanted == nil {
		writer.WriteHeader( http.StatusNotFound )
		return
	}
	links := handler.links
	links.lock.Lock()
	var found *way
	if one := links.known[ wanted.server ] ; one != nil { found = one.way }
	links.lock.Unlock()
	if found == nil {
		var err error
		if found , err = links.way( wanted.server ) ; err != nil {
			writer.WriteHeader( http.StatusBadGateway )
			return
		}
	}
	part := rangeQuery( request.Header.Get( "Range" ) )
	method := http.MethodGet
	if is_head { method = http.MethodHead }
	ctx , cancel := context.WithCancel( request.Context() )
	defer cancel()
	ask , err := newRequest( ctx , method , found.base + wanted.path + part , nil )
	if err != nil {
		writer.WriteHeader( http.StatusBadGateway )
		return
	}
	ask.Header.Set( linkmsg.PeerHeader , found.token )
	answer , err := found.client.Do( ask )
	if err != nil {
		links.lose( wanted.server , found )
		writer.WriteHeader( http.StatusBadGateway )
		return
	}
	defer answer.Body.Close()
	if answer.StatusCode < 200 || answer.StatusCode > 299 {
		status := answer.StatusCode
		if status < 100 || status > 999 { status = http.StatusBadGateway }
		writer.WriteHeader( status )
		return
	}
	status := http.StatusOK
	if part != "" { status = http.StatusPartialContent }
	content_type := "application/octet-stream"
	if wanted.is_list { content_type = listType }
	writer.Header().Set( "Content-Type" , content_type )
	if size := answer.Header.Get( wire.SizeHeader ) ; size != "" {
		if parsed , err := strconv.ParseUint( size , 10 , 64 ) ; err == nil { writer.Header().Set( "Content-Length" , strconv.FormatUint( parsed , 10 ) ) }
	}
	writer.WriteHeader( status )
	if is_head { return }
	io.Copy( writer , answer.Body )
}


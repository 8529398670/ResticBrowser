package main

import (
	context "context"
	subtle "crypto/subtle"
	rand "crypto/rand"
	base64 "encoding/base64"
	hex "encoding/hex"
	json "encoding/json"
	errors "errors"
	fmt "fmt"
	io "io"
	log "log"
	net "net"
	http "net/http"
	strconv "strconv"
	strings "strings"
	sync "sync"
	atomic "sync/atomic"
	time "time"

	wire "resticbrowser/server/wire"
)

const (
	// proxyWorkers is how many requests are answered at once: restic opens five
	// connections at once.
	proxyWorkers = 8
	// proxyMostBytes is the most a file added may have.
	proxyMostBytes = 144 << 20
	listType       = "application/vnd.x.restic.rest.v2"
	bytesType      = "application/octet-stream"
	proxyUser      = "restic"
)

// Proxy is what restic takes for its repo: a small server on this computer
// only, that speaks restic's REST protocol and carries each file to the real
// one.
type Proxy struct {
	Port     uint16
	password string
	link     *Link
	run      string
	// key is the `Authorization` restic sends: others on this computer do not
	// know it.
	key    string
	server *http.Server
	slots  chan struct{}

	lock sync.Mutex
	over string
}

// wishKind is what restic asks for.
type wishKind uint8

const (
	// wishNo is what a backup never needs.
	wishNo wishKind = iota
	wishList
	wishSize
	wishRead
	wishAdd
	wishRemoveLock
)

// wish is what restic wants, from a method and an address: a kind of file, and
// its name.
type wish struct {
	kind wishKind
	a    string
	b    string
}

func isWord( word string ) ( ok bool ) {
	if word == "" { return }
	for at := 0; at < len( word ); at++ {
		c := word[ at ]
		if ( c < '0' || c > '9' ) && ( c < 'a' || c > 'z' ) && ( c < 'A' || c > 'Z' ) { return }
	}
	ok = true
	return
}

// wishOf reads what restic wants from a method and an address.
func wishOf( method string , address string ) ( found wish ) {
	path , _ , _ := strings.Cut( address , "?" )
	path = strings.TrimLeft( path , "/" )
	kind , name , split := strings.Cut( path , "/" )
	switch {
	case split == false && path == "config" && method == http.MethodGet:
		found = wish{ wishRead , path , path }
	case split == false && path == "config" && method == http.MethodHead:
		found = wish{ wishSize , path , path }
	case split && name == "" && method == http.MethodGet && isWord( kind ):
		found = wish{ wishList , kind , "" }
	case split && isWord( kind ) && isWord( name ):
		switch {
		case method == http.MethodGet:
			found = wish{ wishRead , kind , name }
		case method == http.MethodHead:
			found = wish{ wishSize , kind , name }
		case method == http.MethodPost:
			found = wish{ wishAdd , kind , name }
		case method == http.MethodDelete && kind == "locks":
			found = wish{ wishRemoveLock , name , "" }
		}
	}
	return
}

// byteRange is `bytes=5-9` as an offset and a length.
type byteRange struct {
	from      uint64
	length    uint64
	hasLength bool
}

func rangeOf( text string ) ( part byteRange , ok bool ) {
	rest , has := strings.CutPrefix( strings.TrimSpace( text ) , "bytes=" )
	if has == false { return }
	from , to , split := strings.Cut( rest , "-" )
	if split == false { return }
	start , err := strconv.ParseUint( from , 10 , 64 )
	if err != nil { return }
	part.from = start
	if to == "" { return part , true }
	last , err := strconv.ParseUint( to , 10 , 64 )
	if err != nil || last < start || last - start == ^uint64( 0 ) { return part , false }
	part.length , part.hasLength = last - start + 1 , true
	ok = true
	return
}

// StartProxy has a proxy listen on this computer's own address, for the run.
func StartProxy( link *Link , run string ) ( proxy *Proxy , err error ) {
	listener , err := net.Listen( "tcp4" , "127.0.0.1:0" )
	if err != nil {
		err = fmt.Errorf( "no port for restic: %w" , err )
		return
	}
	random := make( []byte , 24 )
	if _ , err = rand.Read( random ); err != nil {
		listener.Close()
		err = fmt.Errorf( "no random numbers: %w" , err )
		return
	}
	password := hex.EncodeToString( random )
	proxy = &Proxy{
		Port:     uint16( listener.Addr().( *net.TCPAddr ).Port ) ,
		password: password ,
		link:     link ,
		run:      run ,
		key:      "Basic " + base64.StdEncoding.EncodeToString( []byte( proxyUser + ":" + password ) ) ,
		slots:    make( chan struct{} , proxyWorkers ) ,
	}
	proxy.server = &http.Server{ Handler: http.HandlerFunc( proxy.answer ) , ErrorLog: log.New( io.Discard , "" , 0 ) }
	go proxy.server.Serve( listener )
	return
}

// Environment is what restic needs in its environment to be let in.
func ( proxy *Proxy ) Environment() ( pairs []string ) {
	pairs = []string{ "RESTIC_REST_USERNAME=" + proxyUser , "RESTIC_REST_PASSWORD=" + proxy.password }
	return
}

// Over is why there is no use in going on, once the server said so.
func ( proxy *Proxy ) Over() ( reason string ) {
	proxy.lock.Lock()
	defer proxy.lock.Unlock()
	reason = proxy.over
	return
}

// Close ends the proxy, when the requests it is answering are answered.
func ( proxy *Proxy ) Close() {
	ctx , stop := context.WithTimeout( context.Background() , time.Minute )
	defer stop()
	if proxy.server.Shutdown( ctx ) != nil { proxy.server.Close() }
}

// reply is a status and a body, or a part of a file.
type reply struct {
	status int
	kind   string
	body   []byte
	// stream is a body that is carried on as it comes, with its size when it
	// is known, and -1 when it is not.
	stream io.ReadCloser
	size   int64
	// head is the size of a file, for HEAD, which has no body of its own.
	head int64
}

func newReply( status int ) ( made reply ) {
	made = reply{ status: status , kind: bytesType , size: -1 , head: -1 }
	return
}

func ( proxy *Proxy ) answer( w http.ResponseWriter , r *http.Request ) {
	proxy.slots <- struct{}{}
	defer func() { <-proxy.slots }()
	var made reply
	if subtle.ConstantTimeCompare( []byte( r.Header.Get( "Authorization" ) ) , []byte( proxy.key ) ) == 1 {
		made = proxy.serve( r )
	} else {
		made = newReply( 401 )
	}
	if made.stream != nil { defer made.stream.Close() }
	w.Header().Set( "Content-Type" , made.kind )
	switch {
	case made.head >= 0:
		w.Header().Set( "Content-Length" , strconv.FormatInt( made.head , 10 ) )
	case made.stream != nil && made.size >= 0:
		w.Header().Set( "Content-Length" , strconv.FormatInt( made.size , 10 ) )
	case made.stream == nil:
		w.Header().Set( "Content-Length" , strconv.Itoa( len( made.body ) ) )
	}
	w.WriteHeader( made.status )
	if made.stream == nil {
		w.Write( made.body )
		return
	}
	// A file that comes in part ends the connection, so restic asks again.
	copied , err := io.Copy( w , io.LimitReader( made.stream , mostBytes + 1 ) )
	if err != nil || copied > mostBytes || ( made.size >= 0 && copied != made.size ) { panic( http.ErrAbortHandler ) }
}

func ( proxy *Proxy ) serve( r *http.Request ) ( made reply ) {
	made , err := proxy.carry( r , wishOf( r.Method , r.RequestURI ) )
	if err == nil { return }
	// These do not get better by asking again, which restic would do for a
	// quarter of an hour.
	status := statusOf( err )
	switch status {
	case 401 , 409 , 410 , 413:
		proxy.lock.Lock()
		if proxy.over == "" { proxy.over = err.Error() }
		proxy.lock.Unlock()
	}
	if status == 0 { status = 502 }
	made = newReply( status )
	return
}

// sizeOf is the size a file says it has.
func sizeOf( answer *http.Response ) ( size int64 , ok bool ) {
	size , err := strconv.ParseInt( answer.Header.Get( wire.SizeHeader ) , 10 , 64 )
	ok = err == nil && size >= 0
	return
}

// tracked remembers whether a body failed to come. The transport can still be
// reading it when the server has answered already.
type tracked struct {
	body io.Reader
	bad  atomic.Bool
}

func ( track *tracked ) Read( buffer []byte ) ( read int , err error ) {
	read , err = track.body.Read( buffer )
	// One that is shorter than it said fails too, and not with io.EOF.
	if err != nil && err != io.EOF { track.bad.Store( true ) }
	return
}

func ( proxy *Proxy ) carry( r *http.Request , found wish ) ( made reply , err error ) {
	files := "/api/client/runs/" + proxy.run + "/files"
	switch found.kind {
	case wishList:
		answer , err := proxy.link.Get( files + "/" + found.a )
		if err != nil { return made , err }
		text , err := Read( answer )
		if err != nil { return made , err }
		var list []wire.RepoFile
		if err = json.Unmarshal( text , &list ); err != nil || list == nil {
			if err == nil { err = errors.New( "invalid type: null, expected a sequence" ) }
			return made , away( err.Error() )
		}
		body , err := json.Marshal( list )
		if err != nil { return made , away( err.Error() ) }
		made = newReply( 200 )
		made.kind , made.body = listType , body
	case wishSize:
		answer , err := proxy.link.Head( files + "/" + found.a + "/" + found.b )
		if err != nil { return made , err }
		answer.Body.Close()
		size , ok := sizeOf( answer )
		if ok == false { return made , away( "it gave no size" ) }
		made = newReply( 200 )
		made.head = size
	case wishRead:
		query := ""
		part , isPart := rangeOf( r.Header.Get( "Range" ) )
		switch {
		case isPart && part.hasLength:
			query = fmt.Sprintf( "?offset=%d&length=%d" , part.from , part.length )
		case isPart:
			query = fmt.Sprintf( "?offset=%d" , part.from )
		}
		answer , err := proxy.link.Get( files + "/" + found.a + "/" + found.b + query )
		if err != nil { return made , err }
		status := 200
		if isPart { status = 206 }
		made = newReply( status )
		made.stream = answer.Body
		if size , ok := sizeOf( answer ); ok { made.size = size }
	case wishAdd:
		if r.ContentLength > proxyMostBytes { return newReply( 400 ) , nil }
		length := r.ContentLength
		var body io.Reader = r.Body
		if length < 0 {
			// It comes without its length, so it is held to send it.
			held , readErr := io.ReadAll( io.LimitReader( r.Body , proxyMostBytes + 1 ) )
			if readErr != nil { return newReply( 400 ) , nil }
			length , body = int64( len( held ) ) , strings.NewReader( string( held ) )
		}
		track := &tracked{ body: io.LimitReader( body , length ) }
		answer , err := proxy.link.PostBytes( files + "/" + found.a + "/" + found.b , bytesType , track , length )
		if track.bad.Load() {
			if err == nil { answer.Body.Close() }
			return newReply( 400 ) , nil
		}
		if err != nil { return made , err }
		if _ , err = Read( answer ); err != nil { return made , err }
		made = newReply( 200 )
	case wishRemoveLock:
		path := "/api/client/runs/" + proxy.run + "/locks/" + found.a + "/delete"
		if _ , err = proxy.link.Post( path , map[ string ]any{} ); err != nil { return made , err }
		made = newReply( 200 )
	default:
		made = newReply( 403 )
	}
	return
}

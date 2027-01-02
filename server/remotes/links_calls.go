package remotes

import (
	bytes "bytes"
	context "context"
	json "encoding/json"
	errors "errors"
	io "io"
	http "net/http"
	os "os"
	exec "os/exec"
	strconv "strconv"
	strings "strings"
	atomic "sync/atomic"
	time "time"

	linkmsg "resticbrowser/server/linkmsg"
	refusal "resticbrowser/server/refusal"
	remote "resticbrowser/server/remote"
	repostore "resticbrowser/server/repostore"
	reposettings "resticbrowser/server/reposettings"
	wire "resticbrowser/server/wire"
)

// The calls to linked servers.

// reply is an answer that is being read. Its owner closes it.
type reply struct {
	status int
	header http.Header
	body   io.ReadCloser
	cancel context.CancelFunc
}

// close ends the request and frees what it holds.
func ( one *reply ) close() {
	one.cancel()
	one.body.Close()
}

// failed is a linked server that did not give what was asked for.
func failed( message string ) ( err error ) {
	err = &remote.Failed{ Message: message }
	return
}

// decodeJSON reads what a linked server said.
func decodeJSON( text []byte , out any ) ( err error ) {
	err = json.Unmarshal( text , out )
	return
}

// said is the words in a refusal of this app.
func said( text []byte ) ( words string ) {
	var answer struct {
		Error any `json:"error"`
	}
	if json.Unmarshal( text , &answer ) != nil { return }
	if found , ok := answer.Error.( string ) ; ok { words = firstChars( withoutControls( found ) , 300 ) }
	return
}

// newRequest is a request of this app to a server.
func newRequest( ctx context.Context , method string , address string , body io.Reader ) ( request *http.Request , err error ) {
	request , err = http.NewRequestWithContext( ctx , method , address , body )
	if err != nil { return }
	request.Header.Set( "User-Agent" , "restic-browser" )
	return
}

// answered is a short answer, whatever its status. It is asked with the token
// and a message.
func ( links *Links ) answered( client *http.Client , method string , address string , token string , message any ) ( status int , text []byte , err error ) {
	payload , err := json.Marshal( message )
	if err != nil { return }
	ctx , cancel := context.WithTimeout( context.Background() , links.timings.greet )
	defer cancel()
	request , err := newRequest( ctx , method , address , bytes.NewReader( payload ) )
	if err != nil { err = errors.New( withoutURL( err ).Error() ) ; return }
	request.Header.Set( "Content-Type" , "application/json" )
	request.Header.Set( linkmsg.PeerHeader , token )
	response , err := client.Do( request )
	if err != nil {
		if ctx.Err() != nil { err = errors.New( "no answer in time" ) } else { err = errors.New( rootReason( err ) ) }
		return
	}
	one := &reply{ status: response.StatusCode , header: response.Header , body: response.Body , cancel: cancel }
	defer one.close()
	text , err = links.whole( one , 1 << 20 )
	if err != nil && errors.Is( ctx.Err() , context.DeadlineExceeded ) { err = errors.New( "no answer in time" ) }
	status = response.StatusCode
	return
}

// whole is all of an answer, as long as it is no longer than most.
func ( links *Links ) whole( one *reply , most int ) ( all []byte , err error ) {
	var total_over , idle_over atomic.Bool
	total := time.AfterFunc( links.timings.answer , func() {
		total_over.Store( true )
		one.cancel()
	})
	defer total.Stop()
	buffer := make( []byte , 32 << 10 )
	for {
		idle := time.AfterFunc( links.timings.read , func() {
			idle_over.Store( true )
			one.cancel()
		})
		got , read_err := one.body.Read( buffer )
		idle.Stop()
		if got > 0 {
			if len( all ) + got > most {
				all , err = nil , failed( "the answer is too long" )
				return
			}
			all = append( all , buffer[ : got ]... )
		}
		switch {
		case read_err == io.EOF:
			return
		case read_err != nil && total_over.Load():
			all , err = nil , failed( "the other server answers too slowly" )
			return
		case read_err != nil && idle_over.Load():
			all , err = nil , failed( "the other server stopped sending" )
			return
		case read_err != nil:
			all , err = nil , failed( "the answer was cut off: " + rootReason( read_err ) )
			return
		}
	}
}

// call sends a request until it is answered, and answers what is good. ask
// makes the request, which is made again after an answer that says wait.
func ( links *Links ) call( place string , patience time.Duration , ask func( ctx context.Context , found *way ) ( *http.Request , error ) ) ( answer *reply , err error ) {
	id := strings.TrimPrefix( place , linkmsg.Prefix )
	found , err := links.way( id )
	if err != nil { return }
	for range waits {
		ctx , cancel := context.WithCancel( context.Background() )
		var timed_out atomic.Bool
		timer := time.AfterFunc( patience , func() {
			timed_out.Store( true )
			cancel()
		})
		request , ask_err := ask( ctx , found )
		if ask_err != nil {
			timer.Stop()
			cancel()
			err = ask_err
			return
		}
		request.Header.Set( linkmsg.PeerHeader , found.token )
		response , send_err := found.client.Do( request )
		timer.Stop()
		if send_err == nil && timed_out.Load() {
			response.Body.Close()
			send_err = context.DeadlineExceeded
		}
		if send_err != nil {
			cancel()
			links.lose( id , found )
			if timed_out.Load() {
				err = failed( "the other server did not answer in time" )
			} else {
				err = failed( "the other server does not answer: " + rootReason( send_err ) )
			}
			return
		}
		one := &reply{ status: response.StatusCode , header: response.Header , body: response.Body , cancel: cancel }
		if one.status >= 200 && one.status <= 299 {
			answer = one
			return
		}
		if one.status == http.StatusTooManyRequests {
			one.close()
			wait := uint64( 5 )
			if parsed , parse_err := strconv.ParseUint( strings.TrimSpace( one.header.Get( "Retry-After" ) ) , 10 , 64 ) ; parse_err == nil { wait = parsed }
			links.sleep( time.Duration( min( max( wait , 1 ) , 60 ) ) * time.Second )
			continue
		}
		text , _ := links.whole( one , 64 << 10 )
		one.close()
		err = links.refused( id , found , one.status , said( text ) )
		return
	}
	err = failed( "the other server had too many requests" )
	return
}

// refused is what to do about an answer that is not a good one. Only a
// remote.Failed is worth another try.
func ( links *Links ) refused( id string , found *way , status int , words string ) ( err error ) {
	switch {
	case status == 404:
		err = &remote.Failed{ Message: "the file is not there any more" , IsMissing: true }
	case status == 401:
		links.lose( id , found )
		err = refusal.Conflict( "the other server ended this link" )
	case status == 413 && words == "" && found.through == Public:
		err = &refusal.Refusal{ Status: 413 , Message: "the public address of the other server takes no file this large: have the two reach each other on the LAN or through Tailscale" }
	case ( status == 400 || status == 403 || status == 409 || status == 410 || status == 413 ) && words != "":
		shown := 409
		if status == 413 { shown = 413 }
		err = &refusal.Refusal{ Status: shown , Message: "the other server says: " + words }
	default:
		if words == "" { links.lose( id , found ) }
		if words == "" { words = "status " + strconv.Itoa( status ) }
		err = failed( "the other server failed: " + words )
	}
	return
}

// get is what a linked server answers to a GET of a path.
func ( links *Links ) get( place string , path string , out any ) ( err error ) {
	answer , err := links.call( place , links.timings.answer , func( ctx context.Context , found *way ) ( *http.Request , error ) {
		return newRequest( ctx , http.MethodGet , found.base + path , nil )
	})
	if err != nil { return }
	err = links.read( answer , out )
	return
}

// read is the answer whole, read as JSON. It closes the answer.
func ( links *Links ) read( answer *reply , out any ) ( err error ) {
	defer answer.close()
	text , err := links.whole( answer , mostAnswer )
	if err != nil { return }
	if json.Unmarshal( text , out ) != nil { err = failed( "the other server's answer does not read" ) }
	return
}

// Password is the password of a repo of a linked server.
func ( links *Links ) Password( place string , repo string ) ( password string , err error ) {
	path := "/api/peer/repos/" + repo + "/open"
	payload := []byte( "{}" )
	answer , err := links.call( place , links.timings.greet , func( ctx context.Context , found *way ) ( request *http.Request , err error ) {
		request , err = newRequest( ctx , http.MethodPost , found.base + path , bytes.NewReader( payload ) )
		if err == nil { request.Header.Set( "Content-Type" , "application/json" ) }
		return
	})
	if err != nil { return }
	opened := linkmsg.Opened{}
	if err = links.read( answer , &opened ) ; err != nil { return }
	password = opened.Password
	return
}

// ---------------------------------------------------------------------------
// The files of their repos, in the terms of Remotes

// spot is what a path in a repo there stands for: `photos/data/ab/ab12`.
type spot struct {
	repo string
	kind repostore.Kind
	id   string
	// has_id says the path names a file.
	has_id bool
}

func noSuch() ( err error ) {
	err = refusal.Invalid( "a linked server has only repos" )
	return
}

func parseSpot( path string ) ( found spot , err error ) {
	parts := strings.Split( path , "/" )
	var kind string
	switch {
	case len( parts ) == 2 && parts[ 1 ] == "config":
		found.repo , kind , found.id , found.has_id = parts[ 0 ] , "config" , "config" , true
	case len( parts ) == 2:
		found.repo , kind = parts[ 0 ] , parts[ 1 ]
	case len( parts ) == 4 && parts[ 1 ] == "data":
		found.repo , kind , found.id , found.has_id = parts[ 0 ] , "data" , parts[ 3 ] , true
	case len( parts ) == 3:
		found.repo , kind , found.id , found.has_id = parts[ 0 ] , parts[ 1 ] , parts[ 2 ] , true
	default:
		err = noSuch()
		return
	}
	parsed , ok := repostore.ParseKind( kind )
	if reposettings.ValidName( found.repo ) == false || ok == false {
		err = noSuch()
		return
	}
	found.kind = parsed
	return
}

// file is the path of the file it names.
func ( found spot ) file() ( path string , err error ) {
	if found.has_id == false {
		err = noSuch()
		return
	}
	path = "/api/peer/repos/" + found.repo + "/files/" + found.kind.Folder() + "/" + found.id
	return
}

// Walk is every file of a kind there is in a repo there.
func ( links *Links ) Walk( place string , path string ) ( files []remote.File , err error ) {
	found , err := parseSpot( path )
	if err != nil { return }
	if found.has_id {
		err = noSuch()
		return
	}
	var listed []wire.RepoFile
	if err = links.get( place , "/api/peer/repos/" + found.repo + "/files/" + found.kind.Folder() , &listed ) ; err != nil { return }
	files = make( []remote.File , 0 , len( listed ) )
	for _ , one := range listed { files = append( files , remote.File{ Path: one.Name , Size: one.Size } ) }
	return
}

// List is what a repo there has to list: it is not empty, and there is nothing
// else to list.
func ( links *Links ) List( place string , path string ) ( listed []remote.Entry , err error ) {
	size , err := links.Stat( place , path + "/config" )
	if err != nil { return }
	listed = []remote.Entry{}
	if size != nil { listed = append( listed , remote.Entry{ Name: "config" , Size: size } ) }
	return
}

// Space is how much there is and how much is free for a repo there.
func ( links *Links ) Space( place string , repo string ) ( total *uint64 , free *uint64 , err error ) {
	var shared linkmsg.Shared
	if err = links.get( place , "/api/peer/repos/" + repo , &shared ) ; err != nil { return }
	id := strings.TrimPrefix( place , linkmsg.Prefix )
	total , free = shared.TotalBytes , shared.FreeBytes
	links.lock.Lock()
	defer links.lock.Unlock()
	if one := links.known[ id ] ; one != nil {
		kept := []linkmsg.Shared{}
		for _ , each := range one.shared {
			if each.Repo != repo { kept = append( kept , each ) }
		}
		one.shared = append( kept , shared )
	}
	return
}

// sizeOf is the size a server says a file has.
func sizeOf( header http.Header ) ( size *uint64 ) {
	parsed , err := strconv.ParseUint( header.Get( wire.SizeHeader ) , 10 , 64 )
	if err == nil { size = &parsed }
	return
}

// Stat is how large a file is there, or nil when there is none.
func ( links *Links ) Stat( place string , path string ) ( size *uint64 , err error ) {
	found , err := parseSpot( path )
	if err != nil { return }
	file , err := found.file()
	if err != nil { return }
	answer , err := links.call( place , links.timings.answer , func( ctx context.Context , found *way ) ( *http.Request , error ) {
		return newRequest( ctx , http.MethodHead , found.base + file , nil )
	})
	if err != nil {
		if remote.IsMissing( err ) { err = nil }
		return
	}
	defer answer.close()
	if size = sizeOf( answer.header ) ; size == nil { err = failed( "the other server gave no size" ) }
	return
}

// OpenPart reads a part of a file there: from there on, that many bytes or the rest.
func ( links *Links ) OpenPart( place string , path string , from uint64 , length *uint64 ) ( reading io.ReadCloser , err error ) {
	found , err := parseSpot( path )
	if err != nil { return }
	file , err := found.file()
	if err != nil { return }
	query := "?offset=" + strconv.FormatUint( from , 10 )
	if length != nil { query += "&length=" + strconv.FormatUint( *length , 10 ) }
	answer , err := links.call( place , links.timings.answer , func( ctx context.Context , found *way ) ( *http.Request , error ) {
		return newRequest( ctx , http.MethodGet , found.base + file + query , nil )
	})
	if err != nil { return }
	reading = NewReading( answer.body , answer.cancel , links.timings.read )
	return
}

// Send adds a file. The other server takes it whole or not at all. SendPatience
// is for the file to be sent and for the answer to begin, and no read deadline
// of the connection runs while the file is written, so a large file on a slow
// line has the time. A server that says no half way through is heard.
func ( links *Links ) Send( file string , place string , path string ) ( err error ) {
	found , err := parseSpot( path )
	if err != nil { return }
	to , err := found.file()
	if err != nil { return }
	facts , err := os.Stat( file )
	if err != nil { return }
	size := facts.Size()
	answer , err := links.call( place , links.timings.send , func( ctx context.Context , found *way ) ( request *http.Request , err error ) {
		var content io.Reader
		if size > 0 {
			opened , open_err := os.Open( file )
			if open_err != nil { err = open_err ; return }
			content = opened
		}
		request , err = newRequest( ctx , http.MethodPost , found.base + to , content )
		if err != nil {
			if opened , ok := content.( *os.File ) ; ok { opened.Close() }
			return
		}
		request.Header.Set( "Content-Type" , "application/octet-stream" )
		request.ContentLength = size
		return
	})
	if err != nil { return }
	defer answer.close()
	_ , err = links.whole( answer , 64 << 10 )
	return
}

// TellRestic has restic read a repo of a linked server, through a server of our
// own that only this computer can reach.
func ( links *Links ) TellRestic( command *exec.Cmd , place string , repo string ) ( err error ) {
	id := strings.TrimPrefix( place , linkmsg.Prefix )
	if _ , err = links.way( id ) ; err != nil { return }
	links.proxy_lock.Lock()
	if links.proxy == nil {
		started , start_err := startProxy( links )
		if start_err != nil {
			links.proxy_lock.Unlock()
			err = start_err
			return
		}
		links.proxy = started
	}
	running := links.proxy
	links.proxy_lock.Unlock()
	command.Args = append( command.Args , "--repo" , "rest:http://127.0.0.1:" + strconv.Itoa( running.port ) + "/" + id + "/" + repo + "/" )
	setEnv( command , "RESTIC_REST_USERNAME" , proxyUser )
	setEnv( command , "RESTIC_REST_PASSWORD" , running.password )
	return
}

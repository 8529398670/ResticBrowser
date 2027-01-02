package remotes

import (
	bytes "bytes"
	context "context"
	json "encoding/json"
	errors "errors"
	io "io"
	net "net"
	http "net/http"
	strconv "strconv"
	strings "strings"
	atomic "sync/atomic"
	time "time"

	refusal "resticbrowser/server/refusal"
	remote "resticbrowser/server/remote"
)

// The calls to rclone, which runs as a child with its remote control on a
// socket that only this process can open.

// newRcloneClient reaches rclone through its socket. It follows no redirect and
// takes no proxy.
func newRcloneClient( socket string ) ( client *http.Client ) {
	dialer := &net.Dialer{}
	transport := &http.Transport{
		DialContext: func( ctx context.Context , _ string , _ string ) ( net.Conn , error ) {
			return dialer.DialContext( ctx , "unix" , socket )
		},
		DisableCompression: true,
		MaxIdleConns:       4,
		IdleConnTimeout:    30 * time.Second,
	}
	client = &http.Client{
		Transport: transport,
		CheckRedirect: func( *http.Request , []*http.Request ) ( err error ) {
			err = http.ErrUseLastResponse
			return
		},
	}
	return
}

// gone is rclone not answering.
func gone( err error ) ( refused error ) {
	refused = refusal.Unavailable( "rclone does not answer: %s" , withoutURL( err ).Error() )
	return
}

// worded is what went wrong, out of the answer rclone gives.
func worded( answer string ) ( words string ) {
	said := strings.TrimSpace( answer )
	if value , err := decodeValue( []byte( answer ) ) ; err == nil {
		if text , ok := asString( member( value , "error" ) ) ; ok { said = text }
	}
	for strings.HasPrefix( said , "error in ListJSON: " ) { said = strings.TrimPrefix( said , "error in ListJSON: " ) }
	words = firstChars( withoutControls( said ) , 300 )
	if words == "" { words = "the remote did not answer" }
	return
}

// tooSlow is a remote that did not answer in time.
func tooSlow() ( err error ) {
	err = &remote.Failed{ Message: "the remote did not answer in time" }
	return
}

// unlessMissing is no failure when what was asked for is not there.
func unlessMissing( err error ) ( failure error ) {
	if err != nil && remote.IsMissing( err ) == false { failure = err }
	return
}

// call asks rclone for something and answers what it says.
func call( client *http.Client , what string , ask any ) ( answer any , err error ) {
	answer , err = callFor( client , what , ask , AnswerPatience )
	return
}

// callFor is call with its own patience for the whole answer.
func callFor( client *http.Client , what string , ask any , patience time.Duration ) ( answer any , err error ) {
	body , err := json.Marshal( ask )
	if err != nil { return }
	ctx , cancel := context.WithTimeout( context.Background() , patience )
	defer cancel()
	request , err := http.NewRequestWithContext( ctx , http.MethodPost , "http://rclone/" + what , bytes.NewReader( body ) )
	if err != nil { return }
	request.Header.Set( "Content-Type" , "application/json" )
	failed := func( err error ) error {
		if errors.Is( ctx.Err() , context.DeadlineExceeded ) { return tooSlow() }
		return gone( err )
	}
	response , err := client.Do( request )
	if err != nil {
		err = failed( err )
		return
	}
	defer response.Body.Close()
	text , err := io.ReadAll( response.Body )
	if err != nil {
		err = failed( err )
		return
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		err = &remote.Failed{ Message: worded( string( text ) ) , IsMissing: response.StatusCode == http.StatusNotFound }
		return
	}
	answer , err = decodeValue( text )
	return
}

// openFile asks for a file of rclone's, all of it or what the range says. The
// body of the answer is read as it comes, each piece within ReadPatience.
func openFile( client *http.Client , place string , from uint64 , length *uint64 ) ( reading *Reading , err error ) {
	ctx , cancel := context.WithCancel( context.Background() )
	request , err := http.NewRequestWithContext( ctx , http.MethodGet , "http://rclone/" + inPath( place ) , nil )
	if err != nil {
		cancel()
		return
	}
	if from > 0 || length != nil {
		last := ""
		if length != nil {
			end := from + *length
			if end < from { end = ^uint64( 0 ) }
			if end > 0 { end-- }
			last = strconv.FormatUint( end , 10 )
		}
		request.Header.Set( "Range" , "bytes=" + strconv.FormatUint( from , 10 ) + "-" + last )
	}
	var timed_out atomic.Bool
	timer := time.AfterFunc( AnswerPatience , func() {
		timed_out.Store( true )
		cancel()
	})
	response , err := client.Do( request )
	timer.Stop()
	if err != nil {
		cancel()
		if timed_out.Load() { err = tooSlow() } else { err = gone( err ) }
		return
	}
	if timed_out.Load() {
		response.Body.Close()
		cancel()
		err = tooSlow()
		return
	}
	status := response.StatusCode
	if from > 0 && status == http.StatusOK {
		response.Body.Close()
		cancel()
		err = errors.New( "the remote cannot go on in the middle of a file" )
		return
	}
	if status < 200 || status > 299 {
		is_missing := status == http.StatusNotFound
		message := "the file is not there any more"
		if is_missing == false {
			text , _ := io.ReadAll( io.LimitReader( response.Body , 1 << 20 ) )
			message = worded( string( text ) )
		}
		response.Body.Close()
		cancel()
		err = &remote.Failed{ Message: message , IsMissing: is_missing }
		return
	}
	reading = NewReading( response.Body , cancel , ReadPatience )
	return
}

package remotes

import (
	bytes "bytes"
	context "context"
	json "encoding/json"
	errors "errors"
	net "net"
	url "net/url"
	os "os"
	exec "os/exec"
	strconv "strconv"
	strings "strings"
	unicode "unicode"

	refusal "resticbrowser/server/refusal"
)

// Clean is a path on a remote without what could lead out of the folder it is in.
func Clean( path string ) ( cleaned string , err error ) {
	parts := []string{}
	for _ , part := range strings.Split( path , "/" ) {
		if part != "" { parts = append( parts , part ) }
	}
	is_bad := len( path ) > 4000
	for _ , part := range parts {
		if part == "." || part == ".." || strings.IndexFunc( part , unicode.IsControl ) >= 0 { is_bad = true }
	}
	if is_bad {
		err = refusal.InvalidField( "path" , "that is no path on a remote" )
		return
	}
	cleaned = strings.Join( parts , "/" )
	return
}

// join is a folder and a path below it, with no empty part.
func join( folder string , below string ) ( joined string ) {
	parts := []string{}
	for _ , part := range []string{ folder , below } {
		if part != "" { parts = append( parts , part ) }
	}
	joined = strings.Join( parts , "/" )
	return
}

// inPath is what rclone is asked for a path with: all but letters, digits and
// / . - _ is percent-encoded.
func inPath( text string ) ( encoded string ) {
	const hex = "0123456789ABCDEF"
	var out strings.Builder
	for index := 0; index < len( text ); index++ {
		each := text[ index ]
		if each >= 'a' && each <= 'z' || each >= 'A' && each <= 'Z' || each >= '0' && each <= '9' || each == '/' || each == '.' || each == '-' || each == '_' {
			out.WriteByte( each )
		} else {
			out.WriteByte( '%' )
			out.WriteByte( hex[ each >> 4 ] )
			out.WriteByte( hex[ each & 15 ] )
		}
	}
	encoded = out.String()
	return
}

// setEnv sets a variable of the environment a command gets. Without any of its
// own, the command has that of this process.
func setEnv( command *exec.Cmd , name string , value string ) {
	if command.Env == nil { command.Env = os.Environ() }
	kept := make( []string , 0 , len( command.Env ) + 1 )
	for _ , each := range command.Env {
		if strings.HasPrefix( each , name + "=" ) == false { kept = append( kept , each ) }
	}
	command.Env = append( kept , name + "=" + value )
}

// withoutURL is what went wrong, without the address a request had.
func withoutURL( err error ) ( inner error ) {
	inner = err
	var at *url.Error
	if errors.As( err , &at ) { inner = at.Err }
	return
}

// rootReason is what went wrong at the bottom of it, without an address.
func rootReason( err error ) ( text string ) {
	if isTimeout( err ) {
		text = "no answer in time"
		return
	}
	last := err
	for {
		next := errors.Unwrap( last )
		if next == nil { break }
		last = next
	}
	text = firstChars( last.Error() , 200 )
	return
}

// isTimeout says the wait for it ran out.
func isTimeout( err error ) ( is bool ) {
	var timeout net.Error
	is = errors.Is( err , context.DeadlineExceeded ) || errors.As( err , &timeout ) && timeout.Timeout()
	return
}

// firstChars is at most that many characters of the text.
func firstChars( text string , most int ) ( cut string ) {
	count := 0
	for at := range text {
		if count == most { cut = text[ : at ] ; return }
		count++
	}
	cut = text
	return
}

// withoutControls drops the control characters of a text.
func withoutControls( text string ) ( clean string ) {
	clean = strings.Map( func( char rune ) rune {
		if unicode.IsControl( char ) { return -1 }
		return char
	} , text )
	return
}

// withField says which request field a refusal is about.
func withField( err error , field string ) ( same error ) {
	same = err
	if found , ok := err.( *refusal.Refusal ) ; ok { found.Field = field }
	return
}

// Values of rclone's JSON answers. Numbers are kept as they are written.

func decodeValue( text []byte ) ( value any , err error ) {
	reader := json.NewDecoder( bytes.NewReader( text ) )
	reader.UseNumber()
	if err = reader.Decode( &value ) ; err != nil { return }
	if reader.More() { err = errors.New( "trailing characters" ) }
	return
}

// member is a member of an object, or nil.
func member( value any , name string ) ( found any ) {
	if object , ok := value.( map[ string ]any ) ; ok { found = object[ name ] }
	return
}

func asString( value any ) ( text string , ok bool ) {
	text , ok = value.( string )
	return
}

func asBool( value any ) ( flag bool , ok bool ) {
	flag , ok = value.( bool )
	return
}

func asArray( value any ) ( list []any ) {
	list , _ = value.( []any )
	return
}

// asUint64 is a number that is a whole one, not below zero. Nil for any other.
func asUint64( value any ) ( number *uint64 ) {
	written , ok := value.( json.Number )
	if ok == false { return }
	if parsed , err := strconv.ParseUint( string( written ) , 10 , 64 ) ; err == nil { number = &parsed }
	return
}

// asInt64 is a number that is a whole one, and fits.
func asInt64( value any ) ( number *int64 ) {
	written , ok := value.( json.Number )
	if ok == false { return }
	if parsed , err := strconv.ParseInt( string( written ) , 10 , 64 ) ; err == nil { number = &parsed }
	return
}

// jsonText is a value written as JSON.
func jsonText( value any ) ( text string ) {
	written , _ := json.Marshal( value )
	text = string( written )
	return
}

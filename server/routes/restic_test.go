package routes

import (
	http "net/http"
	testing "testing"
	time "time"

	fiber "github.com/gofiber/fiber/v3"

	refusals "resticbrowser/server/refusal"
)

func TestResticPathsAreWholePaths( t *testing.T ) {
	t.Parallel()
	if path , err := resticOptionalPath( nil ); err != nil || path != "/" { t.Errorf( "no path: %q %v" , path , err ) }
	some := "/a b/c/"
	if path , err := resticOptionalPath( &some ); err != nil || path != "/a b/c" { t.Errorf( "%q: %q %v" , some , path , err ) }
	for _ , bad := range []string{ "" , "a" , "/a/../b" , "/a//b" , "/./a" , "/a\x00" } {
		if _ , err := resticCleanPath( bad , false ); err == nil { t.Errorf( "%q was taken" , bad ) }
	}
	// Only a path that was left out is the top: an empty one is not a path.
	empty := ""
	if _ , err := resticOptionalPath( &empty ); err == nil { t.Error( "an empty path was taken" ) }
	for _ , top := range []string{ "/" , "//" } {
		if path , err := resticCleanPath( top , false ); err != nil || path != "/" { t.Errorf( "%q: %q %v" , top , path , err ) }
	}
	_ , err := resticCleanPath( "a" , false )
	refused , is_refusal := err.( *refusals.Refusal )
	if is_refusal == false || refused.Status != fiber.StatusBadRequest || refused.Field != "path" || refused.Message != "path must start with / and be a whole path" { t.Errorf( "%#v" , err ) }
}

func TestResticOnlyTextIsShownAsText( t *testing.T ) {
	t.Parallel()
	if text , ok := resticAsText( []byte( "plain" ) , false ); ok == false || text != "plain" { t.Errorf( "%q %v" , text , ok ) }
	// A cut can end inside a character: that character is left out.
	if text , ok := resticAsText( []byte( "né" )[ : 2 ] , true ); ok == false || text != "n" { t.Errorf( "%q %v" , text , ok ) }
	// Old text files are often Latin-1.
	if text , ok := resticAsText( []byte{ 'n' , 0xe9 , ' ' } , false ); ok == false || text != "né " { t.Errorf( "%q %v" , text , ok ) }
	if _ , ok := resticAsText( []byte{ 1 , 0xff , 3 } , false ); ok { t.Error( "control bytes were text" ) }
	if _ , ok := resticAsText( []byte{ 'a' , 0 } , false ); ok { t.Error( "a NUL was text" ) }
	// The same cut without the cut flag is not UTF-8, so it is read as Latin-1.
	if text , ok := resticAsText( []byte( "né" )[ : 2 ] , false ); ok == false || text != "nÃ" { t.Errorf( "%q %v" , text , ok ) }
	for path , want := range map[string]string{ "/a/b.JPG": "image/jpeg" , "/x.jfif": "image/jpeg" , "/a.pdf": "application/pdf" , "/.png": "image/png" } {
		if kind , shown := resticShownAs( path ); shown == false || kind != want { t.Errorf( "%s: %q %v" , path , kind , shown ) }
	}
	for _ , path := range []string{ "/a.png/drawing.svg" , "/a/page.html" , "/a/noextension" , "/a.png/readme" , "/" } {
		if kind , shown := resticShownAs( path ); shown || kind != "" { t.Errorf( "%s was shown as %q" , path , kind ) }
	}
}

func TestResticAddressesAreWrittenAsForms( t *testing.T ) {
	t.Parallel()
	got := resticFormQuery( "repo" , "my repo" , "path" , "/a/b~c*d.txt" , "id" , "x-1/2026" , "archive" , "zip" , "é" , "ü&=" )
	want := "repo=my+repo&path=%2Fa%2Fb%7Ec*d.txt&id=x-1%2F2026&archive=zip&%C3%A9=%C3%BC%26%3D"
	if got != want { t.Errorf( "%s" , got ) }
}

func TestResticAMomentIsReadAsRFC3339( t *testing.T ) {
	t.Parallel()
	for _ , text := range []string{ "2025-01-31T12:00:00Z" , "2025-01-31t12:00:00z" , "2025-01-31 12:00:00Z" , "2025-01-31T13:00:00+01:00" , "2025-01-31T12:00:00.5Z" } {
		moment , ok := resticParseMoment( text )
		if ok == false || moment.Unix() != 1738324800 { t.Errorf( "%s: %v %v" , text , moment , ok ) }
	}
	for _ , text := range []string{ "" , "yesterday" , "2025-01-31" , "2025-01-31T12:00:00" } {
		if _ , ok := resticParseMoment( text ); ok { t.Errorf( "%q was a time" , text ) }
	}
	if _ , err := resticAskOf( "point" , "full" , "soon" , "grey" ); err == nil { t.Error( "a bad time was taken" ) }
	ask , err := resticAskOf( "point" , "full" , "" , "hidden" )
	if err != nil || ask.HideMissing == false || ask.At != 1<<63 - 1 { t.Errorf( "%#v %v" , ask , err ) }
}

// A download is always an attachment with its name written so that it cannot
// end the header or the quotes around it, and a preview can run nothing.
func TestResticDownloadsAreAttachments( t *testing.T ) {
	t.Parallel()
	app := fiber.New()
	app.Get( "/download" , func( c fiber.Ctx ) ( err error ) {
		backupHeaders( c , fiber.MIMEOctetStream , "a\"b\r\nX-Evil: 1.html" )
		return
	})
	app.Get( "/preview" , func( c fiber.Ctx ) ( err error ) {
		previewHeaders( c , "text/plain; charset=utf-8" )
		return
	})
	for path , want := range map[string]map[string]string{
		"/download": {
			"Content-Type": "application/octet-stream",
			"Content-Disposition": `attachment; filename="a_b__X-Evil__1.html"; filename*=UTF-8''a%22b%0D%0AX-Evil%3A%201.html`,
			"Cache-Control": "private, no-store", "Vary": "Cookie, Authorization",
		},
		"/preview": {
			"Content-Type": "text/plain; charset=utf-8", "Content-Disposition": "attachment",
			"Content-Security-Policy": "sandbox; default-src 'none'", "Cache-Control": "private, no-store",
			"Vary": "Cookie, Authorization", "X-Robots-Tag": "noindex",
		},
	} {
		request , _ := newResticRequest( path )
		response , err := app.Test( request , fiber.TestConfig{ Timeout: 5 * time.Second } )
		if err != nil { t.Fatal( err ) }
		for name , value := range want {
			if got := response.Header.Get( name ); got != value { t.Errorf( "%s %s: %q" , path , name , got ) }
		}
		if got := response.Header.Get( "X-Evil" ); got != "" { t.Errorf( "%s split its header: %q" , path , got ) }
	}
}

func newResticRequest( path string ) ( request *http.Request , err error ) {
	request , err = http.NewRequest( http.MethodGet , "http://example.test" + path , nil )
	return
}

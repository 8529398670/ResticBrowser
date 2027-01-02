package restic

import (
	rand "math/rand"
	strings "strings"
	testing "testing"
	time "time"

	refusal "resticbrowser/server/refusal"
)

func lines( all ...string ) ( result []string ) {
	result = all
	return
}

func TestPatternsAreThoseOfRestic( t *testing.T ) {
	set , err := Patterns( lines( "*.tmp" , "/Cache" , "node_modules/" , "a/*/c" ) )
	if err != nil { t.Fatal( err ) }
	for _ , path := range []string{ "x.tmp" , "a/b/x.tmp" , "Cache" , "x/node_modules" , "a/b/c" , "x/a/b/c" } {
		if set.IsMatch( path ) == false { t.Errorf( "%s is not matched" , path ) }
	}
	for _ , path := range []string{ "tmp" , "x/Cache" , "a/b/d/c" , "node_modules2" } {
		if set.IsMatch( path ) { t.Errorf( "%s is matched" , path ) }
	}
	if _ , err := Patterns( lines( "a[" ) ); err == nil { t.Error( "a[ can be read" ) } else if _ , is := err.( *refusal.Refusal ); is == false || err.Error() != "a[ is not a pattern that can be read" {
		t.Errorf( "got %v" , err )
	}
}

func TestTheSyntaxIsThatOfGlobset( t *testing.T ) {
	type one struct {
		pattern string
		yes     []string
		no      []string
	}
	for _ , each := range []one{
		// * and ? stay inside a name.
		{ "/a*c" , []string{ "ac" , "abc" , "abbc" } , []string{ "a/c" , "a/bc" , "x/abc" , "abcd" } },
		{ "/a?c" , []string{ "abc" } , []string{ "ac" , "a/c" , "abbc" } },
		// ** at the start, in the middle and at the end.
		{ "/**/foo" , []string{ "foo" , "a/foo" , "a/b/foo" } , []string{ "xfoo" , "foo/a" } },
		{ "/a/**/b" , []string{ "a/b" , "a/x/b" , "a/x/y/b" } , []string{ "ab" , "a/xb" , "x/a/b" } },
		{ "/a/**" , []string{ "a/b" , "a/b/c" } , []string{ "a" , "ab/c" } },
		{ "/**" , []string{ "" , "a" , "a/b/c" } , nil },
		{ "a**b" , []string{ "ab" , "axb" } , []string{ "a/b" } },
		{ "/a/**b" , []string{ "a/xb" } , []string{ "a/x/b" } },
		// Classes.
		{ "/[a-c]x" , []string{ "ax" , "cx" } , []string{ "dx" , "x" } },
		{ "/[!a-c]x" , []string{ "dx" , "zx" } , []string{ "ax" , "/x" } },
		{ "/[^a]x" , []string{ "bx" } , []string{ "ax" } },
		{ "/[]a]x" , []string{ "]x" , "ax" } , []string{ "bx" } },
		{ "/[a-]x" , []string{ "-x" , "ax" } , []string{ "bx" } },
		{ "/[[:digit:]]x" , []string{ "5x" } , []string{ "ax" } },
		{ "/a[/]b" , nil , []string{ "a/b" , "ab" } },
		{ "/a[+-0]b" , []string{ "a+b" , "a0b" } , []string{ "a/b" } },
		// Alternatives, nested ones too.
		{ "/{a,b}c" , []string{ "ac" , "bc" } , []string{ "cc" , "c" } },
		{ "/x{a,{b,c}d}y" , []string{ "xay" , "xbdy" , "xcdy" } , []string{ "xby" , "xy" } },
		// An empty alternative is left out, as globset does without empty_alternates.
		{ "/a{,b}" , []string{ "ab" } , []string{ "a" } },
		{ "/{a,b/**}" , []string{ "a" , "b/c" } , []string{ "b" } },
		{ "/a,b" , []string{ "a,b" } , []string{ "a" } },
		// Escapes.
		{ "/a\\*b" , []string{ "a*b" } , []string{ "axb" } },
		{ "/a\\[b" , []string{ "a[b" } , nil },
		{ "/a\\\\b" , []string{ "a\\b" } , nil },
		// Dots and other characters of regexps are plain.
		{ "/a.b" , []string{ "a.b" } , []string{ "axb" } },
		{ "/a+(b)|c$" , []string{ "a+(b)|c$" } , []string{ "aab" } },
		// A name is read as bytes.
		{ "/?" , []string{ "a" } , []string{ "\u00e9" } },
		{ "/??" , []string{ "\u00e9" } , nil },
		{ "/\u00e9*" , []string{ "\u00e9" , "\u00e9x" } , []string{ "e" } },
		// A trailing / is taken off, and one pattern that is nothing leaves all.
		{ "a/" , []string{ "a" , "x/a" } , []string{ "ab" } },
		{ "/" , []string{ "" , "a" } , nil },
	} {
		set , err := Patterns( lines( each.pattern ) )
		if err != nil {
			t.Errorf( "%q: %v" , each.pattern , err )
			continue
		}
		for _ , path := range each.yes {
			if set.IsMatch( path ) == false { t.Errorf( "%q does not match %q" , each.pattern , path ) }
		}
		for _ , path := range each.no {
			if set.IsMatch( path ) { t.Errorf( "%q matches %q" , each.pattern , path ) }
		}
	}
}

func TestPatternsThatCannotBeReadAreRefused( t *testing.T ) {
	for _ , pattern := range []string{ "a[" , "[" , "[a" , "[!" , "{a" , "a}" , "{a,{b}" , "a\\" , "[b-a]" , "/{" , strings.Repeat( "{" , 101 ) + strings.Repeat( "}" , 101 ) } {
		if _ , err := Patterns( lines( "ok" , pattern ) ); err == nil {
			t.Errorf( "%q can be read" , pattern )
		} else if refused , is := err.( *refusal.Refusal ); is == false || refused.Field != "excludes" || refused.Status != 400 {
			t.Errorf( "%q gave %v" , pattern , err )
		}
	}
	if _ , err := Patterns( lines( strings.Repeat( "{" , 100 ) + "a" + strings.Repeat( "}" , 100 ) ) ); err != nil { t.Errorf( "100 levels: %v" , err ) }
}

func TestWhichPatternsMatchAreTold( t *testing.T ) {
	set , _ := Patterns( lines( "*.tmp" , "/a" , "a" , "b/**" ) )
	got := set.Matches( "a" )
	if len( got ) != 2 || got[ 0 ] != 1 || got[ 1 ] != 2 { t.Errorf( "got %v" , got ) }
	if got := set.Matches( "x/y.tmp" ); len( got ) != 1 || got[ 0 ] != 0 { t.Errorf( "got %v" , got ) }
	if got := set.Matches( "zz" ); len( got ) != 0 { t.Errorf( "got %v" , got ) }
	if empty , _ := Patterns( nil ); empty.IsMatch( "a" ) || len( empty.Matches( "a" ) ) != 0 { t.Error( "no patterns matched" ) }
}

func TestALongNameIsMatchedAtOnce( t *testing.T ) {
	set , err := Patterns( lines( "a*a*a*a*a*a*a*a*a*a*b" , "{a*,a*}*{a*,a*}*c" , "**/a/**/a/**/a/**/b" ) )
	if err != nil { t.Fatal( err ) }
	name := strings.Repeat( "a" , 30000 )
	started := time.Now()
	if set.IsMatch( name ) || set.IsMatch( strings.Repeat( "a/" , 10000 ) + "c" ) { t.Error( "matched" ) }
	if took := time.Since( started ); took > 20 * time.Second { t.Errorf( "took %v" , took ) }
}

func TestLeaveHasTheTopOfTheImport( t *testing.T ) {
	excludes , _ := Patterns( lines( "*.tmp" ) )
	junk , _ := Patterns( lines( "Android/data/**/cache" ) )
	leave := &Leave{ Excludes: excludes , Junk: junk , Top: "Android/data" }
	if leave.Has( "x.tmp" ) == false || leave.Has( "com.app/cache" ) == false || leave.Has( "com.app/files" ) { t.Error( "wrong" ) }
	top := &Leave{ Excludes: excludes , Junk: junk , Top: "" }
	if top.Has( "Android/data/a/cache" ) == false || top.Has( "a/cache" ) { t.Error( "wrong at the top" ) }
	// A folder imported from a drive's root is named with a leading slash.
	if ( &Leave{ Excludes: excludes , Junk: junk , Top: "/Android" } ).Has( "data/a/cache" ) == false { t.Error( "the leading slash stays" ) }
}

// TestTheQuickWaysAgreeWithTheRegexps holds every shortcut of IsMatch to the
// regexp of each pattern, with patterns and paths made at random.
func TestTheQuickWaysAgreeWithTheRegexps( t *testing.T ) {
	random := rand.New( rand.NewSource( 7 ) )
	atoms := []string{ "a" , "b" , "." , "*" , "**" , "?" , "/" , "/" , "[ab]" , "[!a]" , "{a,b}" , "{a,b/c}" , "tmp" , ".tmp" , "x/y" , "\\*" , "\u00e9" , "**/" , "/**" , "a/**/b" }
	pieces := []string{ "a" , "b" , "x" , "y" , ".tmp" , "/" , "/" , "\u00e9" , "tmp" , "." , "*" , "c" , "a/b" , "x/y" , "\n" }
	build := func( from []string , most int ) ( text string ) {
		for count := 1 + random.Intn( most ); count > 0; count-- { text += from[ random.Intn( len( from ) ) ] }
		return
	}
	paths := []string{ "" }
	for len( paths ) < 1000 { paths = append( paths , build( pieces , 6 ) ) }
	for round := 0; round < 200; round++ {
		lines := []string{}
		for count := 1 + random.Intn( 4 ); count > 0; count-- {
			line := build( atoms , 5 )
			if random.Intn( 3 ) == 0 { line = "/" + line }
			lines = append( lines , line )
		}
		set , err := Patterns( lines )
		if err != nil { continue }
		for _ , path := range paths {
			if set.IsMatch( path ) != ( len( set.Matches( path ) ) > 0 ) { t.Fatalf( "%q on %q: quick %v" , lines , path , set.IsMatch( path ) ) }
		}
	}
	set , _ := Patterns( Of( Usual() ) )
	for _ , path := range []string{ "a/.git/HEAD" , "Library/Application Support/x/y/Cache" , "x/target/debug" , "x/.nfs0a" , "y/.Trash-1000" , "a/b.tmp" , "node_modules" , "x/node_modules/y" , ".git/annex/objects" } {
		if set.IsMatch( path ) != ( len( set.Matches( path ) ) > 0 ) { t.Errorf( "junk on %q" , path ) }
	}
}

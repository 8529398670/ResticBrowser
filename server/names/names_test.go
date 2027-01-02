package names

import (
	testing "testing"
)

func TestANameOfAnyBytesComesBack( t *testing.T ) {
	for _ , name := range []string{ "plain" , "r\u00e9sum\u00e9 \U0001f338" , "bad\xff\xfe\x80name" } {
		if got := ToOS( ToText( name ) ); got != name { t.Errorf( "%q came back as %q" , name , got ) }
	}
	// The Rust version stored this text in indexes and sent it to pages.
	if got := ToText( "a\xff" ); got != "a\U0010ffff" { t.Errorf( "got %q" , got ) }
}

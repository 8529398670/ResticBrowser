package main

import (
	os "os"
	filepath "path/filepath"
	slices "slices"
	testing "testing"
)

func TestHostsAreReadWithWhatIsIncludedAndWithoutPatterns( t *testing.T ) {
	home := t.TempDir()
	ssh := filepath.Join( home , ".ssh" )
	if err := os.MkdirAll( filepath.Join( ssh , "more" ) , 0o777 ); err != nil { t.Fatal( err ) }
	write := func( path string , text string ) {
		if err := os.WriteFile( path , []byte( text ) , 0o666 ); err != nil { t.Fatal( err ) }
	}
	write( filepath.Join( ssh , "config" ) , "Include more/*.conf ~/other\nHost desk  lab # home\n  HostName 10.0.0.2\nhost=equals\nHost * !no web-*\n" +
		"Host -oProxyCommand=x \"a;b\" desk\nMatch host x\nInclude config\n" )
	write( filepath.Join( ssh , "more/one.conf" ) , "HOST one\n" )
	write( filepath.Join( ssh , "more/two.txt" ) , "Host two\n" )
	write( filepath.Join( home , "other" ) , "Host other\n" )
	if got := Hosts( home ); slices.Equal( got , []string{ "one" , "other" , "desk" , "lab" , "equals" } ) == false { t.Errorf( "got %v" , got ) }
	if got := Hosts( "/nowhere" ); len( got ) != 0 || got == nil { t.Errorf( "got %v" , got ) }
}

func TestANameForSshIsNeverAnOption( t *testing.T ) {
	for _ , good := range []string{ "desk" , "a.b-c_d" , "me@host" , "x" } {
		if IsHost( good ) == false { t.Errorf( "%q was refused" , good ) }
	}
	for _ , bad := range []string{ "" , "-oProxyCommand=x" , "!no" , "a b" , "a;b" , "*" } {
		if IsHost( bad ) { t.Errorf( "%q was let through" , bad ) }
	}
}

func TestAPatternFitsByBytes( t *testing.T ) {
	for pattern , name := range map[ string ]string{ "*.conf": "one.conf" , "a?c": "abc" , "*": "" , "a*b*c": "aXbYbc" } {
		if fits( pattern , name ) == false { t.Errorf( "%s does not fit %s" , pattern , name ) }
	}
	for pattern , name := range map[ string ]string{ "*.conf": "one.txt" , "a?c": "ac" , "a": "" } {
		if fits( pattern , name ) { t.Errorf( "%s fits %s" , pattern , name ) }
	}
}

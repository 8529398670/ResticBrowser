package main

import (
	bytes "bytes"
	gzip "compress/gzip"
	http "net/http"
	httptest "net/http/httptest"
	os "os"
	filepath "path/filepath"
	runtime "runtime"
	strings "strings"
	testing "testing"

	wire "resticbrowser/server/wire"
)

func program( status string ) []byte {
	return []byte( "#!/bin/sh\nexit " + status + "\n" )
}

func TestANewProgramReplacesTheOldOnlyIfItRuns( t *testing.T ) {
	if runtime.GOOS == "windows" { t.Skip( "the test programs are scripts" ) }
	folder := t.TempDir()
	to := filepath.Join( folder , "restic-client" )
	os.WriteFile( to , program( "0" ) , 0o700 )
	if err := Put( program( "1" ) , to , "--version" ); err == nil || err.Error() != "the new restic-client does not run here" { t.Errorf( "got %v" , err )	}
	if raw , _ := os.ReadFile( to ); string( raw ) != string( program( "0" ) ) { t.Error( "a program that does not run took the place of the old one" ) }
	if _ , err := os.Stat( filepath.Join( folder , "restic-client.new.exe" ) ); err == nil { t.Error( "the bad program was left beside it" ) }
	if err := Put( program( "0" ) , to , "--version" ); err != nil { t.Fatal( err ) }
	if facts , _ := os.Stat( to ); facts.Mode().Perm() != 0o700 { t.Errorf( "mode %v" , facts.Mode() ) }
}

func TestAProgramIsTakenOnlyWithTheHashTheServerGave( t *testing.T ) {
	if runtime.GOOS == "windows" { t.Skip( "the test programs are scripts" ) }
	var packed bytes.Buffer
	zipper := gzip.NewWriter( &packed )
	zipper.Write( program( "0" ) )
	zipper.Close()
	served := map[ string ][]byte{ "client": program( "0" ) , "restic": packed.Bytes() }
	server := httptest.NewServer( http.HandlerFunc( func( w http.ResponseWriter , r *http.Request ) {
		if r.URL.Path != "/api/client/programs/" + system() || r.Header.Get( wire.TokenHeader ) != "tok" {
			w.WriteHeader( 404 )
			return
		}
		w.Write( served[ r.URL.Query().Get( "what" ) ] )
	} ) )
	defer server.Close()
	link := NewLink( &Settings{ Server: server.URL , Token: "tok" } )
	place := Place{ Folder: t.TempDir() }

	// The hash is of what came, and not of what was unpacked.
	if err := UpdateRestic( link , &place , "" ); err == nil || err.Error() != "this server has no restic for this computer" { t.Errorf( "got %v" , err ) }
	if err := UpdateRestic( link , &place , hash( []byte( "other" ) ) ); err == nil || strings.Contains( err.Error() , "is not the one the server has" ) == false { t.Errorf( "got %v" , err ) }
	wanted := hash( packed.Bytes() )
	if err := UpdateRestic( link , &place , wanted ); err != nil { t.Fatal( err ) }
	if raw , _ := os.ReadFile( place.Restic() ); string( raw ) != string( program( "0" ) ) { t.Error( "restic was not unpacked" ) }
	if mark , _ := os.ReadFile( place.ResticMark() ); string( mark ) != wanted { t.Errorf( "mark %q" , mark ) }
	// What is there is kept while it is the one wanted.
	served[ "restic" ] = nil
	if err := UpdateRestic( link , &place , wanted ); err != nil { t.Error( err ) }

	if changed , err := UpdateProgram( link , &place , "same" , "same" ); changed || err != nil { t.Errorf( "got %v %v" , changed , err ) }
	if changed , err := UpdateProgram( link , &place , "old" , "" ); changed || err != nil { t.Errorf( "got %v %v" , changed , err ) }
	if _ , err := UpdateProgram( link , &place , "old" , "wrong" ); err == nil { t.Error( "a program with another hash was taken" ) }
	if changed , err := UpdateProgram( link , &place , "old" , hash( program( "0" ) ) ); err != nil || changed == false { t.Errorf( "got %v %v" , changed , err ) }
	if HashOf( place.Program() ) != hash( program( "0" ) ) || HashOf( filepath.Join( place.Folder , "none" ) ) != "" { t.Error( "wrong hash" ) }
}

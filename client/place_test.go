package main

import (
	os "os"
	filepath "path/filepath"
	runtime "runtime"
	strings "strings"
	testing "testing"
)

func TestAnExtensionIsReplacedOrAdded( t *testing.T ) {
	for from , want := range map[ string ]string{
		"/a/restic-client.exe": "/a/restic-client.new.exe" ,
		"/a/restic-client": "/a/restic-client.new.exe" ,
		"/a/restic.sha256": "/a/restic.new.exe" ,
		"/a/.hidden": "/a/.hidden.new.exe" ,
	} {
		if got := withExtension( from , "new.exe" ); got != want { t.Errorf( "%s: got %s" , from , got ) }
	}
	if withExtension( "/a/log.txt" , "old.txt" ) != "/a/log.old.txt" || withExtension( "/a/config.json" , "new" ) != "/a/config.new" { t.Error( "wrong names" ) }
}

func TestSettingsAreKeptInAFileOfHerOwn( t *testing.T ) {
	place := Place{ Folder: filepath.Join( t.TempDir() , "deeper" ) , Home: "/home" }
	if _ , err := place.Settings(); err == nil || strings.HasPrefix( err.Error() , "this computer is not linked: use the install command of the Clients screen" ) == false { t.Errorf( "got %v" , err ) }
	if err := place.Make(); err != nil { t.Fatal( err ) }
	saved := Settings{ Server: "https://a.example" , Token: "t<&>" , Name: "Mac" , SshHost: "desk" , Port: 3000 }
	if err := place.Save( &saved ); err != nil { t.Fatal( err ) }
	raw , _ := os.ReadFile( filepath.Join( place.Folder , "config.json" ) )
	want := "{\n  \"server\": \"https://a.example\",\n  \"token\": \"t<&>\",\n  \"name\": \"Mac\",\n  \"ssh_host\": \"desk\",\n  \"port\": 3000\n}"
	if string( raw ) != want { t.Errorf( "got %s" , raw ) }
	if got , err := place.Settings(); err != nil || got != saved { t.Errorf( "got %+v %v" , got , err ) }
	if _ , err := os.Stat( filepath.Join( place.Folder , "config.new" ) ); err == nil { t.Error( "the file put aside is still there" ) }
	if runtime.GOOS != "windows" {
		if facts , _ := os.Stat( filepath.Join( place.Folder , "config.json" ) ); facts.Mode().Perm() != 0o600 { t.Errorf( "mode %v" , facts.Mode() ) }
		if facts , _ := os.Stat( place.Folder ); facts.Mode().Perm() != 0o700 { t.Errorf( "folder mode %v" , facts.Mode() ) }
	}
	// Old settings with fewer fields still read.
	os.WriteFile( filepath.Join( place.Folder , "config.json" ) , []byte( `{"server":"s"}` ) , 0o600 )
	if got , err := place.Settings(); err != nil || got.Server != "s" || got.Port != 0 { t.Errorf( "got %+v %v" , got , err ) }
}

func TestOnlyOneCopyServes( t *testing.T ) {
	place := Place{ Folder: t.TempDir() }
	first , err := place.Lock()
	if err != nil || first == nil { t.Fatalf( "got %v %v" , first , err ) }
	if second , err := place.Lock(); err != nil || second != nil { t.Errorf( "a second copy got the lock: %v %v" , second , err ) }
	first.Close()
	third , err := place.Lock()
	if err != nil || third == nil { t.Errorf( "the lock was not let go: %v %v" , third , err ) }
	third.Close()
}

func TestTheLogIsPutAsideWhenLarge( t *testing.T ) {
	place := Place{ Folder: t.TempDir() }
	place.Log( "one" )
	raw , _ := os.ReadFile( place.LogFile() )
	if strings.HasSuffix( string( raw ) , "Z one\n" ) == false { t.Errorf( "got %q" , raw ) }
	os.WriteFile( place.LogFile() , make( []byte , logBytes + 1 ) , 0o666 )
	place.Log( "two" )
	if facts , err := os.Stat( filepath.Join( place.Folder , "log.old.txt" ) ); err != nil || facts.Size() != logBytes + 1 { t.Errorf( "got %v %v" , facts , err ) }
	raw , _ = os.ReadFile( place.LogFile() )
	if strings.HasSuffix( string( raw ) , "Z two\n" ) == false || strings.Count( string( raw ) , "\n" ) != 1 { t.Errorf( "got %q" , raw ) }
}

func TestTheFolderIsWhereTheEnvironmentSays( t *testing.T ) {
	t.Setenv( "RESTIC_CLIENT_DIR" , "/x/y" )
	place , err := FindPlace()
	if err != nil || place.Folder != "/x/y" || place.Home == "" { t.Errorf( "got %+v %v" , place , err ) }
}

package main

import (
	os "os"
	filepath "path/filepath"
	slices "slices"
	testing "testing"

	wire "resticbrowser/server/wire"
)

func TestABackupFollowsItsDriveAndTakesNoOtherForIt( t *testing.T ) {
	place := t.TempDir()
	at := func( name string ) string { return filepath.Join( place , name ) }
	os.MkdirAll( at( "one/photos" ) , 0o777 )
	os.MkdirAll( at( "two/photos" ) , 0o777 )
	drive := func( id string , name string ) wire.Drive { return wire.Drive{ ID: id , Path: at( name ) } }
	task := wire.Task{ Drive: "a" , Below: "photos" , Path: at( "one/photos" ) }
	if got , err := FindFolder( &task , []wire.Drive{ drive( "a" , "two" ) } ); err != nil || got != at( "two/photos" ) { t.Errorf( "got %q %v" , got , err ) }
	if _ , err := FindFolder( &task , []wire.Drive{ drive( "b" , "one" ) } ); err != errMissing { t.Errorf( "got %v" , err ) }
	byPath := task
	byPath.Drive = ""
	if got , err := FindFolder( &byPath , []wire.Drive{ drive( "" , "one" ) } ); err != nil || got != at( "one/photos" ) { t.Errorf( "got %q %v" , got , err ) }
	// The network folder is not mounted.
	if _ , err := FindFolder( &byPath , []wire.Drive{ drive( "c" , "" ) } ); err != errMissing { t.Errorf( "got %v" , err ) }
	os.WriteFile( at( "one/file" ) , nil , 0o666 )
	if _ , err := FindFolder( &wire.Task{ Drive: "a" , Below: "file" } , []wire.Drive{ drive( "a" , "one" ) } ); err != errMissing { t.Error( "a file was taken for a folder" ) }
}

func TestThisComputerHasADriveWithAnIdAndSpace( t *testing.T ) {
	drives := ( &Drives{} ).List()
	own , _ , found := wire.Place( drives , os.TempDir() )
	if found == false || own.TotalBytes == 0 || own.Name == "" { t.Errorf( "got %+v from %+v" , own , drives ) }
}

func TestALookListsFoldersOnly( t *testing.T ) {
	place := t.TempDir()
	for _ , name := range []string{ "b" , "A" , ".hidden" , ".Trashes" } { os.Mkdir( filepath.Join( place , name ) , 0o777 ) }
	os.WriteFile( filepath.Join( place , "file" ) , nil , 0o666 )
	if got := Look( place ).Folders; slices.Equal( got , []string{ "A" , "b" , ".hidden" } ) == false { t.Errorf( "got %v" , got ) }
	missing := Look( "/definitely/not/here" )
	if missing.Problem == "" || missing.Folders != nil { t.Errorf( "got %+v" , missing ) }
	t.Log( missing.Problem )
}

func TestALookIsCutAtAThousand( t *testing.T ) {
	place := t.TempDir()
	for at := 0; at < 1005; at++ { os.Mkdir( filepath.Join( place , "d" + string( rune( 'a' + at / 100 ) ) + string( rune( 'a' + at % 100 / 10 ) ) + string( rune( 'a' + at % 10 ) ) ) , 0o777 ) }
	got := Look( place )
	if len( got.Folders ) != 1000 || got.Cut == false { t.Errorf( "got %d folders, cut %v" , len( got.Folders ) , got.Cut ) }
}

func TestOnlyDrivesAndNetworkFoldersAreListed( t *testing.T ) {
	text := `22 1 8:2 / / rw,relatime shared:1 - ext4 /dev/sda2 rw
23 22 0:5 / /proc rw - proc proc rw
24 22 8:17 / /media/her/My\040Drive rw - exfat /dev/sdb1 rw
25 22 7:1 / /snap/core/1 ro - squashfs /dev/loop1 ro
26 22 8:1 / /boot/efi rw - vfat /dev/sda1 rw
27 22 0:50 / /mnt/nas rw - nfs4 nas:/files rw
`
	paths := []string{}
	for _ , one := range mountsOf( text ) { paths = append( paths , one.path ) }
	if slices.Equal( paths , []string{ "/" , "/media/her/My Drive" , "/mnt/nas" } ) == false { t.Errorf( "got %v" , paths ) }
}

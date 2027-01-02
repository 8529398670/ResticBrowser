package wire

import (
	json "encoding/json"
	fmt "fmt"
	strings "strings"
	testing "testing"
)

func drive( id string , path string ) ( result Drive ) {
	result = Drive{ ID: id , Path: path }
	return
}

func TestAPathIsOnTheDriveMountedClosestAboveIt( t *testing.T ) {
	drives := []Drive{ drive( "root" , "/" ) , drive( "usb" , "/Volumes/USB" ) , drive( "c" , "C:\\" ) }
	type want struct {
		id    string
		below string
		found bool
	}
	for path , expected := range map[ string ]want{
		"/Volumes/USB/a/b":  { "usb" , "a/b" , true },
		"/Volumes/USB":      { "usb" , "" , true },
		"/Volumes/USB2/a":   { "root" , "Volumes/USB2/a" , true },
		"C:\\Users\\her":    { "c" , "Users\\her" , true },
		"D:\\x":             { "" , "" , false },
	} {
		found , below , ok := Place( drives , path )
		id := ""
		if found != nil { id = found.ID }
		if ( want{ id , below , ok } ) != expected { t.Errorf( "%s: got %q %q %v" , path , id , below , ok ) }
	}
}

func TestAClockTimeIsTwoDigitsAndTwoDigits( t *testing.T ) {
	for text , expected := range map[ string ][ 2 ]int{ "03:30": { 3 , 30 } , "23:59": { 23 , 59 } } {
		hours , minutes , ok := Clock( text )
		if ok == false || hours != expected[ 0 ] || minutes != expected[ 1 ] { t.Errorf( "%s is %d:%d %v" , text , hours , minutes , ok ) }
	}
	for _ , wrong := range []string{ "24:00" , "12:60" , "3:30" , "+3:30" , "0330" , "" , "03:30:00" } {
		if _ , _ , ok := Clock( wrong ); ok { t.Errorf( "%q was read as a time" , wrong ) }
	}
}

func TestEveryFieldIsWrittenAndListsAreLists( t *testing.T ) {
	raw , err := json.Marshal( Poll{ About: About{ Hostname: "h" } } )
	if err != nil { t.Fatal( err ) }
	want := `{"seen":0,"about":{"hostname":"h","system":"","via":"https","ssh_hosts":[],"ssh_problem":"","home":"","drives":[],"tasks":[]}}`
	if string( raw ) != want { t.Errorf( "got %s" , raw ) }
	raw , _ = json.Marshal( Task{ ID: "a" } )
	if strings.Contains( string( raw ) , `"excludes":[]` ) == false || strings.Contains( string( raw ) , `"at":null` ) == false { t.Errorf( "got %s" , raw ) }
	raw , _ = json.Marshal( Progress{ State: Partial } )
	if strings.Contains( string( raw ) , `"state":"partial"` ) == false { t.Errorf( "got %s" , raw ) }
}

func TestAMissingFieldTakesItsDefault( t *testing.T ) {
	var orders Orders
	if err := json.Unmarshal( []byte( `{"now":5,"tasks":[{"id":"x","at":"03:00"}]}` ) , &orders ); err != nil { t.Fatal( err ) }
	if orders.Now != 5 || len( orders.Tasks ) != 1 || orders.Tasks[ 0 ].At == nil || *orders.Tasks[ 0 ].At != "03:00" || orders.Tasks[ 0 ].LastStart != nil { t.Errorf( "got %+v" , orders ) }
	var state State
	if json.Unmarshal( []byte( `"nonsense"` ) , &state ) == nil { t.Error( "a made up state was taken" ) }
	var via Via
	if err := json.Unmarshal( []byte( `"ssh"` ) , &via ); err != nil || via != Ssh { t.Errorf( "got %v %v" , via , err ) }
}

func TestThePasswordIsNeverPrinted( t *testing.T ) {
	started := Started{ Run: "r1" , Password: "hunter2" }
	for _ , text := range []string{ fmt.Sprintf( "%v" , started ) , fmt.Sprintf( "%+v" , started ) , fmt.Sprintf( "%#v" , started ) , fmt.Sprint( &started ) } {
		if strings.Contains( text , "hunter2" ) || text != "Started(r1)" { t.Errorf( "printed %q" , text ) }
	}
}

func TestFileNames( t *testing.T ) {
	if ProgramFile( "windows" ) != "restic-client-windows.exe" || ProgramFile( "linux" ) != "restic-client-linux" || ResticFile( "linux" ) != "restic-linux.gz" { t.Error( "wrong names" ) }
}

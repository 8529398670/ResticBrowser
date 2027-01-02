package remotes

import (
	reflect "reflect"
	strings "strings"
	testing "testing"
)

// problemOf is what is wrong with the first remote of a config.
func problemOf( t *testing.T , text string ) ( problem string , is_wrong bool ) {
	t.Helper()
	read , bad := ReadConfig( text )
	if bad != "" { t.Fatalf( "%q does not read: %s" , text , bad ) }
	all := []Placed{}
	for _ , one := range read { all = append( all , Placed{ Section: one } ) }
	problem , is_wrong = Problems( all )[ all[ 0 ].Section.Name ]
	return
}

func TestAConfigIsReadAndWritten( t *testing.T ) {
	text := "# mine\n[gdrive]\ntype = drive\nscope=drive\ntoken = {\"access_token\":\"a=b:c\"}\nteam_drive = \n\n[nas]\ntype = smb\nhost = 10.0.0.2\n"
	all , bad := ReadConfig( text )
	if bad != "" { t.Fatal( bad ) }
	if len( all ) != 2 { t.Fatalf( "%d remotes" , len( all ) ) }
	if got := all[ 0 ].Get( "token" ) ; got != "{\"access_token\":\"a=b:c\"}" { t.Errorf( "token is %q" , got ) }
	if all[ 1 ].Kind() != "Samba" || all[ 1 ].Address() != "10.0.0.2" { t.Errorf( "got %q %q" , all[ 1 ].Kind() , all[ 1 ].Address() ) }
	again := ""
	for _ , one := range all { again += one.Write() }
	read_again , bad := ReadConfig( again )
	if bad != "" || reflect.DeepEqual( read_again , all ) == false { t.Errorf( "written and read again: %v %q" , read_again , bad ) }
	if problem , is_wrong := problemOf( t , text ) ; is_wrong { t.Errorf( "problem %q" , problem ) }
	if _ , bad := ReadConfig( "# Encrypted rclone configuration File\n\nRCLONE_ENCRYPT_V0:\nabc" ) ; bad == "" { t.Error( "a locked config was read" ) }
	for _ , text := range []string{ "type = smb" , "[a]\nb" , "[a:b]" , "[-a]" , "[a]\n[a]" , "[a]\nA.b = 1" , "[a]\nglobal.x = 1" , "[a]\nx = 1\nx = 2" , "[DEFAULT]" } {
		if _ , bad := ReadConfig( text ) ; bad == "" { t.Errorf( "%q was read" , text ) }
	}
}

func TestAConfigSaysWhichLineIsWrong( t *testing.T ) {
	if _ , bad := ReadConfig( "[a]\ntype = smb\nnonsense" ) ; bad != "line 3: that is no setting" { t.Errorf( "got %q" , bad ) }
	if _ , bad := ReadConfig( "\n\ntype = smb" ) ; bad != "line 3: a remote begins with its name, such as [photos]" { t.Errorf( "got %q" , bad ) }
	if _ , bad := ReadConfig( "[a]\r\ntype = smb\r\n" ) ; bad != "" { t.Errorf( "CRLF: %q" , bad ) }
}

func TestWhatRunsProgramsOrReadsFilesIsRefused( t *testing.T ) {
	for _ , text := range []string{
		"[a]\ntype = local",
		"[a]\ntype = memory",
		"[a]\ntype = union\nupstreams = /etc",
		"[a]\nhost = b",
		"[a]\ntype = sftp\nssh = touch x",
		"[a]\ntype = sftp\nssh : touch x = y",
		"[a]\ntype = sftp\nserver_command = x",
		"[a]\ntype = sftp\nkey_file = ~/.ssh/id",
		"[a]\ntype = webdav\nbearer_token_command = x",
		"[a]\ntype = drive\nservice_account_file = /etc/x",
		"[a]\ntype = s3\nenv_auth = true",
		"[a]\ntype = alias\nremote = /etc",
		"[a]\ntype = alias\nremote = :local:/etc",
		"[a]\ntype = alias\nremote = b:x",
		"[a]\ntype = crypt\nremote = b,type=local:x\n[b]\ntype = smb",
		"[a]\ntype = crypt\nremote = a:x",
		"[a]\ntype = crypt\nremote = b:x\n[b]\ntype = local",
		"[a]\ntype = smb\nhost = \"x",
		"[a]\ntype = smb\nhost = %(pass)s",
		"[a]\ntype = smb\nhost = x\\",
	} {
		if _ , is_wrong := problemOf( t , text ) ; is_wrong == false { t.Errorf( "%q was let through" , text ) }
	}
	for _ , text := range []string{
		"[a]\ntype = s3\nenv_auth = false\nendpoint = x",
		"[a]\ntype = crypt\nremote = b:x\npassword = y\n[b]\ntype = alias\nremote = c:\n[c]\ntype = smb",
		"[a]\ntype = dropbox\nshared_files = true",
	} {
		if problem , is_wrong := problemOf( t , text ) ; is_wrong { t.Errorf( "%q was refused: %s" , text , problem ) }
	}
	read , _ := ReadConfig( "[a]\ntype = box" )
	if read[ 0 ].Problem( true ) == "" || read[ 0 ].Problem( false ) != "" { t.Error( "a sign-in that is renewed once is fine only in a file of our own" ) }
}

func TestAnAddressShowsNoPassword( t *testing.T ) {
	read , _ := ReadConfig( "[a]\ntype = webdav\nurl = https://me:secret@cloud.test/dav" )
	if got := read[ 0 ].Address() ; got != "https://cloud.test/dav" { t.Errorf( "got %q" , got ) }
	with_port , _ := ReadConfig( "[a]\ntype = sftp\nhost = nas\nport = 2222" )
	if got := with_port[ 0 ].Address() ; got != "nas:2222" { t.Errorf( "got %q" , got ) }
}

func TestANameIsNeverTakenForSomethingElse( t *testing.T ) {
	for name , is := range map[ string ]bool{
		"photos": true , "My Drive 2": true , "a.b-c_d+e@f": true , "é": true , "": false , " a": false , "a ": false ,
		"-a": false , "a:b": false , "a/b": false , "DEFAULT": false , strings.Repeat( "a" , 61 ): false , strings.Repeat( "a" , 60 ): true ,
	} {
		if IsName( name ) != is { t.Errorf( "%q is %v" , name , IsName( name ) ) }
	}
}

func TestASambaShareIsMadeWithItsPort( t *testing.T ) {
	for host , want := range map[ string ][2]string{ "nas": { "nas" , "" } , "nas:4450": { "nas" , "4450" } , "fe80::1": { "fe80::1" , "" } } {
		made := Samba( "a" , host , "me" , "xyz" , "" )
		if made.Get( "host" ) != want[ 0 ] || made.Get( "port" ) != want[ 1 ] { t.Errorf( "%s is %v" , host , made.Settings ) }
		if _ , has := made.Settings[ "domain" ] ; has { t.Error( "an empty setting was kept" ) }
	}
}

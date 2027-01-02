package remotes

import (
	io "io"
	net "net"
	os "os"
	exec "os/exec"
	filepath "path/filepath"
	strconv "strconv"
	strings "strings"
	syscall "syscall"
	testing "testing"
	time "time"

	config "resticbrowser/server/config"
	db "resticbrowser/server/db"
	refusal "resticbrowser/server/refusal"
	remote "resticbrowser/server/remote"
)

// These need rclone, which serves a WebDAV folder that plays a remote. They
// are skipped on a computer that has none.

func rcloneBinary( t *testing.T ) ( path string ) {
	t.Helper()
	path , err := exec.LookPath( "rclone" )
	if err != nil { t.Skip( "rclone is not installed" ) }
	return
}

// farm is a folder served by rclone, and the remotes that reach it.
type farm struct {
	t       *testing.T
	remotes *Remotes
	store   *db.Store
	// served is the folder on the far side.
	served string
	port   int
	server *exec.Cmd
	// binary is the rclone that the remotes start.
	binary string
}

func freePort( t *testing.T ) ( port int ) {
	t.Helper()
	listener , err := net.Listen( "tcp" , "127.0.0.1:0" )
	if err != nil { t.Fatal( err ) }
	port = listener.Addr().( *net.TCPAddr ).Port
	listener.Close()
	return
}

func newFarm( t *testing.T ) ( one *farm ) {
	t.Helper()
	binary := rcloneBinary( t )
	store := testStore( t )
	cfg := &config.Config{ Restic: config.ResticConfig{ RcloneBinary: binary } }
	one = &farm{ t: t , store: store , served: t.TempDir() , binary: binary , port: freePort( t ) }
	one.remotes = New( cfg , store , NewLinks( cfg , t.TempDir() , store ) )
	t.Cleanup( one.remotes.Stop )
	one.server = exec.Command( binary , "serve" , "webdav" , "--config" , "/dev/null" , "--dir-cache-time" , "1s" , "--addr" , "127.0.0.1:" + strconv.Itoa( one.port ) , one.served )
	if err := one.server.Start() ; err != nil { t.Fatal( err ) }
	t.Cleanup( func() {
		one.server.Process.Kill()
		one.server.Wait()
	})
	until := time.Now().Add( 15 * time.Second )
	for {
		conn , err := net.Dial( "tcp" , "127.0.0.1:" + strconv.Itoa( one.port ) )
		if err == nil { conn.Close() ; break }
		if time.Now().After( until ) { t.Fatal( "the server of rclone does not answer" ) }
		time.Sleep( 20 * time.Millisecond )
	}
	one.add( "nas" , "" )
	return
}

// add is a remote added in the app, that leads to the folder.
func ( one *farm ) add( name string , root string ) {
	one.t.Helper()
	text := "[" + name + "]\ntype = webdav\nvendor = rclone\nurl = http://127.0.0.1:" + strconv.Itoa( one.port ) + "\n"
	sections , bad := ReadConfig( text )
	if bad != "" { one.t.Fatal( bad ) }
	if err := one.remotes.Save( sections , root , true ) ; err != nil { one.t.Fatal( err ) }
}

func ( one *farm ) write( path string , text string ) {
	one.t.Helper()
	full := filepath.Join( one.served , path )
	os.MkdirAll( filepath.Dir( full ) , 0o755 )
	if err := os.WriteFile( full , []byte( text ) , 0o644 ) ; err != nil { one.t.Fatal( err ) }
}

func ( one *farm ) pid() ( pid int ) {
	one.remotes.lock.Lock()
	defer one.remotes.lock.Unlock()
	if one.remotes.state.child != nil { pid = one.remotes.state.child.cmd.Process.Pid }
	return
}

// isAlive says a process is there.
func isAlive( pid int ) ( alive bool ) {
	alive = pid > 0 && syscall.Kill( pid , 0 ) == nil
	return
}

func names( listed []remote.Entry ) ( found string ) {
	for _ , one := range listed {
		if one.IsFolder { found += one.Name + "/," } else { found += one.Name + "," }
	}
	return
}

func TestTheRemotesAreAddedAndListed( t *testing.T ) {
	one := newFarm( t )
	all , problem , err := one.remotes.All()
	if err != nil || problem != "" || len( all ) != 1 { t.Fatalf( "got %v %q %v" , all , problem , err ) }
	if all[ 0 ].Name != "nas" || all[ 0 ].Kind != "WebDAV" || all[ 0 ].IsAdded == false || all[ 0 ].Problem != "" || all[ 0 ].Address != "http://127.0.0.1:" + strconv.Itoa( one.port ) { t.Errorf( "got %+v" , all[ 0 ] ) }
	found , err := one.remotes.Get( "nas" )
	if err != nil || found.Name != "nas" { t.Errorf( "got %+v, %v" , found , err ) }
	if _ , err = one.remotes.Get( "none" ) ; statusOf( err ) != 404 { t.Errorf( "got %v" , err ) }
	// Twice is no better than once, whatever the case.
	sections , _ := ReadConfig( "[NAS]\ntype = smb\nhost = x" )
	err = one.remotes.Save( sections , "" , true )
	if statusOf( err ) != 409 || err.( *refusal.Refusal ).Field != "name" || err.Error() != "there is a remote named nas already" { t.Errorf( "got %v" , err )  }
	bad , _ := ReadConfig( "[fresh]\ntype = local" )
	err = one.remotes.Save( bad , "" , true )
	if statusOf( err ) != 409 || err.Error() != "fresh cannot be used: remotes of type local cannot be used here" { t.Errorf( "got %v" , err ) }
	added , err := one.remotes.Added( "nas" )
	if err != nil || added.Get( "vendor" ) != "rclone" { t.Errorf( "got %v, %v" , added , err ) }
	if _ , err = one.remotes.Added( "none" ) ; statusOf( err ) != 404 { t.Errorf( "got %v" , err ) }
	// A change of one that is there.
	changed , _ := ReadConfig( "[nas]\ntype = webdav\nvendor = other\nurl = http://127.0.0.1:" + strconv.Itoa( one.port ) )
	if err = one.remotes.Save( changed , "in" , false ) ; err != nil { t.Fatal( err ) }
	if got , _ := one.remotes.Get( "nas" ) ; got.Root != "in" { t.Errorf( "root is %q" , got.Root ) }
}

func TestTheFilesOfARemoteAreListedAndRead( t *testing.T ) {
	one := newFarm( t )
	one.write( "a.txt" , "hello there" )
	one.write( "sub/b bin" , "0123456789" )
	one.write( "sub/deep/c~1.txt" , "deep" )
	listed , err := one.remotes.List( "nas" , "" )
	if err != nil { t.Fatal( err ) }
	if names( listed ) != "a.txt,sub/," && names( listed ) != "sub/,a.txt," { t.Errorf( "listed %q" , names( listed ) ) }
	for _ , entry := range listed {
		if entry.Name == "a.txt" && ( entry.Size == nil || *entry.Size != 11 || entry.Modified == nil || entry.Modified.Location() != time.UTC ) { t.Errorf( "entry %+v" , entry ) }
	}
	walked , err := one.remotes.Walk( "nas" , "sub" )
	if err != nil || len( walked ) != 2 { t.Fatalf( "walked %v, %v" , walked , err ) }
	sizes := map[ string ]uint64{}
	for _ , file := range walked { sizes[ file.Path ] = file.Size }
	if sizes[ "b bin" ] != 10 || sizes[ "deep/c~1.txt" ] != 4 { t.Errorf( "walked %v" , sizes )  }
	size , err := one.remotes.Stat( "nas" , "sub/b bin" )
	if err != nil || size == nil || *size != 10 { t.Errorf( "stat gave %v, %v" , size , err ) }
	if size , err = one.remotes.Stat( "nas" , "sub/none" ) ; err != nil || size != nil { t.Errorf( "a missing file gave %v, %v" , size , err ) }
	read := func( from uint64 , length *uint64 ) ( text string , err error ) {
		reading , err := one.remotes.OpenPart( "nas" , "sub/b bin" , from , length )
		if err != nil { return }
		defer reading.Close()
		all , err := io.ReadAll( reading )
		text = string( all )
		return
	}
	if text , err := read( 0 , nil ) ; err != nil || text != "0123456789" { t.Errorf( "whole: %q, %v" , text , err ) }
	if text , err := read( 4 , nil ) ; err != nil || text != "456789" { t.Errorf( "from 4: %q, %v" , text , err ) }
	three := uint64( 3 )
	if text , err := read( 2 , &three ) ; err != nil || text != "234" { t.Errorf( "2 for 3: %q, %v" , text , err ) }
	if text , err := read( 0 , &three ) ; err != nil || text != "012" { t.Errorf( "0 for 3: %q, %v" , text , err ) }
	whole , err := one.remotes.Open( "nas" , "sub/b bin" , 7 )
	if err != nil { t.Fatal( err ) }
	text , _ := io.ReadAll( whole )
	whole.Close()
	if string( text ) != "789" { t.Errorf( "open from 7: %q" , text ) }
	_ , err = one.remotes.Open( "nas" , "sub/none" , 0 )
	if remote.IsMissing( err ) == false || err.Error() != "the file is not there any more" { t.Errorf( "got %v" , err ) }
	if _ , err = one.remotes.List( "none" , "" ) ; statusOf( err ) != 404 { t.Errorf( "a remote that is not there gave %v" , err ) }
}

func TestARemoteBeginsAtItsRoot( t *testing.T ) {
	one := newFarm( t )
	one.add( "inner" , "sub" )
	one.write( "top.txt" , "top" )
	one.write( "sub/in.txt" , "inside" )
	listed , err := one.remotes.List( "inner" , "" )
	if err != nil || names( listed ) != "in.txt," { t.Errorf( "got %q, %v" , names( listed ) , err ) }
	walked , _ := one.remotes.Walk( "inner" , "" )
	if len( walked ) != 1 || walked[ 0 ].Path != "in.txt" { t.Errorf( "walked %v" , walked ) }
	command := exec.Command( "restic" )
	if err = one.remotes.TellRestic( command , "inner" , "repos/a" ) ; err != nil { t.Fatal( err ) }
	if command.Args[ 2 ] != "rclone:inner:sub/repos/a" { t.Errorf( "repo is %q" , command.Args[ 2 ] ) }
}

func TestAFileIsSentWholeAndNothingIsReplaced( t *testing.T ) {
	one := newFarm( t )
	local := filepath.Join( t.TempDir() , "pack" )
	os.WriteFile( local , []byte( "first" ) , 0o600 )
	if err := one.remotes.Send( local , "nas" , "data/ab/pack1" ) ; err != nil { t.Fatal( err ) }
	got , err := os.ReadFile( filepath.Join( one.served , "data/ab/pack1" ) )
	if err != nil || string( got ) != "first" { t.Errorf( "got %q, %v" , got , err ) }
	os.WriteFile( local , []byte( "second, and larger" ) , 0o600 )
	one.remotes.Send( local , "nas" , "data/ab/pack1" )
	if got , _ = os.ReadFile( filepath.Join( one.served , "data/ab/pack1" ) ) ; string( got ) != "first" { t.Errorf( "a file was replaced: %q" , got ) }
	if err = one.remotes.Send( filepath.Join( t.TempDir() , "none" ) , "nas" , "data/x" ) ; err == nil { t.Error( "a file that is not there was sent" ) }
	if err = one.remotes.Send( "" , "nas" , "data/x" ) ; err == nil || err.Error() != "that is no file to send" { t.Errorf( "got %v" , err ) }
}

func TestAFileIsDeletedAndEmptyFoldersGo( t *testing.T ) {
	one := newFarm( t )
	one.write( "r/data/ab/f1" , "x" )
	one.write( "r/data/cd/f2" , "y" )
	if err := one.remotes.Delete( "nas" , "r/data/ab/f1" ) ; err != nil { t.Fatal( err ) }
	if _ , err := os.Stat( filepath.Join( one.served , "r/data/ab/f1" ) ) ; err == nil { t.Error( "the file is still there" ) }
	if err := one.remotes.Delete( "nas" , "r/data/ab/f1" ) ; err != nil { t.Errorf( "deleting what is not there failed: %v" , err ) }
	if err := one.remotes.DeleteEmptyFolders( "nas" , "r/data" ) ; err != nil { t.Fatal( err ) }
	if _ , err := os.Stat( filepath.Join( one.served , "r/data/ab" ) ) ; err == nil { t.Error( "an empty folder is still there" ) }
	if _ , err := os.Stat( filepath.Join( one.served , "r/data/cd/f2" ) ) ; err != nil { t.Error( "a folder with a file in it went" ) }
	if err := one.remotes.DeleteEmptyFolders( "nas" , "none/there" ) ; err != nil { t.Errorf( "a folder that is not there failed: %v" , err ) }
	if err := one.remotes.Delete( linkPrefixed() , "a/b" ) ; statusOf( err ) != 409 { t.Errorf( "deleting from a linked server gave %v" , err ) }
	if err := one.remotes.DeleteEmptyFolders( linkPrefixed() , "a" ) ; statusOf( err ) != 409 { t.Errorf( "got %v" , err ) }
}

func linkPrefixed() ( name string ) {
	name = "server:someone"
	return
}

func TestTheSpaceOfARemoteIsAskedOrSaidNot( t *testing.T ) {
	one := newFarm( t )
	total , free , err := one.remotes.Space( "nas" , "" )
	// A WebDAV folder of rclone may or may not say, and then it is no failure of the app.
	if err != nil && remote.AsFailed( err ) == nil { t.Errorf( "got %v" , err ) }
	_ , _ = total , free
}

func TestWhatRcloneIsGivenAndWhatIsNot( t *testing.T ) {
	binary := rcloneBinary( t )
	t.Setenv( "SECRET_OF_THE_TEST" , "do-not-pass-on" )
	t.Setenv( "RCLONE_CONFIG_PASS" , "do-not-pass-on" )
	scripts := t.TempDir()
	dump := filepath.Join( scripts , "dump" )
	script := filepath.Join( scripts , "rclone" )
	os.WriteFile( script , []byte( "#!/bin/sh\n/usr/bin/env > " + dump + ".env\nprintf '%s\\n' \"$@\" > " + dump + ".args\nexec " + binary + " \"$@\"\n" ) , 0o700 )
	store := testStore( t )
	cfg := &config.Config{ Restic: config.ResticConfig{ RcloneBinary: script } }
	remotes := New( cfg , store , NewLinks( cfg , t.TempDir() , store ) )
	defer remotes.Stop()
	sections , _ := ReadConfig( "[nas]\ntype = webdav\nurl = http://127.0.0.1:9\npass = hunter2-the-secret" )
	if err := remotes.Save( sections , "" , true ) ; err != nil { t.Fatal( err ) }
	if _ , err := remotes.List( "nas" , "" ) ; err == nil { t.Log( "nothing listens there, yet it listed" ) }
	env , _ := os.ReadFile( dump + ".env" )
	for _ , line := range strings.Split( strings.TrimSpace( string( env ) ) , "\n" ) {
		name , value , _ := strings.Cut( line , "=" )
		switch name {
		case "HOME": if value != remotes.folder { t.Errorf( "HOME is %q" , value ) }
		case "PATH" , "PWD" , "SHLVL" , "_" , "OLDPWD":
		default: t.Errorf( "the environment has %s" , name )
		}
	}
	if strings.Contains( string( env ) , "do-not-pass-on" ) { t.Error( "a secret of this environment was passed on" ) }
	args , _ := os.ReadFile( dump + ".args" )
	want := []string{
		"rcd" , "--config" , filepath.Join( remotes.folder , "rclone.conf" ) , "--cache-dir" , filepath.Join( remotes.folder , "cache" ) ,
		"--rc-addr" , "unix://" + filepath.Join( remotes.folder , "s" ) , "--rc-no-auth" , "--rc-serve" , "--log-level" , "ERROR" ,
		"--rc-server-read-timeout" , "240h" , "--rc-server-write-timeout" , "240h" , "--contimeout" , "15s" , "--timeout" , "2m" , "--low-level-retries" , "3" ,
	}
	if string( args ) != strings.Join( want , "\n" ) + "\n" { t.Errorf( "arguments:\n%s\nwanted:\n%s" , args , strings.Join( want , "\n" ) ) }
	if strings.Contains( string( args ) , "hunter2" ) { t.Error( "a secret is in an argument" ) }
}

func TestTheConfigOfRcloneIsPrivate( t *testing.T ) {
	one := newFarm( t )
	one.write( "a" , "x" )
	if _ , err := one.remotes.List( "nas" , "" ) ; err != nil { t.Fatal( err ) }
	folder , err := os.Stat( one.remotes.folder )
	if err != nil || folder.Mode().Perm() != 0o700 { t.Errorf( "folder %v, %v" , folder , err ) }
	file , err := os.Stat( one.remotes.configFile() )
	if err != nil || file.Mode().Perm() != 0o600 { t.Errorf( "config %v, %v" , file , err ) }
	if _ , err = os.Stat( filepath.Join( one.remotes.folder , "new.conf" ) ) ; err == nil { t.Error( "the file aside is still there" ) }
	// A changed config is written anew, as private as before.
	one.add( "second" , "" )
	if _ , err = one.remotes.List( "second" , "" ) ; err != nil { t.Fatal( err ) }
	text , _ := os.ReadFile( one.remotes.configFile() )
	if strings.Contains( string( text ) , "[second]" ) == false { t.Errorf( "config is %q" , text ) }
	if file , _ = os.Stat( one.remotes.configFile() ) ; file.Mode().Perm() != 0o600 { t.Errorf( "config is %v" , file.Mode() ) }
}

func TestRcloneDiesWithStopAndComesBackWhenNeeded( t *testing.T ) {
	one := newFarm( t )
	one.write( "a" , "x" )
	if _ , err := one.remotes.List( "nas" , "" ) ; err != nil { t.Fatal( err ) }
	first := one.pid()
	if isAlive( first ) == false { t.Fatal( "rclone is not running" ) }
	folder := one.remotes.folder
	one.remotes.Stop()
	if isAlive( first ) { t.Error( "rclone still runs after Stop" ) }
	if _ , err := os.Stat( folder ) ; err == nil { t.Error( "its folder is still there" ) }
	// It starts again when a remote is used, and once only if it is used twice.
	if _ , err := one.remotes.List( "nas" , "" ) ; err != nil { t.Fatal( err ) }
	second := one.pid()
	if second == first || isAlive( second ) == false { t.Errorf( "pids %d and %d" , first , second ) }
	one.remotes.List( "nas" , "" )
	if one.pid() != second { t.Error( "rclone was started again with nothing to do" ) }
	// One that was killed is started again.
	syscall.Kill( second , syscall.SIGKILL )
	for range 100 {
		if isAlive( second ) == false { break }
		time.Sleep( 10 * time.Millisecond )
	}
	if _ , err := one.remotes.List( "nas" , "" ) ; err != nil { t.Fatal( err ) }
	if third := one.pid() ; third == second || isAlive( third ) == false { t.Errorf( "pids %d and %d" , second , third ) }
	one.remotes.Stop()
	one.remotes.Stop()
}

func TestANewRemoteIsInTheConfigOfARunningRclone( t *testing.T ) {
	one := newFarm( t )
	one.write( "f" , "x" )
	if _ , err := one.remotes.List( "nas" , "" ) ; err != nil { t.Fatal( err ) }
	pid := one.pid()
	one.add( "later" , "" )
	if listed , err := one.remotes.List( "later" , "" ) ; err != nil || names( listed ) != "f," { t.Errorf( "got %q, %v" , names( listed ) , err ) }
	if one.pid() != pid { t.Error( "rclone was started again for a new remote" ) }
}

func TestARemoteThatCannotBeUsedIsSaidWhy( t *testing.T ) {
	one := newFarm( t )
	folder := t.TempDir()
	os.WriteFile( filepath.Join( folder , "rclone.conf" ) , []byte( "[owned]\ntype = box\n[fine]\ntype = smb\nhost = nas\n[bad]\ntype = local\n" ) , 0o600 )
	cfg := &config.Config{ Restic: config.ResticConfig{ RcloneBinary: one.binary } , Docker: config.DockerConfig{ RcloneDir: folder } }
	remotes := New( cfg , one.store , one.remotes.Links )
	defer remotes.Stop()
	all , problem , err := remotes.All()
	if err != nil || problem != "" || len( all ) != 4 { t.Fatalf( "got %v %q %v" , all , problem , err ) }
	byName := map[ string ]Remote{}
	for _ , each := range all { byName[ each.Name ] = each }
	if byName[ "owned" ].Problem == "" || strings.Contains( byName[ "owned" ].Problem , "renewed at every use" ) == false { t.Errorf( "owned: %+v" , byName[ "owned" ] ) }
	if byName[ "fine" ].Problem != "" || byName[ "fine" ].IsAdded || byName[ "fine" ].Kind != "Samba" { t.Errorf( "fine: %+v" , byName[ "fine" ] ) }
	if byName[ "bad" ].Kind != "local" || byName[ "bad" ].Problem != "remotes of type local cannot be used here" { t.Errorf( "bad: %+v" , byName[ "bad" ] ) }
	if byName[ "nas" ].IsAdded == false { t.Errorf( "nas: %+v" , byName[ "nas" ] ) }
	if _ , err = remotes.List( "bad" , "" ) ; statusOf( err ) != 409 || err.Error() != "bad cannot be used: remotes of type local cannot be used here" { t.Errorf( "got %v" , err ) }
	// One added here wins over the server's of the same name, whatever the case.
	one.add( "FINE" , "" )
	remotes.LookAgain()
	if got , _ := remotes.Get( "FINE" ) ; got.IsAdded == false || got.Kind != "WebDAV" { t.Errorf( "got %+v" , got ) }
	if _ , err = remotes.Get( "fine" ) ; statusOf( err ) != 404 { t.Errorf( "the server's remote is still there: %v" , err ) }
}

func TestTheServersConfigIsReadAgainWhenItChanges( t *testing.T ) {
	one := newFarm( t )
	folder := t.TempDir()
	file := filepath.Join( folder , "rclone.conf" )
	cfg := &config.Config{ Restic: config.ResticConfig{ RcloneBinary: one.binary } , Docker: config.DockerConfig{ RcloneDir: folder } }
	remotes := New( cfg , one.store , one.remotes.Links )
	defer remotes.Stop()
	if all , problem , _ := remotes.All() ; len( all ) != 1 || problem != "" { t.Errorf( "no file: %v %q" , all , problem ) }
	os.WriteFile( file , []byte( "RCLONE_ENCRYPT_V0:\nabc" ) , 0o600 )
	remotes.LookAgain()
	if all , problem , _ := remotes.All() ; len( all ) != 1 || problem != "the rclone config is locked with a password, so it cannot be read here" { t.Errorf( "locked: %v %q" , all , problem ) }
	os.WriteFile( file , []byte( "[host]\ntype = smb\nhost = nas\n" ) , 0o600 )
	// Not read before the time is up.
	if all , _ , _ := remotes.All() ; len( all ) != 1 { t.Errorf( "read again at once: %v" , all ) }
	remotes.LookAgain()
	if all , problem , _ := remotes.All() ; len( all ) != 2 || problem != "" { t.Errorf( "fixed: %v %q" , all , problem ) }
	os.Remove( file )
	remotes.LookAgain()
	if all , _ , _ := remotes.All() ; len( all ) != 1 { t.Errorf( "removed: %v" , all ) }
}

func TestARenewedSignInIsKeptOnlyForWhatWasAddedHere( t *testing.T ) {
	one := newFarm( t )
	sections , _ := ReadConfig( "[gd]\ntype = drive\ntoken = OLD\n[gd2]\ntype = drive\ntoken = OLD2" )
	if err := one.remotes.Save( sections , "" , true ) ; err != nil { t.Fatal( err ) }
	if _ , err := one.remotes.Obscure( "x" ) ; err != nil { t.Fatal( err ) }
	// What rclone writes when it renews a sign-in.
	renewed , _ := os.ReadFile( one.remotes.configFile() )
	if strings.Contains( string( renewed ) , "token = OLD\n" ) == false { t.Fatalf( "config is %q" , renewed ) }
	os.WriteFile( one.remotes.configFile() , []byte( strings.Replace( string( renewed ) , "token = OLD\n" , "token = NEW\n" , 1 ) ) , 0o600 )
	// One that was changed since rclone got its config is not touched.
	changed , _ := ReadConfig( "[gd2]\ntype = drive\ntoken = OTHER" )
	if err := one.remotes.Save( changed , "" , false ) ; err != nil { t.Fatal( err ) }
	if err := one.remotes.KeepSignIns() ; err != nil { t.Fatal( err ) }
	if got , _ := one.remotes.Added( "gd" ) ; got.Get( "token" ) != "NEW" { t.Errorf( "gd has %q" , got.Get( "token" ) ) }
	if got , _ := one.remotes.Added( "gd2" ) ; got.Get( "token" ) != "OTHER" { t.Errorf( "gd2 has %q" , got.Get( "token" ) ) }
	// And it is saved when rclone ends. Its config is made again first, as it is
	// before the next use.
	if _ , err := one.remotes.Obscure( "x" ) ; err != nil { t.Fatal( err ) }
	text , _ := os.ReadFile( one.remotes.configFile() )
	os.WriteFile( one.remotes.configFile() , []byte( strings.Replace( string( text ) , "token = NEW\n" , "token = NEWER\n" , 1 ) ) , 0o600 )
	one.remotes.Stop()
	if got , _ := one.remotes.Added( "gd" ) ; got.Get( "token" ) != "NEWER" { t.Errorf( "gd has %q after Stop" , got.Get( "token" ) ) }
	// With no rclone running there is nothing to keep.
	if err := one.remotes.KeepSignIns() ; err != nil { t.Errorf( "got %v" , err ) }
}

func TestResticIsToldHowToReachARemote( t *testing.T ) {
	one := newFarm( t )
	t.Setenv( "HOME" , "/home/someone" )
	command := exec.Command( "restic" , "snapshots" )
	command.Env = []string{ "HOME=/elsewhere" , "KEEP=1" }
	if err := one.remotes.TellRestic( command , "nas" , "repos/a b" ) ; err != nil { t.Fatal( err ) }
	config_file := filepath.Join( one.remotes.folder , "rclone.conf" )
	want := []string{
		"restic" , "snapshots" , "--repo" , "rclone:nas:repos/a b" ,
		"-o" , "\"rclone.program=\"\"" + one.binary + "\"\"\"" ,
		"-o" , "\"rclone.args=serve restic --stdio --append-only --config \"\"" + config_file + "\"\"\"" ,
	}
	if strings.Join( command.Args , "\n" ) != strings.Join( want , "\n" ) { t.Errorf( "arguments:\n%s\nwanted:\n%s" , strings.Join( command.Args , "\n" ) , strings.Join( want , "\n" ) ) }
	if strings.Join( command.Env , "," ) != "KEEP=1,HOME=" + one.remotes.folder { t.Errorf( "environment %v" , command.Env ) }
	if err := one.remotes.TellRestic( exec.Command( "restic" ) , "none" , "x" ) ; statusOf( err ) != 404 { t.Errorf( "got %v" , err ) }
}

func TestTheQuotingOfOptionsIsRestics( t *testing.T ) {
	if got := quoted( "a\\b \"c\"" ) ; got != "\"a\\\\b \\\"c\\\"\"" { t.Errorf( "quoted is %s" , got ) }
	if got := option( "x=\"y\"" ) ; got != "\"x=\"\"y\"\"\"" { t.Errorf( "option is %s" , got ) }
}

func TestAPathIsCleanedOrRefused( t *testing.T ) {
	for path , want := range map[ string ]string{ "" : "" , "/a//b/" : "a/b" , "a/b c/d" : "a/b c/d" } {
		if got , err := Clean( path ) ; err != nil || got != want { t.Errorf( "%q is %q, %v" , path , got , err ) }
	}
	for _ , path := range []string{ "a/../b" , "./a" , "a/." , "a/b\x00" , "a\nb" , strings.Repeat( "a/" , 2001 ) } {
		if _ , err := Clean( path ) ; statusOf( err ) != 400 || err.( *refusal.Refusal ).Field != "path" { t.Errorf( "%q gave %v" , path , err ) }
	}
}

func TestAPathIsAskedForByTheBytesRcloneTakes( t *testing.T ) {
	if got := inPath( "[nas:]/a b/c~1é.txt?#%" ) ; got != "%5Bnas%3A%5D/a%20b/c%7E1%C3%A9.txt%3F%23%25" { t.Errorf( "got %s" , got ) }
	if got := inPath( "a-b_c.d/e" ) ; got != "a-b_c.d/e" { t.Errorf( "got %s" , got ) }
}

func TestWhatRcloneSaysIsWorded( t *testing.T ) {
	for text , want := range map[ string ]string{
		`{"error":"error in ListJSON: directory not found","status":404}` : "directory not found" ,
		"plain words\n" : "plain words" ,
		"" : "the remote did not answer" ,
		`{"error":"a\u0007b"}` : "ab" ,
		strings.Repeat( "x" , 400 ) : strings.Repeat( "x" , 300 ) ,
	} {
		if got := worded( text ) ; got != want { t.Errorf( "%q is %q, not %q" , text , got , want ) }
	}
}

func TestAnIdIsOneThatCanBePutInAName( t *testing.T ) {
	for text , want := range map[ string ]string{ "1AbC-_9": "1AbC-_9" , "1AbC\t2Xy": "1AbC" , "": "" , "a b": "" , "a/b": "" , "é": "" } {
		got := id( text )
		if ( want == "" ) != ( got == nil ) || got != nil && *got != want { t.Errorf( "%q gave %v" , text , got ) }
	}
}

func TestAnEntryIsReadWithWhatIsKnownOfIt( t *testing.T ) {
	value , _ := decodeValue( []byte( `{"Name":"a","IsDir":false,"Size":-1,"ModTime":"2024-05-06T07:08:09.123456789+02:00","ID":"x1\tshortcut"}` ) )
	made := entry( value )
	if made.Name != "a" || made.IsFolder || made.Size != nil || made.ID == nil || *made.ID != "x1" { t.Errorf( "got %+v" , made ) }
	if made.Modified == nil || made.Modified.Format( time.RFC3339Nano ) != "2024-05-06T05:08:09.123456789Z" { t.Errorf( "modified is %v" , made.Modified ) }
	bare , _ := decodeValue( []byte( `{"Name":"d","IsDir":true}` ) )
	if got := entry( bare ) ; got.IsFolder == false || got.Size != nil || got.Modified != nil || got.ID != nil { t.Errorf( "got %+v" , got ) }
}

func TestTheSizeOfAFileHasNoLimitOfTheFolderItIsIn( t *testing.T ) {
	one := newFarm( t )
	one.write( "big" , strings.Repeat( "z" , 3 << 20 ) )
	reading , err := one.remotes.Open( "nas" , "big" , 0 )
	if err != nil { t.Fatal( err ) }
	defer reading.Close()
	got , err := io.Copy( io.Discard , reading )
	if err != nil || got != 3 << 20 { t.Errorf( "read %d, %v" , got , err ) }
}

func TestAFileWithDoubleNamesIsFetchedByItsId( t *testing.T ) {
	one := newFarm( t )
	one.remotes.HasDoubles.Store( true )
	one.write( "f~1.txt" , "first one" )
	listed , err := one.remotes.List( "nas" , "" )
	if err != nil || len( listed ) != 1 || listed[ 0 ].Name != "f.txt" || listed[ 0 ].ID == nil || *listed[ 0 ].ID != "f~1.txt" { t.Fatalf( "got %+v, %v" , listed , err ) }
	to := filepath.Join( t.TempDir() , "got.txt" )
	if err = one.remotes.Fetch( "nas" , *listed[ 0 ].ID , to , func() bool { return false } ) ; err != nil { t.Fatal( err ) }
	if got , _ := os.ReadFile( to ) ; string( got ) != "first one" { t.Errorf( "got %q" , got ) }
	if one.remotes.TellsApart( "nas" ) == false { t.Error( "it does not tell two of a name apart" ) }
	one.remotes.HasDoubles.Store( false )
	if one.remotes.TellsApart( "nas" ) { t.Error( "WebDAV tells two of a name apart" ) }
	one.remotes.HidesSizes.Store( true )
	if listed , _ = one.remotes.List( "nas" , "" ) ; len( listed ) != 1 || listed[ 0 ].Size != nil { t.Errorf( "got %+v" , listed ) }
}

func TestAPasswordIsObscuredByRclone( t *testing.T ) {
	one := newFarm( t )
	obscured , err := one.remotes.Obscure( "my-password" )
	if err != nil || obscured == "" || strings.Contains( obscured , "my-password" ) { t.Errorf( "got %q, %v" , obscured , err ) }
}

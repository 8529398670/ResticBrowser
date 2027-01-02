package repo

import (
	bufio "bufio"
	bytes "bytes"
	json "encoding/json"
	errors "errors"
	fmt "fmt"
	os "os"
	exec "os/exec"
	filepath "path/filepath"
	sort "sort"
	strings "strings"
	sync "sync"
	testing "testing"
	time "time"

	names "resticbrowser/server/names"
	restic "resticbrowser/third_party/restic/restic"
)

func TestWindowsPathsBecomeThePathsInTheTree( t *testing.T ) {
	for path , want := range map[ string ]string{ `C:\Users\her`: "/C/Users/her" , "/home/her": "/home/her" , `c:`: "/c" , "": "" , "1:\\x": "1:\\x" , "a": "a" } {
		if got := FromWindows( path ) ; got != want { t.Errorf( "%q is %q, not %q" , path , got , want ) }
	}
}

func TestAListingGivesTheCreationDatesItHas( t *testing.T ) {
	listing := `{ "nodes": [
		{ "name": "a" , "type": "file" , "content": [] , "generic_attributes": {
			"windows.creation_time": { "LowDateTime": 3577643008 , "HighDateTime": 27111902 } , "windows.file_attributes": 32 } } ,
		{ "name": "b" , "type": "file" , "content": [] } ,
		{ "name": "c" , "type": "file" , "content": [] , "generic_attributes": { "windows.creation_time": { "LowDateTime": 0 , "HighDateTime": 0 } } } ,
		{ "name": "d" , "type": "file" , "content": [] , "generic_attributes": { "windows.creation_time": "odd" } } ,
		{ "name": "e" , "type": "file" , "content": [] , "generic_attributes": { "windows.creation_time": { "LowDateTime": 3577643008 , "HighDateTime": 4294967296 } } } ,
		{ "name": "f" , "type": "file" , "content": [] , "generic_attributes": { "windows.creation_time": { "LowDateTime": 1.5 , "HighDateTime": 27111902 } } } ,
		{ "name": "g" , "type": "file" , "content": [] , "generic_attributes": { "windows.creation_time": { "LowDateTime": 3577643008 } } } ,
		{ "name": "h" , "type": "file" , "content": [] , "generic_attributes": { "windows.creation_time": { "LowDateTime": 3577643008 , "HighDateTime": 27111902 } } }
	] }`
	var tree restic.Tree
	if err := json.Unmarshal( []byte( listing ) , &tree ) ; err != nil { t.Fatal( err ) }
	// 116444736000000000 is 1970.
	want := map[ string ]*int64{ "a": new( int64 ) , "h": new( int64 ) }
	for _ , node := range tree.Nodes {
		got := created( node.GenericAttributes )
		if ( got == nil ) != ( want[ node.Name ] == nil ) || ( got != nil && *got != *want[ node.Name ] ) { t.Errorf( "%s is %v" , node.Name , got ) }
	}
	// A day after 1970, in ticks.
	later := ( uint64( 116444736000000000 ) + 864_000_000_000 )
	raw := fmt.Sprintf( `{ "windows.creation_time": { "LowDateTime": %d , "HighDateTime": %d } }` , later & 0xFFFFFFFF , later >> 32 )
	var attributes map[ restic.GenericAttributeType ]json.RawMessage
	json.Unmarshal( []byte( raw ) , &attributes )
	if got := created( attributes ) ; got == nil || *got != 86_400_000 { t.Errorf( "a day later is %v" , got ) }
}

func TestAPasswordNeverShowsItsText( t *testing.T ) {
	password := Password{ Text: "hunter2 the secret" }
	for _ , shown := range [ ]string{ fmt.Sprint( password ) , fmt.Sprintf( "%v" , password ) , fmt.Sprintf( "%+v" , password ) , fmt.Sprintf( "%#v" , password ) , fmt.Sprintf( "%s" , &password ) , fmt.Sprintf( "%v" , []Password{ password } ) , fmt.Sprintf( "%+v" , struct{ P Password }{ password } ) } {
		if strings.Contains( shown , "hunter2" ) { t.Errorf( "the password is shown: %s" , shown ) }
	}
	if password.String() != "Text" || ( Password{ File: "/x/pass" , Text: "t" } ).String() != "File(/x/pass)" { t.Errorf( "got %q" , password.String() ) }
	if password.GoString() != "Text" { t.Errorf( "got %q" , password.GoString() ) }
}

func TestAPasswordFileIsTrimmedAndWinsOverTheText( t *testing.T ) {
	file := filepath.Join( t.TempDir() , "pass" )
	os.WriteFile( file , []byte( "\n  built password \t\r\n\n" ) , 0o600 )
	built := theBuiltRepo( t )
	for _ , password := range [ ]Password{ { File: file , Text: "wrong" } , { Text: "built password" } } {
		opened , err := Open( InFolder( built.Folder ) , password )
		if err != nil { t.Errorf( "%v: %v" , password , err ) ; continue }
		opened.Close()
	}
	// The text is not trimmed: it is what the owner typed.
	if _ , err := Open( InFolder( built.Folder ) , Password{ Text: " built password" } ) ; errors.Is( err , ErrWrongPassword ) == false { t.Errorf( "got %v" , err ) }
}

func TestOnlyAWrongPasswordIsAWrongPassword( t *testing.T ) {
	built := theBuiltRepo( t )
	before := stateOf( t , built.Folder )
	for _ , wrong := range [ ]Password{ { Text: "" } , { Text: "built password\n" } } {
		if _ , err := Open( InFolder( built.Folder ) , wrong ) ; errors.Is( err , ErrWrongPassword ) == false { t.Errorf( "%v: got %v" , wrong , err ) }
	}
	if ErrWrongPassword.Error() != "the password does not open this repo" { t.Errorf( "text %q" , ErrWrongPassword ) }
	// Other troubles are not taken for it.
	_ , err := Open( InFolder( built.Folder ) , Password{ File: filepath.Join( t.TempDir() , "missing" ) } )
	if err == nil || errors.Is( err , ErrWrongPassword ) || strings.Contains( err.Error() , "reading the password file" ) == false { t.Errorf( "a missing password file: %v" , err )  }
	_ , err = Open( InFolder( t.TempDir() ) , Password{ Text: "built password" } )
	if err == nil || errors.Is( err , ErrWrongPassword ) || err.Error() != "the repo is not there: are its drive or remote connected?" { t.Errorf( "no repo: %v" , err ) }
	// A config that is damaged.
	damaged := filepath.Join( t.TempDir() , "damaged" )
	if out , err := exec.Command( "cp" , "-a" , built.Folder , damaged ).CombinedOutput() ; err != nil { t.Fatalf( "%v: %s" , err , out ) }
	os.Remove( filepath.Join( damaged , "config" ) )
	putIn( t , damaged , "config" , "damaged damaged damaged damaged damaged damaged damaged" )
	if _ , err = Open( InFolder( damaged ) , Password{ Text: "built password" } ) ; err == nil || errors.Is( err , ErrWrongPassword ) { t.Errorf( "a damaged config: %v" , err ) }
	sameState( t , before , stateOf( t , built.Folder ) )
}

func TestAWrongPasswordIsNotToldOfARemoteThatFails( t *testing.T ) {
	slept := noSleep( t )
	built := theBuiltRepo( t )
	fake := newFake( t )
	os.MkdirAll( filepath.Dir( fake.path( farFolder ) ) , 0o755 )
	if out , err := exec.Command( "cp" , "-a" , built.Folder , fake.path( farFolder ) ).CombinedOutput() ; err != nil { t.Fatalf( "%v: %s" , err , out ) }
	far := NewFar( fake , "remote1" , farFolder , t.TempDir() )
	if err := far.Look() ; err != nil { t.Fatal( err ) }
	fake.lock.Lock() ; fake.fail = 1000 ; fake.lock.Unlock()
	_ , err := Open( OnRemote( far ) , Password{ Text: "built password" } )
	if err == nil || errors.Is( err , ErrWrongPassword ) { t.Errorf( "got %v" , err ) }
	_ = slept
}

func TestABuiltRepoGivesItsSnapshotsAsTheyAre( t *testing.T ) {
	built := theBuiltRepo( t )
	opened , err := Open( InFolder( built.Folder ) , Password{ Text: "built password" } )
	if err != nil { t.Fatal( err ) }
	defer opened.Close()
	found , err := opened.Snapshots()
	if err != nil || len( found ) != 2 { t.Fatalf( "got %v , %v" , found , err ) }
	old , windows := found[ 0 ] , found[ 1 ]
	when := time.Date( 2024 , 5 , 6 , 7 , 8 , 9 , 123_000_000 , time.UTC ).UnixMilli()
	if windows.ID != built.ID.String() || len( windows.ID ) != 64 || windows.Time != when || windows.Host != "winbox" || windows.User != "her" { t.Errorf( "got %+v" , windows ) }
	if strings.Join( windows.Tags , "," ) != "b,a" || strings.Join( windows.Paths , "," ) != "/C/Users/her,/D/Data" || windows.IsWindows == false { t.Errorf( "got %+v" , windows ) }
	if windows.Size == nil || *windows.Size != 4242 || windows.Tree != built.Tree { t.Errorf( "got %+v" , windows ) }
	if old.Time != when - 3_600_000 || old.Size != nil || old.IsWindows || old.Tags == nil || len( old.Tags ) != 0 || strings.Join( old.Paths , "," ) != "/home/her" { t.Errorf( "got %+v" , old ) }
}

func TestAListingIsAsStoredWithRawNamesAndCreationDates( t *testing.T ) {
	built := theBuiltRepo( t )
	opened , err := Open( InFolder( built.Folder ) , Password{ Text: "built password" } )
	if err != nil { t.Fatal( err ) }
	defer opened.Close()
	for _ , dated := range [ ]bool{ true , false } {
		listings , err := opened.Listings( dated )
		if err != nil { t.Fatal( err ) }
		listed , err := listings.Read( built.Tree )
		if err != nil { t.Fatal( err ) }
		order := []string{}
		for _ , one := range listed { order = append( order , one.Node.Name ) }
		if strings.Join( order , "," ) != "Users,caf\xe9,made.txt,odd.txt,plain.txt" { t.Errorf( "order %q" , order ) }
		if names.ToText( listed[ 1 ].Node.Name ) == listed[ 1 ].Node.Name { t.Error( "a raw name is text already" ) }
		for _ , one := range listed {
			want := dated && one.Node.Name == "made.txt"
			if ( one.Created != nil ) != want || ( want && *one.Created != 0 ) { t.Errorf( "dated %v: %s has %v" , dated , one.Node.Name , one.Created ) }
		}
		inner , err := listings.Read( *listed[ 0 ].Node.Subtree )
		if err != nil || len( inner ) != 1 || inner[ 0 ].Node.Name != "inner.txt" { t.Errorf( "inner %v %v" , inner , err ) }
	}
}

func TestReadingATreeThatIsNotThereIsAnError( t *testing.T ) {
	built := theBuiltRepo( t )
	opened , _ := Open( InFolder( built.Folder ) , Password{ Text: "built password" } )
	defer opened.Close()
	listings , err := opened.Listings( false )
	if err != nil { t.Fatal( err ) }
	if _ , err = listings.Read( restic.ID{ 1 , 2 , 3 } ) ; err == nil { t.Error( "a tree that is not in the repo was read" ) }
}

// resticJSON runs restic on a repo that is a copy and reads its JSON lines.
func resticLines( t *testing.T , folder string , arguments ...string ) ( lines []map[ string ]json.RawMessage ) {
	t.Helper()
	command := exec.Command( "restic" , append( []string{ "-r" , folder , "--password-file" , filepath.Join( samples , "test.pass" ) , "--no-lock" , "--json" } , arguments... )... )
	var out bytes.Buffer
	command.Stdout = &out
	if err := command.Run() ; err != nil { t.Fatalf( "restic %v: %v" , arguments , err ) }
	scanner := bufio.NewScanner( &out )
	scanner.Buffer( nil , 1 << 24 )
	for scanner.Scan() {
		text := strings.TrimSpace( scanner.Text() )
		if text == "" { continue }
		if strings.HasPrefix( text , "[" ) {
			var all []map[ string ]json.RawMessage
			if err := json.Unmarshal( []byte( text ) , &all ) ; err != nil { t.Fatal( err ) }
			lines = append( lines , all... )
			continue
		}
		var line map[ string ]json.RawMessage
		if err := json.Unmarshal( []byte( text ) , &line ) ; err != nil { t.Fatal( err ) }
		lines = append( lines , line )
	}
	return
}

func text( raw json.RawMessage ) ( value string ) {
	json.Unmarshal( raw , &value )
	return
}

func TestSnapshotsAndListingsAreWhatResticSays( t *testing.T ) {
	needRestic( t )
	for _ , sample := range [ ]string{ "alpha" , "beta" } {
		// restic reads another copy, so what it does cannot touch the one read here.
		resticCopy := copySample( t , sample )
		opened , err := Open( InFolder( copySample( t , sample ) ) , samplePassword() )
		if err != nil { t.Fatal( err ) }
		defer opened.Close()
		found , err := opened.Snapshots()
		if err != nil { t.Fatal( err ) }
		wanted := resticLines( t , resticCopy , "snapshots" )
		if len( found ) != len( wanted ) || len( found ) == 0 { t.Fatalf( "%s: %d snapshots, restic has %d" , sample , len( found ) , len( wanted ) ) }
		sort.Slice( wanted , func( a int , b int ) bool {
			first , second := parseTime( t , text( wanted[ a ][ "time" ] ) ) , parseTime( t , text( wanted[ b ][ "time" ] ) )
			if first != second { return first < second }
			return text( wanted[ a ][ "id" ] ) < text( wanted[ b ][ "id" ] )
		} )
		for index , one := range found {
			line := wanted[ index ]
			var tags , paths []string
			json.Unmarshal( line[ "tags" ] , &tags )
			json.Unmarshal( line[ "paths" ] , &paths )
			var summary struct{ Total uint64 `json:"total_bytes_processed"` }
			json.Unmarshal( line[ "summary" ] , &summary )
			if one.ID != text( line[ "id" ] ) || one.Time != parseTime( t , text( line[ "time" ] ) ) || one.Host != text( line[ "hostname" ] ) || one.User != text( line[ "username" ] ) { t.Errorf( "%s: got %+v" , sample , one ) }
			if one.Tree.String() != text( line[ "tree" ] ) || strings.Join( one.Tags , "," ) != strings.Join( tags , "," ) || strings.Join( one.Paths , "," ) != strings.Join( paths , "," ) { t.Errorf( "%s: got %+v" , sample , one ) }
			if one.IsWindows || one.Size == nil || *one.Size != summary.Total { t.Errorf( "%s: got %+v" , sample , one ) }
		}
		if sample != "alpha" { continue }
		listings , err := opened.Listings( false )
		if err != nil { t.Fatal( err ) }
		for _ , one := range []Found{ found[ 0 ] , found[ len( found ) - 1 ] } {
			got := map[ string ]string{}
			listAll( t , listings , one.Tree , "" , got )
			ls := map[ string ]string{}
			for _ , line := range resticLines( t , resticCopy , "ls" , one.ID ) {
				if text( line[ "struct_type" ] ) != "node" { continue }
				var size uint64
				json.Unmarshal( line[ "size" ] , &size )
				if text( line[ "type" ] ) != "file" { size = 0 }
				ls[ text( line[ "path" ] ) ] = fmt.Sprintf( "%s %d" , text( line[ "type" ] ) , size )
			}
			if len( got ) != len( ls ) || len( got ) == 0 { t.Errorf( "%s: %d entries, restic has %d" , one.ID[ :8 ] , len( got ) , len( ls ) ) }
			for path , kind := range ls {
				if got[ path ] != kind { t.Errorf( "%s: %s is %q, restic says %q" , one.ID[ :8 ] , path , got[ path ] , kind ) ; break }
			}
		}
	}
}

func parseTime( t *testing.T , value string ) ( milliseconds int64 ) {
	t.Helper()
	parsed , err := time.Parse( time.RFC3339Nano , value )
	if err != nil { t.Fatal( err ) }
	milliseconds = parsed.UnixMilli()
	return
}

// listAll walks a snapshot's trees and gives each entry's path with its type and size.
func listAll( t *testing.T , listings *Listings , tree restic.ID , below string , into map[ string ]string ) {
	t.Helper()
	listed , err := listings.Read( tree )
	if err != nil { t.Fatal( err ) }
	for _ , one := range listed {
		path := below + "/" + names.ToText( one.Node.Name )
		size := uint64( 0 )
		if one.Node.Type == restic.NodeTypeFile { size = one.Node.Size }
		into[ path ] = fmt.Sprintf( "%s %d" , one.Node.Type , size )
		if one.Node.Type == restic.NodeTypeDir && one.Node.Subtree != nil { listAll( t , listings , *one.Node.Subtree , path , into ) }
	}
}

// forBoth runs a test on a sample copy as a folder, if folder_too, and as a
// remote over another copy.
func forBoth( t *testing.T , sample string , folder_too bool , test func( files *Files , repo string , own string ) ) {
	t.Helper()
	if folder_too {
		t.Run( "folder" , func( t *testing.T ) {
			folder := copySample( t , sample )
			test( InFolder( folder ) , folder , "" )
		} )
	}
	t.Run( "remote" , func( t *testing.T ) {
		fake := newFake( t )
		folder := copySample( t , sample )
		if out , err := exec.Command( "cp" , "-a" , folder , fake.path( sample ) ).CombinedOutput() ; err != nil { t.Fatalf( "%v: %s" , err , out ) }
		own := t.TempDir()
		far := NewFar( fake , "remote1" , sample , own )
		if err := far.Look() ; err != nil { t.Fatal( err ) }
		test( OnRemote( far ) , fake.path( sample ) , own )
	} )
}

func TestReadingARepoWritesNothingToIt( t *testing.T ) {
	for _ , sample := range [ ]string{ "alpha" , "empty" } {
		// Every open takes a moment, so only the big one is read both ways.
		forBoth( t , sample , true , func( files *Files , repo string , own string ) {
			before := stateOf( t , repo )
			opened , err := Open( files , samplePassword() )
			if err != nil { t.Fatal( err ) }
			found , err := opened.Snapshots()
			if err != nil { t.Fatal( err ) }
			listings , err := opened.Listings( true )
			if err != nil { t.Fatal( err ) }
			total := 0
			for _ , one := range found { total += walkTrees( t , listings , one.Tree ) }
			if sample != "empty" && total == 0 { t.Error( "nothing was read" ) }
			opened.Close()
			// A wrong password leaves it as it is too.
			if sample == "alpha" {
				if _ , err = Open( files , Password{ Text: "wrong" } ) ; errors.Is( err , ErrWrongPassword ) == false { t.Errorf( "wrong password: %v" , err ) }
			}
			after := stateOf( t , repo )
			sameState( t , before , after )
			// No lock was taken, and the locks folder is as it was.
			if entries , _ := os.ReadDir( filepath.Join( repo , "locks" ) ) ; len( entries ) != 0 { t.Errorf( "%d locks" , len( entries ) ) }
		} )
	}
}

func TestOnlyARemoteRepoHasACacheAndItIsInItsOwnFolder( t *testing.T ) {
	forBoth( t , "beta" , false , func( files *Files , repo string , own string ) {
		opened , err := Open( files , samplePassword() )
		if err != nil { t.Fatal( err ) }
		defer opened.Close()
		found , _ := opened.Snapshots()
		listings , err := opened.Listings( false )
		if err != nil { t.Fatal( err ) }
		for _ , one := range found { walkTrees( t , listings , one.Tree ) }
		kept := opened.Repo.Cache()
		if kept == nil || kept.Base != filepath.Join( own , "cache" ) { t.Fatalf( "cache %v" , kept ) }
		for _ , kind := range [ ]string{ "snapshots" , "index" } {
			entries , err := os.ReadDir( filepath.Join( kept.Base , opened.Repo.Config().ID , kind ) )
			if err != nil || len( entries ) == 0 { t.Errorf( "nothing of %s is cached: %v" , kind , err ) }
		}
		// What is cached is not asked of the remote again.
		fake := files.Far().remotes.( *fakeRemote )
		first := fake.count( "open" )
		again , err := Open( files , samplePassword() )
		if err != nil { t.Fatal( err ) }
		again.Snapshots()
		again.Close()
		if second := fake.count( "open" ) - first ; second >= first { t.Errorf( "the first open asked %d times, the second %d" , first , second ) }
	} )
}

func TestSeveralGoroutinesReadAtOnce( t *testing.T ) {
	forBoth( t , "alpha" , true , func( files *Files , repo string , own string ) {
		opened , err := Open( files , samplePassword() )
		if err != nil { t.Fatal( err ) }
		defer opened.Close()
		listings , err := opened.Listings( true )
		if err != nil { t.Fatal( err ) }
		found , err := opened.Snapshots()
		if err != nil { t.Fatal( err ) }
		want := make( []int , len( found ) )
		for index , one := range found { want[ index ] = walkTrees( t , listings , one.Tree ) }
		var group sync.WaitGroup
		for worker := 0 ; worker < 4 ; worker++ {
			group.Add( 1 )
			go func() {
				defer group.Done()
				for round := 0 ; round < 1 ; round++ {
					for index := range found {
						index = ( index + worker ) % len( found )
						listed , err := listings.Read( found[ index ].Tree )
						if err != nil { t.Error( err ) ; return }
						if len( listed ) == 0 { t.Error( "an empty root" ) }
						if worker % 3 == 0 {
							if again , err := opened.Snapshots() ; err != nil || len( again ) != len( found ) { t.Errorf( "snapshots %d %v" , len( again ) , err ) }
						}
					}
				}
			}()
		}
		group.Wait()
		for index , one := range found {
			if got := walkTrees( t , listings , one.Tree ) ; got != want[ index ] { t.Errorf( "snapshot %d read %d, then %d" , index , want[ index ] , got ) }
		}
	} )
}

func TestTheBackendRefusesToWrite( t *testing.T ) {
	folder := copySample( t , "beta" )
	before := stateOf( t , folder )
	be := NewReadOnly( InFolder( folder ) )
	handle := restic_handle( "data" , id( "a" ) )
	ctx := t.Context()
	if err := be.Save( ctx , handle , nil ) ; errors.Is( err , ErrReadOnly ) == false { t.Errorf( "save: %v" , err ) }
	if err := be.Remove( ctx , handle ) ; errors.Is( err , ErrReadOnly ) == false { t.Errorf( "remove: %v" , err ) }
	if err := be.Delete( ctx ) ; errors.Is( err , ErrReadOnly ) == false { t.Errorf( "delete: %v" , err ) }
	if be.IsPermanentError( ErrReadOnly ) == false { t.Error( "a refusal is not permanent" ) }
	if err := be.Close() ; err != nil { t.Error( err ) }
	if warm , err := be.Warmup( ctx , nil ) ; err != nil || warm == nil { t.Errorf( "warmup %v %v" , warm , err ) }
	if be.WarmupWait( ctx , nil ) != nil || be.Hasher() != nil { t.Error( "warmup wait or hasher" ) }
	if be.Properties().Connections == 0 { t.Error( "no connections" ) }
	sameState( t , before , stateOf( t , folder ) )
}

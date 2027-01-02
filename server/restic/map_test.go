package restic

import (
	archive_tar "archive/tar"
	bytes "bytes"
	errors "errors"
	fmt "fmt"
	os "os"
	exec "os/exec"
	filepath "path/filepath"
	sort "sort"
	strings "strings"
	atomic "sync/atomic"
	syscall "syscall"
	testing "testing"
	time "time"

	refusal "resticbrowser/server/refusal"
	repo "resticbrowser/server/repo"
)

func mapPassword_( t *testing.T ) ( password repo.Password ) {
	t.Helper()
	password = repo.Password{ File: filepath.Join( runnerSamples( t ) , "test.pass" ) }
	return
}

// mapRestic runs the real restic on a repo with the sample password.
func mapRestic( t *testing.T , folder string , arguments ...string ) ( out string ) {
	t.Helper()
	if _ , err := exec.LookPath( "restic" ); err != nil { t.Skip( "restic is not installed" ) }
	command := exec.Command( "restic" , append( []string{ "--repo" , folder , "--password-file" , filepath.Join( runnerSamples( t ) , "test.pass" ) , "--no-cache" } , arguments... )... )
	raw , err := command.Output()
	if err != nil {
		var failed *exec.ExitError
		if errors.As( err , &failed ) { t.Fatalf( "restic %v: %s" , arguments , failed.Stderr ) }
		t.Fatal( err )
	}
	out = string( raw )
	return
}

func mapClone( t *testing.T , name string , to string ) {
	t.Helper()
	if err := os.MkdirAll( filepath.Dir( to ) , 0o700 ); err != nil { t.Fatal( err ) }
	if out , err := exec.Command( "cp" , "-R" , filepath.Join( runnerSamples( t ) , name ) , to ).CombinedOutput(); err != nil { t.Fatalf( "%v: %s" , err , out ) }
}

func mapPackNames( t *testing.T , folder string ) ( found []string ) {
	t.Helper()
	files := repo.InFolder( folder )
	names , err := mapSortedNames( files , "data" )
	if err != nil { t.Fatal( err ) }
	found = names
	return
}

// mapDamage changes a byte in the middle of a file.
func mapDamage( t *testing.T , file string ) {
	t.Helper()
	if err := os.Chmod( file , 0o600 ); err != nil { t.Fatal( err ) }
	raw , err := os.ReadFile( file )
	if err != nil { t.Fatal( err ) }
	raw[ len( raw ) / 2 ] ^= 1
	if err = os.WriteFile( file , raw , 0o600 ); err != nil { t.Fatal( err ) }
}

func TestAMapIsEverythingButTheContents( t *testing.T ) {
	password := mapPassword_( t )
	folder := t.TempDir()
	source := filepath.Join( folder , "alpha" )
	mapClone( t , "alpha" , source )
	made := filepath.Join( folder , "map" )
	var never atomic.Bool
	facts , err := CopyMap( repo.InFolder( source ) , password , "" , made , &never )
	if err != nil { t.Fatal( err ) }
	if facts.Snapshots != 6 { t.Errorf( "snapshots %d" , facts.Snapshots ) }
	checked , err := CheckMapFiles( made )
	if err != nil || checked != facts { t.Fatalf( "%+v %+v %v" , checked , facts , err ) }

	// Only packs with folder listings, and all of those.
	opened , err := repo.Open( repo.InFolder( source ) , password )
	if err != nil { t.Fatal( err ) }
	if _ , err = opened.Listings( false ); err != nil { t.Fatal( err ) }
	listed , err := mapListingPacks( opened )
	opened.Close()
	if err != nil { t.Fatal( err ) }
	var wanted []string
	for name := range listed { wanted = append( wanted , name ) }
	sort.Strings( wanted )
	in_map , in_repo := mapPackNames( t , made ) , mapPackNames( t , source )
	if strings.Join( in_map , " " ) != strings.Join( wanted , " " ) { t.Errorf( "packs %v want %v" , in_map , wanted ) }
	if len( in_map ) >= len( in_repo ) || len( in_map ) == 0 { t.Errorf( "%d of %d packs" , len( in_map ) , len( in_repo ) ) }

	// restic itself sees the same snapshots and files in it.
	if mapRestic( t , made , "snapshots" , "--json" ) != mapRestic( t , source , "snapshots" , "--json" ) { t.Error( "snapshots differ" ) }
	if mapRestic( t , made , "ls" , "--json" , "latest" ) != mapRestic( t , source , "ls" , "--json" , "latest" ) { t.Error( "listings differ" ) }
	walked , err := CheckMapContents( made , password )
	if err != nil { t.Fatal( err ) }
	if walked.Snapshots != 6 || walked.Files <= 2500 || walked.Chunks <= 2500 { t.Errorf( "%+v" , walked ) }
	if _ , err = CheckMapContents( made , repo.Password{ Text: "wrong" } ); errors.Is( err , repo.ErrWrongPassword ) == false { t.Errorf( "wrong password: %v" , err ) }
}

func TestAMapBringsBackARepoThatLostItsIndexAndFolders( t *testing.T ) {
	password := mapPassword_( t )
	folder := t.TempDir()
	source , made := filepath.Join( folder , "repo" ) , filepath.Join( folder , "map" )
	mapClone( t , "alpha" , source )
	var never atomic.Bool
	if _ , err := CopyMap( repo.InFolder( source ) , password , "" , made , &never ); err != nil { t.Fatal( err ) }
	var tar bytes.Buffer
	if err := PackMap( made , &tar ); err != nil { t.Fatal( err ) }

	for _ , name := range mapPackNames( t , made ) {
		if err := os.Remove( filepath.Join( source , filepath.FromSlash( mapPathOf( "data" , name ) ) ) ); err != nil { t.Fatal( err ) }
	}
	if err := os.RemoveAll( filepath.Join( source , "index" ) ); err != nil { t.Fatal( err ) }
	if err := os.RemoveAll( filepath.Join( source , "snapshots" ) ); err != nil { t.Fatal( err ) }

	unpacked := filepath.Join( folder , "unpacked" )
	if err := os.Mkdir( unpacked , 0o700 ); err != nil { t.Fatal( err ) }
	if err := UnpackMap( &tar , unpacked ); err != nil { t.Fatal( err ) }
	one , err := mapContents( unpacked )
	if err != nil { t.Fatal( err ) }
	other , err := mapContents( made )
	if err != nil { t.Fatal( err ) }
	if strings.Join( one , "\n" ) != strings.Join( other , "\n" ) { t.Error( "the unpacked map is not the map" ) }
	// rsync replaces files that are read-only; cp does not.
	if out , err := exec.Command( "chmod" , "-R" , "u+w" , source ).CombinedOutput(); err != nil { t.Fatalf( "%v: %s" , err , out ) }
	if out , err := exec.Command( "cp" , "-R" , unpacked + "/." , source ).CombinedOutput(); err != nil { t.Fatalf( "%v: %s" , err , out ) }
	mapRestic( t , source , "check" , "--read-data" )
	original := filepath.Join( folder , "original" )
	mapClone( t , "alpha" , original )
	if mapRestic( t , source , "snapshots" , "--json" ) != mapRestic( t , original , "snapshots" , "--json" ) { t.Error( "snapshots differ" ) }
}

func TestMapsAreMadeWhenSomethingChangedAndTheOldestGo( t *testing.T ) {
	password := mapPassword_( t )
	folder := t.TempDir()
	source := filepath.Join( folder , "repo" )
	mapClone( t , "beta" , source )
	files := repo.InFolder( source )
	maps := NewMaps( filepath.Join( folder , "maps" ) )
	var never atomic.Bool
	make_map := func() ( kept *Kept , err error ) {
		// A map's name has its second in it.
		time.Sleep( 1100 * time.Millisecond )
		return maps.Make( "Beta" , files , password , 2 , &never )
	}
	first , err := make_map()
	if err != nil || first == nil { t.Fatalf( "%v %v" , first , err ) }
	if again , err := make_map(); err != nil || again != nil { t.Fatalf( "unchanged: %v %v" , again , err ) }

	note := filepath.Join( folder , "note.txt" )
	made := []string{ first.ID }
	for _ , text := range []string{ "one" , "two" } {
		if err := os.WriteFile( note , []byte( text ) , 0o600 ); err != nil { t.Fatal( err ) }
		mapRestic( t , source , "backup" , note )
		next , err := make_map()
		if err != nil || next == nil { t.Fatalf( "%v %v" , next , err ) }
		made = append( made , next.ID )
	}
	sort.Sort( sort.Reverse( sort.StringSlice( made ) ) )
	var kept []string
	for _ , one := range maps.List() { kept = append( kept , one.ID ) }
	if strings.Join( kept , " " ) != strings.Join( made[ :2 ] , " " ) { t.Fatalf( "kept %v want %v" , kept , made[ :2 ] ) }
	if _ , _ , err := maps.Find( made[ 2 ] ); err == nil { t.Error( "a removed map is found" ) }
	if _ , _ , err := maps.Find( "../../etc" ); err == nil { t.Error( "a path is found" ) }
	for _ , id := range kept {
		_ , path , err := maps.Find( id )
		if err != nil { t.Fatal( err ) }
		if _ , err = CheckMapFiles( path ); err != nil { t.Error( err ) }
	}
	// The note of a removed map is gone too.
	if _ , err := os.Stat( filepath.Join( folder , "maps" , made[ 2 ] + ".json" ) ); err == nil { t.Error( "the note of a removed map is left" ) }
	keys , err := mapSortedNames( files , "keys" )
	if err != nil { t.Fatal( err ) }
	_ , newest , _ := maps.Find( kept[ 0 ] )
	info , err := os.Stat( filepath.Join( newest , "keys" , keys[ 0 ] ) )
	if err != nil { t.Fatal( err ) }
	if links := info.Sys().( *syscall.Stat_t ).Nlink; links != 2 { t.Errorf( "links %d" , links ) }

	// What is damaged in the last map is copied again, not carried on.
	packs := mapPackNames( t , newest )
	mapDamage( t , filepath.Join( newest , filepath.FromSlash( mapPathOf( "data" , packs[ 0 ] ) ) ) )
	if err = os.WriteFile( note , []byte( "three" ) , 0o600 ); err != nil { t.Fatal( err ) }
	mapRestic( t , source , "backup" , note )
	after , err := make_map()
	if err != nil || after == nil { t.Fatalf( "%v %v" , after , err ) }
	_ , path , _ := maps.Find( after.ID )
	if _ , err = CheckMapFiles( path ); err != nil { t.Errorf( "after damage: %v" , err ) }

	// A damaged repo gives no map, and takes none away.
	var before []string
	for _ , one := range maps.List() { before = append( before , one.ID ) }
	if err = os.WriteFile( note , []byte( "four" ) , 0o600 ); err != nil { t.Fatal( err ) }
	mapRestic( t , source , "backup" , note )
	in_repo , _ := mapSortedNames( files , "snapshots" )
	known , _ := mapSortedNames( repo.InFolder( path ) , "snapshots" )
	have := map[string]bool{}
	for _ , name := range known { have[ name ] = true }
	for _ , name := range in_repo {
		if have[ name ] == false { mapDamage( t , filepath.Join( source , "snapshots" , name ) ) }
	}
	_ , err = make_map()
	if err == nil || strings.Contains( err.Error() , "damaged" ) == false { t.Fatalf( "err %v" , err )}
	var now []string
	for _ , one := range maps.List() { now = append( now , one.ID ) }
	if strings.Join( now , " " ) != strings.Join( before , " " ) { t.Errorf( "maps %v want %v" , now , before )}
	own := filepath.Join( folder , "maps" , strings.Split( before[ 0 ] , "/" )[ 0 ] )
	for _ , name := range mapFolders( own ) {
		if strings.HasPrefix( name , mapUnfinished ) { t.Errorf( "%s is left" , name ) }
	}
}

func TestAMapThatWasMadeJustNowIsRefused( t *testing.T ) {
	password := mapPassword_( t )
	folder := t.TempDir()
	source := filepath.Join( folder , "repo" )
	mapClone( t , "beta" , source )
	files := repo.InFolder( source )
	fingerprint , ok := files.Fingerprint()
	if ok == false { t.Fatal( "no fingerprint" ) }
	maps := NewMaps( filepath.Join( folder , "maps" ) )
	own := filepath.Join( folder , "maps" , mapOwnFolder( "Beta" , fingerprint ) )
	if err := os.MkdirAll( own , 0o700 ); err != nil { t.Fatal( err ) }
	taken := time.Now().UTC().Format( "20060102-150405" )
	var never atomic.Bool
	// The clock may tick on; a second try covers that.
	for try := 0; try < 3; try++ {
		if err := os.MkdirAll( filepath.Join( own , taken ) , 0o700 ); err != nil { t.Fatal( err ) }
		_ , err := maps.Make( "Beta" , files , password , 2 , &never )
		var refused *refusal.Refusal
		if errors.As( err , &refused ) && refused.Status == 409 { return }
		os.RemoveAll( filepath.Join( own , taken ) )
		taken = time.Now().UTC().Format( "20060102-150405" )
	}
	t.Error( "no refusal" )
}

func TestAStoppedMapIsAnErrorAndLeavesNothing( t *testing.T ) {
	password := mapPassword_( t )
	folder := t.TempDir()
	source := filepath.Join( folder , "repo" )
	mapClone( t , "beta" , source )
	maps := NewMaps( filepath.Join( folder , "maps" ) )
	var stop atomic.Bool
	stop.Store( true )
	_ , err := maps.Make( "Beta" , repo.InFolder( source ) , password , 2 , &stop )
	if err == nil || err.Error() != "the map was stopped" { t.Fatalf( "err %v" , err ) }
	if len( maps.List() ) != 0 { t.Error( "a map was kept" ) }
	fingerprint , _ := repo.InFolder( source ).Fingerprint()
	for _ , name := range mapFolders( filepath.Join( folder , "maps" , mapOwnFolder( "Beta" , fingerprint ) ) ) { t.Errorf( "%s is left" , name ) }
}

func TestATarThatIsNotAMapIsRefused( t *testing.T ) {
	id := strings.Repeat( "ab" , 32 )
	for _ , good := range []string{ "config" , "keys" , "index/" + id , "data/ab" , "data/ab/" + id , "data" , "snapshots" } {
		if mapIsPath( good ) == false { t.Errorf( "%s" , good ) }
	}
	for _ , bad := range []string{ "" , "/config" , "../config" , "keys/../x" , "data/cd/x" , "data/cd/" + id , "locks/" + id , "./keys/" + id , "config/x" , "data/ab/" + id + "/x" , "index/" + id[ :63 ] , "index/" + strings.Repeat( "g" , 64 ) , "data/a" , "data/abc" , "keys/" } {
		if mapIsPath( bad ) { t.Errorf( "%q" , bad ) }
	}
	tar_of := func( entries ...archive_tar.Header ) ( raw []byte ) {
		var out bytes.Buffer
		writer := archive_tar.NewWriter( &out )
		for _ , header := range entries {
			header.Format = archive_tar.FormatGNU
			if err := writer.WriteHeader( &header ); err != nil { t.Fatal( err ) }
			if header.Typeflag == archive_tar.TypeReg { writer.Write( make( []byte , header.Size ) ) }
		}
		writer.Close()
		raw = out.Bytes()
		return
	}
	cases := map[string][]archive_tar.Header{
		"other file": { { Name: "other.txt" , Size: 1 , Typeflag: archive_tar.TypeReg } },
		"outside": { { Name: "../config" , Size: 1 , Typeflag: archive_tar.TypeReg } },
		"absolute": { { Name: "/config" , Size: 1 , Typeflag: archive_tar.TypeReg } },
		"a link": { { Name: "keys" , Typeflag: archive_tar.TypeSymlink , Linkname: "/etc" } },
		"a hard link": { { Name: "config" , Typeflag: archive_tar.TypeLink , Linkname: "/etc/passwd" } },
		"a device": { { Name: "config" , Typeflag: archive_tar.TypeChar } },
		"after a good one": { { Name: "keys/" , Typeflag: archive_tar.TypeDir , Mode: 0o700 } , { Name: "keys/../../x" , Size: 1 , Typeflag: archive_tar.TypeReg } },
	}
	for name , entries := range cases {
		folder := t.TempDir()
		err := UnpackMap( bytes.NewReader( tar_of( entries... ) ) , folder )
		if err == nil || strings.HasPrefix( err.Error() , "this is not a map: " ) == false { t.Errorf( "%s: err %v" , name , err ) }
		// Nothing went outside the folder.
		if _ , stat_err := os.Stat( filepath.Join( folder , ".." , "x" ) ); stat_err == nil { t.Errorf( "%s: wrote outside" , name ) }
	}
	folder := t.TempDir()
	err := UnpackMap( bytes.NewReader( tar_of( archive_tar.Header{ Name: "other.txt" , Size: 1 , Typeflag: archive_tar.TypeReg } ) ) , folder )
	if err == nil || err.Error() != `this is not a map: it holds "other.txt"` { t.Errorf( "err %v" , err ) }
	if entries , _ := os.ReadDir( folder ); len( entries ) != 0 { t.Errorf( "%d entries" , len( entries ) ) }
	link := tar_of( archive_tar.Header{ Name: "keys" , Typeflag: archive_tar.TypeSymlink , Linkname: "/etc" } )
	if err = UnpackMap( bytes.NewReader( link ) , t.TempDir() ); err == nil || err.Error() != `this is not a map: "keys" is a link` { t.Errorf( "link: %v" , err ) }
}

func TestAnUnpackedMapHasPrivateFoldersAndNoOverwrites( t *testing.T ) {
	id := strings.Repeat( "cd" , 32 )
	var out bytes.Buffer
	writer := archive_tar.NewWriter( &out )
	for _ , header := range []archive_tar.Header{
		{ Name: "data/cd/" + id , Size: 3 , Typeflag: archive_tar.TypeReg , Mode: 0o644 } ,
	} {
		writer.WriteHeader( &header )
		writer.Write( []byte( "abc" ) )
	}
	writer.Close()
	raw := out.Bytes()
	folder := t.TempDir()
	if err := UnpackMap( bytes.NewReader( raw ) , folder ); err != nil { t.Fatal( err ) }
	info , err := os.Stat( filepath.Join( folder , "data" , "cd" ) )
	if err != nil || info.Mode().Perm() != 0o700 { t.Errorf( "%v %v" , info , err ) }
	// A file that is there is not written over.
	if err = UnpackMap( bytes.NewReader( raw ) , folder ); err == nil { t.Error( "overwritten" ) }
}

func TestAMapNoteIsWhatTheRustServerWrote( t *testing.T ) {
	at := time.Date( 2026 , 1 , 31 , 23 , 59 , 59 , 123456000 , time.UTC )
	kept := Kept{ Repo: "Beta" , Fingerprint: "abcdef0123456789" , MadeAt: at , Facts: Facts{ Files: 3 , Bytes: 4 , Snapshots: 2 } }
	note , err := mapNote( &kept )
	want := `{"repo":"Beta","fingerprint":"abcdef0123456789","made_at":"2026-01-31T23:59:59.123456Z","files":3,"bytes":4,"snapshots":2}`
	if err != nil || string( note ) != want { t.Fatalf( "%s %v" , note , err ) }
	var read Kept
	if err = read.UnmarshalJSON( note ); err != nil || read.MadeAt.Equal( at ) == false || read.Facts != kept.Facts || read.Repo != "Beta" { t.Errorf( "%+v %v" , read , err ) }
	for name , text := range map[string]string{
		"missing" : `{"repo":"a","fingerprint":"b","made_at":"2026-01-31T23:59:59Z","files":1,"bytes":2}` ,
		"negative" : `{"repo":"a","fingerprint":"b","made_at":"2026-01-31T23:59:59Z","files":-1,"bytes":2,"snapshots":1}` ,
		"float" : `{"repo":"a","fingerprint":"b","made_at":"2026-01-31T23:59:59Z","files":1.0,"bytes":2,"snapshots":1}` ,
		"null" : `{"repo":null,"fingerprint":"b","made_at":"2026-01-31T23:59:59Z","files":1,"bytes":2,"snapshots":1}` ,
		"time" : `{"repo":"a","fingerprint":"b","made_at":"yesterday","files":1,"bytes":2,"snapshots":1}` ,
		"twice" : `{"repo":"a","repo":"c","fingerprint":"b","made_at":"2026-01-31T23:59:59Z","files":1,"bytes":2,"snapshots":1}` ,
		"array" : `[]` ,
	} {
		var bad Kept
		if bad.UnmarshalJSON( []byte( text ) ) == nil { t.Errorf( "%s was read" , name ) }
	}
	// Other fields are ignored.
	var more Kept
	if err = more.UnmarshalJSON( []byte( `{"repo":"a","fingerprint":"b","made_at":"2026-01-31T23:59:59+00:00","files":1,"bytes":2,"snapshots":1,"extra":true}` ) ); err != nil { t.Errorf( "extra: %v" , err ) }
}

func TestMapsListNewestFirstAndSkipWhatIsNotAMap( t *testing.T ) {
	folder := t.TempDir()
	maps := NewMaps( folder )
	put := func( own string , stamp string , made string , folder_too bool ) {
		dir := filepath.Join( folder , own )
		os.MkdirAll( dir , 0o700 )
		note := fmt.Sprintf( `{"repo":"x","fingerprint":"f","made_at":%q,"files":1,"bytes":2,"snapshots":3}` , made )
		os.WriteFile( filepath.Join( dir , stamp + ".json" ) , []byte( note ) , 0o600 )
		if folder_too { os.MkdirAll( filepath.Join( dir , stamp ) , 0o700 ) }
	}
	put( "a-11111111" , "20260101-000000" , "2026-01-01T00:00:00Z" , true )
	put( "a-11111111" , "20260102-000000" , "2026-01-02T00:00:00Z" , true )
	put( "b-22222222" , "20260101-120000" , "2026-01-01T12:00:00Z" , true )
	put( "b-22222222" , "20260103-000000" , "2026-01-03T00:00:00Z" , false )
	os.MkdirAll( filepath.Join( folder , "c-33333333" , "20260105-000000" ) , 0o700 )
	os.WriteFile( filepath.Join( folder , "c-33333333" , "20260106-000000.json" ) , []byte( "{" ) , 0o600 )
	var ids []string
	for _ , one := range maps.List() { ids = append( ids , one.ID ) }
	want := "a-11111111/20260102-000000 b-22222222/20260101-120000 a-11111111/20260101-000000"
	if strings.Join( ids , " " ) != want { t.Errorf( "got %v" , ids ) }
	if newest := maps.Newest( "a" , "11111111abcdef" ); newest == nil || newest.ID != "a-11111111/20260102-000000" { t.Errorf( "newest %v" , newest ) }
	if maps.Newest( "a" , "99999999aaaa" ) != nil { t.Error( "another repo's map" ) }
}

func TestMapFlags( t *testing.T ) {
	flags , err := parseMapFlags( "map create" , []string{ "--repo" , "r" , "-out=o" , "--password-file" , "-" } , []string{ "repo" , "password-file" , "out" } )
	if err != nil || flags[ "repo" ] != "r" || flags[ "out" ] != "o" || flags[ "password-file" ] != "-" { t.Errorf( "%v %v" , flags , err ) }
	for _ , one := range []struct{ arguments []string ; want string }{
		{ []string{ "x" } , "map create takes no argument `x`: flags look like --name value" } ,
		{ []string{ "--zzz" , "1" } , "unknown option `--zzz` for map create (options: --repo, --password-file, --out)" } ,
		{ []string{ "--repo" } , "option `--repo` needs a value" } ,
		{ []string{ "---repo" , "1" } , "map create takes no argument `---repo`: flags look like --name value" } ,
	} {
		if _ , err = parseMapFlags( "map create" , one.arguments , []string{ "repo" , "password-file" , "out" } ); err == nil || err.Error() != one.want { t.Errorf( "%v: %v" , one.arguments , err ) }
	}
	if _ , err = flags.required( "missing" ); err == nil || err.Error() != "--missing is required" { t.Errorf( "err %v" , err ) }
	if err = RunMapCommand( nil ); err == nil || err.Error() != mapUsage { t.Errorf( "usage %v" , err ) }
	if err = RunMapCommand( []string{ "nope" } ); err == nil || strings.HasPrefix( err.Error() , "unknown command `nope`\n\nusage: server map <command>" ) == false { t.Errorf( "unknown %v" , err ) }
}

func TestMapCommandMakesAndChecksAMap( t *testing.T ) {
	samples := runnerSamples( t )
	folder := t.TempDir()
	source := filepath.Join( folder , "alpha" )
	mapClone( t , "alpha" , source )
	out := filepath.Join( folder , "out" , "alpha.tar" )
	if err := os.Mkdir( filepath.Dir( out ) , 0o700 ); err != nil { t.Fatal( err ) }
	password := filepath.Join( samples , "test.pass" )
	if err := RunMapCommand( []string{ "create" , "--repo" , source , "--password-file" , password , "--out" , out } ); err != nil { t.Fatal( err ) }
	if err := RunMapCommand( []string{ "create" , "--repo" , source , "--password-file" , password , "--out" , out } ); err == nil || err.Error() != out + " already exists" { t.Errorf( "again: %v" , err ) }
	// Only the tar is left.
	entries , _ := os.ReadDir( filepath.Dir( out ) )
	if len( entries ) != 1 { t.Errorf( "%d entries" , len( entries ) ) }
	if err := RunMapCommand( []string{ "check" , "--map" , out , "--password-file" , password } ); err != nil { t.Errorf( "check: %v" , err ) }
	if err := RunMapCommand( []string{ "check" , "--map" , out } ); err != nil { t.Errorf( "check without password: %v" , err ) }
	if err := RunMapCommand( []string{ "check" , "--map" , out , "--password-file" , filepath.Join( folder , "no-password" ) } ); err == nil { t.Error( "no password file" ) }
	if entries , _ = os.ReadDir( filepath.Dir( out ) ); len( entries ) != 1 { t.Errorf( "%d entries after check" , len( entries ) ) }
}

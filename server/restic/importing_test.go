package restic

// Imports from a WebDAV server that rclone itself plays, and from a drive.
// They need restic and rclone, and skip without them.

import (
	fmt "fmt"
	io "io"
	net "net"
	os "os"
	exec "os/exec"
	filepath "path/filepath"
	reflect "reflect"
	runtime "runtime"
	slices "slices"
	strings "strings"
	sync "sync"
	testing "testing"
	time "time"

	db "resticbrowser/server/db"
	models "resticbrowser/server/models"
	remotes "resticbrowser/server/remotes"
)

func importID( text string ) ( id *string ) {
	if text != "" { id = &text }
	return
}

func importSize( size uint64 ) ( pointer *uint64 ) { return &size }

func TestThoseOfOneNameGetNamesOfTheirOwn( t *testing.T ) {
	t.Parallel()
	item := func( name string , id string , size *uint64 , kind ImportKind ) ImportItem {
		return ImportItem{ Name: name , Kind: kind , Size: size , ID: importID( id ) }
	}
	all := []ImportItem{
		item( "a.docx" , "1" , nil , ImportFile ) , item( "a.docx" , "3" , importSize( 5 ) , ImportFile ) , item( "a.docx" , "2" , importSize( 5 ) , ImportFile ),
		item( "a (2).docx" , "4" , importSize( 5 ) , ImportFile ) , item( "v1.0" , "5" , nil , ImportFolder ) , item( "v1.0" , "6" , nil , ImportFolder ),
		item( "x" , "" , nil , ImportFile ) , item( "x" , "" , nil , ImportFile ) , item( "one" , "7" , nil , ImportFile ),
	}
	twins := importTellApart( all )
	got := []string{}
	for _ , one := range all { got = append( got , one.Name ) }
	expected := []string{ "a (4).docx" , "a (3).docx" , "a.docx" , "a (2).docx" , "v1.0" , "v1.0 (2)" , "x" , "x" , "one" }
	if !reflect.DeepEqual( got , expected ) { t.Errorf( "names %q" , got ) }
	wanted := []importTold{ { 2 , false } , { 1 , true } , { 0 , true } , { 4 , false } , { 5 , true } }
	if !reflect.DeepEqual( twins , wanted ) { t.Errorf( "twins %v" , twins ) }
	for _ , each := range [][3]string{ { ".profile" , ".profile (2)" } , { "Dr. Who" , "Dr. Who (2)" } , { "a.tar.gz" , "a.tar (2).gz" } } {
		if made := importNumbered( each[ 0 ] , 2 , false ); made != each[ 1 ] { t.Errorf( "%s is %s" , each[ 0 ] , made ) }
	}
}

// The patterns of an import are those of patterns.go, which patterns_test.go
// tests with the cases of the Rust test `patterns_are_those_of_restic`.

// importCutOff gives some bytes and then ends as if all were there, or fails.
type importCutOff struct {
	from  io.Reader
	error error
}

func ( one *importCutOff ) Read( into []byte ) ( count int , err error ) {
	count , err = one.from.Read( into )
	if err == io.EOF && one.error != nil { err = one.error }
	return
}

func ( one *importCutOff ) Close() ( err error ) { return }

func importTestStep( t *testing.T ) ( step *importStep ) {
	t.Helper()
	live := &ImportLive{}
	live.begin( "x" , func() {} )
	step = newImportStep( nil , live , nil , true , 1 << 40 , nil )
	return
}

func TestAFileThatEndsEarlyIsAnErrorAndNeverAShortEnd( t *testing.T ) {
	t.Parallel()
	step := importTestStep( t )
	read := func( size *uint64 , content string ) ( got string , err error ) {
		pass := &importPass{ step: step , left: uint64( len( content ) ) }
		reading := &importReading{ pass: pass , step: step , path: "f" , size: size , from: &importCutOff{ from: strings.NewReader( content ) } }
		raw , err := io.ReadAll( reading )
		reading.Close()
		got = string( raw )
		return
	}
	if got , err := read( importSize( 5 ) , "12345" ); err != nil || got != "12345" { t.Errorf( "whole: %q %v" , got , err ) }
	if _ , err := read( importSize( 9 ) , "12345" ); err == nil || err.Error() != "it changed while it was read" { t.Errorf( "short: %v" , err ) }
	if step.skipped_count.Load() != 1 || step.in_a_row.Load() != 1 { t.Errorf( "counted %d %d" , step.skipped_count.Load() , step.in_a_row.Load() ) }
	if got , err := read( nil , "12345" ); err != nil || got != "12345" { t.Errorf( "unknown size: %q %v" , got , err ) }
	// An error of the connection is an error, whatever was read.
	broken := &importReading{ pass: &importPass{ step: step , left: 5 } , step: step , path: "g" , size: nil , from: &importCutOff{ from: strings.NewReader( "123" ) , error: io.ErrUnexpectedEOF } , at: 0 }
	if _ , err := io.ReadAll( broken ); err == nil || err.Error() != io.ErrUnexpectedEOF.Error() { t.Errorf( "cut off: %v" , err ) }
}

func TestTheWalkGivesFoldersBeforeTheirFilesAndSettlesWhatWasNotOpened( t *testing.T ) {
	t.Parallel()
	folder := t.TempDir()
	for name , content := range map[ string ]string{ "b.txt": "bb" , "a/x.txt": "x" , "a/y.txt": "yy" , "junk/$RECYCLE.BIN/z": "z" } {
		full := filepath.Join( folder , filepath.FromSlash( name ) )
		if err := os.MkdirAll( filepath.Dir( full ) , 0o755 ); err != nil { t.Fatal( err ) }
		if err := os.WriteFile( full , []byte( content ) , 0o644 ); err != nil { t.Fatal( err ) }
	}
	step := importTestStep( t )
	step.from = &ImportFrom{ is_local: true , local: folder }
	step.leave = &Leave{ Excludes: &GlobSet{} , Junk: &GlobSet{} }
	source := newImportSource( step , "/p/q" )
	paths := []string{}
	for {
		entry , err := source.Next()
		if err != nil { t.Fatal( err ) }
		if entry == nil { break }
		paths = append( paths , entry.Path )
		// The first file is read, the others were in the parents.
		if entry.Open != nil && strings.HasSuffix( entry.Path , "x.txt" ) {
			reading , err := entry.Open()
			if err != nil { t.Fatal( err ) }
			got , _ := io.ReadAll( reading )
			reading.Close()
			if string( got ) != "x" { t.Errorf( "read %q" , got ) }
		}
	}
	expected := []string{ "/p/q" , "/p/q/a" , "/p/q/a/x.txt" , "/p/q/a/y.txt" , "/p/q/b.txt" , "/p/q/junk" , "/p/q/junk/$RECYCLE.BIN" }
	// The junk folder of the system is left out, its parent is not.
	expected = slices.DeleteFunc( expected , func( path string ) bool { return strings.Contains( path , "RECYCLE" ) } )
	if !reflect.DeepEqual( paths , expected ) { t.Errorf( "walked %q" , paths ) }
	if step.is_whole.Load() == false { t.Error( "the walk did not come to the end" ) }
	if step.live.DoneFiles.Load() != 3 || step.live.DoneBytes.Load() != 5 { t.Errorf( "done %d files, %d bytes" , step.live.DoneFiles.Load() , step.live.DoneBytes.Load() ) }
}

// ---------------------------------------------------------------------------
// With restic and rclone

type importPlace struct {
	*testPlace
	lib    *Library
	port   int
	server *exec.Cmd
}

func needsRclone( t *testing.T ) {
	t.Helper()
	needsRestic( t )
	if _ , err := exec.LookPath( "rclone" ); err != nil { t.Skip( "rclone is not installed" ) }
}

// newImportPlace is a drive with a new repo on it, and a remote named nas.
func newImportPlace( t *testing.T ) ( place *importPlace ) {
	t.Helper()
	needsRclone( t )
	base := newPlace( t )
	for _ , one := range []string{ "slots/1/RESTIC" , "slots/2" , "remote" } {
		must( t , os.MkdirAll( filepath.Join( base.folder , filepath.FromSlash( one ) ) , 0o755 ) )
	}
	base.config.Docker.RcloneDir = filepath.Join( base.folder , "rclone" )
	place = &importPlace{ testPlace: base , lib: base.library( t ) }
	_ , err := place.lib.Create( &FreshRepo{ Name: "Into" , Slot: 1 , Folder: "RESTIC" , Password: "test-only" } )
	must( t , err )
	listener , err := net.Listen( "tcp" , "127.0.0.1:0" )
	must( t , err )
	place.port = listener.Addr().( *net.TCPAddr ).Port
	listener.Close()
	text := fmt.Sprintf( "[nas]\ntype = webdav\nvendor = rclone\nurl = http://127.0.0.1:%d\n" , place.port )
	sections , problem := remotes.ReadConfig( text )
	if problem != "" { t.Fatal( problem ) }
	must( t , place.lib.Remotes.Save( sections , "" , true ) )
	place.plug( t )
	t.Cleanup( func() {
		place.unplug()
		place.lib.Remotes.Stop()
	})
	return
}

func ( place *importPlace ) plug( t *testing.T ) {
	t.Helper()
	command := exec.Command( "rclone" , "serve" , "webdav" , "--config" , "/dev/null" , "--dir-cache-time" , "0s" , "--addr" , fmt.Sprintf( "127.0.0.1:%d" , place.port ) , place.remote( "" ) )
	must( t , command.Start() )
	place.server = command
	until := time.Now().Add( 15 * time.Second )
	for {
		connection , err := net.Dial( "tcp" , fmt.Sprintf( "127.0.0.1:%d" , place.port ) )
		if err == nil {
			connection.Close()
			return
		}
		if time.Now().After( until ) { t.Fatal( "rclone does not answer" ) }
		time.Sleep( 20 * time.Millisecond )
	}
}

func ( place *importPlace ) unplug() {
	if place.server == nil { return }
	place.server.Process.Kill()
	place.server.Wait()
	place.server = nil
}

func ( place *importPlace ) remote( below string ) ( folder string ) {
	folder = filepath.Join( place.folder , "remote" , filepath.FromSlash( below ) )
	return
}

func ( place *importPlace ) repoFolder() ( folder string ) {
	folder = filepath.Join( place.folder , "slots" , "1" , "RESTIC" , "Into" )
	return
}

func ( place *importPlace ) add( t *testing.T , name string , folder string ) ( id string ) {
	t.Helper()
	wanted := &WantedImport{ Name: "Test" , Remote: name , Folder: folder , Repo: "Into" , Put: "/nas//all/" , Excludes: []string{ "*.tmp" } , Rename: true , Zone: "UTC" }
	added , err := place.lib.AddImport( wanted )
	must( t , err )
	id = added.ID
	return
}

func ( place *importPlace ) run( t *testing.T ) ( done string ) {
	t.Helper()
	done , err := place.lib.RunImports( func() {} )
	must( t , err )
	return
}

func ( place *importPlace ) one( t *testing.T , id string ) ( one *models.Import ) {
	t.Helper()
	must( t , place.store.Read( func( tx *db.Tx ) ( err error ) {
		one , err = models.GetImport( tx , id )
		return
	}))
	return
}

func ( place *importPlace ) again( t *testing.T , id string ) ( one *models.Import ) {
	t.Helper()
	_ , err := place.lib.StartImport( id )
	must( t , err )
	place.run( t )
	one = place.one( t , id )
	return
}

func ( place *importPlace ) change( t *testing.T , id string , change func( one *models.Import ) ) {
	t.Helper()
	must( t , place.store.Write( func( tx *db.Tx ) ( err error ) {
		_ , err = models.ChangeImport( tx , id , func( one *models.Import ) error {
			change( one )
			return nil
		})
		return
	}))
}

func ( place *importPlace ) restic( t *testing.T , arguments ...string ) {
	t.Helper()
	command := exec.Command( "restic" , append( []string{ "-q" , "--no-cache" , "--password-command" , "echo test-only" , "-r" , place.repoFolder() } , arguments... )... )
	out , err := command.CombinedOutput()
	if err != nil { t.Fatalf( "restic %v: %v: %s" , arguments , err , out ) }
}

// restored is what a snapshot has in a folder: each file with its date and content.
func ( place *importPlace ) restored( t *testing.T , id string , below string ) ( found map[ string ]importContent ) {
	t.Helper()
	out := t.TempDir()
	place.restic( t , "restore" , id , "--target" , out )
	found = importContents( t , filepath.Join( out , filepath.FromSlash( below ) ) )
	return
}

type importContent struct {
	date  int64
	bytes string
}

func importContents( t *testing.T , folder string ) ( all map[ string ]importContent ) {
	t.Helper()
	all = map[ string ]importContent{}
	left := []string{ folder }
	for len( left ) > 0 {
		at := left[ len( left ) - 1 ]
		left = left[ :len( left ) - 1 ]
		entries , err := os.ReadDir( at )
		must( t , err )
		for _ , entry := range entries {
			path := filepath.Join( at , entry.Name() )
			facts , err := os.Stat( path )
			must( t , err )
			if facts.IsDir() {
				left = append( left , path )
				continue
			}
			raw , err := os.ReadFile( path )
			must( t , err )
			relative , _ := filepath.Rel( folder , path )
			all[ filepath.ToSlash( relative ) ] = importContent{ date: facts.ModTime().Unix() , bytes: string( raw ) }
		}
	}
	return
}

func importNoise( size int , seed uint64 ) ( raw []byte ) {
	state := seed + 1
	raw = make( []byte , size )
	for at := range raw {
		state = state * 6_364_136_223_846_793_005 + 1_442_695_040_888_963_407
		raw[ at ] = byte( state >> 40 )
	}
	return
}

func importFill( t *testing.T , folder string ) {
	t.Helper()
	for _ , file := range []struct{ name string ; content []byte }{
		{ "a.txt" , importNoise( 10 , 1 ) } , { "a/b/deep.bin" , importNoise( 3_000_000 , 2 ) } , { "a-b.txt" , importNoise( 20 , 3 ) },
		{ "ü [x] 100% #1?.txt" , importNoise( 30 , 4 ) } , { "Ordner mit Leerzeichen/leer" , nil } , { "z/big.bin" , importNoise( 5_000_000 , 5 ) },
	} {
		path := filepath.Join( folder , filepath.FromSlash( file.name ) )
		must( t , os.MkdirAll( filepath.Dir( path ) , 0o755 ) )
		must( t , os.WriteFile( path , file.content , 0o644 ) )
	}
}

func importCount( t *testing.T , folder string ) ( count int ) {
	t.Helper()
	entries , err := os.ReadDir( folder )
	must( t , err )
	count = len( entries )
	return
}

func TestARemoteIsImportedAndOnlyWhatChangedIsReadAgain( t *testing.T ) {
	t.Parallel()
	place := newImportPlace( t )
	importFill( t , place.remote( "" ) )
	there := importContents( t , place.remote( "" ) )
	must( t , os.WriteFile( place.remote( "a/left.tmp" ) , []byte( "no" ) , 0o644 ) )
	id := place.add( t , "nas" , "" )
	place.run( t )
	first := place.one( t , id )
	if first.State != models.StateDone || first.Problem != "" || first.SkippedCount != 0 { t.Errorf( "first: %v %q %d" , first.State , first.Problem , first.SkippedCount ) }
	if first.Files != 6 || first.Bytes != 8_000_060 { t.Errorf( "first read %d files, %d bytes" , first.Files , first.Bytes ) }
	if !reflect.DeepEqual( place.restored( t , first.Snapshot , "nas/all" ) , there ) { t.Error( "the first snapshot is not what is there" ) }

	second := place.again( t , id )
	if second.State != models.StateDone || second.Files != 0 || second.Bytes != 0 || second.Unchanged == false { t.Errorf( "second: %+v" , second ) }
	if second.Snapshot != first.Snapshot { t.Error( "the snapshot changed" ) }

	must( t , os.WriteFile( place.remote( "a/b/new.txt" ) , []byte( "new" ) , 0o644 ) )
	must( t , os.Remove( place.remote( "z/big.bin" ) ) )
	must( t , os.Remove( place.remote( "a/left.tmp" ) ) )
	third := place.again( t , id )
	if third.State != models.StateDone || third.Files != 1 || third.Bytes != 3 || third.Unchanged { t.Errorf( "third: %v %d %d %v" , third.State , third.Files , third.Bytes , third.Unchanged ) }
	if !reflect.DeepEqual( place.restored( t , third.Snapshot , "nas/all" ) , importContents( t , place.remote( "" ) ) ) { t.Error( "the third snapshot is not what is there" ) }
	place.restic( t , "check" , "--read-data" )
	if count := importCount( t , filepath.Join( place.repoFolder() , "snapshots" ) ); count != 2 { t.Errorf( "%d snapshots" , count ) }

	// The repo and the remote stay as long as the import does.
	wantStatus( t , 409 , place.lib.Remove( "Into" ) )
	must( t , place.lib.RemoveImport( id ) )
	must( t , place.lib.Remove( "Into" ) )
}

func TestTheUsualJunkStaysOutUntilItIsWanted( t *testing.T ) {
	t.Parallel()
	place := newImportPlace( t )
	app := "Root/Android/data/com.groupme.android"
	kept := []string{ app + "/files/a.txt" , "Root/DCIM/b.jpg" }
	junk := []string{ app + "/cache/groupme_image_cache/-1844" , "Root/web/node_modules/x.js" }
	for _ , name := range append( slices.Clone( kept ) , junk... ) {
		must( t , os.MkdirAll( filepath.Dir( place.remote( name ) ) , 0o755 ) )
		must( t , os.WriteFile( place.remote( name ) , []byte( name ) , 0o644 ) )
	}
	add := func( folder string ) ( id string ) {
		wanted := &WantedImport{ Name: "Test" , Remote: "nas" , Folder: folder , Repo: "Into" , Put: "/p" , Skip: Usual() , Rename: true , Zone: "UTC" }
		added , err := place.lib.AddImport( wanted )
		must( t , err )
		id = added.ID
		return
	}
	id := add( "" )
	// What Android/data means is still known below it.
	below := add( "Root/Android/data" )
	place.run( t )
	names := func( id string ) ( all []string ) {
		for path := range place.restored( t , place.one( t , id ).Snapshot , "p" ) { all = append( all , path ) }
		slices.Sort( all )
		return
	}
	expected := slices.Clone( kept )
	slices.Sort( expected )
	if got := names( id ); !reflect.DeepEqual( got , expected ) { t.Errorf( "kept %q" , got ) }
	if got := names( below ); !reflect.DeepEqual( got , []string{ "com.groupme.android/files/a.txt" } ) { t.Errorf( "below %q" , got ) }

	place.change( t , id , func( one *models.Import ) { one.Skip = nil } )
	place.again( t , id )
	if got := names( id ); len( got ) != 4 { t.Errorf( "without the filter %q" , got ) }
}

func TestFilesWithoutASizeAreReadAgainOnlyWhenTheirDateChanged( t *testing.T ) {
	t.Parallel()
	place := newImportPlace( t )
	place.lib.Remotes.HidesSizes.Store( true )
	importFill( t , place.remote( "" ) )
	id := place.add( t , "nas" , "" )
	place.run( t )
	first := place.one( t , id )
	if first.State != models.StateDone || first.Files != 6 || first.SkippedCount != 0 { t.Errorf( "first: %v %d %d %s" , first.State , first.Files , first.SkippedCount , first.Problem ) }
	if !reflect.DeepEqual( place.restored( t , first.Snapshot , "nas/all" ) , importContents( t , place.remote( "" ) ) ) { t.Error( "the first snapshot is not what is there" ) }
	second := place.again( t , id )
	if second.Files != 0 || second.Unchanged == false { t.Errorf( "second: %d %v" , second.Files , second.Unchanged ) }
	later := time.Now().Add( 5 * time.Second )
	must( t , os.Chtimes( place.remote( "a.txt" ) , later , later ) )
	if files := place.again( t , id ).Files; files != 1 { t.Errorf( "after the date changed: %d files" , files ) }
}

func TestFilesOfOneNameAreLeftOutOrRenamed( t *testing.T ) {
	t.Parallel()
	place := newImportPlace( t )
	place.lib.Remotes.HasDoubles.Store( true )
	for _ , name := range []string{ "a~1.txt" , "a~2.txt" , "b.txt" , "F~1/x~1.bin" , "F~1/x~2.bin" , "F~2/in/y.txt" , "F~2/x.bin" } {
		must( t , os.MkdirAll( filepath.Dir( place.remote( name ) ) , 0o755 ) )
		must( t , os.WriteFile( place.remote( name ) , []byte( "this is " + name ) , 0o644 ) )
	}
	id := place.add( t , "nas" , "" )
	rename := func( to bool ) { place.change( t , id , func( one *models.Import ) { one.Rename = to } ) }
	rename( false )
	// A step for every file: what was left out is still known at the end.
	_ , err := place.lib.runImportsBy( 1 , func() {} )
	must( t , err )
	first := place.one( t , id )
	if first.State != models.StateDone || first.Renamed != 0 { t.Errorf( "first: %v %d %s" , first.State , first.Renamed , first.Problem ) }
	left := [][2]string{}
	for _ , one := range first.Skipped { left = append( left , [2]string{ one.Path , one.Problem } ) }
	expected := [][2]string{}
	for _ , path := range []string{ "F" , "F/x.bin" , "a.txt" } { expected = append( expected , [2]string{ path , ImportSameName } ) }
	if !reflect.DeepEqual( left , expected ) { t.Errorf( "left out %v" , left ) }
	if got := place.restored( t , first.Snapshot , "nas/all" )[ "a.txt" ].bytes; got != "this is a~1.txt" { t.Errorf( "a.txt is %q" , got ) }

	rename( true )
	second := place.again( t , id )
	if second.State != models.StateDone || second.SkippedCount != 0 || second.Renamed != 3 { t.Errorf( "second: %v %d %d %s" , second.State , second.SkippedCount , second.Renamed , second.Problem ) }
	texts := map[ string ]string{}
	for path , content := range place.restored( t , second.Snapshot , "nas/all" ) { texts[ path ] = content.bytes }
	wanted := map[ string ]string{}
	for _ , pair := range [][2]string{
		{ "F (2)/in/y.txt" , "F~2/in/y.txt" } , { "F (2)/x.bin" , "F~2/x.bin" } , { "F/x (2).bin" , "F~1/x~2.bin" } , { "F/x.bin" , "F~1/x~1.bin" },
		{ "a (2).txt" , "a~2.txt" } , { "a.txt" , "a~1.txt" } , { "b.txt" , "b.txt" },
	} { wanted[ pair[ 0 ] ] = "this is " + pair[ 1 ] }
	if !reflect.DeepEqual( texts , wanted ) { t.Errorf( "restored %v" , texts ) }
	// They have the same names again, so nothing is read.
	third := place.again( t , id )
	if third.Files != 0 || third.Unchanged == false || third.Renamed != 3 { t.Errorf( "third: %d %v %d" , third.Files , third.Unchanged , third.Renamed ) }
	if _ , err := os.Stat( place.lib.importFolder( id ) ); err == nil { t.Error( "the import's folder is still there" ) }
}

func TestItSaysHowFarItIs( t *testing.T ) {
	t.Parallel()
	place := newImportPlace( t )
	for number := 0 ; number < 40 ; number++ {
		must( t , os.WriteFile( place.remote( fmt.Sprintf( "%03d.bin" , number ) ) , importNoise( 300_000 , uint64( number ) ) , 0o644 ) )
	}
	id := place.add( t , "nas" , "" )
	type seen struct {
		files uint64
		bytes uint64
		total *Counted
	}
	var mutex sync.Mutex
	all := []seen{}
	changed := func() {
		// Told while the import takes or gives up its place, which is locked then.
		if place.lib.Imports.mutex.TryLock() == false { return }
		defer place.lib.Imports.mutex.Unlock()
		if live := place.lib.Imports.now; live != nil && live.ID == id {
			mutex.Lock()
			all = append( all , seen{ live.DoneFiles.Load() , live.DoneBytes.Load() , live.Total() } )
			mutex.Unlock()
		}
	}
	// Many steps, each of which goes through everything again.
	_ , err := place.lib.runImportsBy( 2_000_000 , changed )
	must( t , err )
	mutex.Lock()
	defer mutex.Unlock()
	for at := 1 ; at < len( all ) ; at++ {
		before , now := all[ at - 1 ] , all[ at ]
		if now.files < before.files || ( now.files == before.files && now.bytes < before.bytes ) { t.Fatalf( "it went back: %v" , all ) }
	}
	has_total := false
	for _ , one := range all {
		if one.total != nil && *one.total == ( Counted{ Files: 40 , Bytes: 12_000_000 } ) { has_total = true }
		if one.files > 40 || one.bytes > 12_000_000 { t.Fatalf( "too far: %v" , one ) }
	}
	if has_total == false { t.Errorf( "the total was never told: %v" , all ) }
}

func TestOneThatWasCutOffGoesOn( t *testing.T ) {
	t.Parallel()
	place := newImportPlace( t )
	// Files are looked for well ahead of the one that is read, so it takes many.
	for number := 0 ; number < 200 ; number++ {
		must( t , os.WriteFile( place.remote( fmt.Sprintf( "%03d.bin" , number ) ) , importNoise( 300_000 , uint64( number ) ) , 0o644 ) )
	}
	id := place.add( t , "nas" , "" )
	// Stopped by the owner once some steps are done.
	var group sync.WaitGroup
	group.Add( 1 )
	go func() {
		defer group.Done()
		if _ , err := place.lib.runImportsBy( 2_000_000 , func() {} ); err != nil { t.Error( err ) }
	}()
	until := time.Now().Add( 2 * time.Minute )
	for place.one( t , id ).Files < 4 {
		if time.Now().After( until ) { t.Fatal( "no step was done" ) }
		time.Sleep( time.Millisecond )
	}
	must( t , place.lib.StopImport( id ) )
	group.Wait()
	part := place.one( t , id )
	if part.State != models.StateStopped { t.Errorf( "state %v" , part.State ) }
	if part.Held == "" || part.Files >= 200 { t.Errorf( "held %q after %d files" , part.Held , part.Files ) }
	if count := importCount( t , filepath.Join( place.repoFolder() , "snapshots" ) ); count != 0 { t.Errorf( "%d snapshots" , count ) }

	// The remote is away: it waits, and goes on later.
	place.unplug()
	away := place.again( t , id )
	if away.State != models.StateWaiting || away.RetryAt == nil { t.Errorf( "away: %v %v %s" , away.State , away.RetryAt , away.Problem ) }
	if done := place.run( t ); done != "nothing to import" { t.Errorf( "done %q" , done ) }
	place.plug( t )
	done := place.again( t , id )
	if done.State != models.StateDone || done.SkippedCount != 0 { t.Errorf( "done: %v %d %s" , done.State , done.SkippedCount , done.Problem ) }
	// Only the step it was in is read again.
	if done.Files < 200 || done.Files >= 300 { t.Errorf( "%d files" , done.Files ) }
	if !reflect.DeepEqual( place.restored( t , done.Snapshot , "nas/all" ) , importContents( t , place.remote( "" ) ) ) { t.Error( "the snapshot is not what is there" ) }
	place.restic( t , "check" , "--read-data" )
}

func TestADriveIsImportedAndWhatDoesNotReadIsNamed( t *testing.T ) {
	t.Parallel()
	if runtime.GOOS == "windows" { t.Skip( "links and modes are those of Unix" ) }
	place := newImportPlace( t )
	photos := filepath.Join( place.folder , "slots" , "2" , "Photos" )
	importFill( t , photos )
	must( t , os.Symlink( "/etc" , filepath.Join( photos , "link" ) ) )
	must( t , os.WriteFile( filepath.Join( photos , "locked.txt" ) , []byte( "locked" ) , 0o644 ) )
	must( t , os.Chmod( filepath.Join( photos , "locked.txt" ) , 0 ) )
	if file , err := os.Open( filepath.Join( photos , "locked.txt" ) ); err == nil {
		file.Close()
		t.Skip( "files can be read whatever their mode" )
	}
	must( t , os.Symlink( place.folder , filepath.Join( place.folder , "slots" , "2" , "out" ) ) )
	place.lib.Drives()

	id := place.add( t , "" , "2/Photos" )
	place.run( t )
	one := place.one( t , id )
	if one.State != models.StateDone || one.SkippedCount != 1 || one.Files != 6 { t.Errorf( "one: %v %d %d %s" , one.State , one.SkippedCount , one.Files , one.Problem ) }
	if len( one.Skipped ) == 0 || one.Skipped[ 0 ].Path != "locked.txt" { t.Errorf( "skipped %v" , one.Skipped ) }
	out := t.TempDir()
	place.restic( t , "restore" , one.Snapshot , "--target" , out )
	if to , err := os.Readlink( filepath.Join( out , "nas" , "all" , "link" ) ); err != nil || to != "/etc" { t.Errorf( "link %q %v" , to , err ) }

	refused := func( folder string , put string ) {
		t.Helper()
		_ , err := place.lib.AddImport( &WantedImport{ Name: "No" , Repo: "Into" , Folder: folder , Put: put , Rename: true , Zone: "UTC" } )
		wantStatus( t , 400 , err )
	}
	// The repo is in it, it is not on a drive, and it leads off the drive.
	for _ , folder := range []string{ "1/RESTIC" , "1" , "1/RESTIC/Into/data" , "" , "../remote" , "2/../../remote" , "2/out/remote" , "2/none" } { refused( folder , "/x" ) }
	refused( "2/Photos" , "/a/../b" )
}

func TestRemotesComeFromTheServerAndTheApp( t *testing.T ) {
	t.Parallel()
	place := newImportPlace( t )
	must( t , os.MkdirAll( place.remote( "below/here" ) , 0o755 ) )
	all := place.lib.Remotes
	type shown struct {
		name     string
		is_added bool
		is_fine  bool
	}
	names := func() ( found []shown ) {
		listed , _ , err := all.All()
		must( t , err )
		for _ , one := range listed { found = append( found , shown{ one.Name , one.IsAdded , one.Problem == "" } ) }
		return
	}
	if got := names(); !reflect.DeepEqual( got , []shown{ { "nas" , true , true } } ) { t.Errorf( "names %v" , got ) }
	listed , err := all.List( "nas" , "below" )
	must( t , err )
	if listed[ 0 ].Name != "here" { t.Errorf( "listed %v" , listed ) }

	// The server's file changes while rclone runs.
	folder := filepath.Join( place.folder , "rclone" )
	must( t , os.MkdirAll( folder , 0o755 ) )
	text := fmt.Sprintf( "[theirs]\ntype = webdav\nurl = http://127.0.0.1:%d/below\n\n[bad]\ntype = sftp\nhost = x\nssh = touch /tmp/x\n\n[here]\ntype = local\n\n[nas]\ntype = local\n" , place.port )
	must( t , os.WriteFile( filepath.Join( folder , "rclone.conf" ) , []byte( text ) , 0o644 ) )
	all.LookAgain()
	expected := []shown{ { "theirs" , false , true } , { "bad" , false , false } , { "here" , false , false } , { "nas" , true , true } }
	if got := names(); !reflect.DeepEqual( got , expected ) { t.Errorf( "names %v" , got ) }
	listed , err = all.List( "theirs" , "" )
	must( t , err )
	if listed[ 0 ].Name != "here" { t.Errorf( "theirs %v" , listed ) }
	_ , err = all.List( "bad" , "" )
	wantStatus( t , 409 , err )
	_ , err = all.List( "none" , "" )
	wantStatus( t , 404 , err )

	save := func( text string , is_new bool ) ( err error ) {
		sections , problem := remotes.ReadConfig( text )
		if problem != "" { t.Fatal( problem ) }
		err = all.Save( sections , "" , is_new )
		return
	}
	wantStatus( t , 409 , save( "[Theirs]\ntype = smb\nhost = x" , true ) )
	wantStatus( t , 409 , save( "[x]\ntype = local" , true ) )
	wantStatus( t , 409 , save( "[x]\ntype = webdav\nurl = http://x\nbearer_token_command = id" , true ) )
	wantStatus( t , 409 , save( "[x]\ntype = alias\nremote = /etc" , true ) )
	must( t , save( "[x]\ntype = alias\nremote = theirs:here" , true ) )
	listed , err = all.List( "x" , "" )
	must( t , err )
	if len( listed ) != 0 { t.Errorf( "x has %v" , listed ) }

	// A password is not kept as it was typed, and a guest has none.
	hidden , err := all.Obscure( "test-only" )
	must( t , err )
	if hidden == "" || hidden == "test-only" { t.Errorf( "obscured %q" , hidden ) }
	// One that dies is started again.
	all.Stop()
	listed , err = all.List( "nas" , "below" )
	must( t , err )
	if len( listed ) != 1 { t.Errorf( "after a stop %v" , listed ) }
}

func TestAnImportFollowsItsFolderToAnotherPlace( t *testing.T ) {
	t.Parallel()
	place := newImportPlace( t )
	importFill( t , place.remote( "" ) )
	there := importContents( t , place.remote( "" ) )
	id := place.add( t , "nas" , "" )
	place.run( t )
	first := place.one( t , id )
	_ , err := place.lib.MoveFolder( "Into" , "/nas/all" , "/School/gdrive" )
	must( t , err )
	run := func() ( state models.JobState ) {
		_ , err := place.lib.RunFolderMoves( func() {} )
		must( t , err )
		must( t , place.store.Read( func( tx *db.Tx ) error {
			all , err := models.ListFolderMoves( tx )
			if err == nil { state = all[ 0 ].State }
			return err
		}))
		return
	}
	// An import that is to run goes first.
	_ , err = place.lib.StartImport( id )
	must( t , err )
	if state := run(); state != models.StateWaiting { t.Errorf( "the move is %v" , state ) }
	if put := place.one( t , id ).Put; put != "/nas/all" { t.Errorf( "put %q" , put ) }
	place.run( t )
	if state := run(); state != models.StateDone { t.Errorf( "the move is %v" , state ) }
	moved := place.one( t , id )
	if moved.Put != "/School/gdrive" { t.Errorf( "put %q" , moved.Put ) }
	if moved.Snapshot == first.Snapshot { t.Error( "the snapshot did not change" ) }
	if !reflect.DeepEqual( place.restored( t , moved.Snapshot , "School/gdrive" ) , there ) { t.Error( "the moved snapshot is not what was there" ) }

	// It goes on there, and reads only what is new.
	again := place.again( t , id )
	if again.State != models.StateDone || again.Files != 0 || again.Bytes != 0 { t.Errorf( "again: %v %d %d" , again.State , again.Files , again.Bytes ) }
	// The folders above it are its own from then on.
	if place.again( t , id ).Unchanged == false { t.Error( "it changed" ) }
	must( t , os.WriteFile( place.remote( "a/b/new.txt" ) , []byte( "new" ) , 0o644 ) )
	next := place.again( t , id )
	if next.State != models.StateDone || next.Files != 1 || next.Bytes != 3 { t.Errorf( "next: %v %d %d %s" , next.State , next.Files , next.Bytes , next.Problem ) }
	if !reflect.DeepEqual( place.restored( t , next.Snapshot , "School/gdrive" ) , importContents( t , place.remote( "" ) ) ) { t.Error( "the last snapshot is not what is there" ) }
	place.restic( t , "check" , "--read-data" )
}


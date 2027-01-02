package archive

import (
	bytes "bytes"
	context "context"
	errors "errors"
	io "io"
	rand "math/rand"
	os "os"
	exec "os/exec"
	filepath "path/filepath"
	strings "strings"
	atomic "sync/atomic"
	testing "testing"
	time "time"

	backend "resticbrowser/third_party/restic/backend"
	local "resticbrowser/third_party/restic/backend/local"
	repository "resticbrowser/third_party/restic/repository"
	restic "resticbrowser/third_party/restic/restic"
)

var when = time.Date( 2024 , 5 , 6 , 7 , 8 , 9 , 123456789 , time.UTC )

// full refuses packs once it is told to.
type full struct {
	backend.Backend
	is_full atomic.Bool
}

var errFull = errors.New( "the drive is full" )

func ( one *full ) Save( ctx context.Context , handle backend.Handle , from backend.RewindReader ) error {
	if one.is_full.Load() && handle.Type == restic.PackFile { return errFull }
	return one.Backend.Save( ctx , handle , from )
}

func newRepo( t *testing.T ) ( folder string , be *full ) {
	t.Helper()
	folder = filepath.Join( t.TempDir() , "repo" )
	made , err := local.Create( t.Context() , local.Config{ Path: folder , Connections: 2 } )
	if err != nil { t.Fatal( err ) }
	be = &full{ Backend: made }
	repo , err := repository.New( be , repository.Options{} )
	if err != nil { t.Fatal( err ) }
	if err = repo.Init( t.Context() , 2 , "secret" , nil ); err != nil { t.Fatal( err ) }
	return
}

func open( t *testing.T , be backend.Backend ) ( repo *repository.Repository ) {
	t.Helper()
	repo , err := repository.New( be , repository.Options{} )
	if err != nil { t.Fatal( err ) }
	if err = repo.SearchKey( t.Context() , "secret" , 1 , "" ); err != nil { t.Fatal( err ) }
	if err = repo.LoadIndex( t.Context() , nil ); err != nil { t.Fatal( err ) }
	return
}

// given is a source of a list.
type given struct {
	all   []any
	opens atomic.Int64
}

func ( one *given ) Next() ( entry *Entry , err error ) {
	if len( one.all ) == 0 { return }
	next := one.all[ 0 ]
	one.all = one.all[ 1: ]
	switch next := next.( type ) {
	case error: err = next
	case *Entry:
		own := *next
		if open := own.Open; open != nil {
			own.Open = func() ( io.ReadCloser , error ) {
				one.opens.Add( 1 )
				return open()
			}
		}
		entry = &own
	}
	return
}

func node( path string , kind restic.NodeType , size int ) ( made *restic.Node ) {
	made = &restic.Node{ Name: filepath.Base( path ) , Type: kind , Mode: 0o644 , ModTime: when , Size: uint64( size ) }
	if kind == restic.NodeTypeDir { made.Mode = os.ModeDir | 0o700 }
	return
}

func file( path string , content []byte ) ( entry *Entry ) {
	entry = &Entry{ Path: path , Node: node( path , restic.NodeTypeFile , len( content ) ) , Open: func() ( io.ReadCloser , error ) {
		return io.NopCloser( bytes.NewReader( content ) ) , nil
	}}
	return
}

func folder( path string ) ( entry *Entry ) {
	entry = &Entry{ Path: path , Node: node( path , restic.NodeTypeDir , 0 ) }
	return
}

// read is every path of a tree with its content.
func read( t *testing.T , repo *repository.Repository , tree restic.ID , above string , into map[string]string ) {
	t.Helper()
	listing , err := restic.LoadTree( t.Context() , repo , tree )
	if err != nil { t.Fatal( err ) }
	for _ , node := range listing.Nodes {
		path := above + "/" + node.Name
		if node.Type == restic.NodeTypeDir {
			into[ path ] = "folder"
			read( t , repo , *node.Subtree , path , into )
			continue
		}
		var content bytes.Buffer
		for _ , id := range node.Content {
			piece , err := repo.LoadBlob( t.Context() , restic.DataBlob , id , nil )
			if err != nil { t.Fatal( err ) }
			content.Write( piece )
		}
		if uint64( content.Len() ) != node.Size { t.Errorf( "%s: size %d, content %d" , path , node.Size , content.Len() ) }
		into[ path ] = content.String()
	}
}

func check( t *testing.T , folder string ) {
	t.Helper()
	binary , err := exec.LookPath( "restic" )
	if err != nil { return }
	command := exec.Command( binary , "-r" , folder , "check" , "--read-data" , "--no-cache" )
	command.Env = append( os.Environ() , "RESTIC_PASSWORD=secret" )
	if out , err := command.CombinedOutput(); err != nil { t.Errorf( "restic check: %s" , out ) }
}

func random( seed int64 , size int ) ( content []byte ) {
	content = make( []byte , size )
	rand.New( rand.NewSource( seed ) ).Read( content )
	return
}

func TestFilesComeBack( t *testing.T ) {
	t.Parallel()
	place , be := newRepo( t )
	big , odd := random( 1 , 30 << 20 ) , "/a/b/bad\xff\xfename"
	want := map[string]string{ "/a": "folder" , "/a/b": "folder" , "/a/b/big": string( big ) , odd: "odd" , "/a/empty": "" , "/c": "folder" , "/z<&>\"": "top" }
	all := []any{ file( "/a/b/big" , big ) , file( odd , []byte( "odd" ) ) , file( "/a/empty" , nil ) , folder( "/c" ) , file( "/z<&>\"" , []byte( "top" ) ) }
	for at := range 300 {
		name := "/c/" + strings.Repeat( "f" , at + 1 )
		content := random( int64( at ) + 10 , at * 100 )
		want[ name ] = string( content )
		all = append( all[ :len( all ) - 1 ] , file( name , content ) , all[ len( all ) - 1 ] )
	}
	words := "said"
	made , err := Make( t.Context() , open( t , be ) , &given{ all: all } , Snapshot{ Time: when , Hostname: "host" , Description: &words } , Options{ Paths: []string{ "/a" } } )
	if err != nil { t.Fatal( err ) }
	if made.Errors != 0 { t.Errorf( "%d errors" , made.Errors ) }
	repo := open( t , be )
	got := map[string]string{}
	read( t , repo , made.Snapshot.Tree , "" , got )
	if len( got ) != len( want ) { t.Errorf( "%d paths, not %d" , len( got ) , len( want ) ) }
	for path , content := range want {
		if got[ path ] != content { t.Errorf( "%q is not the same" , path ) }
	}
	saved , err := Load( t.Context() , repo , made.Snapshot.ID )
	if err != nil { t.Fatal( err ) }
	if *saved.Description != "said" || saved.Hostname != "host" || saved.Summary.TotalFilesProcessed != 304 || saved.Paths[ 0 ] != "/a" { t.Errorf( "saved as %+v" , saved ) }
	check( t , place )
}

func TestUnchangedFilesAreNotRead( t *testing.T ) {
	t.Parallel()
	place , be := newRepo( t )
	entries := func( changed string ) []any {
		return []any{ folder( "/a" ) , file( "/a/one" , []byte( "one" ) ) , file( "/a/two" , []byte( changed ) ) , file( "/b" , []byte( "b" ) ) }
	}
	first , err := Make( t.Context() , open( t , be ) , &given{ all: entries( "two" ) } , Snapshot{ Time: when } , Options{} )
	if err != nil { t.Fatal( err ) }
	source := &given{ all: entries( "changed" ) }
	second , err := Make( t.Context() , open( t , be ) , source , Snapshot{ Time: when } , Options{ Parents: []string{ strings.Repeat( "0" , 64 ) , first.Snapshot.ID.String() } } )
	if err != nil { t.Fatal( err ) }
	if source.opens.Load() != 1 { t.Errorf( "%d files were read" , source.opens.Load() ) }
	if second.AddedFiles != 7 { t.Errorf( "added %d bytes" , second.AddedFiles ) }
	if *second.Snapshot.Parent != first.Snapshot.ID { t.Error( "another parent" ) }
	summary := second.Snapshot.Summary
	if summary.FilesUnmodified != 2 || summary.FilesChanged != 1 || summary.DirsUnmodified != 0 || summary.DirsChanged != 2 { t.Errorf( "counted %+v" , summary ) }
	got := map[string]string{}
	read( t , open( t , be ) , second.Snapshot.Tree , "" , got )
	if got[ "/a/one" ] != "one" || got[ "/a/two" ] != "changed" { t.Errorf( "got %v" , got ) }
	check( t , place )
}

// A connection that breaks gives io.ErrUnexpectedEOF, which the chunker takes
// for the end of the file.
func TestAFileThatIsCutOffIsLeftOut( t *testing.T ) {
	t.Parallel()
	_ , be := newRepo( t )
	for _ , reason := range []error{ io.ErrUnexpectedEOF , errors.New( "broken" ) } {
		for _ , size := range []int{ 0 , 100 , 9 << 20 } {
			cut := &Entry{ Path: "/cut" , Node: node( "/cut" , restic.NodeTypeFile , 20 << 20 ) , Open: func() ( io.ReadCloser , error ) {
				return io.NopCloser( io.MultiReader( bytes.NewReader( random( 3 , size ) ) , failing{ reason } ) ) , nil
			}}
			made , err := Make( t.Context() , open( t , be ) , &given{ all: []any{ cut , errors.New( "a folder" ) , file( "/whole" , []byte( "x" ) ) } } , Snapshot{ Time: when } , Options{} )
			if err != nil { t.Fatal( err ) }
			if made.Errors != 2 { t.Errorf( "%d errors" , made.Errors ) }
			got := map[string]string{}
			read( t , open( t , be ) , made.Snapshot.Tree , "" , got )
			if len( got ) != 1 || got[ "/whole" ] != "x" { t.Errorf( "%v after %d: %d paths" , reason , size , len( got ) ) }
		}
	}
}

type failing struct {
	reason error
}

func ( one failing ) Read( []byte ) ( int , error ) { return 0 , one.reason }

func TestAFullDriveEndsIt( t *testing.T ) {
	t.Parallel()
	place , be := newRepo( t )
	repo := open( t , be )
	be.is_full.Store( true )
	all := []any{}
	for at := range 20 { all = append( all , file( "/" + strings.Repeat( "f" , at + 1 ) , random( int64( at ) , 5 << 20 ) ) ) }
	_ , err := Make( t.Context() , repo , &given{ all: all } , Snapshot{ Time: when } , Options{} )
	if errors.Is( err , errFull ) == false { t.Errorf( "got %v" , err ) }
	for _ , kind := range []string{ "snapshots" , "index" } {
		if left , _ := os.ReadDir( filepath.Join( place , kind ) ); len( left ) != 0 { t.Errorf( "%d %s" , len( left ) , kind ) }
	}
}

func TestPacksArePutTogetherInTheirFolder( t *testing.T ) {
	_ , be := newRepo( t )
	repository.PackTempDir = filepath.Join( t.TempDir() , "missing" )
	defer func() { repository.PackTempDir = "" }()
	_ , err := Make( t.Context() , open( t , be ) , &given{ all: []any{ file( "/a" , []byte( "a" ) ) } } , Snapshot{ Time: when } , Options{} )
	if errors.Is( err , os.ErrNotExist ) == false { t.Errorf( "got %v" , err ) }
}

func TestTreesAreMerged( t *testing.T ) {
	t.Parallel()
	place , be := newRepo( t )
	newer := file( "/both/same" , []byte( "newer" ) )
	newer.Node.ModTime = when.Add( time.Hour )
	trees := []restic.ID{}
	for _ , all := range [][]any{
		{ file( "/both/one" , []byte( "1" ) ) , newer , file( "/first" , []byte( "f" ) ) },
		{ file( "/both/same" , []byte( "older" ) ) , file( "/both/two" , []byte( "2" ) ) , file( "/second" , []byte( "s" ) ) },
	} {
		made , err := Make( t.Context() , open( t , be ) , &given{ all: all } , Snapshot{ Time: when } , Options{} )
		if err != nil { t.Fatal( err ) }
		trees = append( trees , made.Snapshot.Tree )
	}
	repo := open( t , be )
	summary := &restic.SnapshotSummary{}
	all := Snapshot{ Time: when }
	err := Write( t.Context() , repo , func( ctx context.Context ) ( err error ) {
		all.Tree , err = Merge( ctx , repo , trees , summary )
		return
	})
	if err != nil { t.Fatal( err ) }
	if err = all.Save( t.Context() , repo ); err != nil { t.Fatal( err ) }
	got := map[string]string{}
	read( t , open( t , be ) , all.Tree , "" , got )
	want := map[string]string{ "/both": "folder" , "/both/one": "1" , "/both/same": "newer" , "/both/two": "2" , "/first": "f" , "/second": "s" }
	if len( got ) != len( want ) { t.Errorf( "got %v" , got ) }
	for path , content := range want {
		if got[ path ] != content { t.Errorf( "%s is %q" , path , got[ path ] ) }
	}
	if summary.TotalFilesProcessed != 5 { t.Errorf( "counted %+v" , summary ) }
	check( t , place )
}

package repo

import (
	bytes "bytes"
	io "io"
	os "os"
	exec "os/exec"
	filepath "path/filepath"
	strings "strings"
	testing "testing"

	encryption "resticbrowser/server/encryption"
)

// folderRepo is the folders of a repo with a few files of no real content.
func folderRepo( t *testing.T ) ( folder string ) {
	t.Helper()
	folder = filepath.Join( t.TempDir() , "repo" )
	for _ , name := range [ ]string{ "keys" , "snapshots" , "index" , "data" , "locks" } {
		if err := os.MkdirAll( filepath.Join( folder , name ) , 0o755 ) ; err != nil { t.Fatal( err ) }
	}
	if err := os.WriteFile( filepath.Join( folder , "config" ) , []byte( "sealed" ) , 0o644 ) ; err != nil { t.Fatal( err ) }
	return
}

func id( character string ) ( text string ) {
	text = strings.Repeat( character , 64 )
	return
}

func putIn( t *testing.T , folder string , path string , content string ) {
	t.Helper()
	full := filepath.Join( folder , filepath.FromSlash( path ) )
	if err := os.MkdirAll( filepath.Dir( full ) , 0o755 ) ; err != nil { t.Fatal( err ) }
	if err := os.WriteFile( full , []byte( content ) , 0o644 ) ; err != nil { t.Fatal( err ) }
}

func TestAFolderRepoIsThereWhenItHasAConfig( t *testing.T ) {
	folder := folderRepo( t )
	files := InFolder( folder )
	if files.IsThere() == false { t.Error( "not there" ) }
	os.Remove( filepath.Join( folder , "config" ) )
	if files.IsThere() { t.Error( "there without a config" ) }
	if there , err := files.Exists() ; there == false || err != nil { t.Errorf( "exists %v %v" , there , err ) }
	if there , _ := InFolder( filepath.Join( folder , "nothing" ) ).Exists() ; there { t.Error( "a folder that is not there exists" ) }
	if err := files.Look() ; err != nil { t.Error( err ) }
	if got , ok := files.Folder() ; ok == false || got != folder { t.Errorf( "folder %q" , got ) }
	if files.String() != folder { t.Errorf( "string %q" , files.String() ) }
	if _ , ok := files.Cache() ; ok { t.Error( "a folder has a cache" ) }
}

func TestAFolderRepoIsToldToResticByItsFolder( t *testing.T ) {
	folder := folderRepo( t )
	command := exec.Command( "restic" , "snapshots" )
	if err := InFolder( folder ).TellRestic( command ) ; err != nil { t.Fatal( err ) }
	if strings.Join( command.Args , " " ) != "restic snapshots --repo " + folder { t.Errorf( "got %v" , command.Args ) }
}

func TestAFolderRepoHasItsFingerprintAndSpace( t *testing.T ) {
	folder := folderRepo( t )
	files := InFolder( folder )
	if got , ok := files.Fingerprint() ; ok == false || got != encryption.Sha256Hex( "sealed" ) { t.Errorf( "got %q" , got ) }
	if free := files.FreeBytes() ; free == nil || *free == 0 { t.Errorf( "free %v" , free ) }
	// A folder that is not made yet has the room of the one above it.
	if free := InFolder( filepath.Join( folder , "a/b/c" ) ).FreeBytes() ; free == nil { t.Error( "no room said for a folder to be made" ) }
	if err := files.CheckWritable() ; err != nil { t.Errorf( "got %v" , err ) }
	files.IsMountedWritable()
}

func TestAFolderRepoReadsItsFiles( t *testing.T ) {
	folder := folderRepo( t )
	content := []byte( "a snapshot" )
	name := nameFor( t , "snapshots" , content )
	putIn( t , folder , "snapshots/" + name.ID() , string( content ) )
	files := InFolder( folder )
	if size , err := files.Size( name ) ; size != 10 || err != nil { t.Errorf( "size %d %v" , size , err ) }
	if files.Has( "snapshots" , name.ID() ) == false || files.Has( "snapshots" , id( "f" ) ) || files.Has( "nonsense" , name.ID() ) || files.Has( "snapshots" , "../x" ) { t.Error( "Has" ) }
	if got , err := files.ReadAll( name ) ; err != nil || bytes.Equal( got , content ) == false { t.Errorf( "got %q %v" , got , err ) }
	four := uint64( 4 )
	part , err := files.Read( name , 2 , &four )
	if err != nil { t.Fatal( err ) }
	got , err := io.ReadAll( part )
	part.Close()
	if string( got ) != "snap" || err != nil || part.Size != 4 { t.Errorf( "got %q %v %d" , got , err , part.Size ) }
	if got , err := files.Whole( name ) ; err != nil || bytes.Equal( got , content ) == false { t.Errorf( "whole %q %v" , got , err ) }
	if sound , err := files.IsSound( name ) ; sound == false || err != nil { t.Errorf( "sound %v %v" , sound , err ) }
	damaged := nameFor( t , "snapshots" , []byte( "other" ) )
	putIn( t , folder , "snapshots/" + damaged.ID() , "changed" )
	if got , err := files.Whole( damaged ) ; got != nil || err != nil { t.Errorf( "whole %q %v" , got , err ) }
	if sound , _ := files.IsSound( damaged ) ; sound { t.Error( "sound" ) }
	_ , err = files.Size( nameFor( t , "data" , []byte( "nothing" ) ) )
	expectStatus( t , err , 404 )
	// More than there is.
	fifty := uint64( 50 )
	_ , err = files.Read( name , 0 , &fifty )
	expectStatus( t , err , 400 )
}

func TestAllIsEveryFileInTheOrderTheyAreCopiedAndLookedForTheOtherWay( t *testing.T ) {
	folder := folderRepo( t )
	putIn( t , folder , "data/bb/" + id( "b" ) , "12" )
	putIn( t , folder , "data/aa/" + id( "a" ) , "1" )
	putIn( t , folder , "index/" + id( "c" ) , "123" )
	putIn( t , folder , "snapshots/" + id( "d" ) , "1234" )
	putIn( t , folder , "keys/" + id( "e" ) , "12345" )
	putIn( t , folder , "locks/" + id( "f" ) , "1" )
	all , err := InFolder( folder ).All()
	if err != nil { t.Fatal( err ) }
	got := []string{}
	for _ , one := range all { got = append( got , one.Name.Below() ) }
	want := []string{ "data/aa/" + id( "a" ) , "data/bb/" + id( "b" ) , "index/" + id( "c" ) , "snapshots/" + id( "d" ) , "keys/" + id( "e" ) }
	if strings.Join( got , "," ) != strings.Join( want , "," ) { t.Errorf( "got %v" , got ) }
	if all[ 1 ].Size != 2 { t.Errorf( "size %d" , all[ 1 ].Size ) }
	// A copy just begun has none of its folders.
	fresh := filepath.Join( t.TempDir() , "copy" )
	os.MkdirAll( fresh , 0o755 )
	if all , err = InFolder( fresh ).All() ; err != nil || all == nil || len( all ) != 0 { t.Errorf( "got %v %v" , all , err ) }
}

func TestAFolderIsTheSameAsItsLinkAndOverlapsWhatIsInsideIt( t *testing.T ) {
	top := t.TempDir()
	first := filepath.Join( top , "one" )
	os.MkdirAll( filepath.Join( first , "inner" ) , 0o755 )
	os.Symlink( first , filepath.Join( top , "link" ) )
	os.MkdirAll( filepath.Join( top , "one2" ) , 0o755 )
	one , link , inner , other := InFolder( first ) , InFolder( filepath.Join( top , "link" ) ) , InFolder( filepath.Join( first , "inner" ) ) , InFolder( filepath.Join( top , "one2" ) )
	if one.Is( link ) == false || one.Is( inner ) || one.Is( other ) { t.Error( "Is" ) }
	if one.Overlaps( link ) == false || one.Overlaps( inner ) == false || inner.Overlaps( one ) == false { t.Error( "Overlaps" ) }
	// One2 is not in one, though its name begins with it.
	if one.Overlaps( other ) || other.Overlaps( one ) { t.Error( "a folder of a longer name overlaps" ) }
	// A folder that is not there is as its name says.
	if InFolder( filepath.Join( top , "x" ) ).Is( InFolder( filepath.Join( top , "x" ) ) ) == false { t.Error( "a folder that is not there is not itself" ) }
}

func TestRepoFoldersOverlapWhenAFolderOfOneLeadsToTheOther( t *testing.T ) {
	top := t.TempDir()
	real := filepath.Join( top , "real" )
	for _ , name := range [ ]string{ "data" , "keys" } { os.MkdirAll( filepath.Join( real , name ) , 0o755 ) }
	copied := filepath.Join( top , "copy" )
	os.MkdirAll( copied , 0o755 )
	os.Symlink( filepath.Join( real , "data" ) , filepath.Join( copied , "data" ) )
	if InFolder( real ).Overlaps( InFolder( copied ) ) == false || InFolder( copied ).Overlaps( InFolder( real ) ) == false { t.Error( "a linked data folder was not found" ) }
	os.MkdirAll( filepath.Join( top , "apart" , "data" ) , 0o755 )
	if InFolder( real ).Overlaps( InFolder( filepath.Join( top , "apart" ) ) ) { t.Error( "folders apart overlap" ) }
}

func TestAFolderAndARemoteAreNeverTheSameOrOverlap( t *testing.T ) {
	far , _ , _ := newFar( t )
	folder := InFolder( folderRepo( t ) )
	remote := OnRemote( far )
	if folder.Is( remote ) || remote.Is( folder ) || folder.Overlaps( remote ) || remote.Overlaps( folder ) { t.Error( "a folder is a remote" ) }
	if remote.Is( OnRemote( far ) ) == false || remote.Overlaps( OnRemote( far ) ) == false { t.Error( "a remote is not itself" ) }
	if _ , ok := remote.Folder() ; ok { t.Error( "a remote has a folder" ) }
	if remote.Far() != far || remote.String() != far.String() { t.Error( "a remote is not its Far" ) }
	if cache , ok := remote.Cache() ; ok == false || cache != far.Cache() { t.Errorf( "cache %q" , cache ) }
	if remote.IsMountedWritable() { t.Error( "a remote is mounted" ) }
}

func TestARemoteRepoGoesThroughItsFar( t *testing.T ) {
	far , fake , _ := newFar( t )
	files := OnRemote( far )
	if files.IsThere() { t.Error( "there before it was looked at" ) }
	content := []byte( "a pack" )
	name := nameFor( t , "data" , content )
	fake.put( t , farFolder + "/config" , []byte( "c" ) )
	if err := files.Look() ; err != nil { t.Fatal( err ) }
	if files.IsThere() == false { t.Error( "not there after it was looked at" ) }
	if _ , ok := files.Fingerprint() ; ok == false { t.Error( "no fingerprint" ) }
	if err := files.CheckWritable() ; err != nil { t.Error( err ) }
	if _ , err := files.Add( name , bytes.NewReader( content ) , func() error { return nil } ) ; err != nil { t.Fatal( err ) }
	if files.Has( "data" , name.ID() ) == false { t.Error( "the file is not there" ) }
	if got , err := files.ReadAll( name ) ; err != nil || bytes.Equal( got , content ) == false { t.Errorf( "got %q %v" , got , err ) }
	if sound , _ := files.IsSound( name ) ; sound == false { t.Error( "not sound" ) }
	if got , _ := files.Whole( name ) ; bytes.Equal( got , content ) == false { t.Error( "whole" ) }
	all , err := files.All()
	if err != nil || len( all ) != 1 || all[ 0 ].Name != name { t.Errorf( "all %v %v" , all , err ) }
	if err = files.RemoveFromCopy( name ) ; err != nil { t.Fatal( err ) }
	if files.Has( "data" , name.ID() ) { t.Error( "the file is still there" ) }
	if err = files.BeginCopy() ; err != nil { t.Error( err ) }
	files.Sweep()
}

func TestAFolderRepoAddsAndRemovesFilesThroughTheStore( t *testing.T ) {
	folder := folderRepo( t )
	files := InFolder( folder )
	content := []byte( "a pack" )
	name := nameFor( t , "data" , content )
	added , err := files.Add( name , bytes.NewReader( content ) , func() error { return nil } )
	if err != nil || added.Known || added.Size != 6 { t.Fatalf( "added %+v %v" , added , err ) }
	if added , err = files.Add( name , bytes.NewReader( content ) , func() error { return nil } ) ; err != nil || added.Known == false { t.Errorf( "added again %+v %v" , added , err ) }
	lock := nameFor( t , "locks" , []byte( "lock" ) )
	if _ , err = files.Add( lock , strings.NewReader( "lock" ) , func() error { return nil } ) ; err != nil { t.Fatal( err ) }
	if err = files.RemoveLock( lock ) ; err != nil { t.Error( err ) }
	files.Sweep()
	// A copy: begun, filled, given a config, and taken apart.
	copied := InFolder( filepath.Join( t.TempDir() , "copy" ) )
	if err = copied.BeginCopy() ; err != nil { t.Fatal( err ) }
	if err = copied.AddToCopy( name , content ) ; err != nil { t.Fatal( err ) }
	if err = copied.AddConfig( []byte( "config" ) ) ; err != nil { t.Fatal( err ) }
	if copied.IsThere() == false { t.Error( "the copy is no repo" ) }
	if err = copied.RemoveFromCopy( name ) ; err != nil { t.Fatal( err ) }
	if left , err := copied.RemoveFolders() ; err != nil || left != 1 { t.Errorf( "left %d %v" , left , err ) }
}

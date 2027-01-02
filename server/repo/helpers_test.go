package repo

import (
	context "context"
	sha256 "crypto/sha256"
	hex "encoding/hex"
	json "encoding/json"
	fmt "fmt"
	io "io"
	fs "io/fs"
	os "os"
	exec "os/exec"
	filepath "path/filepath"
	sync "sync"
	testing "testing"
	time "time"

	errgroup "golang.org/x/sync/errgroup"

	local "resticbrowser/third_party/restic/backend/local"
	repository "resticbrowser/third_party/restic/repository"
	restic "resticbrowser/third_party/restic/restic"
)

// samples has the repos scripts/make_test_repos.sh makes with restic: alpha and
// beta have snapshots, empty has none. They are copied before any use.
var samples = filepath.Join( ".." , ".." , ".run" , "test-repos" )

func needSamples( t *testing.T ) {
	t.Helper()
	if _ , err := os.Stat( filepath.Join( samples , "test.pass" ) ) ; err != nil { t.Skip( "scripts/make_test_repos.sh was not run" ) }
}

func needRestic( t *testing.T ) {
	t.Helper()
	if _ , err := exec.LookPath( "restic" ) ; err != nil { t.Skip( "restic is not installed" ) }
}

// copySample copies a sample repo to a temp folder, with its times.
func copySample( t *testing.T , name string ) ( folder string ) {
	t.Helper()
	needSamples( t )
	top := t.TempDir()
	if out , err := exec.Command( "cp" , "-a" , filepath.Join( samples , name ) , top ).CombinedOutput() ; err != nil { t.Fatalf( "%v: %s" , err , out ) }
	folder = filepath.Join( top , name )
	return
}

func samplePassword() ( password Password ) {
	password = Password{ File: filepath.Join( samples , "test.pass" ) }
	return
}

// stateOf is every file and folder below a folder: its kind, mode, times, and a
// hash of its content. Reading a repo must leave it as it was.
func stateOf( t *testing.T , folder string ) ( state map[ string ]string ) {
	t.Helper()
	state = map[ string ]string{}
	err := filepath.WalkDir( folder , func( path string , entry fs.DirEntry , walk_err error ) ( err error ) {
		if walk_err != nil { return walk_err }
		facts , err := os.Lstat( path )
		if err != nil { return }
		below , _ := filepath.Rel( folder , path )
		text := fmt.Sprintf( "%v %d %d" , facts.Mode() , facts.Size() , facts.ModTime().UnixNano() )
		if facts.Mode().IsRegular() {
			file , open_err := os.Open( path )
			if open_err != nil { return open_err }
			defer file.Close()
			hash := sha256.New()
			if _ , err = io.Copy( hash , file ) ; err != nil { return }
			text += " " + hex.EncodeToString( hash.Sum( nil ) )
		}
		state[ below ] = text
		return
	} )
	if err != nil { t.Fatal( err ) }
	return
}

func sameState( t *testing.T , before map[ string ]string , after map[ string ]string ) {
	t.Helper()
	for path , text := range before {
		if got , there := after[ path ] ; there == false { t.Errorf( "%s was removed" , path ) } else if got != text { t.Errorf( "%s changed: %s -> %s" , path , text , got ) }
	}
	for path := range after {
		if _ , there := before[ path ] ; there == false { t.Errorf( "%s was added" , path ) }
	}
}

// walkTrees reads every folder below a tree and says how many entries it saw.
func walkTrees( t *testing.T , listings *Listings , tree restic.ID ) ( entries int ) {
	t.Helper()
	listed , err := listings.Read( tree )
	if err != nil { t.Fatal( err ) }
	for _ , one := range listed {
		entries++
		if one.Node.Type == restic.NodeTypeDir && one.Node.Subtree != nil { entries += walkTrees( t , listings , *one.Node.Subtree ) }
	}
	return
}

// builtRepo is a repo made with restic's own code, so its content is known.
type builtRepo struct {
	Folder string
	ID     restic.ID
	Tree   restic.ID
}

var (
	sharedOnce  sync.Once
	sharedBuilt builtRepo
	sharedRoot  string
)

// theBuiltRepo is the same repo for every test that only reads it: making one
// takes a moment, as does every open of one. Tests that change a repo copy it.
func theBuiltRepo( t *testing.T ) ( built builtRepo ) {
	t.Helper()
	sharedOnce.Do( func() {
		var err error
		if sharedRoot , err = os.MkdirTemp( "" , "repo-built" ) ; err != nil { t.Fatal( err ) }
		sharedBuilt = buildWindowsRepoIn( t , filepath.Join( sharedRoot , "built" ) )
	} )
	if sharedBuilt.Folder == "" { t.Fatal( "the shared repo was not made" ) }
	built = sharedBuilt
	return
}

// TestMain removes the shared repo, whose files are read-only.
func TestMain( m *testing.M ) {
	code := m.Run()
	if sharedRoot != "" { os.RemoveAll( sharedRoot ) }
	os.Exit( code )
}

func buildWindowsRepo( t *testing.T ) ( built builtRepo ) {
	t.Helper()
	return buildWindowsRepoIn( t , filepath.Join( t.TempDir() , "built" ) )
}

// buildWindowsRepoIn makes a repo whose one snapshot was made on Windows: a
// folder with two files, one with a creation time, one with a name that is not
// UTF-8. The password is "built password".
func buildWindowsRepoIn( t *testing.T , folder string ) ( built builtRepo ) {
	t.Helper()
	ctx := context.Background()
	built.Folder = folder
	be , err := local.Create( ctx , local.Config{ Path: built.Folder , Connections: 2 } )
	if err != nil { t.Fatal( err ) }
	repo , err := repository.New( be , repository.Options{} )
	if err != nil { t.Fatal( err ) }
	if err = repo.Init( ctx , 2 , "built password" , nil ) ; err != nil { t.Fatal( err ) }
	var group errgroup.Group
	repo.StartPackUploader( ctx , &group )
	when := time.Date( 2024 , 5 , 6 , 7 , 8 , 9 , 123_456_789 , time.UTC )
	dated := map[ restic.GenericAttributeType ]json.RawMessage{
		restic.TypeCreationTime: json.RawMessage( `{"LowDateTime":3577643008,"HighDateTime":27111902}` ) ,
		restic.TypeFileAttributes: json.RawMessage( `32` ) ,
	}
	odd := map[ restic.GenericAttributeType ]json.RawMessage{ restic.TypeCreationTime: json.RawMessage( `"odd"` ) }
	sub := restic.NewTree( 0 )
	if err = sub.Insert( &restic.Node{ Name: "inner.txt" , Type: restic.NodeTypeFile , Mode: 0o644 , ModTime: when , Size: 0 , Content: restic.IDs{} } ) ; err != nil { t.Fatal( err ) }
	subtree , err := restic.SaveTree( ctx , repo , sub )
	if err != nil { t.Fatal( err ) }
	top := restic.NewTree( 0 )
	nodes := []*restic.Node{
		{ Name: "made.txt" , Type: restic.NodeTypeFile , Mode: 0o644 , ModTime: when , Size: 0 , Content: restic.IDs{} , GenericAttributes: dated } ,
		{ Name: "odd.txt" , Type: restic.NodeTypeFile , Mode: 0o644 , ModTime: when , Content: restic.IDs{} , GenericAttributes: odd } ,
		{ Name: "plain.txt" , Type: restic.NodeTypeFile , Mode: 0o644 , ModTime: when , Content: restic.IDs{} } ,
		{ Name: "caf\xe9" , Type: restic.NodeTypeFile , Mode: 0o644 , ModTime: when , Content: restic.IDs{} } ,
		{ Name: "Users" , Type: restic.NodeTypeDir , Mode: os.ModeDir | 0o755 , ModTime: when , Subtree: &subtree } ,
	}
	for _ , node := range nodes {
		if err = top.Insert( node ) ; err != nil { t.Fatal( err ) }
	}
	if built.Tree , err = restic.SaveTree( ctx , repo , top ) ; err != nil { t.Fatal( err ) }
	if err = repo.Flush( ctx ) ; err != nil { t.Fatal( err ) }
	if err = group.Wait() ; err != nil { t.Fatal( err ) }
	snapshot := &restic.Snapshot{
		Time: when , Tree: &built.Tree , Paths: []string{ `C:\Users\her` , `D:\Data` } , Hostname: "winbox" , Username: "her" , Tags: []string{ "b" , "a" } ,
		Summary: &restic.SnapshotSummary{ TotalBytesProcessed: 4242 } ,
	}
	if built.ID , err = restic.SaveSnapshot( ctx , repo , snapshot ) ; err != nil { t.Fatal( err ) }
	// A snapshot without a summary, as old restics wrote.
	old := &restic.Snapshot{ Time: when.Add( -time.Hour ) , Tree: &built.Tree , Paths: []string{ "/home/her" } , Hostname: "oldbox" , Username: "her" }
	if _ , err = restic.SaveSnapshot( ctx , repo , old ) ; err != nil { t.Fatal( err ) }
	repo.Close()
	return
}

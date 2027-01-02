package repo

import (
	crypto_sha256 "crypto/sha256"
	hex "encoding/hex"
	io "io"
	fs "io/fs"
	os "os"
	exec "os/exec"
	filepath "path/filepath"
	sort "sort"
	strings "strings"
	sync "sync"
	testing "testing"
	time "time"

	linkmsg "resticbrowser/server/linkmsg"
	remote "resticbrowser/server/remote"
	repostore "resticbrowser/server/repostore"
)

// fakeRemote is a Remotes that keeps its files in a folder.
type fakeRemote struct {
	root string
	lock sync.Mutex
	// calls is what was asked, in order: "stat r:path".
	calls []string
	// fail is how many of the next calls fail with a broken connection.
	fail int
	// gone makes every call answer that the file is missing.
	gone  bool
	total *uint64
	free  *uint64
	// linked is the name of a linked server, and shared what it says it shares.
	linked string
	shared *linkmsg.Shared
	// before runs before a call is answered.
	before func( call string )
	// slow waits in Send.
	slow time.Duration
}

func newFake( t *testing.T ) ( fake *fakeRemote ) {
	t.Helper()
	fake = &fakeRemote{ root: filepath.Join( t.TempDir() , "remote" ) }
	if err := os.MkdirAll( fake.root , 0o755 ) ; err != nil { t.Fatal( err ) }
	return
}

func ( fake *fakeRemote ) path( path string ) ( full string ) {
	full = filepath.Join( fake.root , filepath.FromSlash( path ) )
	return
}

func ( fake *fakeRemote ) enter( call string , name string , path string ) ( err error ) {
	fake.lock.Lock()
	fake.calls = append( fake.calls , call + " " + name + ":" + path )
	before := fake.before
	broken := fake.fail > 0
	if broken { fake.fail-- }
	gone := fake.gone
	fake.lock.Unlock()
	if before != nil { before( call ) }
	if broken { err = &remote.Failed{ Message: "connection broke" } ; return }
	if gone { err = &remote.Failed{ Message: "no such file" , IsMissing: true } }
	return
}

func ( fake *fakeRemote ) asked() ( calls []string ) {
	fake.lock.Lock()
	defer fake.lock.Unlock()
	calls = append( calls , fake.calls... )
	return
}

func ( fake *fakeRemote ) count( call string ) ( number int ) {
	for _ , one := range fake.asked() {
		if strings.HasPrefix( one , call + " " ) { number++ }
	}
	return
}

func missing( err error ) ( out error ) {
	out = err
	if err != nil && os.IsNotExist( err ) { out = &remote.Failed{ Message: "not found" , IsMissing: true } }
	return
}

func ( fake *fakeRemote ) List( name string , path string ) ( entries []remote.Entry , err error ) {
	if err = fake.enter( "list" , name , path ) ; err != nil { return }
	found , err := os.ReadDir( fake.path( path ) )
	if err != nil { err = missing( err ) ; return }
	for _ , one := range found { entries = append( entries , remote.Entry{ Name: one.Name() , IsFolder: one.IsDir() } ) }
	return
}

func ( fake *fakeRemote ) Walk( name string , path string ) ( files []remote.File , err error ) {
	if err = fake.enter( "walk" , name , path ) ; err != nil { return }
	top := fake.path( path )
	if _ , err = os.Stat( top ) ; err != nil { err = missing( err ) ; return }
	err = filepath.WalkDir( top , func( found string , entry fs.DirEntry , walk_err error ) ( err error ) {
		if walk_err != nil || entry.IsDir() { return walk_err }
		facts , err := entry.Info()
		if err != nil { return }
		below , _ := filepath.Rel( top , found )
		files = append( files , remote.File{ Path: filepath.ToSlash( below ) , Size: uint64( facts.Size() ) } )
		return
	} )
	return
}

func ( fake *fakeRemote ) Stat( name string , path string ) ( size *uint64 , err error ) {
	if err = fake.enter( "stat" , name , path ) ; err != nil { return }
	facts , err := os.Stat( fake.path( path ) )
	if os.IsNotExist( err ) { err = nil ; return }
	if err != nil { return }
	found := uint64( facts.Size() )
	size = &found
	return
}

func ( fake *fakeRemote ) Open( name string , path string , from uint64 ) ( reader io.ReadCloser , err error ) {
	return fake.OpenPart( name , path , from , nil )
}

type limited struct {
	io.Reader
	io.Closer
}

func ( fake *fakeRemote ) OpenPart( name string , path string , from uint64 , length *uint64 ) ( reader io.ReadCloser , err error ) {
	if err = fake.enter( "open" , name , path ) ; err != nil { return }
	file , err := os.Open( fake.path( path ) )
	if err != nil { err = missing( err ) ; return }
	if _ , err = file.Seek( int64( from ) , io.SeekStart ) ; err != nil { file.Close() ; return }
	reader = file
	if length != nil { reader = limited{ io.LimitReader( file , int64( *length ) ) , file } }
	return
}

func ( fake *fakeRemote ) Send( file string , name string , path string ) ( err error ) {
	if err = fake.enter( "send" , name , path ) ; err != nil { return }
	if fake.slow > 0 { time.Sleep( fake.slow ) }
	content , err := os.ReadFile( file )
	if err != nil { return }
	if err = os.MkdirAll( filepath.Dir( fake.path( path ) ) , 0o755 ) ; err != nil { return }
	err = os.WriteFile( fake.path( path ) , content , 0o644 )
	return
}

func ( fake *fakeRemote ) Delete( name string , path string ) ( err error ) {
	if err = fake.enter( "delete" , name , path ) ; err != nil { return }
	err = missing( os.Remove( fake.path( path ) ) )
	return
}

func ( fake *fakeRemote ) DeleteEmptyFolders( name string , path string ) ( err error ) {
	if err = fake.enter( "empty" , name , path ) ; err != nil { return }
	top := fake.path( path )
	folders := []string{}
	filepath.WalkDir( top , func( found string , entry fs.DirEntry , walk_err error ) error {
		if walk_err == nil && entry.IsDir() && found != top { folders = append( folders , found ) }
		return nil
	} )
	sort.Sort( sort.Reverse( sort.StringSlice( folders ) ) )
	for _ , folder := range folders { os.Remove( folder ) }
	return
}

func ( fake *fakeRemote ) Space( name string , path string ) ( total *uint64 , free *uint64 , err error ) {
	if err = fake.enter( "space" , name , path ) ; err != nil { return }
	total , free = fake.total , fake.free
	return
}

func ( fake *fakeRemote ) TellRestic( command *exec.Cmd , name string , path string ) ( err error ) {
	command.Args = append( command.Args , "--repo" , "rclone:" + name + ":" + path )
	return
}

func ( fake *fakeRemote ) LinkName( place string ) ( name string , is_linked bool ) {
	name , is_linked = fake.linked , fake.linked != ""
	return
}

func ( fake *fakeRemote ) LinkShared( place string , repo string ) ( shared *linkmsg.Shared ) {
	shared = fake.shared
	return
}

var _ Remotes = &fakeRemote{}

// put writes a file of the remote.
func ( fake *fakeRemote ) put( t *testing.T , path string , content []byte ) {
	t.Helper()
	if err := os.MkdirAll( filepath.Dir( fake.path( path ) ) , 0o755 ) ; err != nil { t.Fatal( err ) }
	if err := os.WriteFile( fake.path( path ) , content , 0o644 ) ; err != nil { t.Fatal( err ) }
}

// nameFor is the name a file with this content has in a repo.
func nameFor( t *testing.T , kind string , content []byte ) ( name repostore.Name ) {
	t.Helper()
	sum := crypto_sha256.Sum256( content )
	name , err := repostore.NewName( kind , hex.EncodeToString( sum[ : ] ) )
	if err != nil { t.Fatal( err ) }
	return
}

// noSleep makes the pauses between tries no time at all, and notes them.
func noSleep( t *testing.T ) ( slept *[]time.Duration ) {
	t.Helper()
	old := sleep
	var lock sync.Mutex
	slept = &[]time.Duration{}
	sleep = func( pause time.Duration ) {
		lock.Lock()
		defer lock.Unlock()
		*slept = append( *slept , pause )
	}
	t.Cleanup( func() { sleep = old } )
	return
}

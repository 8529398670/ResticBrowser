package repo

import (
	context "context"
	json "encoding/json"
	errors "errors"
	fmt "fmt"
	slog "log/slog"
	os "os"
	sort "sort"
	strconv "strconv"
	strings "strings"

	backend "resticbrowser/third_party/restic/backend"
	cache "resticbrowser/third_party/restic/backend/cache"
	repository "resticbrowser/third_party/restic/repository"
	restic "resticbrowser/third_party/restic/restic"
)

// Password is a repo's password: in a file, or typed in by the owner. File wins
// when it is set.
type Password struct {
	File string
	Text string
}

// String never shows the password, whatever prints a value that holds one.
func ( password Password ) String() ( text string ) {
	if password.File != "" { text = "File(" + password.File + ")" } else { text = "Text" }
	return
}

func ( password Password ) GoString() ( text string ) {
	text = password.String()
	return
}

// LogValue keeps the password out of the logs.
func ( password Password ) LogValue() ( value slog.Value ) {
	value = slog.StringValue( password.String() )
	return
}

// resolve is the password itself.
func ( password Password ) resolve() ( text string , err error ) {
	if password.File == "" {
		text = password.Text
		return
	}
	raw , err := os.ReadFile( password.File )
	if err != nil {
		err = fmt.Errorf( "reading the password file %s: %w" , password.File , err )
		return
	}
	// restic itself leaves out the space around the password in such a file.
	text = strings.TrimSpace( string( raw ) )
	return
}

// ErrWrongPassword says the password does not open the repo.
var ErrWrongPassword = errors.New( "the password does not open this repo" )

// Found is one snapshot, as the repo describes it.
type Found struct {
	ID string
	// Time is milliseconds since 1970.
	Time  int64
	Host  string
	User  string
	Tags  []string
	Paths []string
	Tree  restic.ID
	// IsWindows says it was made on Windows, so its folder listings have
	// creation dates.
	IsWindows bool
	// Size is the size of all files restic went through, if it was noted.
	Size *uint64
}

// Listed is one entry of a folder. Created is the milliseconds since 1970 it
// was created at, when the listing is dated and says so.
type Listed struct {
	Node    *restic.Node
	Created *int64
}

// Listings reads the folder trees of a repo. Its index is loaded, so it takes
// memory while it is kept. Several goroutines may read at once.
type Listings struct {
	repo  *repository.Repository
	dated bool
}

// Read is what is in a folder, as stored. Node names are raw bytes: names.ToText
// makes them text.
func ( listings *Listings ) Read( id restic.ID ) ( listed []Listed , err error ) {
	tree , err := restic.LoadTree( context.Background() , listings.repo , id )
	if err != nil { return }
	listed = make( []Listed , 0 , len( tree.Nodes ) )
	for _ , node := range tree.Nodes {
		entry := Listed{ Node: node }
		if listings.dated { entry.Created = created( node.GenericAttributes ) }
		listed = append( listed , entry )
	}
	return
}

// created is when Windows made a file. It counts tenths of a microsecond since
// 1601, in two halves.
func created( attributes map[ restic.GenericAttributeType ]json.RawMessage ) ( milliseconds *int64 ) {
	const to_1970 = 11_644_473_600_000
	raw , ok := attributes[ restic.TypeCreationTime ]
	if ok == false { return }
	var time map[ string ]json.RawMessage
	if json.Unmarshal( raw , &time ) != nil { return }
	half := func( name string ) ( value uint64 , ok bool ) {
		text , found := time[ name ]
		if found == false { return }
		value , err := strconv.ParseUint( string( text ) , 10 , 64 )
		ok = err == nil && value <= 0xFFFF_FFFF
		return
	}
	high , high_ok := half( "HighDateTime" )
	low , low_ok := half( "LowDateTime" )
	if high_ok == false || low_ok == false { return }
	ticks := ( high << 32 ) | low
	// None was set.
	if ticks == 0 { return }
	since := int64( ticks / 10_000 ) - to_1970
	milliseconds = &since
	return
}

// Opened is a repo that is open for reading.
type Opened struct {
	Repo *repository.Repository
}

// Open opens the repo in files for reading, and only reading: nothing is written
// there and no lock is taken.
func Open( files *Files , password Password ) ( opened *Opened , err error ) {
	if files.IsThere() == false {
		err = errors.New( "the repo is not there: are its drive or remote connected?" )
		return
	}
	folder , _ := files.Cache()
	repo , err := Unlock( NewReadOnly( files ) , password , folder )
	if err != nil { return }
	opened = &Opened{ Repo: repo }
	return
}

// packSize is how large the packs that are added are made. A large repo in
// restic's 16 MiB ones is a great many files, which is slow on a remote.
const packSize = 32 << 20

// Unlock opens a repo by whatever reads its files. cache is a folder to keep
// its indexes and folder listings in; empty keeps none.
func Unlock( be backend.Backend , password Password , cache_folder string ) ( repo *repository.Repository , err error ) {
	text , err := password.resolve()
	if err != nil { return }
	repo , err = repository.New( be , repository.Options{ PackSize: packSize } )
	if err != nil { return nil , err }
	// Every key is tried, as a password may be any one's.
	if err = repo.SearchKey( context.Background() , text , 0 , "" ) ; err != nil {
		if errors.Is( err , repository.ErrNoKeyFound ) { err = ErrWrongPassword }
		return nil , err
	}
	if cache_folder != "" {
		kept , cache_err := cache.New( repo.Config().ID , cache_folder )
		if cache_err != nil { return nil , cache_err }
		repo.UseCache( kept )
	}
	return
}

// Close lets go of the repo.
func ( opened *Opened ) Close() {
	opened.Repo.Close()
}

// Snapshots is every snapshot, oldest first.
func ( opened *Opened ) Snapshots() ( found []Found , err error ) {
	found = []Found{}
	err = restic.ForAllSnapshots( context.Background() , opened.Repo , opened.Repo , restic.NewIDSet() , func( id restic.ID , snapshot *restic.Snapshot , load_err error ) ( err error ) {
		if load_err != nil { return fmt.Errorf( "reading snapshot %s: %w" , id , load_err ) }
		if snapshot.Tree == nil { return fmt.Errorf( "snapshot %s has no tree" , id ) }
		entry := Found{
			ID: id.String() ,
			Time: snapshot.Time.UnixMilli() ,
			Host: snapshot.Hostname ,
			User: snapshot.Username ,
			Tags: append( []string{} , snapshot.Tags... ) ,
			Paths: []string{} ,
			Tree: *snapshot.Tree ,
		}
		for _ , path := range snapshot.Paths {
			entry.Paths = append( entry.Paths , FromWindows( path ) )
			if hasDrive( path ) { entry.IsWindows = true }
		}
		if snapshot.Summary != nil && snapshot.Summary.TotalBytesProcessed > 0 {
			size := snapshot.Summary.TotalBytesProcessed
			entry.Size = &size
		}
		found = append( found , entry )
		return
	} )
	if err != nil { found = nil ; return }
	sort.Slice( found , func( a int , b int ) ( less bool ) {
		if found[ a ].Time != found[ b ].Time { return found[ a ].Time < found[ b ].Time }
		return found[ a ].ID < found[ b ].ID
	} )
	return
}

// Listings loads the repo's index, which takes memory while it is kept. dated
// says the entries get the creation dates there are to read.
func ( opened *Opened ) Listings( dated bool ) ( listings *Listings , err error ) {
	if err = opened.Repo.LoadIndex( context.Background() , nil ) ; err != nil { return }
	listings = &Listings{ repo: opened.Repo , dated: dated }
	return
}

func hasDrive( path string ) ( has bool ) {
	has = len( path ) >= 2 && ( ( path[ 0 ] >= 'a' && path[ 0 ] <= 'z' ) || ( path[ 0 ] >= 'A' && path[ 0 ] <= 'Z' ) ) && path[ 1 ] == ':'
	return
}

// FromWindows is the path of a Windows backup as it is in the tree: a backup of
// C:\Users has its files under /C/Users.
func FromWindows( path string ) ( tree_path string ) {
	if hasDrive( path ) {
		tree_path = "/" + path[ :1 ] + strings.ReplaceAll( path[ 2: ] , "\\" , "/" )
	} else {
		tree_path = path
	}
	return
}

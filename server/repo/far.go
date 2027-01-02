// Package repo is where the files of one repo are, and all that is ever done
// with them there: a folder this process can open, or a folder on a remote. It
// also opens a repo for reading, with restic's own code over a backend that
// refuses every write.
package repo

import (
	errors "errors"
	io "io"
	exec "os/exec"
	os "os"
	filepath "path/filepath"
	sort "sort"
	strings "strings"
	sync "sync"
	time "time"

	disk "resticbrowser/server/disk"
	encryption "resticbrowser/server/encryption"
	linkmsg "resticbrowser/server/linkmsg"
	refusal "resticbrowser/server/refusal"
	remote "resticbrowser/server/remote"
	repostore "resticbrowser/server/repostore"
)

const (
	// headroom is left free on this computer, and on the remote if it says how much is.
	headroom uint64 = 1 << 30
	// spaceEvery is how often a remote is asked for its free space.
	spaceEvery = 10 * time.Minute
	// configLimit: a repo's config is about 155 bytes.
	configLimit uint64 = 64 << 10
	// patience is how often it may not answer before it counts as away.
	patience = 2
)

// pauses are the seconds before each next try of one call: it is tried once
// more after each, and the last pause is none.
var pauses = [ ]time.Duration{ 2 * time.Second , 8 * time.Second , 0 }

// sleep is how a pause is waited. Tests replace it.
var sleep = time.Sleep

// Remotes is what Far asks of the remotes: *remotes.Remotes has all of it.
type Remotes interface {
	List( name string , path string ) ( []remote.Entry , error )
	Walk( name string , path string ) ( []remote.File , error )
	// Stat answers nil for a file that is not there.
	Stat( name string , path string ) ( *uint64 , error )
	Open( name string , path string , from uint64 ) ( io.ReadCloser , error )
	OpenPart( name string , path string , from uint64 , length *uint64 ) ( io.ReadCloser , error )
	Send( file string , name string , path string ) error
	Delete( name string , path string ) error
	DeleteEmptyFolders( name string , path string ) error
	Space( name string , path string ) ( total *uint64 , free *uint64 , err error )
	TellRestic( command *exec.Cmd , name string , path string ) error
	// LinkName is the name of a linked server as the owner knows it.
	LinkName( place string ) ( name string , is_linked bool )
	LinkShared( place string , repo string ) *linkmsg.Shared
}

// Far is a repo on a remote. What is added goes through this app's own folder
// first: only a file that is whole and has the hash of its name is sent on. What
// the remote said last is kept, so a page never waits for it.
type Far struct {
	remotes Remotes
	Remote  string
	Folder  string
	// own is this app's folder for what is on its way there, and for the cache.
	own  string
	lock sync.Mutex
	seen seen
}

// seen is what the remote said last.
type seen struct {
	// fingerprint is of the repo that is there.
	fingerprint *string
	problem     string
	failures    int
	looked      time.Time
	total       *uint64
	free        *uint64
	space_at    time.Time
}

// NewFar is the repo in folder on a remote. own is this app's folder for it.
func NewFar( remotes Remotes , remote string , folder string , own string ) ( far *Far ) {
	far = &Far{ remotes: remotes , Remote: remote , Folder: folder , own: own }
	return
}

func ( far *Far ) String() ( text string ) {
	text = far.Remote + ":" + far.Folder
	return
}

// isMissing says it is not there, though the remote answers.
func isMissing( err error ) ( missing bool ) {
	missing = remote.IsMissing( err )
	return
}

// worded puts an answer of a remote in words a linked computer gets too, and as
// something to try again.
func worded( err error ) ( out error ) {
	out = err
	if err == nil { return }
	if failed := remote.AsFailed( err ) ; failed != nil {
		if failed.IsMissing {
			out = refusal.NotFound( "the repo has no such file" )
		} else {
			out = refusal.Unavailable( "the remote failed: %s" , failed.Message )
		}
	}
	return
}

// again tries a call more than once: a connection can break for a moment.
func again[ T any ]( work func() ( T , error ) ) ( result T , err error ) {
	for index := 0 ; ; index++ {
		var pause time.Duration
		if index < len( pauses ) { pause = pauses[ index ] }
		result , err = work()
		failed := remote.AsFailed( err )
		if err != nil && pause > 0 && failed != nil && failed.IsMissing == false {
			sleep( pause )
			continue
		}
		err = worded( err )
		return
	}
}

func ( far *Far ) at( below string ) ( path string ) {
	parts := []string{}
	for _ , part := range [ ]string{ far.Folder , below } {
		if part != "" { parts = append( parts , part ) }
	}
	path = strings.Join( parts , "/" )
	return
}

// SweepFar removes what this program left on its way when it was ended. own is
// the folder NewFar was given.
func SweepFar( own string ) {
	os.RemoveAll( filepath.Join( own , "sending" ) )
}

// Cache is where restic keeps the indexes and folder listings of such repos.
func ( far *Far ) Cache() ( folder string ) {
	folder = filepath.Join( far.own , "cache" )
	return
}

// -----------------------------------------------------------------------
// What is known of it

// Fingerprint is what tells the repo from any other. Not ok when it is not there.
func ( far *Far ) Fingerprint() ( fingerprint string , ok bool ) {
	far.lock.Lock()
	defer far.lock.Unlock()
	if far.seen.fingerprint != nil { fingerprint , ok = *far.seen.fingerprint , true }
	return
}

// Problem is why it is not there, when it is not.
func ( far *Far ) Problem() ( problem string ) {
	far.lock.Lock()
	defer far.lock.Unlock()
	problem = far.seen.problem
	return
}

// Space is how large the remote is, and how much of it is free, as far as it says.
func ( far *Far ) Space() ( total *uint64 , free *uint64 ) {
	far.lock.Lock()
	defer far.lock.Unlock()
	total , free = far.seen.total , far.seen.free
	return
}

// IsLinked says it is on a linked server, which decides what may be done with it.
func ( far *Far ) IsLinked() ( linked bool ) {
	linked = strings.HasPrefix( far.Remote , linkmsg.Prefix )
	return
}

// RemoteName is the remote as the owner knows it.
func ( far *Far ) RemoteName() ( name string ) {
	name = far.Remote
	if known , is_linked := far.remotes.LinkName( far.Remote ) ; is_linked { name = known }
	return
}

// Is says the other is the same folder on the same remote.
func ( far *Far ) Is( other *Far ) ( same bool ) {
	same = far.Remote == other.Remote && far.Folder == other.Folder
	return
}

// Overlaps says one is the other, or a folder in it.
func ( far *Far ) Overlaps( other *Far ) ( overlaps bool ) {
	own , other_folder := far.Folder + "/" , other.Folder + "/"
	overlaps = far.Remote == other.Remote && ( strings.HasPrefix( own , other_folder ) || strings.HasPrefix( other_folder , own ) )
	return
}

// LookIfDue asks the remote whether the repo is there. One that does not answer
// is asked less often: some lock an account after a few wrong passwords.
func ( far *Far ) LookIfDue() {
	far.lock.Lock()
	failures , looked := far.seen.failures , far.seen.looked
	far.lock.Unlock()
	steps := failures - 1
	if steps < 0 { steps = 0 }
	if steps > 10 { steps = 10 }
	pause := time.Duration( steps ) * time.Minute
	if looked.IsZero() || time.Since( looked ) >= pause { far.Look() }
}

// Look asks the remote now.
func ( far *Far ) Look() ( err error ) {
	config , err := far.readConfig()
	far.lock.Lock()
	is_due := far.seen.space_at.IsZero() || time.Since( far.seen.space_at ) > spaceEvery
	far.lock.Unlock()
	// Not every remote says.
	var total , free *uint64
	asked := err == nil && is_due
	if asked {
		var space_err error
		total , free , space_err = far.remotes.Space( far.Remote , far.Folder )
		if space_err != nil { total , free = nil , nil }
	}
	far.lock.Lock()
	defer far.lock.Unlock()
	far.seen.looked = time.Now()
	if asked {
		far.seen.total , far.seen.free , far.seen.space_at = total , free , time.Now()
	}
	if err == nil {
		fingerprint := encryption.Sha256Hex( string( config ) )
		far.seen.fingerprint , far.seen.problem , far.seen.failures = &fingerprint , "" , 0
		return
	}
	far.seen.failures++
	gone := isMissing( err )
	if gone {
		far.seen.problem = "there is no repo in that folder"
	} else {
		far.seen.problem = err.Error()
	}
	if gone || far.seen.failures >= patience { far.seen.fingerprint = nil }
	return
}

// LookForRepo is the same, where no repo being there is an answer too.
func ( far *Far ) LookForRepo() ( err error ) {
	_ , err = again( func() ( nothing struct{} , inner error ) {
		inner = far.Look()
		if isMissing( inner ) { inner = nil }
		return
	} )
	return
}

func ( far *Far ) readConfig() ( content []byte , err error ) {
	reader , err := far.remotes.Open( far.Remote , far.at( "config" ) , 0 )
	if err != nil { return }
	defer reader.Close()
	content , read_err := io.ReadAll( io.LimitReader( reader , int64( configLimit + 1 ) ) )
	if read_err != nil {
		content , err = nil , &remote.Failed{ Message: read_err.Error() }
		return
	}
	if len( content ) == 0 || uint64( len( content ) ) > configLimit {
		content , err = nil , &remote.Failed{ Message: "there is no repo in that folder" , IsMissing: true }
	}
	return
}

// Exists says something is in its folder.
func ( far *Far ) Exists() ( exists bool , err error ) {
	return again( func() ( found bool , inner error ) {
		entries , inner := far.remotes.List( far.Remote , far.Folder )
		// Some remotes have no folders, and list nothing where there is none.
		if inner == nil { found = len( entries ) > 0 ; return }
		if isMissing( inner ) { inner = nil }
		return
	} )
}

// TellRestic has restic use this repo.
func ( far *Far ) TellRestic( command *exec.Cmd ) ( err error ) {
	err = far.remotes.TellRestic( command , far.Remote , far.Folder )
	return
}

// -----------------------------------------------------------------------
// Its files

func ( far *Far ) walk( below string ) ( found []remote.File , err error ) {
	return again( func() ( []remote.File , error ) { return far.remotes.Walk( far.Remote , far.at( below ) ) } )
}

// List is the files of one kind, by name and without doubles.
func ( far *Far ) List( kind repostore.Kind ) ( files []repostore.Entry , err error ) {
	if kind == repostore.Config {
		err = refusal.Invalid( "a repo has one config" )
		return
	}
	found , err := again( func() ( []remote.File , error ) {
		walked , inner := far.remotes.Walk( far.Remote , far.at( kind.Folder() ) )
		if isMissing( inner ) { return nil , nil }
		return walked , inner
	} )
	if err != nil { return }
	files = []repostore.Entry{}
	for _ , file := range found {
		name := file.Path[ strings.LastIndex( file.Path , "/" ) + 1: ]
		if repostore.IsID( name ) { files = append( files , repostore.Entry{ Name: name , Size: file.Size } ) }
	}
	// Google Drive can have two files of one name.
	sort.Slice( files , func( a int , b int ) ( less bool ) {
		if files[ a ].Name != files[ b ].Name { return files[ a ].Name < files[ b ].Name }
		return files[ a ].Size < files[ b ].Size
	} )
	unique := make( []repostore.Entry , 0 , len( files ) )
	for index , entry := range files {
		if index > 0 && entry.Name == files[ index - 1 ].Name { continue }
		unique = append( unique , entry )
	}
	files = unique
	return
}

// Size is the size of a file.
func ( far *Far ) Size( name repostore.Name ) ( size uint64 , err error ) {
	found , err := again( func() ( *uint64 , error ) { return far.remotes.Stat( far.Remote , far.at( name.Below() ) ) } )
	if err != nil { return }
	if found == nil {
		err = refusal.NotFound( "the repo has no such file" )
		return
	}
	size = *found
	return
}

// Read opens a part of a file: from offset, and length bytes or the rest.
func ( far *Far ) Read( name repostore.Name , offset uint64 , length *uint64 ) ( part *Part , err error ) {
	path := far.at( name.Below() )
	var size uint64
	if length != nil {
		size = *length
	} else {
		whole , size_err := far.Size( name )
		if size_err != nil { err = size_err ; return }
		if offset > whole {
			err = refusal.Invalid( "the file is shorter than that" )
			return
		}
		size = whole - offset
	}
	if size == 0 {
		part = &Part{ Size: 0 , from: strings.NewReader( "" ) }
		return
	}
	reader , err := again( func() ( io.ReadCloser , error ) { return far.remotes.OpenPart( far.Remote , path , offset , length ) } )
	if err != nil { return }
	part = newPart( size , reader , reader )
	return
}

// ReadAll is all of a file, tried again when it is cut off.
func ( far *Far ) ReadAll( name repostore.Name ) ( content []byte , err error ) {
	path := far.at( name.Below() )
	return again( func() ( []byte , error ) {
		reader , inner := far.remotes.Open( far.Remote , path , 0 )
		if inner != nil { return nil , inner }
		defer reader.Close()
		read , read_err := io.ReadAll( io.LimitReader( reader , int64( repostore.MostBytes + 1 ) ) )
		if read_err != nil { return nil , &remote.Failed{ Message: read_err.Error() } }
		return read , nil
	} )
}

// Whole is the content of a file, or nil when it does not have the hash of its name.
func ( far *Far ) Whole( name repostore.Name ) ( content []byte , err error ) {
	read , err := far.ReadAll( name )
	if err != nil { return }
	if encryption.Sha256Hex( string( read ) ) == name.ID() {
		content = read
		if content == nil { content = []byte{} }
	}
	return
}

// CheckWritable refuses when nothing can be added there.
func ( far *Far ) CheckWritable() ( err error ) {
	if far.IsLinked() {
		shared := far.remotes.LinkShared( far.Remote , far.Folder )
		if shared == nil || shared.CanAdd == false {
			err = refusal.Conflict( "%s shares this repo to read only" , far.RemoteName() )
			return
		}
	}
	err = far.checkRoom()
	return
}

func ( far *Far ) checkRoom() ( err error ) {
	if _ , free := far.Space() ; free != nil && *free < headroom {
		err = &refusal.Refusal{ Status: 413 , Message: far.RemoteName() + " is almost full" }
	}
	return
}

// Add adds one file, whole and with the hash of its name, or nothing. allow is
// asked right before it counts.
func ( far *Far ) Add( name repostore.Name , from io.Reader , allow func() error ) ( added repostore.Added , err error ) {
	if err = name.Kind.CheckAddable() ; err != nil { return }
	if name.Kind != repostore.Lock {
		if err = far.checkRoom() ; err != nil { return }
	}
	if _ , there := far.Fingerprint() ; there == false {
		err = refusal.Unavailable( "the remote with this repo is not connected" )
		return
	}
	return far.receive( name , from , repostore.MostBytes , allow )
}

// receive holds the file here, and sends it on only once it is whole, is the
// one file of its name, and allow says yes.
func ( far *Far ) receive( name repostore.Name , from io.Reader , most uint64 , allow func() error ) ( added repostore.Added , err error ) {
	sending := filepath.Join( far.own , "sending" )
	if err = os.MkdirAll( sending , 0o777 ) ; err != nil { return }
	if free , _ , space_err := disk.Space( sending ) ; space_err == nil && free < headroom {
		err = refusal.Unavailable( "the server has no room for what is on its way to the remote" )
		return
	}
	held , err := repostore.Hold( sending , name , from , most )
	if err != nil { return }
	defer held.Close()
	path := far.at( name.Below() )
	leave := repostore.Enter( far.Remote + ":" + path )
	defer leave()
	size , err := again( func() ( *uint64 , error ) { return far.remotes.Stat( far.Remote , path ) } )
	if err != nil { return }
	if size != nil {
		if *size == held.Size {
			added = repostore.Added{ Known: true }
			return
		}
		err = refusal.Conflict( "the repo has another file by this name" )
		return
	}
	if err = allow() ; err != nil { return }
	_ , err = again( func() ( struct{} , error ) { return struct{}{} , far.remotes.Send( held.Path , far.Remote , path ) } )
	if err != nil { return }
	added = repostore.Added{ Size: held.Size }
	return
}

func ( far *Far ) delete( below string ) ( err error ) {
	_ , err = again( func() ( struct{} , error ) { return struct{}{} , far.remotes.Delete( far.Remote , far.at( below ) ) } )
	return
}

// RemoveLock removes a lock.
func ( far *Far ) RemoveLock( name repostore.Name ) ( err error ) {
	if name.Kind != repostore.Lock {
		err = refusal.Invalid( "only a lock can be removed" )
		return
	}
	err = far.delete( name.Below() )
	return
}

// -----------------------------------------------------------------------
// Whole copies

// IsSound reads a file back from the remote.
func ( far *Far ) IsSound( name repostore.Name ) ( sound bool , err error ) {
	content , err := far.Whole( name )
	sound = err == nil && content != nil
	return
}

// AddToCopy adds a file to a copy that has no config yet.
func ( far *Far ) AddToCopy( name repostore.Name , content []byte ) ( err error ) {
	if err = far.checkRoom() ; err != nil { return }
	_ , err = far.receive( name , strings.NewReader( string( content ) ) , ^uint64( 0 ) , func() error { return nil } )
	return
}

// AddConfig makes a repo of a copy that has all of its files.
func ( far *Far ) AddConfig( content []byte ) ( err error ) {
	sending := filepath.Join( far.own , "sending" )
	if err = os.MkdirAll( sending , 0o777 ) ; err != nil { return }
	held := filepath.Join( sending , "config-" + encryption.GenerateURLToken( 6 ) )
	if err = os.WriteFile( held , content , 0o666 ) ; err != nil { return }
	_ , sent := again( func() ( struct{} , error ) { return struct{}{} , far.remotes.Send( held , far.Remote , far.at( "config" ) ) } )
	os.Remove( held )
	if sent != nil { err = sent ; return }
	config_name , err := repostore.NewName( "config" , "config" )
	if err != nil { return }
	read , err := far.ReadAll( config_name )
	if err != nil { return }
	if string( read ) != string( content ) {
		err = errors.New( "the config did not read back as it was written" )
		return
	}
	err = far.Look()
	return
}

// RemoveFromCopy removes one file of a copy that is not the repo.
func ( far *Far ) RemoveFromCopy( name repostore.Name ) ( err error ) {
	err = far.delete( name.Below() )
	return
}

// RemoveFolders removes the folders of a copy whose files are gone. It answers
// how many files that are not restic's are left in it.
func ( far *Far ) RemoveFolders() ( left uint64 , err error ) {
	found , err := far.walk( "" )
	if err != nil {
		var refused *refusal.Refusal
		// Without its files, the folder is gone on many remotes.
		if errors.As( err , &refused ) && refused.Status == 404 { err = nil }
		return
	}
	for _ , file := range found {
		// What rclone calls a file until it is whole.
		name := file.Path[ strings.LastIndex( file.Path , "/" ) + 1: ]
		first , _ , _ := strings.Cut( name , "." )
		is_part := strings.HasSuffix( name , ".partial" ) && ( repostore.IsID( first ) || first == "config" )
		if is_part {
			if err = far.delete( file.Path ) ; err != nil { return }
		} else {
			left++
		}
	}
	_ , err = again( func() ( struct{} , error ) { return struct{}{} , far.remotes.DeleteEmptyFolders( far.Remote , far.Folder ) } )
	return
}

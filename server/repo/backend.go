package repo

import (
	context "context"
	errors "errors"
	fmt "fmt"
	hash "hash"
	io "io"
	fs "io/fs"

	refusal "resticbrowser/server/refusal"
	repostore "resticbrowser/server/repostore"
	backend "resticbrowser/third_party/restic/backend"
)

// ErrReadOnly is what Save, Remove and Delete answer: a repo is only read here.
var ErrReadOnly = errors.New( "this repo is only read" )

// ReadOnly is a restic repo wherever it is, for reading only. restic asks for a
// backend that can write as well, and this one refuses. It takes no lock in the
// repo either, so opening one writes nothing there.
type ReadOnly struct {
	files *Files
}

// NewReadOnly reads the repo in files.
func NewReadOnly( files *Files ) ( be *ReadOnly ) {
	be = &ReadOnly{ files: files }
	return
}

var _ backend.Backend = &ReadOnly{}

// kindOf is the kind of file restic's type names.
func kindOf( file_type backend.FileType ) ( kind repostore.Kind , ok bool ) {
	ok = true
	switch file_type {
	case backend.ConfigFile: kind = repostore.Config
	case backend.PackFile: kind = repostore.Data
	case backend.KeyFile: kind = repostore.Key
	case backend.SnapshotFile: kind = repostore.Snapshot
	case backend.IndexFile: kind = repostore.Index
	case backend.LockFile: kind = repostore.Lock
	default: ok = false
	}
	return
}

// nameOf is the file a handle asks for.
func nameOf( handle backend.Handle ) ( name repostore.Name , err error ) {
	kind , ok := kindOf( handle.Type )
	if ok == false {
		err = fmt.Errorf( "no such files: %v" , handle.Type )
		return
	}
	if kind == repostore.Config {
		return repostore.NewName( "config" , "config" )
	}
	return repostore.NewName( kind.Folder() , handle.Name )
}

func ( be *ReadOnly ) failed( what string , file_type backend.FileType , err error ) ( out error ) {
	out = fmt.Errorf( "%s %s of %s: %w" , what , file_type , be.files , err )
	return
}

// Properties says how many reads to run at once.
func ( be *ReadOnly ) Properties() ( properties backend.Properties ) {
	properties = backend.Properties{ Connections: 2 }
	if _ , far := be.files.Cache() ; far { properties.Connections = 5 }
	return
}

// Hasher is nil: nothing is saved.
func ( be *ReadOnly ) Hasher() ( hasher hash.Hash ) { return }

func ( be *ReadOnly ) Remove( ctx context.Context , handle backend.Handle ) ( err error ) {
	err = ErrReadOnly
	return
}

func ( be *ReadOnly ) Save( ctx context.Context , handle backend.Handle , reader backend.RewindReader ) ( err error ) {
	err = ErrReadOnly
	return
}

func ( be *ReadOnly ) Delete( ctx context.Context ) ( err error ) {
	err = ErrReadOnly
	return
}

// Close has nothing to let go of.
func ( be *ReadOnly ) Close() ( err error ) { return }

// Load gives the file at handle from offset: length bytes, or all the rest when
// length is 0. A file too short for that is an error.
func ( be *ReadOnly ) Load( ctx context.Context , handle backend.Handle , length int , offset int64 , fn func( reader io.Reader ) error ) ( err error ) {
	if offset < 0 || length < 0 {
		err = fmt.Errorf( "reading %s of %s: a negative offset or length" , handle.Type , be.files )
		return
	}
	if err = ctx.Err() ; err != nil { return }
	name , err := nameOf( handle )
	if err != nil { return be.failed( "reading" , handle.Type , err ) }
	var wanted *uint64
	if length > 0 {
		size := uint64( length )
		wanted = &size
	}
	part , err := be.files.Read( name , uint64( offset ) , wanted )
	if err != nil { return be.failed( "reading" , handle.Type , err ) }
	err = fn( part )
	if err != nil {
		part.Close()
		return
	}
	if err = part.Close() ; err != nil { err = be.failed( "reading" , handle.Type , err ) }
	return
}

// Stat is the size of a file.
func ( be *ReadOnly ) Stat( ctx context.Context , handle backend.Handle ) ( info backend.FileInfo , err error ) {
	name , err := nameOf( handle )
	if err != nil { err = be.failed( "reading" , handle.Type , err ) ; return }
	size , err := be.files.Size( name )
	if err != nil { err = be.failed( "reading" , handle.Type , err ) ; return }
	info = backend.FileInfo{ Size: int64( size ) , Name: handle.Name }
	return
}

// List runs fn for each file of a type, as stored. The config is listed only
// when a repo is there.
func ( be *ReadOnly ) List( ctx context.Context , file_type backend.FileType , fn func( info backend.FileInfo ) error ) ( err error ) {
	kind , ok := kindOf( file_type )
	if ok == false {
		err = be.failed( "listing" , file_type , errors.New( "no such files" ) )
		return
	}
	if kind == repostore.Config {
		if be.files.IsThere() == false { return }
		name , name_err := repostore.NewName( "config" , "config" )
		if name_err != nil { return be.failed( "reading" , file_type , name_err ) }
		size , size_err := be.files.Size( name )
		if size_err != nil { return be.failed( "reading" , file_type , size_err ) }
		return fn( backend.FileInfo{ Size: int64( size ) , Name: "config" } )
	}
	found , err := be.files.List( kind )
	if err != nil { return be.failed( "listing" , file_type , err ) }
	for _ , entry := range found {
		if err = ctx.Err() ; err != nil { return }
		if err = fn( backend.FileInfo{ Size: int64( entry.Size ) , Name: entry.Name } ) ; err != nil { return }
	}
	return
}

// IsNotExist says the error is of a file that is not there.
func ( be *ReadOnly ) IsNotExist( err error ) ( missing bool ) {
	var refused *refusal.Refusal
	missing = errors.Is( err , fs.ErrNotExist ) || ( errors.As( err , &refused ) && refused.Status == 404 )
	return
}

// IsPermanentError says trying again will not help: the file is not there, or
// is shorter than asked for.
func ( be *ReadOnly ) IsPermanentError( err error ) ( permanent bool ) {
	var refused *refusal.Refusal
	permanent = be.IsNotExist( err ) || errors.Is( err , io.ErrUnexpectedEOF ) || errors.Is( err , ErrReadOnly ) || ( errors.As( err , &refused ) && refused.Status == 400 )
	return
}

// Warmup has nothing to warm: no file is on cold storage here.
func ( be *ReadOnly ) Warmup( ctx context.Context , handles []backend.Handle ) ( warming []backend.Handle , err error ) {
	warming = []backend.Handle{}
	return
}

func ( be *ReadOnly ) WarmupWait( ctx context.Context , handles []backend.Handle ) ( err error ) { return }

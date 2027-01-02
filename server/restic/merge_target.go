package restic

import (
	context "context"
	errors "errors"
	fmt "fmt"
	io "io"
	fs "io/fs"
	os "os"
	filepath "path/filepath"
	sync "sync"
	atomic "sync/atomic"

	repo "resticbrowser/server/repo"
	repostore "resticbrowser/server/repostore"
	backend "resticbrowser/third_party/restic/backend"
	repository "resticbrowser/third_party/restic/repository"
	restic "resticbrowser/third_party/restic/restic"
)

// target is a repo that is written to, as restic's code sees it: files are
// added through repostore, and the snapshots of unfinished steps are kept in
// this app's own folder.
type target struct {
	*repo.ReadOnly
	files *repo.Files
	// aside is where the snapshots of steps are.
	aside string
	// is_final says snapshots go into the repo.
	is_final atomic.Bool
	// reads_back has every pack read back from where it is before it counts as
	// saved, so no index names one that is not right.
	reads_back bool
	// wrote is told how much was added.
	wrote func( bytes uint64 )

	mutex sync.Mutex
	last  string
	// first_problem is why a file was not added, in words for the owner.
	first_problem error
}

var _ backend.Backend = &target{}

func newTarget( files *repo.Files , aside string , wrote func( bytes uint64 ) ) ( be *target ) {
	be = &target{ ReadOnly: repo.NewReadOnly( files ) , files: files , aside: aside , wrote: wrote }
	return
}

// unlockTarget opens it to be written to. The index is not loaded yet.
func unlockTarget( be *target , password repo.Password , cache string ) ( opened *repository.Repository , err error ) {
	opened , err = repo.Unlock( be , password , cache )
	return
}

// makeFinal says that from here on snapshots are really made.
func ( be *target ) makeFinal() { be.is_final.Store( true ) }

// lastSnapshot is the one written last.
func ( be *target ) lastSnapshot() ( id string ) {
	be.mutex.Lock()
	defer be.mutex.Unlock()
	id = be.last
	return
}

// problem is why a file was not added, if one was not.
func ( be *target ) problem() ( err error ) {
	be.mutex.Lock()
	defer be.mutex.Unlock()
	err = be.first_problem
	return
}

func ( be *target ) hold( id string , from io.Reader ) ( err error ) {
	if err = os.MkdirAll( be.aside , 0o700 ); err != nil { return }
	part := filepath.Join( be.aside , "part" )
	file , err := os.OpenFile( part , os.O_WRONLY | os.O_CREATE | os.O_TRUNC , 0o600 )
	if err != nil { return }
	_ , err = io.Copy( file , from )
	if err == nil { err = file.Sync() }
	if close_err := file.Close(); err == nil { err = close_err }
	if err == nil { err = os.Rename( part , filepath.Join( be.aside , id ) ) }
	return
}

// Save adds one file to the repo, or keeps the snapshot of a step.
func ( be *target ) Save( ctx context.Context , handle backend.Handle , from backend.RewindReader ) ( err error ) {
	if err = ctx.Err(); err != nil { return }
	folder := ""
	switch handle.Type {
	case backend.PackFile: folder = "data"
	case backend.IndexFile: folder = "index"
	case backend.SnapshotFile: folder = "snapshots"
	default:
		err = errors.New( "no such file is added here" )
		return
	}
	if handle.Type == backend.SnapshotFile {
		be.mutex.Lock()
		be.last = handle.Name
		be.mutex.Unlock()
		if be.is_final.Load() == false {
			if err = be.hold( handle.Name , from ); err != nil { err = fmt.Errorf( "keeping a step: %w" , err ) }
			return
		}
	}
	if err = be.add( folder , handle.Name , from ); err != nil {
		be.mutex.Lock()
		if be.first_problem == nil { be.first_problem = err }
		be.mutex.Unlock()
	}
	return
}

func ( be *target ) add( folder string , id string , from io.Reader ) ( err error ) {
	name , err := repostore.NewName( folder , id )
	if err != nil { return }
	added , err := be.files.Add( name , from , func() error { return nil } )
	if err != nil { return }
	if be.reads_back && folder == "data" {
		sound , read_err := be.files.IsSound( name )
		if read_err != nil { return read_err }
		if sound == false { return errors.New( "what was written does not read back right: is the drive all right?" ) }
	}
	if added.Known == false { be.wrote( added.Size ) }
	return
}

// List has the snapshots of steps too.
func ( be *target ) List( ctx context.Context , file_type backend.FileType , fn func( info backend.FileInfo ) error ) ( err error ) {
	if err = be.ReadOnly.List( ctx , file_type , fn ); err != nil || file_type != backend.SnapshotFile { return }
	held , _ := os.ReadDir( be.aside )
	for _ , entry := range held {
		if _ , id_err := restic.ParseID( entry.Name() ); id_err != nil { continue }
		facts , facts_err := entry.Info()
		if facts_err != nil { continue }
		if err = fn( backend.FileInfo{ Name: entry.Name() , Size: facts.Size() } ); err != nil { return }
	}
	return
}

func ( be *target ) Stat( ctx context.Context , handle backend.Handle ) ( info backend.FileInfo , err error ) {
	if handle.Type == backend.SnapshotFile {
		if facts , held_err := os.Stat( filepath.Join( be.aside , handle.Name ) ); held_err == nil {
			info = backend.FileInfo{ Name: handle.Name , Size: facts.Size() }
			return
		}
	}
	info , err = be.ReadOnly.Stat( ctx , handle )
	return
}

func ( be *target ) Load( ctx context.Context , handle backend.Handle , length int , offset int64 , fn func( from io.Reader ) error ) ( err error ) {
	if handle.Type == backend.SnapshotFile {
		file , held_err := os.Open( filepath.Join( be.aside , handle.Name ) )
		if held_err == nil {
			defer file.Close()
			if _ , err = file.Seek( offset , io.SeekStart ); err != nil { return }
			var from io.Reader = file
			if length > 0 { from = io.LimitReader( file , int64( length ) ) }
			err = fn( from )
			return
		}
		if errors.Is( held_err , fs.ErrNotExist ) == false { return held_err }
	}
	err = be.ReadOnly.Load( ctx , handle , length , offset , fn )
	return
}

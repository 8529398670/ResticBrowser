package repostore

import (
	hex "encoding/hex"
	errors "errors"
	fmt "fmt"
	io "io"
	fs "io/fs"
	os "os"
	sha256 "crypto/sha256"
	disk "resticbrowser/server/disk"
	encryption "resticbrowser/server/encryption"
	refusal "resticbrowser/server/refusal"
	filepath "path/filepath"
	runtime "runtime"
)

func join( parts ...string ) ( path string ) {
	path = filepath.Join( parts... )
	return
}

// syncFolder has the folder itself on the drive. Not every file system can sync
// a folder, and exFAT is one, so it is not an error; and Windows cannot open one.
func syncFolder( folder string ) {
	if runtime.GOOS == "windows" { return }
	handle , err := os.Open( folder )
	if err != nil { return }
	_ = handle.Sync()
	handle.Close()
}

// Add adds one file, whole and with the hash of its name, or nothing. A file
// that is there is never replaced. allow is asked once it is all here, right
// before it counts: an upload can take long enough for things to change.
func Add( repo string , name Name , from io.Reader , allow func() error ) ( added Added , err error ) {
	var free *uint64
	if free_bytes , _ , space_err := disk.Space( repo ); space_err == nil { free = &free_bytes }
	return addWith( repo , name , from , free , allow )
}

func addWith( repo string , name Name , from io.Reader , free *uint64 , allow func() error ) ( added Added , err error ) {
	if err = name.Kind.CheckAddable(); err != nil { return }
	// A lock is a few hundred bytes, and lets a full drive say what is wrong.
	if name.Kind != Lock && free != nil && *free < Headroom {
		err = tooBig( "the drive with this repo is almost full" )
		return
	}
	// restic makes all of a repo's folders at its start, but for a drive that
	// was copied without its empty ones. The repo itself has to be there.
	if facts , stat_err := os.Stat( join( repo , "config" ) ); stat_err != nil || facts.Mode().IsRegular() == false {
		err = refusal.Unavailable( "the drive with this repo is not connected" )
		return
	}
	return receive( repo , name , from , MostBytes , allow )
}

// Held is a file that is here whole, and has the hash of its name, but does not
// count yet. Close it: that removes the file, unless it was placed.
type Held struct {
	// Path is where the file is, aside.
	Path string
	Size uint64
	done bool
}

// Close removes the file, unless Placed was called. Calling it again is fine.
func ( held *Held ) Close() {
	if held.done { return }
	held.done = true
	_ = os.Remove( held.Path )
}

// Placed says the file has been moved into place, so Close leaves it alone.
func ( held *Held ) Placed() {
	held.done = true
}

// Hold takes all of an upload into a file aside in folder, and checks it has
// the hash of its name. It is gone when the Held is closed.
func Hold( folder string , name Name , from io.Reader , most uint64 ) ( held *Held , err error ) {
	if err = os.MkdirAll( folder , 0o777 ); err != nil {
		err = fmt.Errorf( "making %s: %w" , folder , err )
		return
	}
	aside := join( folder , name.id + unfinished + encryption.GenerateURLToken( 6 ) )
	file , err := os.OpenFile( aside , os.O_WRONLY | os.O_CREATE | os.O_EXCL , 0o666 )
	if err != nil {
		err = fmt.Errorf( "writing %s: %w" , aside , err )
		return
	}
	made := &Held{ Path: aside }
	defer func() {
		if err != nil {
			file.Close()
			made.Close()
		}
	}()
	hash := sha256.New()
	buffer := make( []byte , piece )
	for {
		count , read_err := from.Read( buffer )
		if count > 0 {
			made.Size += uint64( count )
			if made.Size > most {
				err = tooBig( "the file is larger than any in a repo" )
				return
			}
			hash.Write( buffer[ :count ] )
			if _ , err = file.Write( buffer[ :count ] ); err != nil {
				err = fmt.Errorf( "writing %s: %w" , aside , err )
				return
			}
		}
		if read_err == io.EOF { break }
		// A sender that stops half way is their trouble, not a failure here.
		if read_err != nil {
			err = refusal.Invalid( "the upload was cut short" )
			return
		}
	}
	if hex.EncodeToString( hash.Sum( nil ) ) != name.id {
		err = refusal.Invalid( "the file does not have the hash it is named by" )
		return
	}
	if err = file.Sync(); err != nil { return }
	file.Close()
	held = made
	return
}

func receive( repo string , name Name , from io.Reader , most uint64 , allow func() error ) ( added Added , err error ) {
	folder := name.folder( repo )
	held , err := Hold( folder , name , from , most )
	if err != nil { return }
	defer held.Close()
	path := name.path( repo )
	leave := Enter( path )
	defer leave()
	facts , err := os.Lstat( path )
	switch {
	case err == nil && facts.Mode().IsRegular() && uint64( facts.Size() ) == held.Size:
		added = Added{ Known: true }
		return
	case err == nil:
		err = refusal.Conflict( "the repo has another file by this name" )
		return
	case errors.Is( err , fs.ErrNotExist ):
		err = nil
	default:
		return
	}
	if err = allow(); err != nil { return }
	if err = os.Rename( held.Path , path ); err != nil {
		err = fmt.Errorf( "placing %s: %w" , path , err )
		return
	}
	held.Placed()
	syncFolder( folder )
	added = Added{ Size: held.Size }
	return
}

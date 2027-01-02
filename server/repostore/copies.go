package repostore

import (
	bytes "bytes"
	sha256 "crypto/sha256"
	hex "encoding/hex"
	errors "errors"
	fmt "fmt"
	io "io"
	fs "io/fs"
	os "os"
	disk "resticbrowser/server/disk"
	refusal "resticbrowser/server/refusal"
	strings "strings"
)

// Whole gives the content of a file, and says whether it has the hash of its
// name. Content is nil when it does not.
func Whole( repo string , name Name ) ( content []byte , sound bool , err error ) {
	path := name.path( repo )
	read , err := os.ReadFile( path )
	if err != nil {
		err = fmt.Errorf( "reading %s: %w" , path , err )
		return
	}
	sum := sha256.Sum256( read )
	if hex.EncodeToString( sum[ : ] ) == name.id {
		content = read
		sound = true
	}
	return
}

// IsSound reads a file back from the drive, and says whether it has the hash of
// its name.
func IsSound( repo string , name Name ) ( sound bool , err error ) {
	path := name.path( repo )
	file , err := os.Open( path )
	if err != nil {
		err = fmt.Errorf( "reading %s: %w" , path , err )
		return
	}
	defer file.Close()
	disk.ForgetCached( file )
	hash := sha256.New()
	buffer := make( []byte , piece )
	for {
		count , read_err := file.Read( buffer )
		hash.Write( buffer[ :count ] )
		if read_err == io.EOF { break }
		if read_err != nil {
			err = fmt.Errorf( "reading %s: %w" , path , read_err )
			return
		}
	}
	sound = hex.EncodeToString( hash.Sum( nil ) ) == name.id
	return
}

// AddToCopy adds a file to a copy that has no config yet, so is no repo to anyone.
func AddToCopy( copy string , name Name , content []byte ) ( err error ) {
	// Never made here: with its drive gone, it would be on whatever is below.
	if facts , stat_err := os.Stat( copy ); stat_err != nil || facts.IsDir() == false {
		err = refusal.Unavailable( "the new drive is not connected" )
		return
	}
	if free , _ , space_err := disk.Space( copy ); space_err == nil && free < Headroom {
		err = tooBig( "the new drive is almost full" )
		return
	}
	_ , err = receive( copy , name , bytes.NewReader( content ) , ^uint64( 0 ) , func() error { return nil } )
	return
}

// AddConfig makes a repo of a copy that has all of its files.
func AddConfig( copy string , content []byte ) ( err error ) {
	for _ , kind := range [ ]Kind{ Data , Index , Snapshot , Key , Lock } {
		if err = os.MkdirAll( join( copy , kind.Folder() ) , 0o777 ); err != nil { return }
	}
	aside , path := join( copy , "config" + unfinished ) , join( copy , "config" )
	file , err := os.OpenFile( aside , os.O_WRONLY | os.O_CREATE | os.O_TRUNC , 0o666 )
	if err != nil {
		err = fmt.Errorf( "writing %s: %w" , aside , err )
		return
	}
	defer file.Close()
	if _ , err = file.Write( content ); err != nil { return }
	if err = file.Sync(); err != nil { return }
	disk.ForgetCached( file )
	read , err := os.ReadFile( aside )
	if err != nil { return }
	if bytes.Equal( read , content ) == false {
		err = errors.New( "the config did not read back as it was written" )
		return
	}
	// Closed before the rename, which Windows would refuse otherwise.
	if err = file.Close(); err != nil { return }
	if err = os.Rename( aside , path ); err != nil { return }
	syncFolder( copy )
	return
}

// RemoveFromCopy removes one file of a copy that is not the repo.
func RemoveFromCopy( copy string , name Name ) ( err error ) {
	path := name.path( copy )
	if remove_err := os.Remove( path ); remove_err != nil && errors.Is( remove_err , fs.ErrNotExist ) == false {
		err = fmt.Errorf( "deleting %s: %w" , path , remove_err )
	}
	return
}

// below lists a folder, or nothing where it cannot be read.
func below( folder string ) ( entries []fs.DirEntry ) {
	entries , _ = os.ReadDir( folder )
	return
}

// RemoveFolders removes the folders of a copy whose files are gone, and what
// uploads left in them. A folder with anything else in it stays: it answers how
// many such files there are.
func RemoveFolders( copy string ) ( left uint64 , err error ) {
	folders := []string{ copy }
	for _ , word := range [ ]string{ "keys" , "snapshots" , "index" , "locks" , "data" } { folders = append( folders , join( copy , word ) ) }
	for _ , entry := range below( join( copy , "data" ) ) {
		name := entry.Name()
		if len( name ) == 2 && isHex( name ) && entry.IsDir() { folders = append( folders , join( copy , "data" , name ) ) }
	}
	for index := len( folders ) - 1 ; index >= 0 ; index-- {
		folder := folders[ index ]
		for _ , entry := range below( folder ) {
			id , _ , found := strings.Cut( entry.Name() , unfinished )
			if found && ( IsID( id ) || id == "config" ) {
				if err = os.Remove( join( folder , entry.Name() ) ); err != nil { return }
			}
		}
		// It fails for one that is not empty.
		_ = os.Remove( folder )
	}
	left = countFiles( copy )
	return
}

func isHex( text string ) ( is_hex bool ) {
	for index := 0 ; index < len( text ) ; index++ {
		character := text[ index ]
		if ( character < '0' || character > '9' ) && ( character < 'a' || character > 'f' ) && ( character < 'A' || character > 'F' ) { return }
	}
	is_hex = true
	return
}

func countFiles( folder string ) ( count uint64 ) {
	for _ , entry := range below( folder ) {
		if entry.IsDir() {
			count += countFiles( join( folder , entry.Name() ) )
		} else {
			count++
		}
	}
	return
}

// RemoveLock removes a lock. The caller has checked that this run made it.
func RemoveLock( repo string , name Name ) ( err error ) {
	if name.Kind != Lock {
		err = refusal.Invalid( "only a lock can be removed" )
		return
	}
	if remove_err := os.Remove( name.path( repo ) ); remove_err != nil && errors.Is( remove_err , fs.ErrNotExist ) == false { err = remove_err }
	return
}

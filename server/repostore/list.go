package repostore

import (
	errors "errors"
	fmt "fmt"
	io "io"
	fs "io/fs"
	os "os"
	refusal "resticbrowser/server/refusal"
)

// Entry is the name and size of one file of a repo.
type Entry struct {
	Name string
	Size uint64
}

// List gives the names and sizes of a repo's files of one kind.
func List( repo string , kind Kind ) ( found []Entry , err error ) {
	found = []Entry{}
	top := join( repo , kind.Folder() )
	switch kind {
	case Config:
		found = nil
		err = refusal.Invalid( "a repo has one config" )
	case Data:
		entries , read_err := os.ReadDir( top )
		if read_err != nil {
			found = nil
			err = fmt.Errorf( "listing %s: %w" , top , read_err )
			return
		}
		for _ , entry := range entries {
			if entry.IsDir() == false { continue }
			if err = listFolder( join( top , entry.Name() ) , &found ); err != nil { found = nil ; return }
		}
	default:
		if err = listFolder( top , &found ); err != nil { found = nil }
	}
	return
}

func listFolder( folder string , found *[]Entry ) ( err error ) {
	entries , err := os.ReadDir( folder )
	if err != nil {
		err = fmt.Errorf( "listing %s: %w" , folder , err )
		return
	}
	for _ , entry := range entries {
		name := entry.Name()
		if IsID( name ) == false { continue }
		// A lock can go between the listing and the look at it.
		facts , info_err := entry.Info()
		if info_err != nil {
			if errors.Is( info_err , fs.ErrNotExist ) { continue }
			err = info_err
			return
		}
		*found = append( *found , Entry{ Name: name , Size: uint64( facts.Size() ) } )
	}
	return
}

// missing says a file is not there as a 404, and leaves any other trouble as it is.
func missing( err error ) ( out error ) {
	out = err
	if errors.Is( err , fs.ErrNotExist ) { out = refusal.NotFound( "the repo has no such file" ) }
	return
}

// Size is the size of a file.
func Size( repo string , name Name ) ( size uint64 , err error ) {
	facts , err := os.Stat( name.path( repo ) )
	if err != nil { err = missing( err ) ; return }
	size = uint64( facts.Size() )
	return
}

// Part is a part of a file being read. Close it when done.
type Part struct {
	// Size is how many bytes it gives.
	Size   uint64
	file   *os.File
	reader io.Reader
}

func ( part *Part ) Read( into []byte ) ( count int , err error ) {
	return part.reader.Read( into )
}

// Close lets go of the file.
func ( part *Part ) Close() ( err error ) {
	return part.file.Close()
}

// Read opens a part of a file: from offset, and length bytes or the rest.
func Read( repo string , name Name , offset uint64 , length *uint64 ) ( part *Part , err error ) {
	file , err := os.Open( name.path( repo ) )
	if err != nil { err = missing( err ) ; return }
	facts , err := file.Stat()
	if err != nil { file.Close() ; return }
	size := uint64( facts.Size() )
	end := size
	in_range := true
	if length != nil {
		end = offset + *length
		in_range = end >= offset
	}
	if in_range == false || end > size || offset > end {
		file.Close()
		err = refusal.Invalid( "the file is shorter than that" )
		return
	}
	take := size - offset
	if length != nil { take = *length }
	if _ , err = file.Seek( int64( offset ) , io.SeekStart ); err != nil { file.Close() ; return }
	part = &Part{ Size: take , file: file , reader: io.LimitReader( file , int64( take ) ) }
	return
}

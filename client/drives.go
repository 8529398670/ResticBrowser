package main

import (
	errors "errors"
	fmt "fmt"
	os "os"
	filepath "path/filepath"
	runtime "runtime"
	sort "sort"
	strconv "strconv"
	strings "strings"
	syscall "syscall"
	utf8 "unicode/utf8"

	wire "resticbrowser/server/wire"
)

// mostFolders is how many folders one look answers.
const mostFolders = 1000

// privacy is what to say when macOS does not let restic-client read a folder.
const privacy = "macOS does not let restic-client read this. On that Mac, open System Settings, " +
	"Privacy & Security, Full Disk Access, and switch restic-client on."

// junk is what systems keep on drives for themselves. It is never backed up.
var junk = []string{
	"$RECYCLE.BIN" ,
	"System Volume Information" ,
	".Trashes" ,
	".Spotlight-V100" ,
	".fseventsd" ,
	".TemporaryItems" ,
	".DocumentRevisions-V100" ,
	".DS_Store" ,
	"Thumbs.db" ,
	"desktop.ini" ,
}

// errMissing is why a task cannot run now.
var errMissing = errors.New( "missing" )

// FindFolder is where a task's folder is now.
func FindFolder( task *wire.Task , drives []wire.Drive ) ( folder string , err error ) {
	if task.Drive == "" {
		// A network folder that is not mounted leaves an empty one in its place,
		// on a drive that does have an id.
		drive , _ , found := wire.Place( drives , task.Path )
		if found == false || drive.ID != "" { return "" , errMissing }
		folder = task.Path
	} else {
		var drive *wire.Drive
		for at := range drives {
			if drives[ at ].ID == task.Drive {
				drive = &drives[ at ]
				break
			}
		}
		if drive == nil { return "" , errMissing }
		folder = filepath.Join( drive.Path , task.Below )
	}
	if facts , statErr := os.Stat( folder ); statErr != nil || facts.IsDir() == false { return "" , errMissing }
	return
}

// Look is the folders in a folder, for someone who picks one.
func Look( path string ) ( listing wire.Listing ) {
	entries , err := os.ReadDir( path )
	if err != nil {
		listing.Problem = explain( err )
		return
	}
	folders := []string{}
	for _ , entry := range entries {
		name := entry.Name()
		if entry.IsDir() && utf8.ValidString( name ) && isJunk( name ) == false { folders = append( folders , name ) }
	}
	sort.SliceStable( folders , func( a int , b int ) bool {
		dotA , dotB := strings.HasPrefix( folders[ a ] , "." ) , strings.HasPrefix( folders[ b ] , "." )
		if dotA != dotB { return dotA == false }
		return strings.ToLower( folders[ a ] ) < strings.ToLower( folders[ b ] )
	} )
	listing.Cut = len( folders ) > mostFolders
	if listing.Cut { folders = folders[ : mostFolders ] }
	listing.Folders = folders
	return
}

// explain says why a folder cannot be listed, as the system words it.
func explain( err error ) ( text string ) {
	// macOS's own guard answers EPERM. An ordinary refusal is EACCES.
	if runtime.GOOS == "darwin" && errors.Is( err , syscall.EPERM ) { return privacy }
	var path *os.PathError
	if errors.As( err , &path ) { err = path.Err }
	var number syscall.Errno
	if errors.As( err , &number ) {
		text = number.Error()
		if text != "" { text = strings.ToUpper( text[ : 1 ] ) + text[ 1 : ] }
		text = fmt.Sprintf( "%s (os error %d)" , text , uintptr( number ) )
		return
	}
	text = err.Error()
	return
}

func isJunk( name string ) ( result bool ) {
	for _ , each := range junk {
		if strings.EqualFold( each , name ) && isASCII( name ) { return true }
	}
	return
}

func isASCII( text string ) ( result bool ) {
	for at := 0; at < len( text ); at++ {
		if text[ at ] >= 0x80 { return }
	}
	result = true
	return
}

// bySize is the id of a drive that has none of its own. It goes by its size,
// which another at the same place seldom shares.
func bySize( totalBytes uint64 ) ( id string ) {
	if totalBytes != 0 { id = "size-" + strconv.FormatUint( totalBytes , 10 ) }
	return
}

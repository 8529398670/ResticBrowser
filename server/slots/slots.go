// Package slots is the numbered folders that drives are mounted in, and the
// repos on those drives.
package slots

import (
	io "io"
	os "os"
	filepath "path/filepath"
	sort "sort"
	strconv "strconv"
	strings "strings"

	config "resticbrowser/server/config"
	disk "resticbrowser/server/disk"
	encryption "resticbrowser/server/encryption"
	refusal "resticbrowser/server/refusal"
)

const (
	// ContainerSlots is where docker/run.sh mounts the slots folder.
	ContainerSlots = "/slots"
	// Count is how many slots there are.
	Count = 10
	// Depth is how far below a slot a repo is looked for.
	Depth = 4
	// mostFolders is how many folders one search opens. Folders near the top come first.
	mostFolders = 5000
	// configLimit: a repo's config file is a few hundred bytes.
	configLimit = 64 * 1024
)

// OnDrive is a repo on a drive in a slot.
type OnDrive struct {
	Slot uint32
	// Path is below the slots folder: 1/backups/photos.
	Path        string
	Folder      string
	Fingerprint string
}

// Slot is a slot with something in it.
type Slot struct {
	Number uint32
	// Writable says the drive could be written to from here.
	Writable bool
	// TakesRepos says a repo can be made on it. Unlike Writable it is also
	// right outside the container.
	TakesRepos bool
	FreeBytes  *uint64
}

// Drives is what Look found.
type Drives struct {
	Slots []Slot
	Repos []OnDrive
	// Cut says there were too many folders to look in all of them.
	Cut bool
}

// ValidRoot says text is docker.slots_dir as the config may have it.
func ValidRoot( text string ) ( valid bool ) {
	if text == "" { valid = true ; return }
	starts := strings.HasPrefix( text , "/" ) || strings.HasPrefix( text , "~/" )
	valid = starts && len( strings.TrimRight( text , "/" ) ) > 1 && strings.ContainsAny( text , ":\n\r\t" ) == false
	return
}

// Root is the slots folder as this process sees it.
func Root( cfg *config.Config ) ( root string , ok bool ) {
	named := cfg.Docker.SlotsDir
	if named == "" { return }
	if config.InContainer() {
		root , ok = ContainerSlots , true
		return
	}
	if rest , is_home := strings.CutPrefix( named , "~/" ) ; is_home {
		home , err := os.UserHomeDir()
		if err != nil || home == "" { return }
		root , ok = filepath.Join( home , rest ) , true
		return
	}
	root , ok = named , true
	return
}

// Fingerprint is what tells one repo from another without its password: every
// repo's config file is sealed under a key and a nonce of its own.
func Fingerprint( folder string ) ( fingerprint string , ok bool ) {
	file := filepath.Join( folder , "config" )
	facts , err := os.Lstat( file )
	if err != nil || facts.Mode().IsRegular() == false || uint64( facts.Size() ) > configLimit { return }
	content , err := os.ReadFile( file )
	if err != nil { return }
	fingerprint , ok = encryption.Sha256Hex( string( content ) ) , true
	return
}

// MayWrite says whether docker/slots.sh mounted the drive a folder is on to be
// written to. Outside the container a drive is the user's own.
func MayWrite( folder string ) ( may bool ) {
	if config.InContainer() == false { may = true ; return }
	below , inside := strings.CutPrefix( filepath.Clean( folder ) , ContainerSlots + "/" )
	if inside == false { return }
	number , _ , _ := strings.Cut( below , "/" )
	if number == "" { return }
	may = isFile( filepath.Join( ContainerSlots , ".writable-" + number ) )
	return
}

// Writable refuses a folder that nothing can be added to.
func Writable( folder string ) ( err error ) {
	read_only , known := disk.IsReadOnly( folder )
	if ( known && read_only ) || MayWrite( folder ) == false {
		err = refusal.Conflict( "this drive is mounted read-only: docker/slots.sh mounts it with --writable" )
	}
	return
}

// isFile follows links, as a file check does.
func isFile( path string ) ( is_file bool ) {
	facts , err := os.Stat( path )
	is_file = err == nil && facts.Mode().IsRegular()
	return
}

func isRealFolder( path string ) ( is_folder bool ) {
	facts , err := os.Lstat( path )
	is_folder = err == nil && facts.IsDir()
	return
}

func looksLikeARepo( folder string ) ( looks bool ) {
	if isFile( filepath.Join( folder , "config" ) ) == false { return }
	for _ , name := range [ ]string{ "keys" , "snapshots" , "index" , "data" } {
		if isRealFolder( filepath.Join( folder , name ) ) == false { return }
	}
	looks = true
	return
}

// hasDrive: an empty folder is a slot without a drive, unless docker/slots.sh
// mounted a new one there to be written to. Only in the container is there a
// mark of it.
func hasDrive( is_empty bool , takes_repos bool , in_container bool ) ( has bool ) {
	has = is_empty == false || ( in_container && takes_repos )
	return
}

// holdsNothing says a folder holds nothing at all. readable is false for one
// that cannot be opened.
func holdsNothing( folder string ) ( nothing bool , readable bool ) {
	file , err := os.Open( folder )
	if err != nil { return }
	defer file.Close()
	readable = true
	_ , err = file.Readdirnames( 1 )
	nothing = err == io.EOF
	return
}

type waiting struct {
	slot   uint32
	depth  int
	folder string
	path   string
}

// Look looks for repos in every slot. Links are not followed, so nothing
// outside the slots folder is ever found.
func Look( root string ) ( found Drives ) {
	found.Slots , found.Repos = []Slot{} , []OnDrive{}
	queue := []waiting{}
	in_container := config.InContainer()
	for number := uint32( 1 ) ; number <= Count ; number++ {
		folder := filepath.Join( root , strconv.FormatUint( uint64( number ) , 10 ) )
		if isRealFolder( folder ) == false { continue }
		nothing , readable := holdsNothing( folder )
		if readable == false { continue }
		read_only , known := disk.IsReadOnly( folder )
		takes_repos := ( known && read_only ) == false && MayWrite( folder )
		if hasDrive( nothing , takes_repos , in_container ) == false { continue }
		// Outside the container the drive is the user's own, writable as ever.
		slot := Slot{ Number: number , Writable: in_container && known && read_only == false , TakesRepos: takes_repos }
		if free , _ , err := disk.Space( folder ) ; err == nil { slot.FreeBytes = &free }
		found.Slots = append( found.Slots , slot )
		queue = append( queue , waiting{ slot: number , folder: folder , path: strconv.FormatUint( uint64( number ) , 10 ) } )
	}
	opened := 0
	for len( queue ) > 0 {
		next := queue[ 0 ]
		queue = queue[ 1: ]
		if looksLikeARepo( next.folder ) {
			if fingerprint , ok := Fingerprint( next.folder ) ; ok {
				found.Repos = append( found.Repos , OnDrive{ Slot: next.slot , Path: next.path , Folder: next.folder , Fingerprint: fingerprint } )
			}
			continue
		}
		if next.depth == Depth { continue }
		if opened == mostFolders { found.Cut = true ; break }
		opened++
		// A folder that cannot be read has what was read before the trouble.
		entries , _ := os.ReadDir( next.folder )
		for _ , entry := range entries {
			name := entry.Name()
			// What systems keep for themselves: .Trashes, $RECYCLE.BIN.
			if strings.HasPrefix( name , "." ) || strings.HasPrefix( name , "$" ) || entry.IsDir() == false { continue }
			queue = append( queue , waiting{ slot: next.slot , depth: next.depth + 1 , folder: filepath.Join( next.folder , name ) , path: next.path + "/" + name } )
		}
	}
	sort.SliceStable( found.Repos , func( a int , b int ) ( less bool ) {
		if found.Repos[ a ].Slot != found.Repos[ b ].Slot { return found.Repos[ a ].Slot < found.Repos[ b ].Slot }
		return found.Repos[ a ].Path < found.Repos[ b ].Path
	} )
	return
}

// Mounts changes when a drive is mounted or unmounted. Reading it wakes no
// drive. Empty where the system has no such list.
func Mounts( root string ) ( mounts string ) {
	below := " " + root + "/"
	raw , err := os.ReadFile( "/proc/self/mountinfo" )
	if err != nil { return }
	lines := []string{}
	for _ , line := range strings.Split( string( raw ) , "\n" ) {
		if strings.Contains( line , below ) { lines = append( lines , line ) }
	}
	mounts = strings.Join( lines , "\n" )
	return
}

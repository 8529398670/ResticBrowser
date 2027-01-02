package restic

// How much room each repo takes on its drive. Counting wakes the drive, so a
// repo is only counted again when it has changed.

import (
	io "io"
	os "os"
	filepath "path/filepath"
	sync "sync"
	atomic "sync/atomic"
	time "time"
)

// sizeFolder is the date and the number of entries of one folder that every
// change to a repo touches.
type sizeFolder struct {
	has_date bool
	modified time.Time
	count    int
}

// sizeStamp is the index and the snapshots folders. A copy can keep the dates,
// and then the counts tell.
type sizeStamp [2]sizeFolder

func ( stamp sizeStamp ) equals( other sizeStamp ) ( same bool ) {
	same = true
	for at := range stamp {
		one , two := stamp[ at ] , other[ at ]
		if one.has_date != two.has_date || one.count != two.count || one.modified.Equal( two.modified ) == false { same = false }
	}
	return
}

type sizeKnown struct {
	stamp sizeStamp
	bytes uint64
}

// Sizes is what each repo takes on its drive.
type Sizes struct {
	mu    sync.Mutex
	known map[string]sizeKnown
}

// Of is the bytes of a repo when it was counted last.
func ( sizes *Sizes ) Of( repo string ) ( bytes uint64 , counted bool ) {
	sizes.mu.Lock()
	defer sizes.mu.Unlock()
	found , counted := sizes.known[ repo ]
	bytes = found.bytes
	return
}

// Refresh counts the repos that changed, and answers how many. What is gone is
// kept: its drive may come back. stop may be nil.
func ( sizes *Sizes ) Refresh( repos []string , stop *atomic.Bool ) ( counted int ) {
	for _ , repo := range repos {
		stamp , ok := sizeStampOf( repo )
		if ok == false { continue }
		sizes.mu.Lock()
		old , has := sizes.known[ repo ]
		sizes.mu.Unlock()
		if has && old.stamp.equals( stamp ) { continue }
		bytes , ok := sizeCount( repo , stop )
		if ok == false { continue }
		sizes.mu.Lock()
		if sizes.known == nil { sizes.known = map[string]sizeKnown{} }
		sizes.known[ repo ] = sizeKnown{ stamp: stamp , bytes: bytes }
		sizes.mu.Unlock()
		counted++
	}
	return
}

func sizeStampOf( repo string ) ( stamp sizeStamp , ok bool ) {
	for at , name := range []string{ "index" , "snapshots" } {
		folder := filepath.Join( repo , name )
		facts , err := os.Stat( folder )
		if err != nil { return }
		// A date that cannot be read is no date, as the folder is still there.
		stamp[ at ].has_date , stamp[ at ].modified = true , facts.ModTime()
		file , err := os.Open( folder )
		if err != nil { return }
		names , _ := file.Readdirnames( -1 )
		file.Close()
		stamp[ at ].count = len( names )
	}
	ok = true
	return
}

// sizeCount is nothing when it was stopped or could not read all of it.
func sizeCount( repo string , stop *atomic.Bool ) ( total uint64 , ok bool ) {
	folders := []string{ repo }
	for len( folders ) > 0 {
		folder := folders[ len( folders ) - 1 ]
		folders = folders[ :len( folders ) - 1 ]
		if stop != nil && stop.Load() { return }
		file , err := os.Open( folder )
		if err != nil { return }
		entries , err := file.ReadDir( -1 )
		file.Close()
		if err != nil && err != io.EOF { return }
		for _ , entry := range entries {
			// A file that restic has just deleted counts for nothing.
			facts , err := entry.Info()
			if err != nil { continue }
			if facts.IsDir() {
				folders = append( folders , filepath.Join( folder , entry.Name() ) )
			} else if facts.Mode().IsRegular() {
				total += uint64( facts.Size() )
			}
		}
	}
	ok = true
	return
}

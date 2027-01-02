package restic

// A scratch folder for making or unpacking a map, and the private folders a
// map is made of.

import (
	fmt "fmt"
	os "os"
	filepath "path/filepath"

	encryption "resticbrowser/server/encryption"
)

// mapScratch is the folder `<parent>/<prefix>-<random>`, which is removed with
// everything in it by remove.
type mapScratch struct {
	path string
}

// newMapScratch makes a private folder.
func newMapScratch( parent string , prefix string ) ( scratch *mapScratch , err error ) {
	path := filepath.Join( parent , prefix + "-" + encryption.GenerateURLToken( 6 ) )
	if err = mapPrivateDir( path ); err != nil { return }
	scratch = &mapScratch{ path: path }
	return
}

// remove takes the folder away. What is not there is not an error.
func ( scratch *mapScratch ) remove() {
	_ = os.RemoveAll( scratch.path )
}

// mapPrivateDir makes a folder, and the ones above it that are missing, that
// only this user can enter.
func mapPrivateDir( folder string ) ( err error ) {
	if err = os.MkdirAll( folder , 0o700 ); err != nil { err = fmt.Errorf( "could not make %s: %w" , folder , err ) }
	return
}

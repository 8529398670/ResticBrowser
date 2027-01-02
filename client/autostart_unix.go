//go:build unix

package main

import (
	os "os"
	filepath "path/filepath"
	syscall "syscall"
)

// writeText writes a file of the system, with its folder.
func writeText( file string , text string ) ( err error ) {
	if err = os.MkdirAll( filepath.Dir( file ) , 0o777 ); err != nil { return }
	err = os.WriteFile( file , []byte( text ) , 0o666 )
	return
}

// Again starts the updated program in place of this one.
func Again( place *Place ) ( err error ) {
	// The lock file closes with this program, and the next one takes it.
	program := place.Program()
	err = syscall.Exec( program , []string{ program , "serve" } , os.Environ() )
	return
}

// StartAutostart starts serving in the background.
func StartAutostart( place *Place ) ( err error ) {
	err = EnableAutostart( place )
	return
}

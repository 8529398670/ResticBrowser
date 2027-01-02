//go:build unix

package main

import (
	os "os"

	unix "golang.org/x/sys/unix"
)

// protect makes the folder this user's alone.
func protect( folder string ) ( err error ) {
	err = os.Chmod( folder , 0o700 )
	return
}

// tryLock takes the lock the way Rust's File::try_lock does: flock.
func tryLock( file *os.File ) ( got bool , err error ) {
	err = unix.Flock( int( file.Fd() ) , unix.LOCK_EX | unix.LOCK_NB )
	switch err {
	case nil:
		got = true
	case unix.EWOULDBLOCK:
		err = nil
	}
	return
}

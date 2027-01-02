package main

import (
	os "os"

	windows "golang.org/x/sys/windows"
)

// protect does nothing: the folder is below this user's own profile.
func protect( folder string ) ( err error ) {
	return
}

// tryLock takes the lock the way Rust's File::try_lock does: LockFileEx over the
// whole file, so a copy of the Rust client and this one lock out each other.
func tryLock( file *os.File ) ( got bool , err error ) {
	over := new( windows.Overlapped )
	err = windows.LockFileEx( windows.Handle( file.Fd() ) , windows.LOCKFILE_EXCLUSIVE_LOCK | windows.LOCKFILE_FAIL_IMMEDIATELY , 0 , 0xFFFFFFFF , 0xFFFFFFFF , over )
	switch err {
	case nil:
		got = true
	case windows.ERROR_LOCK_VIOLATION:
		err = nil
	}
	return
}

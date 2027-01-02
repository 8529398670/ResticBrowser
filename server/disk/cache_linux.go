//go:build linux

package disk

import (
	os "os"

	unix "golang.org/x/sys/unix"
)

// ForgetCached has the system forget what it holds of a file in memory, so that
// reading it reads the drive. The file has to be synced. Only Linux can, and it
// may decline, which is not an error here: the call only gives advice.
func ForgetCached( file *os.File ) {
	_ = unix.Fadvise( int( file.Fd() ) , 0 , 0 , unix.FADV_DONTNEED )
}

//go:build linux

// Package disk says how much room a filesystem has, and whether it may be
// written to. A package of its own only because the system calls differ per
// system, and scripts/build.sh builds for Linux, macOS and Windows.
package disk

import (
	syscall "syscall"
)

// stRdonly is ST_RDONLY: the filesystem is mounted read-only.
const stRdonly = 1

// Space is what the filesystem holding path has: free is what this process may
// use, which leaves out anything reserved for root.
func Space( path string ) ( free uint64 , total uint64 , err error ) {
	var stat syscall.Statfs_t
	if err = syscall.Statfs( path , &stat ); err != nil { return }
	// Block counts are in units of the fundamental block size (f_frsize, as
	// statvfs has it), which is not always the preferred one (f_bsize).
	unit := uint64( stat.Frsize )
	if unit == 0 { unit = uint64( stat.Bsize ) }
	free = mulSaturating( uint64( stat.Bavail ) , unit )
	total = mulSaturating( uint64( stat.Blocks ) , unit )
	return
}

// IsReadOnly says whether path is on a filesystem mounted read-only. known is
// false where the system will not say.
func IsReadOnly( path string ) ( read_only bool , known bool ) {
	var stat syscall.Statfs_t
	if syscall.Statfs( path , &stat ) != nil { return }
	read_only = uint64( stat.Flags ) & stRdonly != 0
	known = true
	return
}

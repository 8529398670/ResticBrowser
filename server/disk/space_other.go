//go:build !windows && !linux

package disk

import (
	syscall "syscall"
)

// mntRdonly is MNT_RDONLY: the filesystem is mounted read-only.
const mntRdonly = 1

// Space is what the filesystem holding path has: free is what this process may
// use, which leaves out anything reserved for root.
func Space( path string ) ( free uint64 , total uint64 , err error ) {
	var stat syscall.Statfs_t
	if err = syscall.Statfs( path , &stat ); err != nil { return }
	// Here the block counts are in f_bsize units, which is also what statvfs
	// reports as f_frsize.
	unit := uint64( stat.Bsize )
	free = mulSaturating( uint64( stat.Bavail ) , unit )
	total = mulSaturating( uint64( stat.Blocks ) , unit )
	return
}

// IsReadOnly says whether path is on a filesystem mounted read-only. known is
// false where the system will not say.
func IsReadOnly( path string ) ( read_only bool , known bool ) {
	var stat syscall.Statfs_t
	if syscall.Statfs( path , &stat ) != nil { return }
	read_only = uint64( stat.Flags ) & mntRdonly != 0
	known = true
	return
}

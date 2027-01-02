package repo

import (
	backend "resticbrowser/third_party/restic/backend"
)

// restic_handle is what restic asks a backend for: the word for the kind, and the name.
func restic_handle( kind string , name string ) ( handle backend.Handle ) {
	types := map[ string ]backend.FileType{
		"data": backend.PackFile , "keys": backend.KeyFile , "locks": backend.LockFile ,
		"snapshots": backend.SnapshotFile , "index": backend.IndexFile , "config": backend.ConfigFile ,
	}
	handle = backend.Handle{ Type: types[ kind ] , Name: name }
	return
}

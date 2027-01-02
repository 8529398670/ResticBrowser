package repostore

import (
	sync "sync"
)

// The files being put in place now, so two uploads of one never cross.
var (
	placing      = map[ string ]bool{}
	placing_lock sync.Mutex
	placed       = sync.NewCond( &placing_lock )
)

// Enter waits until no one else is putting the file at path in place, and then
// is the one that does. Call leave when it is in place or given up. Far repos
// use it with a key that is not a path, such as remote:path.
func Enter( path string ) ( leave func() ) {
	placing_lock.Lock()
	for placing[ path ] { placed.Wait() }
	placing[ path ] = true
	placing_lock.Unlock()
	var once sync.Once
	leave = func() {
		once.Do( func() {
			placing_lock.Lock()
			delete( placing , path )
			placing_lock.Unlock()
			placed.Broadcast()
		})
	}
	return
}

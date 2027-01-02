// Package pace is how fast something goes, and when to tell the pages of it.
package pace

import (
	sync "sync"
	atomic "sync/atomic"
	time "time"
)

const (
	tellEvery = time.Second
	// Speed is how fast it went this long.
	speedOver = 60 * time.Second
)

type mark struct {
	at    time.Time
	bytes uint64
}

// Pace is ready to use as its zero value.
type Pace struct {
	bytes  atomic.Uint64
	mutex  sync.Mutex
	speeds []mark
	told   time.Time
}

func ( pace *Pace ) Add( bytes uint64 ) {
	pace.bytes.Add( bytes )
}

// IsDue says whether it is time to tell the pages, which is not at every file.
func ( pace *Pace ) IsDue() ( due bool ) {
	pace.mutex.Lock()
	defer pace.mutex.Unlock()
	now := time.Now()
	if pace.told.IsZero() == false && now.Sub( pace.told ) < tellEvery { return }
	pace.told = now
	pace.speeds = append( pace.speeds , mark{ at: now , bytes: pace.bytes.Load() } )
	for len( pace.speeds ) > 2 && now.Sub( pace.speeds[ 0 ].at ) > speedOver {
		pace.speeds = pace.speeds[ 1: ]
	}
	due = true
	return
}

// Restart is for when something else begins, at a speed of its own.
func ( pace *Pace ) Restart() {
	pace.mutex.Lock()
	defer pace.mutex.Unlock()
	pace.speeds = nil
}

// Speed is the bytes in a second, or nil while it is not known.
func ( pace *Pace ) Speed() ( speed *uint64 ) {
	pace.mutex.Lock()
	defer pace.mutex.Unlock()
	if len( pace.speeds ) == 0 { return }
	first , last := pace.speeds[ 0 ] , pace.speeds[ len( pace.speeds ) - 1 ]
	seconds := last.at.Sub( first.at ).Seconds()
	if seconds < 1 { return }
	rate := uint64( float64( last.bytes - first.bytes ) / seconds )
	speed = &rate
	return
}

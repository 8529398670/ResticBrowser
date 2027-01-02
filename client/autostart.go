package main

import (
	exec "os/exec"
	time "time"
)

// stopPatience is how long the running copy gets to end.
const stopPatience = 15 * time.Second

// waitUntilGone waits until no copy serves.
func waitUntilGone( place *Place ) ( gone bool ) {
	started := time.Now()
	for time.Since( started ) < stopPatience {
		if held , err := place.Lock(); err == nil && held != nil {
			held.Close()
			return true
		}
		time.Sleep( 200 * time.Millisecond )
	}
	return
}

// worked says whether a command worked. What it says is not shown.
func worked( command *exec.Cmd ) ( ok bool ) {
	ok = command.Run() == nil
	return
}

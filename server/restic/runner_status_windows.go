//go:build windows

package restic

import (
	fmt "fmt"
	os "os"
)

// runnerStatus is how a process ended.
func runnerStatus( state *os.ProcessState ) ( text string ) {
	text = fmt.Sprintf( "exit code: %d" , uint32( state.ExitCode() ) )
	return
}

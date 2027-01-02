//go:build unix

package restic

// How a finished restic is told of in an error text, as Rust's ExitStatus does.

import (
	fmt "fmt"
	os "os"
	syscall "syscall"
)

// runnerSignals names the signals as Rust's ExitStatus does.
var runnerSignals = map[ syscall.Signal ]string{
	1: "SIGHUP" , 2: "SIGINT" , 3: "SIGQUIT" , 4: "SIGILL" , 5: "SIGTRAP" , 6: "SIGABRT" ,
	8: "SIGFPE" , 9: "SIGKILL" , 11: "SIGSEGV" , 13: "SIGPIPE" , 14: "SIGALRM" , 15: "SIGTERM" ,
}

// runnerStatus is how a process ended.
func runnerStatus( state *os.ProcessState ) ( text string ) {
	wait , ok := state.Sys().( syscall.WaitStatus )
	if ok && wait.Signaled() {
		signal := wait.Signal()
		name , known := runnerSignals[ signal ]
		if known == false { name = fmt.Sprintf( "SIG%d" , int( signal ) ) }
		text = fmt.Sprintf( "signal: %d (%s)" , int( signal ) , name )
		if wait.CoreDump() { text += " (core dumped)" }
		return
	}
	text = fmt.Sprintf( "exit status: %d" , state.ExitCode() )
	return
}

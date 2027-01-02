//go:build !windows

package main

import (
	exec "os/exec"
)

// hideWindow has nothing to do where a command has no window.
func hideWindow( command *exec.Cmd ) {
}

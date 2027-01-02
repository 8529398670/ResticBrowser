package main

import (
	exec "os/exec"
	syscall "syscall"
)

// hideWindow has the command open no window of its own.
func hideWindow( command *exec.Cmd ) {
	command.SysProcAttr = &syscall.SysProcAttr{ CreationFlags: 0x08000000 }
}

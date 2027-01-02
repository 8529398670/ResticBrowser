package main

import (
	errors "errors"
	os "os"
	strconv "strconv"
)

// Runs the client whenever this user is signed in: the Run key of the registry
// on Windows. It needs no administrator.

const (
	runKey  = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
	runName = "ResticClient"
)

// EnableAutostart has Windows start the client at each sign in, and starts it.
func EnableAutostart( place *Place ) ( err error ) {
	command := "\"" + place.Program() + "\" start"
	if worked( Quiet( "reg" , "add" , runKey , "/v" , runName , "/t" , "REG_SZ" , "/d" , command , "/f" ) ) == false {
		err = errors.New( "it could not be set to start when you sign in" )
		return
	}
	err = StartAutostart( place )
	return
}

// StartAutostart serves without a window: a program of the terminal would have one.
func StartAutostart( place *Place ) ( err error ) {
	command := Quiet( place.Program() , "serve" )
	if err = command.Start(); err != nil { return }
	err = command.Process.Release()
	return
}

// Again starts the updated program in place of this one.
func Again( place *Place ) ( err error ) {
	err = StartAutostart( place )
	return
}

// DisableAutostart stops the client, and has Windows not start it again.
func DisableAutostart( place *Place ) {
	worked( Quiet( "reg" , "delete" , runKey , "/v" , runName , "/f" ) )
	// Every copy but this one.
	own := "PID ne " + strconv.Itoa( os.Getpid() )
	worked( Quiet( "taskkill" , "/F" , "/T" , "/IM" , "restic-client.exe" , "/FI" , own ) )
	waitUntilGone( place )
}

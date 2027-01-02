package main

import (
	errors "errors"
	fmt "fmt"
	os "os"
	exec "os/exec"
	filepath "path/filepath"
	strings "strings"
)

// Runs the client whenever this user is signed in: systemd on Linux. It needs
// no administrator.

const systemdUnit = "restic-client.service"

func unitFile( place *Place ) ( file string ) {
	file = filepath.Join( place.Home , ".config/systemd/user" , systemdUnit )
	return
}

func systemctl( arguments ...string ) ( ok bool ) {
	ok = worked( exec.Command( "systemctl" , append( []string{ "--user" } , arguments... )... ) )
	return
}

// EnableAutostart has systemd start the client now and at each sign in.
func EnableAutostart( place *Place ) ( err error ) {
	// systemd reads % and \ in a path as its own.
	program := strings.NewReplacer( "\\" , "\\\\" , "%" , "%%" ).Replace( place.Program() )
	text := `[Unit]
Description=Backs up folders to a Restic Browser server

[Service]
ExecStart="` + program + `" serve
Restart=always
RestartSec=30
Nice=10

[Install]
WantedBy=default.target
`
	if err = writeText( unitFile( place ) , text ); err != nil { return }
	if systemctl( "daemon-reload" ) == false || systemctl( "enable" , "--now" , systemdUnit ) == false {
		err = errors.New( "systemd did not start it. Have this run when the computer starts: \"" + program + "\" serve" )
		return
	}
	// Without it, it only runs while this user is signed in.
	if worked( exec.Command( "loginctl" , "enable-linger" ) ) == false {
		fmt.Println( "It runs while you are signed in. For always: sudo loginctl enable-linger \"$USER\"" )
	}
	return
}

// DisableAutostart stops the client, and has systemd not start it again.
func DisableAutostart( place *Place ) {
	systemctl( "disable" , "--now" , systemdUnit )
	os.Remove( unitFile( place ) )
	systemctl( "daemon-reload" )
	waitUntilGone( place )
}

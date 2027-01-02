package main

import (
	errors "errors"
	fmt "fmt"
	os "os"
	exec "os/exec"
	filepath "path/filepath"
	strings "strings"
)

// Runs the client whenever this user is signed in: launchd on a Mac. It needs
// no administrator.

const launchLabel = "org.restic-browser.client"

func launchAgent( place *Place ) ( file string ) {
	file = filepath.Join( place.Home , "Library/LaunchAgents/" + launchLabel + ".plist" )
	return
}

func launchDomain() ( domain string ) {
	domain = fmt.Sprintf( "gui/%d" , os.Getuid() )
	return
}

// EnableAutostart has launchd start the client now and at each sign in.
func EnableAutostart( place *Place ) ( err error ) {
	escape := func( text string ) string {
		return strings.NewReplacer( "&" , "&amp;" , "<" , "&lt;" , ">" , "&gt;" ).Replace( text )
	}
	program := escape( place.Program() )
	text := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>` + launchLabel + `</string>
	<key>ProgramArguments</key><array><string>` + program + `</string><string>serve</string></array>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><true/>
	<key>ThrottleInterval</key><integer>30</integer>
	<key>ProcessType</key><string>Background</string>
	<key>LowPriorityIO</key><true/>
</dict>
</plist>
`
	file := launchAgent( place )
	if err = writeText( file , text ); err != nil { return }
	if worked( exec.Command( "/bin/launchctl" , "bootstrap" , launchDomain() , file ) ) == false {
		err = errors.New( "launchd did not start it. It starts the next time you sign in on this Mac's own screen." )
	}
	return
}

// DisableAutostart stops the client, and has launchd not start it again.
func DisableAutostart( place *Place ) {
	worked( exec.Command( "/bin/launchctl" , "bootout" , launchDomain() + "/" + launchLabel ) )
	os.Remove( launchAgent( place ) )
	waitUntilGone( place )
}

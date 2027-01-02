// The program on a linked computer. It backs folders up to a Restic Browser
// server: the official restic cuts and encrypts here, and this carries the
// pieces there, over SSH or HTTPS.
package main

import (
	errors "errors"
	fmt "fmt"
	os "os"
)

// version is what `--version` says, and what the server's own client says.
const version = "0.1.0"

const usage = `restic-client: backs up folders of this computer to a Restic Browser server.

  restic-client status          what it does, and how the last backups went
  restic-client run <backup>    run a backup now
  restic-client ssh <host>      reach the server through a host of ~/.ssh/config
  restic-client ssh off         reach it over HTTPS
  restic-client uninstall       unlink this computer and remove the program

What is backed up, where to and when is set on the server's Clients screen.`

func main() {
	if err := run( os.Args[ 1 : ] ); err != nil {
		fmt.Fprintln( os.Stderr , err )
		os.Exit( 1 )
	}
}

func run( arguments []string ) ( err error ) {
	place , err := FindPlace()
	if err != nil { return }
	switch {
	case len( arguments ) == 3 && arguments[ 0 ] == "install":
		err = Install( &place , arguments[ 1 ] , arguments[ 2 ] )
	case len( arguments ) == 1 && arguments[ 0 ] == "uninstall":
		err = Uninstall( &place )
	case len( arguments ) == 1 && arguments[ 0 ] == "status":
		err = ShowStatus( &place )
	case len( arguments ) == 2 && arguments[ 0 ] == "run":
		err = RunNow( &place , arguments[ 1 ] )
	case len( arguments ) == 2 && arguments[ 0 ] == "ssh":
		host := arguments[ 1 ]
		if host == "off" { host = "" }
		err = ChooseSSH( &place , host )
	case len( arguments ) == 1 && arguments[ 0 ] == "serve":
		err = Serve( place )
	case len( arguments ) == 1 && arguments[ 0 ] == "start":
		err = StartAutostart( &place )
	case len( arguments ) == 1 && arguments[ 0 ] == "--version":
		fmt.Println( "restic-client " + version )
	case len( arguments ) == 0 || ( len( arguments ) == 1 && ( arguments[ 0 ] == "help" || arguments[ 0 ] == "--help" || arguments[ 0 ] == "-h" ) ):
		fmt.Println( usage )
	default:
		err = errors.New( usage )
	}
	return
}

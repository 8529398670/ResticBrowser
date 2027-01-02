package main

import (
	json "encoding/json"
	fmt "fmt"
	os "os"
	filepath "path/filepath"
	runtime "runtime"
	strings "strings"
	time "time"

	wire "resticbrowser/server/wire"
)

// Hostname is this computer's name.
func Hostname() ( name string ) {
	if runtime.GOOS == "windows" {
		name = os.Getenv( "COMPUTERNAME" )
		return
	}
	name , _ = os.Hostname()
	name = strings.ToValidUTF8( name , "\uFFFD" )
	return
}

// sameFile says two paths lead to the same file, or both to nothing.
func sameFile( one string , other string ) ( same bool ) {
	first , errFirst := filepath.EvalSymlinks( one )
	second , errSecond := filepath.EvalSymlinks( other )
	if errFirst == nil { first , errFirst = filepath.Abs( first ) }
	if errSecond == nil { second , errSecond = filepath.Abs( second ) }
	same = ( errFirst != nil && errSecond != nil ) || ( errFirst == nil && errSecond == nil && first == second )
	return
}

// Install links this computer to a server, and has it back up from now on.
func Install( place *Place , server string , token string ) ( err error ) {
	server , err = CheckServer( server )
	if err != nil { return }
	if err = place.Make(); err != nil { return }
	// Linked to this server before: its backups go on under the new token.
	before , _ := place.Settings()
	settings := Settings{ Server: server , Token: token }
	replaces := ""
	if before.Server == server { replaces = before.Token }
	register := wire.Register{ Hostname: Hostname() , System: system() , Replaces: replaces }
	var linked wire.Registered
	if err = NewLink( &settings ).Ask( "/api/client/register" , &register , &linked ); err != nil { return }
	settings.Token = linked.Token
	settings.Name = linked.Name
	if err = place.Save( &settings ); err != nil { return }

	DisableAutostart( place )
	own , err := os.Executable()
	if err != nil { return }
	if sameFile( own , place.Program() ) == false {
		raw , err := os.ReadFile( own )
		if err != nil { return err }
		if err = Put( raw , place.Program() , "--version" ); err != nil { return err }
	}
	fmt.Println( "Downloading restic..." )
	link := NewLink( &settings )
	about := wire.About{ Hostname: Hostname() , System: system() }
	var orders wire.Orders
	if err = link.Ask( "/api/client/poll" , &wire.Poll{ Seen: 0 , About: about } , &orders ); err != nil { return }
	if err = UpdateRestic( link , place , orders.Restic ); err != nil { return }
	if err = EnableAutostart( place ); err != nil { return }
	fmt.Printf( "\nThis computer is linked to %s as \"%s\".\n" , server , settings.Name )
	fmt.Println( "Next, pick what to back up on its Clients screen." )
	fmt.Printf( "The program is in %s\n" , place.Folder )
	return
}

// Uninstall unlinks this computer and removes what Install put here.
func Uninstall( place *Place ) ( err error ) {
	DisableAutostart( place )
	if settings , err := place.Settings(); err == nil {
		switch _ , left := NewLink( &settings ).Post( "/api/client/leave" , map[ string ]any{} ); {
		case left == nil:
			fmt.Printf( "Unlinked from %s.\n" , settings.Server )
		case statusOf( left ) == 401:
		default:
			fmt.Printf( "The server was not told: %s. Unlink this computer on its Clients screen.\n" , left )
		}
	}
	// Only what this program put there.
	own := []string{ "config.json" , "config.new" , "status.json" , "status.new" , "lock" , "log.txt" , "log.old.txt" , "known_hosts" , "restic.sha256" , "restic.new" }
	for _ , name := range own { os.Remove( filepath.Join( place.Folder , name ) ) }
	for _ , file := range []string{ place.Restic() , place.Program() , withExtension( place.Program() , "old.exe" ) , withExtension( place.Restic() , "old.exe" ) } {
		os.Remove( file )
	}
	os.RemoveAll( place.Cache() )
	if os.Remove( place.Folder ) == nil {
		fmt.Println( "Removed. The backups on the server stay." )
	} else {
		// Windows does not remove a program while it runs.
		fmt.Printf( "Removed, but for %s. The backups on the server stay.\n" , place.Folder )
	}
	return
}

// known is what the serving copy wrote of how things stand.
func known( place *Place ) ( status Status , err error ) {
	raw , err := os.ReadFile( place.Status() )
	if err != nil {
		err = fmt.Errorf( "restic-client has not run yet: %w" , err )
		return
	}
	err = json.Unmarshal( raw , &status )
	return
}

// timeText is a time as people read it, by this computer's clock.
func timeText( at *int64 ) ( text string ) {
	if at == nil { return "never" }
	text = time.Unix( *at , 0 ).In( time.Local ).Format( "2006-01-02 15:04" )
	return
}

// ShowStatus tells what the client does, and how the last backups went.
func ShowStatus( place *Place ) ( err error ) {
	settings , err := place.Settings()
	if err != nil { return }
	fmt.Printf( "Linked to %s as \"%s\".\n" , settings.Server , settings.Name )
	held , err := place.Lock()
	if err != nil { return }
	if held != nil {
		held.Close()
		fmt.Printf( "It is not running. Its log: %s\n" , place.LogFile() )
	}
	status , err := known( place )
	if err != nil { return }
	switch {
	case status.Problem == "" && status.Via == wire.Ssh:
		fmt.Printf( "Reaches the server over SSH, through %s.\n" , settings.SshHost )
	case status.Problem == "":
		fmt.Println( "Reaches the server over HTTPS." )
	default:
		fmt.Println( status.Problem )
	}
	if status.SshProblem != "" { fmt.Println( status.SshProblem ) }
	if status.Running != "" { fmt.Printf( "Backing up %s now.\n" , status.Running ) }
	for _ , task := range status.Tasks {
		var standing *wire.Standing
		for at := range status.Standing {
			if status.Standing[ at ].Task == task.ID {
				standing = &status.Standing[ at ]
				break
			}
		}
		next := "runs when asked"
		switch {
		case standing != nil && standing.Missing:
			next = "waits for its drive"
		case standing != nil && standing.Next != nil:
			next = "next " + timeText( standing.Next )
		}
		fmt.Printf( "  %s  %s  last backup %s, %s\n" , task.Name , task.Path , timeText( task.LastSuccess ) , next )
	}
	return
}

// RunNow asks the server for a backup at once.
func RunNow( place *Place , name string ) ( err error ) {
	status , err := known( place )
	if err != nil { return }
	var found *wire.Task
	names := []string{}
	for at := range status.Tasks {
		names = append( names , status.Tasks[ at ].Name )
		if found == nil && ( status.Tasks[ at ].Name == name || status.Tasks[ at ].ID == name ) { found = &status.Tasks[ at ] }
	}
	if found == nil { return fmt.Errorf( "there is no backup %s here. There are: %s" , name , strings.Join( names , ", " ) ) }
	settings , err := place.Settings()
	if err != nil { return }
	if _ , err = NewLink( &settings ).Post( "/api/client/tasks/" + pathPart( found.ID ) + "/run" , map[ string ]any{} ); err != nil { return }
	fmt.Printf( "%s starts in a moment. \"restic-client status\" shows how it goes.\n" , found.Name )
	return
}

// ChooseSSH has the client reach the server through a host, or over HTTPS when
// the host is empty.
func ChooseSSH( place *Place , host string ) ( err error ) {
	hosts := Hosts( place.Home )
	if host != "" && contains( hosts , host ) == false {
		return fmt.Errorf( "~/.ssh/config has no host %s. It has: %s" , host , strings.Join( hosts , ", " ) )
	}
	settings , err := place.Settings()
	if err != nil { return }
	if _ , err = NewLink( &settings ).Post( "/api/client/ssh" , map[ string ]string{ "host": host } ); err != nil { return }
	if host == "" {
		fmt.Println( "It goes over HTTPS from now on." )
	} else {
		fmt.Printf( "It tries SSH through %s now.\n" , host )
	}
	return
}


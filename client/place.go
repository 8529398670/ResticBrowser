package main

import (
	bytes "bytes"
	json "encoding/json"
	errors "errors"
	fmt "fmt"
	os "os"
	filepath "path/filepath"
	runtime "runtime"
	strings "strings"
	time "time"
)

const logBytes = 1 << 20

// Settings is what the client keeps in config.json.
type Settings struct {
	// Server is such as `https://backups.example.com`.
	Server string `json:"server"`
	Token  string `json:"token"`
	Name   string `json:"name"`
	// SshHost is as the server said last, to reach it by SSH when HTTPS does not work.
	SshHost string `json:"ssh_host"`
	Port    uint16 `json:"port"`
}

// Place is the client's own folder, and what it keeps there.
type Place struct {
	Folder string
	Home   string
}

// system says which of the server's clients this one is.
func system() ( name string ) {
	switch {
	case runtime.GOOS == "darwin" && runtime.GOARCH == "arm64":
		name = "macos-arm64"
	case runtime.GOOS == "darwin":
		name = "macos-intel"
	case runtime.GOOS == "windows":
		name = "windows"
	case runtime.GOARCH == "arm64":
		name = "linux-arm64"
	default:
		name = "linux"
	}
	return
}

// exe is the name of a program here.
func exe( name string ) ( file string ) {
	file = name
	if runtime.GOOS == "windows" { file += ".exe" }
	return
}

// withExtension is the file with its extension, if it has one, replaced.
func withExtension( file string , extension string ) ( result string ) {
	folder , name := filepath.Split( file )
	if name == "" { return file }
	stem := name
	if at := strings.LastIndex( name , "." ); at > 0 { stem = name[ : at ] }
	result = folder + stem
	if extension != "" { result += "." + extension }
	return
}

// pretty is JSON as serde_json writes it when it is made easy to read.
func pretty( value any ) ( raw []byte , err error ) {
	var out bytes.Buffer
	encoder := json.NewEncoder( &out )
	encoder.SetEscapeHTML( false )
	encoder.SetIndent( "" , "  " )
	if err = encoder.Encode( value ); err != nil { return }
	raw = bytes.TrimSuffix( out.Bytes() , []byte( "\n" ) )
	return
}

// FindPlace is where this user's client keeps its files.
func FindPlace() ( place Place , err error ) {
	home , err := os.UserHomeDir()
	if err != nil || home == "" {
		err = errors.New( "this user has no home folder" )
		return
	}
	// For tests, and for more than one server on one computer.
	if folder := os.Getenv( "RESTIC_CLIENT_DIR" ); folder != "" {
		place = Place{ Folder: folder , Home: home }
		return
	}
	var folder string
	switch runtime.GOOS {
	case "darwin":
		folder = filepath.Join( home , "Library/Application Support/restic-client" )
	case "windows":
		base := os.Getenv( "LOCALAPPDATA" )
		if base == "" { base = filepath.Join( home , "AppData/Local" ) }
		folder = filepath.Join( base , "restic-client" )
	default:
		folder = filepath.Join( home , ".local/share/restic-client" )
	}
	place = Place{ Folder: folder , Home: home }
	return
}

// Make has the folder there, for this user alone.
func ( place *Place ) Make() ( err error ) {
	if err = os.MkdirAll( place.Folder , 0o777 ); err != nil {
		err = fmt.Errorf( "making %s: %w" , place.Folder , err )
		return
	}
	err = protect( place.Folder )
	return
}

func ( place *Place ) Program() ( file string ) {
	file = filepath.Join( place.Folder , exe( "restic-client" ) )
	return
}

func ( place *Place ) Restic() ( file string ) {
	file = filepath.Join( place.Folder , exe( "restic" ) )
	return
}

// ResticMark is the SHA-256 of the download the restic here came from.
func ( place *Place ) ResticMark() ( file string ) {
	file = filepath.Join( place.Folder , "restic.sha256" )
	return
}

func ( place *Place ) Cache() ( file string ) {
	file = filepath.Join( place.Folder , "cache" )
	return
}

func ( place *Place ) KnownHosts() ( file string ) {
	file = filepath.Join( place.Folder , "known_hosts" )
	return
}

func ( place *Place ) Status() ( file string ) {
	file = filepath.Join( place.Folder , "status.json" )
	return
}

func ( place *Place ) LogFile() ( file string ) {
	file = filepath.Join( place.Folder , "log.txt" )
	return
}

// Settings reads what Save wrote.
func ( place *Place ) Settings() ( settings Settings , err error ) {
	text , err := os.ReadFile( filepath.Join( place.Folder , "config.json" ) )
	if err != nil {
		err = fmt.Errorf( "this computer is not linked: use the install command of the Clients screen: %w" , err )
		return
	}
	err = json.Unmarshal( text , &settings )
	return
}

func ( place *Place ) Save( settings *Settings ) ( err error ) {
	raw , err := pretty( settings )
	if err != nil { return }
	err = place.Write( filepath.Join( place.Folder , "config.json" ) , raw )
	return
}

// Write replaces a file at once, for this user's eyes only.
func ( place *Place ) Write( file string , raw []byte ) ( err error ) {
	aside := withExtension( file , "new" )
	open , err := os.OpenFile( aside , os.O_WRONLY | os.O_CREATE | os.O_TRUNC , 0o600 )
	if err != nil {
		err = fmt.Errorf( "writing %s: %w" , aside , err )
		return
	}
	_ , err = open.Write( raw )
	if err == nil { err = open.Sync() }
	if closed := open.Close(); err == nil { err = closed }
	if err != nil { return }
	if err = os.Rename( aside , file ); err != nil {
		err = fmt.Errorf( "writing %s: %w" , file , err )
	}
	return
}

// Lock is held by the copy that serves, so there is one. The file is nil when
// another has it. Closing the file lets it go.
func ( place *Place ) Lock() ( held *os.File , err error ) {
	file , err := os.OpenFile( filepath.Join( place.Folder , "lock" ) , os.O_WRONLY | os.O_CREATE , 0o666 )
	if err != nil { return }
	got , err := tryLock( file )
	if err != nil || got == false {
		file.Close()
		return
	}
	held = file
	return
}

// Log adds a line to the log, which is put aside when it is large.
func ( place *Place ) Log( text string ) {
	file := place.LogFile()
	if facts , err := os.Stat( file ); err == nil && facts.Size() > logBytes {
		os.Rename( file , withExtension( file , "old.txt" ) )
	}
	open , err := os.OpenFile( file , os.O_WRONLY | os.O_CREATE | os.O_APPEND , 0o666 )
	if err != nil { return }
	defer open.Close()
	fmt.Fprintf( open , "%s %s\n" , time.Now().UTC().Format( time.RFC3339Nano ) , text )
}

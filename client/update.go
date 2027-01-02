package main

import (
	bytes "bytes"
	gzip "compress/gzip"
	sha256 "crypto/sha256"
	hex "encoding/hex"
	errors "errors"
	fmt "fmt"
	io "io"
	os "os"
	filepath "path/filepath"
	runtime "runtime"
)

func hash( raw []byte ) ( text string ) {
	sum := sha256.Sum256( raw )
	text = hex.EncodeToString( sum[ : ] )
	return
}

// HashOf is the SHA-256 of a file. It is empty when the file cannot be read.
func HashOf( file string ) ( text string ) {
	raw , err := os.ReadFile( file )
	if err == nil { text = hash( raw ) }
	return
}

func download( link *Link , what string , wanted string ) ( raw []byte , err error ) {
	answer , err := link.Get( "/api/client/programs/" + system() + "?what=" + what )
	if err != nil { return }
	raw , err = Read( answer )
	if err != nil { return }
	if hash( raw ) != wanted {
		raw = nil
		err = fmt.Errorf( "the %s that came is not the one the server has" , what )
	}
	return
}

// Put writes a program beside the one it replaces and sees that it runs.
func Put( raw []byte , to string , tryWith string ) ( err error ) {
	aside := withExtension( to , "new.exe" )
	if err = os.WriteFile( aside , raw , 0o666 ); err != nil {
		err = fmt.Errorf( "writing %s: %w" , aside , err )
		return
	}
	if runtime.GOOS != "windows" {
		if err = os.Chmod( aside , 0o700 ); err != nil { return }
	}
	if _ , tried := Quiet( aside , tryWith ).Output(); tried != nil {
		os.Remove( aside )
		err = fmt.Errorf( "the new %s does not run here" , filepath.Base( to ) )
		return
	}
	// Windows does not replace a program that runs, but lets it be renamed.
	if _ , found := os.Stat( to ); runtime.GOOS == "windows" && found == nil {
		old := withExtension( to , "old.exe" )
		os.Remove( old )
		if err = os.Rename( to , old ); err != nil { return }
	}
	if err = os.Rename( aside , to ); err != nil { err = fmt.Errorf( "writing %s: %w" , to , err ) }
	return
}

// UpdateRestic has the restic the server has.
func UpdateRestic( link *Link , place *Place , wanted string ) ( err error ) {
	marked , _ := os.ReadFile( place.ResticMark() )
	if facts , found := os.Stat( place.Restic() ); found == nil && facts.Mode().IsRegular() && ( wanted == "" || string( marked ) == wanted ) { return }
	if wanted == "" { return errors.New( "this server has no restic for this computer" ) }
	packed , err := download( link , "restic" , wanted )
	if err != nil { return }
	unpacker , err := gzip.NewReader( bytes.NewReader( packed ) )
	if err != nil { return fmt.Errorf( "unpacking restic: %w" , err ) }
	unpacker.Multistream( false )
	raw , err := io.ReadAll( unpacker )
	if err != nil { return fmt.Errorf( "unpacking restic: %w" , err ) }
	if err = Put( raw , place.Restic() , "version" ); err != nil { return }
	if err = place.Write( place.ResticMark() , []byte( wanted ) ); err != nil { return }
	place.Log( "restic is up to date" )
	return
}

// UpdateProgram has the client the server has. It answers whether it is
// another one now.
func UpdateProgram( link *Link , place *Place , own string , wanted string ) ( changed bool , err error ) {
	if wanted == "" || wanted == own { return }
	raw , err := download( link , "client" , wanted )
	if err != nil { return }
	if err = Put( raw , place.Program() , "--version" ); err != nil { return }
	place.Log( "updated, starting again" )
	changed = true
	return
}

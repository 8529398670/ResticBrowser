package main

import (
	os "os"
	strconv "strconv"
	strings "strings"
)

// networkKinds are the file systems of network folders.
var networkKinds = []string{ "nfs" , "nfs4" , "cifs" , "smb3" , "fuse.sshfs" , "fuse.rclone" }

// hiddenFolders are not listed with the drives.
var hiddenFolders = []string{ "/boot" , "/efi" , "/snap" , "/var/lib/docker" , "/var/snap" }

// mount is one drive or network folder of mountinfo.
type mount struct {
	path   string
	kind   string
	source string
	// root is the folder of the drive that is mounted.
	root string
}

func isBelow( path string , folder string ) ( below bool ) {
	below = path == folder || strings.HasPrefix( path , folder + "/" )
	return
}

// mountsOf are where real drives and network folders are mounted.
func mountsOf( text string ) ( found []mount ) {
	for _ , line := range strings.Split( text , "\n" ) {
		before , after , split := strings.Cut( line , " - " )
		if split == false { continue }
		left , right := strings.Split( before , " " ) , strings.Split( after , " " )
		if len( left ) < 5 || len( right ) < 2 { continue }
		root , path , kind , source := left[ 3 ] , unescape( left[ 4 ] ) , right[ 0 ] , right[ 1 ]
		hidden := false
		for _ , folder := range hiddenFolders { hidden = hidden || isBelow( path , folder ) }
		is_drive := strings.HasPrefix( source , "/dev/" ) && strings.HasPrefix( source , "/dev/loop" ) == false && kind != "squashfs"
		is_network := false
		for _ , each := range networkKinds { is_network = is_network || each == kind }
		// One file mounted over another, as containers do.
		facts , err := os.Stat( path )
		is_folder := path == "/" || err != nil || facts.Mode().IsRegular() == false
		if ( is_drive || is_network ) && hidden == false && is_folder {
			found = append( found , mount{ path: path , kind: kind , source: unescape( source ) , root: unescape( root ) } )
		}
	}
	return
}

// unescape undoes how the kernel writes a space: \040.
func unescape( text string ) ( plain string ) {
	out := []byte{}
	for at := 0; at < len( text ); at++ {
		if text[ at ] == '\\' && at + 3 < len( text ) {
			if code , err := strconv.ParseUint( text[ at + 1 : at + 4 ] , 8 , 8 ); err == nil {
				out = append( out , byte( code ) )
				at += 3
				continue
			}
		}
		out = append( out , text[ at ] )
	}
	plain = strings.ToValidUTF8( string( out ) , "\uFFFD" )
	return
}

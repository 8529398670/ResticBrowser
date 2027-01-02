package main

import (
	fmt "fmt"
	strings "strings"

	windows "golang.org/x/sys/windows"

	wire "resticbrowser/server/wire"
)

// Drives lists the drives of this computer.
type Drives struct{}

// List is the drives there are now.
func ( *Drives ) List() ( found []wire.Drive ) {
	letters , _ := windows.GetLogicalDrives()
	for at := 0; at < 26; at++ {
		if letters & ( 1 << uint( at ) ) == 0 { continue }
		if drive , ok := lookAt( byte( 'A' + at ) ); ok { found = append( found , drive ) }
	}
	return
}

func lookAt( letter byte ) ( drive wire.Drive , ok bool ) {
	path := string( rune( letter ) ) + ":\\"
	wide , err := windows.UTF16PtrFromString( path )
	if err != nil { return }
	kind := windows.GetDriveType( wide )
	if kind != windows.DRIVE_REMOVABLE && kind != windows.DRIVE_FIXED && kind != windows.DRIVE_REMOTE { return }
	var name [ 261 ]uint16
	var serial uint32
	if windows.GetVolumeInformation( wide , &name[ 0 ] , uint32( len( name ) ) , &serial , nil , nil , nil , 0 ) != nil { return }
	var free , total uint64
	windows.GetDiskFreeSpaceEx( wide , &free , &total , nil )
	label := windows.UTF16ToString( name[ : ] )
	id := ""
	switch {
	case kind == windows.DRIVE_REMOTE:
	case serial == 0:
		id = bySize( total )
	default:
		id = fmt.Sprintf( "%08x" , serial )
	}
	shown := strings.TrimSuffix( path , "\\" )
	if label != "" { shown = label + " (" + shown + ")" }
	drive , ok = wire.Drive{ ID: id , Name: shown , Path: path , FreeBytes: free , TotalBytes: total } , true
	return
}

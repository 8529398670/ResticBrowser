package main

import (
	os "os"
	exec "os/exec"
	filepath "path/filepath"
	strings "strings"
	syscall "syscall"

	unix "golang.org/x/sys/unix"

	wire "resticbrowser/server/wire"
)

type mountKey struct {
	path string
	dev  uint64
}

// Drives lists the drives of this computer. Asking diskutil takes a moment, so
// each mount is asked about once.
type Drives struct {
	known map[ mountKey ]string
}

// space is the free and the total bytes of the drive a path is on.
func space( path string ) ( free uint64 , total uint64 ) {
	var stats unix.Statfs_t
	if unix.Statfs( path , &stats ) != nil { return }
	unit := uint64( stats.Bsize )
	free , total = uint64( stats.Bavail ) * unit , uint64( stats.Blocks ) * unit
	return
}

func deviceOf( facts os.FileInfo ) ( dev uint64 ) {
	if stat , ok := facts.Sys().( *syscall.Stat_t ); ok { dev = uint64( stat.Dev ) }
	return
}

// List is the drives there are now.
func ( drives *Drives ) List() ( found []wire.Drive ) {
	mounts := []string{ "/" }
	entries , _ := os.ReadDir( "/Volumes" )
	for _ , entry := range entries {
		// The start volume is there as a link.
		if entry.IsDir() { mounts = append( mounts , filepath.Join( "/Volumes" , entry.Name() ) ) }
	}
	var top uint64
	if facts , err := os.Stat( "/Volumes" ); err == nil { top = deviceOf( facts ) }
	known := map[ mountKey ]string{}
	for _ , path := range mounts {
		facts , err := os.Stat( path )
		if err != nil { continue }
		is_start := path == "/"
		// A folder somebody left in /Volumes is no drive.
		if is_start == false && deviceOf( facts ) == top { continue }
		free , total := space( path )
		// Upgrades of macOS replace the volume at /, and keep this one.
		key := mountKey{ path , deviceOf( facts ) }
		id , seen := drives.known[ key ]
		if seen == false {
			if is_start {
				id = idOf( "/System/Volumes/Data" , total )
			} else {
				id = idOf( path , total )
			}
		}
		known[ key ] = id
		name := "This computer"
		if is_start == false { name = filepath.Base( path ) }
		found = append( found , wire.Drive{ ID: id , Name: name , Path: path , FreeBytes: free , TotalBytes: total } )
	}
	drives.known = known
	return
}

// idOf is the id of a drive. A network folder is no disk to diskutil, and has
// none.
func idOf( path string , total uint64 ) ( id string ) {
	said , err := exec.Command( "/usr/sbin/diskutil" , "info" , "-plist" , path ).Output()
	if err != nil { return }
	if id = valueOf( string( said ) , "VolumeUUID" ); id == "" { id = bySize( total ) }
	return
}

func valueOf( plist string , key string ) ( value string ) {
	_ , after , found := strings.Cut( plist , "<key>" + key + "</key>" )
	if found == false { return }
	after , found = strings.CutPrefix( strings.TrimLeft( after , " \t\r\n" ) , "<string>" )
	if found == false { return }
	value , _ , _ = strings.Cut( after , "</string>" )
	return
}

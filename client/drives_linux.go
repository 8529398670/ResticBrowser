package main

import (
	os "os"
	filepath "path/filepath"
	strings "strings"

	unix "golang.org/x/sys/unix"

	wire "resticbrowser/server/wire"
)

// Drives lists the drives of this computer.
type Drives struct{}

// space is the free and the total bytes of the drive a path is on.
func space( path string ) ( free uint64 , total uint64 ) {
	var stats unix.Statfs_t
	if unix.Statfs( path , &stats ) != nil { return }
	unit := uint64( stats.Frsize )
	free , total = uint64( stats.Bavail ) * unit , uint64( stats.Blocks ) * unit
	return
}

// List is the drives there are now.
func ( *Drives ) List() ( found []wire.Drive ) {
	raw , _ := os.ReadFile( "/proc/self/mountinfo" )
	seen := map[ string ]bool{}
	for _ , one := range mountsOf( string( raw ) ) {
		if seen[ one.path ] { continue }
		seen[ one.path ] = true
		free , total := space( one.path )
		id := ""
		network := false
		for _ , each := range networkKinds { network = network || each == one.kind }
		if network == false {
			if id = uuidOf( one.source ); id == "" { id = bySize( total ) }
			// Parts of one drive, as btrfs has them, share its id.
			if one.root != "/" { id = id + ":" + one.root }
		}
		name := "This computer"
		if one.path != "/" { name = one.path[ strings.LastIndex( one.path , "/" ) + 1 : ] }
		found = append( found , wire.Drive{ ID: id , Name: name , Path: one.path , FreeBytes: free , TotalBytes: total } )
	}
	return
}

// uuidOf is the UUID the system gives the device, when it does.
func uuidOf( source string ) ( id string ) {
	device , err := filepath.EvalSymlinks( source )
	if err != nil { return }
	entries , _ := os.ReadDir( "/dev/disk/by-uuid" )
	for _ , entry := range entries {
		target , err := filepath.EvalSymlinks( filepath.Join( "/dev/disk/by-uuid" , entry.Name() ) )
		if err == nil && target == device { return entry.Name() }
	}
	return
}

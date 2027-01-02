// Package places says which drive a folder is on, in the words the owner knows
// it by: its label, its model and how it is connected. Linux tells it all
// without any rights: /proc/self/mountinfo has the mounts, /run/udev/data the
// names, and /sys the way to the drive. Elsewhere only the folder is known.
package places

import (
	os "os"
	filepath "path/filepath"
	strconv "strconv"
	strings "strings"
)

const (
	mountsFile = "/proc/self/mountinfo"
	// docker/run.sh mounts it read-only.
	udevFolder   = "/run/udev/data"
	systemFolder = "/sys"
)

// Drive is what is known of the drive a folder is on. Empty means not known.
type Drive struct {
	// Device is the partition: /dev/sdb2.
	Device string `json:"device"`
	Label  string `json:"label"`
	Model  string `json:"model"`
	// Connection is usb, nvme, sata, sd or virtual.
	Connection string `json:"connection"`
	Filesystem string `json:"filesystem"`
	UUID       string `json:"uuid"`
}

// Place is where a copy of a repo is.
type Place struct {
	// Remote is the remote it is on. Empty for a drive in a slot.
	Remote string `json:"remote"`
	// Path is below the slots folder: 1/backups/photos. On a remote, the folder there.
	Path string `json:"path"`
	// Inside is its path on the drive itself, which stays when the drive goes
	// to another slot. Only known on Linux.
	Inside string `json:"inside"`
	Drive  Drive  `json:"drive"`
}

// At is a place below slots, whether something is there or not.
func At( slots string , path string ) ( place Place ) {
	place.Path = path
	folder := filepath.Join( slots , path )
	if found , ok := mountOf( readText( mountsFile ) , folder ); ok {
		place.Inside = insideOf( found , folder )
		place.Drive = driveOf( found )
	}
	return
}

// Far is a place on a remote.
func Far( remote string , path string ) ( place Place ) {
	place = Place{ Remote: remote , Path: path }
	return
}

// Is says whether the other is the same place on the same drive, whatever slot
// that is in.
func ( place *Place ) Is( other *Place ) ( same bool ) {
	switch {
	case place.Remote != "" || other.Remote != "":
		same = place.Remote == other.Remote && place.Path == other.Path
	case place.IsKnown() && other.IsKnown():
		same = place.Drive.UUID == other.Drive.UUID && place.Inside == other.Inside
	default:
		same = place.Path == other.Path
	}
	return
}

// IsKnown says the drive can be told from any other.
func ( place *Place ) IsKnown() ( known bool ) {
	known = place.Drive.UUID != "" && place.Inside != ""
	return
}

// SlotMount is the number of the device in a slot, such as 8:17.
type SlotMount struct {
	Number string
	Slot   uint32
}

func SlotMounts( slots string ) ( mounts []SlotMount ) {
	for _ , line := range strings.Split( readText( mountsFile ) , "\n" ) {
		found , ok := parseMount( line )
		if ok == false { continue }
		below , inside := under( slots , found.at )
		if inside == false { continue }
		if slot , err := strconv.ParseUint( below , 10 , 32 ); err == nil {
			mounts = append( mounts , SlotMount{ Number: found.number , Slot: uint32( slot ) } )
		}
	}
	return
}

// DriveOf is the drive of a folder as it is now.
func DriveOf( folder string ) ( drive Drive , ok bool ) {
	found , ok := mountOf( readText( mountsFile ) , folder )
	if ok { drive = driveOf( found ) }
	return
}

// OnHost is where a slot's folder is on the host. docker/lib.sh notes it when a
// slot holds a folder of a drive and not the drive itself. slots is that
// setting's folder on the host, seen the same folder as this process has it.
func OnHost( slots string , seen string , slot string ) ( path string ) {
	path = strings.TrimRight( slots , "/" ) + "/" + slot
	raw , err := os.ReadFile( filepath.Join( seen , ".source-" + slot ) )
	if err != nil { return }
	noted := strings.TrimRight( string( raw ) , "\n" )
	// The note may be of what was in the slot before.
	found , ok := mountOf( readText( mountsFile ) , filepath.Join( seen , slot ) )
	if ok && strings.HasPrefix( noted , "/" ) && isNoteOf( noted , found.top ) { path = noted }
	return
}

func isNoteOf( noted string , top string ) ( result bool ) {
	result = top != "/" && top != "" && filepath.Base( noted ) == filepath.Base( top )
	return
}

// Named is a value udev noted. It keeps what is not plain in a name as \x20.
func Named( udev string , key string ) ( value string ) {
	start := "E:" + key + "="
	for _ , line := range strings.Split( udev , "\n" ) {
		if found , ok := strings.CutPrefix( line , start ); ok {
			value = strings.TrimSpace( strings.ReplaceAll( found , `\x20` , " " ) )
			return
		}
	}
	return
}

// mount is one line of mountinfo.
type mount struct {
	// number is like 8:18.
	number string
	// top is the folder of the file system that is mounted: / for all of it.
	top        string
	at         string
	filesystem string
	device     string
}

func readText( path string ) ( text string ) {
	raw , _ := os.ReadFile( path )
	text = string( raw )
	return
}

// under is what is left of path below folder, by whole folder names.
func under( folder string , path string ) ( below string , ok bool ) {
	folder = strings.TrimRight( folder , "/" )
	switch {
	case path == folder || path == folder + "/" || ( folder == "" && path == "/" ):
		ok = true
	case strings.HasPrefix( path , folder + "/" ):
		below , ok = path[ len( folder ) + 1: ] , true
	}
	return
}

func insideOf( found mount , folder string ) ( inside string ) {
	below , ok := under( found.at , folder )
	if ok == false { return }
	inside = strings.TrimRight( filepath.Join( found.top , below ) , "/" ) + "/"
	return
}

// plain undoes how mountinfo writes a space: \040.
func plain( text string ) ( result string ) {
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
	result = strings.ToValidUTF8( string( out ) , "\uFFFD" )
	return
}

func parseMount( line string ) ( found mount , ok bool ) {
	left , right , split := strings.Cut( line , " - " )
	if split == false { return }
	own , system := strings.Split( left , " " ) , strings.Split( right , " " )
	if len( own ) < 5 || len( system ) < 2 { return }
	found = mount{ number: own[ 2 ] , top: plain( own[ 3 ] ) , at: plain( own[ 4 ] ) , filesystem: system[ 0 ] , device: plain( system[ 1 ] ) }
	ok = true
	return
}

// mountOf is the mount a folder is in. Of two at one place, the later one
// hides the other.
func mountOf( mountinfo string , folder string ) ( best mount , ok bool ) {
	for _ , line := range strings.Split( mountinfo , "\n" ) {
		found , read := parseMount( line )
		if read == false { continue }
		if _ , inside := under( found.at , folder ); inside == false { continue }
		if ok == false || len( found.at ) >= len( best.at ) { best , ok = found , true }
	}
	return
}

// connection goes by the way to the device: udev's own ID_BUS says ata for a
// USB drive that speaks ATA inside.
func connection( way string ) ( name string ) {
	for _ , kind := range [][ 2 ]string{ { "/usb" , "usb" } , { "/nvme" , "nvme" } , { "/ata" , "sata" } , { "/mmc" , "sd" } , { "/virtio" , "virtual" } } {
		if strings.Contains( way , kind[ 0 ] ) {
			name = kind[ 1 ]
			return
		}
	}
	return
}

func driveOf( found mount ) ( drive Drive ) {
	way , _ := filepath.EvalSymlinks( systemFolder + "/dev/block/" + found.number )
	drive = describe( found , readText( udevFolder + "/b" + found.number ) , way )
	return
}

func describe( found mount , udev string , way string ) ( drive Drive ) {
	drive = Drive{
		Label:      Named( udev , "ID_FS_LABEL" ),
		Model:      strings.ReplaceAll( Named( udev , "ID_MODEL" ) , "_" , " " ),
		Connection: connection( way ),
		Filesystem: found.filesystem,
		UUID:       Named( udev , "ID_FS_UUID" ),
	}
	// Something like overlay is no device.
	if strings.HasPrefix( found.device , "/" ) { drive.Device = found.device }
	if drive.Label == "" { drive.Label = Named( udev , "ID_PART_ENTRY_NAME" ) }
	return
}

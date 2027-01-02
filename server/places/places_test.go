package places

import (
	testing "testing"
)

const mountinfo = `5700 5600 0:120 / / ro,relatime master:900 - overlay overlay ro,lowerdir=/x
5798 5733 8:2 /home/me/restic-slots /slots ro,relatime master:1 - ext4 /dev/sda2 rw
5832 5798 8:18 / /slots/1 ro,nosuid,nodev,noexec,relatime master:614 - exfat /dev/sdb2 ro,uid=1000
4957 5798 259:1 /restic-clients /slots/2 rw,noatime master:136 - ext4 /dev/nvme0n1p1 rw
4958 5798 8:33 /My\040Files /slots/10 rw - ext4 /dev/sdc1 rw
`

const usb = `S:disk/by-uuid/681A-9FFC
E:ID_BUS=ata
E:ID_MODEL=ST8000DM004-2U9188
E:ID_FS_LABEL=81
E:ID_FS_UUID=681A-9FFC
E:ID_FS_TYPE=exfat
`

const usbWay = "/sys/devices/pci0000:00/0000:00:14.0/usb2/2-9/2-9:1.0/host5/target5:0:0/5:0:0:0/block/sdb/sdb2"

func TestAFolderIsOnTheInnermostMount( t *testing.T ) {
	// Slot 10 is not in slot 1.
	for folder , device := range map[ string ]string{ "/slots/1/RESTIC/School": "/dev/sdb2" , "/slots/2": "/dev/nvme0n1p1" , "/slots/3": "/dev/sda2" , "/slots/10": "/dev/sdc1" } {
		if found , ok := mountOf( mountinfo , folder ); ok == false || found.device != device { t.Errorf( "%s is on %q" , folder , found.device ) }
	}
	if found , _ := mountOf( mountinfo , "/slots/10" ); found.top != "/My Files" { t.Errorf( "top is %q" , found.top ) }
	if _ , ok := mountOf( "nonsense\n\n" , "/slots/1" ); ok { t.Error( "nonsense was read as a mount" ) }
}

func TestALaterMountHidesTheOneBefore( t *testing.T ) {
	found , _ := mountOf( mountinfo + "6000 5798 8:49 / /slots/1 rw - ext4 /dev/sdd1 rw\n" , "/slots/1" )
	if found.device != "/dev/sdd1" { t.Errorf( "got %q" , found.device ) }
}

func TestAUSBDriveIsNotTakenForAnInternalOne( t *testing.T ) {
	found , _ := mountOf( mountinfo , "/slots/1" )
	want := Drive{ Device: "/dev/sdb2" , Label: "81" , Model: "ST8000DM004-2U9188" , Connection: "usb" , Filesystem: "exfat" , UUID: "681A-9FFC" }
	if got := describe( found , usb , usbWay ); got != want { t.Errorf( "got %+v" , got ) }
	// Without the names of udev, the rest still shows.
	if bare := describe( found , "" , "" ); bare.Device != "/dev/sdb2" || bare.Label != "" || bare.Connection != "" { t.Errorf( "got %+v" , bare ) }
}

func TestTheWayTellsTheConnection( t *testing.T ) {
	for way , want := range map[ string ]string{
		"/sys/devices/pci0000:00/0000:00:1b.0/0000:01:00.0/nvme/nvme0/nvme0n1/nvme0n1p1": "nvme",
		"/sys/devices/pci0000:00/0000:00:17.0/ata1/host0/target0:0:0/0:0:0:0/block/sda/sda2": "sata",
		"": "",
	} {
		if got := connection( way ); got != want { t.Errorf( "%q is %q" , way , got ) }
	}
}

func TestAPlaceIsKnownInAnySlot( t *testing.T ) {
	place := func( path string , uuid string ) ( result *Place ) {
		found , _ := mountOf( mountinfo , "/slots/" + path )
		result = &Place{ Path: path , Inside: insideOf( found , "/slots/" + path ) , Drive: Drive{ UUID: uuid } }
		return
	}
	for path , inside := range map[ string ]string{ "1/RESTIC/School": "/RESTIC/School/" , "2/x": "/restic-clients/x/" , "2": "/restic-clients/" , "1": "/" } {
		if got := place( path , "" ).Inside; got != inside { t.Errorf( "%s is at %q" , path , got ) }
	}
	moved := place( "1/RESTIC/School" , "a" )
	moved.Path = "7/RESTIC/School"
	if moved.Is( place( "1/RESTIC/School" , "a" ) ) == false { t.Error( "the same drive in another slot is another place" ) }
	// Another drive in the same slot, or another folder of the same one.
	if place( "1/x" , "a" ).Is( place( "1/x" , "b" ) ) || place( "1/x" , "a" ).Is( place( "1/a/x" , "a" ) ) { t.Error( "two places are taken for one" ) }
	// With no drive known, the path has to do.
	if place( "1/x" , "" ).Is( place( "1/x" , "a" ) ) == false { t.Error( "the path did not do" ) }
}

func TestAnOldNoteIsNotBelieved( t *testing.T ) {
	if isNoteOf( "/mnt/storage/restic-clients" , "/restic-clients" ) == false { t.Error( "a note was not believed" ) }
	if isNoteOf( "/mnt/storage/restic-clients" , "/" ) || isNoteOf( "/mnt/storage/restic-clients" , "/other" ) { t.Error( "an old note was believed" ) }
	if got := OnHost( "~/restic-slots/" , t.TempDir() , "2" ); got != "~/restic-slots/2" { t.Errorf( "got %q" , got ) }
}

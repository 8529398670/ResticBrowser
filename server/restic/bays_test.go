package restic

import (
	json "encoding/json"
	fmt "fmt"
	os "os"
	filepath "path/filepath"
	reflect "reflect"
	strings "strings"
	testing "testing"
	time "time"

	config "resticbrowser/server/config"
	places "resticbrowser/server/places"
)

func bayWrite( t *testing.T , file string , text string ) {
	t.Helper()
	if err := os.MkdirAll( filepath.Dir( file ) , 0o755 ); err != nil { t.Fatal( err ) }
	if err := os.WriteFile( file , []byte( text ) , 0o644 ); err != nil { t.Fatal( err ) }
}

func bayLink( t *testing.T , from string , to string ) {
	t.Helper()
	if err := os.MkdirAll( filepath.Dir( to ) , 0o755 ); err != nil { t.Fatal( err ) }
	if err := os.Symlink( from , to ); err != nil { t.Fatal( err ) }
}

// Bay 1 is mounted, bay 2 is not, bay 3 has no drive and bay 4 is gone.
func TestEachBayIsFoundByItsBridge( t *testing.T ) {
	folder := t.TempDir()
	system , udev := filepath.Join( folder , "sys" ) , filepath.Join( folder , "udev" )
	for _ , each := range []struct{ at int; size string; number string }{ { 1 , "16" , "8:16" } , { 2 , "16" , "8:32" } , { 3 , "0" , "8:48" } } {
		device := filepath.Join( system , fmt.Sprintf( "devices/usb2/2-%d" , each.at ) )
		bayWrite( t , filepath.Join( device , "serial" ) , fmt.Sprintf( "BRIDGE%d\n" , each.at ) )
		bayWrite( t , filepath.Join( device , "speed" ) , "5000\n" )
		bayLink( t , device , filepath.Join( system , fmt.Sprintf( "bus/usb/devices/2-%d" , each.at ) ) )
		disk := filepath.Join( device , fmt.Sprintf( "host/block/sd%d" , each.at ) )
		bayWrite( t , filepath.Join( disk , "size" ) , each.size )
		bayWrite( t , filepath.Join( disk , "dev" ) , each.number )
		part := filepath.Join( disk , fmt.Sprintf( "sd%d1" , each.at ) )
		bayWrite( t , filepath.Join( part , "partition" ) , "1" )
		bayWrite( t , filepath.Join( part , "size" ) , "8" )
		bayWrite( t , filepath.Join( disk , "queue/logical_block_size" ) , "512" )
		bayWrite( t , filepath.Join( disk , "queue/physical_block_size" ) , "512" )
		bayWrite( t , filepath.Join( part , "dev" ) , strings.ReplaceAll( each.number , "6" , "7" ) )
		bayLink( t , disk , filepath.Join( system , fmt.Sprintf( "class/block/sd%d" , each.at ) ) )
		bayLink( t , part , filepath.Join( system , fmt.Sprintf( "class/block/sd%d1" , each.at ) ) )
	}
	bayWrite( t , filepath.Join( udev , "b8:16" ) , "E:ID_MODEL=ST8000DM004-TEST\nE:ID_SERIAL_SHORT=TEST1\nE:ID_ATA_ROTATION_RATE_RPM=5425\nS:disk/x\nS:bay/1\nE:ID_PART_TABLE_TYPE=gpt\n" )
	bayWrite( t , filepath.Join( udev , "b8:17" ) , "E:ID_FS_LABEL_ENC=my\\x20disk\nE:ID_FS_TYPE=ext4\n" )
	entries := []config.BayEntry{}
	for number := uint32( 1 ); number <= 4; number++ { entries = append( entries , config.BayEntry{ Number: number , Bridge: fmt.Sprintf( "BRIDGE%d" , number ) } ) }
	bays := bayLook( entries , system , udev , []places.SlotMount{ { Number: "8:17" , Slot: 5 } } )
	statuses := []Status{}
	for _ , bay := range bays { statuses = append( statuses , bay.Status ) }
	if !reflect.DeepEqual( statuses , []Status{ StatusOk , StatusNotMounted , StatusEmpty , StatusOffline } ) { t.Fatalf( "statuses %v" , statuses ) }
	first := bays[ 0 ]
	if first.UsbSpeed == nil || *first.UsbSpeed != 5000 || first.Rpm == nil || *first.Rpm != 5425 || first.Kind != "desktop" || first.Recording != "SMR" { t.Errorf( "got %+v" , first ) }
	if !reflect.DeepEqual( first.Slots , []uint32{ 5 } ) { t.Errorf( "slots %v" , first.Slots ) }
	if first.Device != "sd1" || first.FixedDevice != "/dev/bay/1" || first.Table != "gpt" { t.Errorf( "got %+v" , first ) }
	// The bridge hides what this model's sectors really are.
	if *first.Sectors != ( BaySectors{ 512 , 4096 } ) || *bays[ 1 ].Sectors != ( BaySectors{ 512 , 512 } ) { t.Errorf( "sectors %+v %+v" , first.Sectors , bays[ 1 ].Sectors ) }
	if !reflect.DeepEqual( first.Parts , []BayPart{ { Device: "sd11" , Label: "my disk" , Bytes: 4096 , Filesystem: "ext4" , Slots: []uint32{ 5 } } } ) { t.Errorf( "parts %+v" , first.Parts ) }
	if len( bays[ 2 ].Parts ) != 0 || bays[ 2 ].Parts == nil { t.Errorf( "bay 3 parts %#v" , bays[ 2 ].Parts ) }
	if *first.Drive != ( BayDrive{ Model: "ST8000DM004-TEST" , Serial: "TEST1" , Bytes: 8192 } ) { t.Errorf( "drive %+v" , first.Drive ) }
	if bays[ 1 ].Kind != "" || bays[ 3 ].UsbSpeed != nil { t.Errorf( "bays 2 and 4: %+v %+v" , bays[ 1 ] , bays[ 3 ] ) }

	// A drive that is gone is still known, and the same one is not noted again at once.
	seen := map[uint32]LastSeen{}
	now := time.Now().UTC()
	if bayNote( seen , bays , now ) == false { t.Error( "a new drive is not worth keeping" ) }
	if bayNote( seen , bays , now ) { t.Error( "the same drive was noted again" ) }
	for at := range bays { bays[ at ].Drive = nil }
	if bayNote( seen , bays , now.Add( 24 * time.Hour ) ) { t.Error( "a gone drive was noted" ) }
	if bays[ 0 ].LastSeen == nil || bays[ 0 ].LastSeen.At.Equal( now ) == false { t.Errorf( "last seen %+v" , bays[ 0 ].LastSeen ) }
}

func TestAFolderThatCannotBeReadDoesNotAnswer( t *testing.T ) {
	folder := t.TempDir()
	bays := NewBays( nil , filepath.Join( folder , "bays.json" ) )
	if bays.answers( folder ) == false { t.Error( "a folder did not answer" ) }
	if bays.answers( filepath.Join( folder , "gone" ) ) { t.Error( "a folder that is not there answered" ) }
	bayWrite( t , filepath.Join( folder , "file" ) , "x" )
	if bays.answers( filepath.Join( folder , "file" ) ) { t.Error( "a file answered" ) }
	if len( bays.asked ) != 0 { t.Errorf( "still asked: %v" , bays.asked ) }
}

func TestTheDrivesLastSeenAreKeptAsRustKeptThem( t *testing.T ) {
	folder := t.TempDir()
	file := filepath.Join( folder , "state" , "bays.json" )
	bays := NewBays( []config.BayEntry{ { Number: 2 , Bridge: "B" } } , file )
	found := []Bay{ { Number: 10 , Drive: &BayDrive{ Model: "M" , Serial: "S" , Bytes: 5 } } , { Number: 2 , Drive: &BayDrive{ Model: "N" , Serial: "T" , Bytes: 6 } } }
	bays.remember( found )
	text , err := os.ReadFile( file )
	if err != nil { t.Fatal( err ) }
	var read map[string]struct{ Drive BayDrive; At string }
	if err := json.Unmarshal( text , &read ); err != nil || len( read ) != 2 { t.Fatalf( "%s: %v" , text , err ) }
	if string( text[ :6 ] ) != `{"2":{` { t.Errorf( "the numbers are not in order: %s" , text ) }
	if _ , err := os.Stat( filepath.Join( folder , "state" , "bays.tmp" ) ); err == nil { t.Error( "the temporary file stayed" ) }
	// Another run has them from the file.
	again := NewBays( nil , file )
	again.remember( []Bay{ { Number: 2 } } )
	if again.seen[ 10 ].Drive.Model != "M" || found[ 1 ].LastSeen == nil { t.Errorf( "got %+v" , again.seen ) }
	// A file that is not theirs is left behind.
	bayWrite( t , file , "not json" )
	broken := NewBays( nil , file )
	broken.remember( []Bay{ { Number: 1 , Drive: &BayDrive{ Model: "M" } } } )
	if len( broken.seen ) != 1 { t.Errorf( "got %+v" , broken.seen ) }
}

func TestBaysWithNothingAskedAreNone( t *testing.T ) {
	if found := NewBays( nil , "" ).Look( "" , false ); found == nil || len( found ) != 0 { t.Errorf( "got %#v" , found ) }
}

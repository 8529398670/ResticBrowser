package restic

// The bays of a USB drive enclosure, by the serial number of the USB bridge
// that is built into each. Linux tells it all without any rights: /sys has the
// bridges and the drives behind them, /run/udev/data the names.

import (
	bytes "bytes"
	json "encoding/json"
	io "io"
	log "log"
	os "os"
	filepath "path/filepath"
	sort "sort"
	strconv "strconv"
	strings "strings"
	sync "sync"
	time "time"
	utf8 "unicode/utf8"

	config "resticbrowser/server/config"
	places "resticbrowser/server/places"
)

const (
	baysSystem = "/sys"
	baysUdev   = "/run/udev/data"
	// baysAnswer is how long a drive may take to list its top folder.
	baysAnswer = 3 * time.Second
	baysSeenEvery = 60 * 60
)

// bayModels is what is known of drive models: kind, how they record, and the
// bytes in a sector. udev does not tell, and a USB bridge may hide the real
// sectors.
var bayModels = []struct {
	name      string
	kind      string
	recording string
	sector    uint64
}{
	{ "ST8000NM0065" , "server" , "CMR" , 4096 },
	{ "HUH721212AL4200" , "server" , "CMR" , 4096 },
	{ "ST8000DM004" , "desktop" , "SMR" , 4096 },
	{ "WD2002FYPS" , "server" , "CMR" , 512 },
}

// Status is what a bay is doing.
type Status int

const (
	// StatusOffline is a bay whose bridge is not there: the enclosure is off or the bay dropped out.
	StatusOffline Status = iota
	StatusEmpty
	// StatusNotMounted is a drive that is in no slot.
	StatusNotMounted
	// StatusNotAnswering is a drive in a slot whose folder cannot be read.
	StatusNotAnswering
	StatusOk
)

// Name is the status as the page has it.
func ( status Status ) Name() ( name string ) {
	switch status {
	case StatusOffline:
		name = "offline"
	case StatusEmpty:
		name = "empty"
	case StatusNotMounted:
		name = "not_mounted"
	case StatusNotAnswering:
		name = "not_answering"
	default:
		name = "ok"
	}
	return
}

// BayDrive is a drive in a bay.
type BayDrive struct {
	Model  string `json:"model"`
	Serial string `json:"serial"`
	Bytes  uint64 `json:"bytes"`
}

// BayPart is a partition, or the whole drive when it has a file system and no partitions.
type BayPart struct {
	// Device is sdb1.
	Device     string
	Label      string
	Bytes      uint64
	Filesystem string
	Slots      []uint32
}

// BaySectors is the bytes in a sector as computers see it, and as the drive has it.
type BaySectors struct {
	Seen uint64
	Own  uint64
}

// Bay is one bay of the enclosure.
type Bay struct {
	Number uint32
	Status Status
	// UsbSpeed is in megabits a second.
	UsbSpeed *uint64
	Drive    *BayDrive
	// Device is sdb. It changes when drives are plugged in again.
	Device string
	// FixedDevice is the name a udev rule gives the bay, such as /dev/bay/1. Empty without one.
	FixedDevice string
	// Table is how it is partitioned: gpt or dos. Empty is not at all.
	Table   string
	Sectors *BaySectors
	Parts   []BayPart
	// Rpm is turns a minute.
	Rpm *uint64
	// Kind is server or desktop. Empty is not known.
	Kind string
	// Recording is CMR or SMR. Empty is not known.
	Recording string
	Slots     []uint32
	LastSeen  *LastSeen
}

// LastSeen is the drive last seen in a bay, and when.
type LastSeen struct {
	Drive BayDrive  `json:"drive"`
	At    time.Time `json:"at"`
}

// Bays are the bays, and the last drive seen in each.
type Bays struct {
	entries []config.BayEntry
	file    string
	seenMu  sync.Mutex
	// seen is nil until the file has been read.
	seen map[uint32]LastSeen
	// asked are the slots that were asked and have not answered yet: they are not asked again.
	askedMu sync.Mutex
	asked   map[string]bool
}

// NewBays is the bays of the config's entries, with the file that keeps the drives last seen.
func NewBays( entries []config.BayEntry , file string ) ( bays *Bays ) {
	bays = &Bays{ entries: entries , file: file , asked: map[string]bool{} }
	return
}

// Look is what is in each bay now. slots is the slots folder, if there is one.
func ( bays *Bays ) Look( slots string , has_slots bool ) ( found []Bay ) {
	found = []Bay{}
	if len( bays.entries ) == 0 { return }
	var mounts []places.SlotMount
	if has_slots { mounts = places.SlotMounts( slots ) }
	found = bayLook( bays.entries , baysSystem , baysUdev , mounts )
	for at := range found {
		bay := &found[ at ]
		if bay.Status != StatusOk { continue }
		answers := true
		for _ , slot := range bay.Slots {
			if has_slots && bays.answers( filepath.Join( slots , strconv.FormatUint( uint64( slot ) , 10 ) ) ) == false {
				answers = false
				break
			}
		}
		if answers == false { bay.Status = StatusNotAnswering }
	}
	bays.remember( found )
	return
}

// answers says whether a folder can be read. A drive that hangs never answers,
// so it is asked on a goroutine of its own.
func ( bays *Bays ) answers( folder string ) ( fine bool ) {
	bays.askedMu.Lock()
	if bays.asked[ folder ] {
		bays.askedMu.Unlock()
		return
	}
	bays.asked[ folder ] = true
	bays.askedMu.Unlock()
	told := make( chan bool , 1 )
	go func() {
		answer := bayReadable( folder )
		bays.askedMu.Lock()
		delete( bays.asked , folder )
		bays.askedMu.Unlock()
		told <- answer
	}()
	select {
	case fine = <-told:
	case <-time.After( baysAnswer ):
	}
	return
}

func bayReadable( folder string ) ( fine bool ) {
	file , err := os.Open( folder )
	if err != nil { return }
	defer file.Close()
	_ , err = file.Readdirnames( 1 )
	fine = err == nil || err == io.EOF
	return
}

// bayWithExtension is the file name with its extension replaced, as Rust's
// with_extension makes it.
func bayWithExtension( file string , extension string ) ( changed string ) {
	name := filepath.Base( file )
	stem := name
	if dot := strings.LastIndex( name , "." ); dot > 0 { stem = name[ :dot ] }
	changed = filepath.Join( filepath.Dir( file ) , stem + "." + extension )
	return
}

func ( bays *Bays ) remember( found []Bay ) {
	bays.seenMu.Lock()
	defer bays.seenMu.Unlock()
	if bays.seen == nil {
		bays.seen = map[uint32]LastSeen{}
		if text , err := os.ReadFile( bays.file ); err == nil {
			var read map[uint32]LastSeen
			if json.Unmarshal( text , &read ) == nil && read != nil { bays.seen = read }
		}
	}
	if bayNote( bays.seen , found , time.Now().UTC() ) == false { return }
	text := baySeenJSON( bays.seen )
	fresh := bayWithExtension( bays.file , "tmp" )
	os.MkdirAll( filepath.Dir( bays.file ) , 0o777 )
	err := os.WriteFile( fresh , text , 0o666 )
	if err == nil { err = os.Rename( fresh , bays.file ) }
	if err != nil { log.Printf( "[restic] the drives last seen in the bays were not kept: %v" , err ) }
}

// baySeenJSON writes the drives as serde does a BTreeMap: in the order of the numbers.
func baySeenJSON( seen map[uint32]LastSeen ) ( text []byte ) {
	numbers := []int{}
	for number := range seen { numbers = append( numbers , int( number ) ) }
	sort.Ints( numbers )
	var out bytes.Buffer
	out.WriteString( "{" )
	for at , number := range numbers {
		if at > 0 { out.WriteString( "," ) }
		out.WriteString( "\"" + strconv.Itoa( number ) + "\":" )
		var one bytes.Buffer
		encoder := json.NewEncoder( &one )
		encoder.SetEscapeHTML( false )
		value := seen[ uint32( number ) ]
		value.At = value.At.UTC()
		encoder.Encode( value )
		out.Write( bytes.TrimRight( one.Bytes() , "\n" ) )
	}
	out.WriteString( "}" )
	text = out.Bytes()
	return
}

// bayNote notes the drives that are there, and tells each bay what it had
// last. It answers whether that is worth keeping.
func bayNote( seen map[uint32]LastSeen , bays []Bay , now time.Time ) ( changed bool ) {
	for at := range bays {
		bay := &bays[ at ]
		if bay.Drive != nil {
			last , has := seen[ bay.Number ]
			is_known := has && last.Drive == *bay.Drive && now.Unix() - last.At.Unix() < baysSeenEvery
			if is_known == false {
				seen[ bay.Number ] = LastSeen{ Drive: *bay.Drive , At: now }
				changed = true
			}
		}
		bay.LastSeen = nil
		if last , has := seen[ bay.Number ]; has { bay.LastSeen = &last }
	}
	return
}

// bayText is a file's text without the space around it, and nothing when it is not text.
func bayText( file string ) ( text string , ok bool ) {
	raw , err := os.ReadFile( file )
	if err != nil || utf8.Valid( raw ) == false { return }
	text , ok = strings.TrimSpace( string( raw ) ) , true
	return
}

// bayInside is the paths in a folder, in order.
func bayInside( folder string ) ( all []string ) {
	entries , _ := os.ReadDir( folder )
	for _ , entry := range entries { all = append( all , filepath.Join( folder , entry.Name() ) ) }
	sort.Strings( all )
	return
}

func bayFileName( path string ) ( name string ) {
	name = strings.ToValidUTF8( filepath.Base( path ) , "\uFFFD" )
	return
}

// bayNumber reads a whole number the way Rust's parse does.
func bayNumber( text string ) ( number uint64 , ok bool ) {
	digits := strings.TrimPrefix( text , "+" )
	if digits == "" { return }
	for _ , char := range digits {
		if char < '0' || char > '9' { return }
	}
	number , err := strconv.ParseUint( digits , 10 , 64 )
	ok = err == nil
	return
}

// bayLines are the lines of a text as Rust's lines() has them.
func bayLines( text string ) ( all []string ) {
	for _ , line := range strings.Split( text , "\n" ) { all = append( all , strings.TrimSuffix( line , "\r" ) ) }
	if len( all ) > 0 && all[ len( all ) - 1 ] == "" { all = all[ :len( all ) - 1 ] }
	return
}

// baySize is the bytes of a device. Linux counts in 512 bytes here, whatever
// the sectors of the drive are.
func baySize( device string ) ( bytes uint64 ) {
	if text , ok := bayText( filepath.Join( device , "size" ) ); ok {
		if count , ok := bayNumber( text ); ok { bytes = count * 512 }
	}
	return
}

func bayReadUdev( udev string , number string ) ( names string ) {
	raw , err := os.ReadFile( filepath.Join( udev , "b" + number ) )
	if err == nil && utf8.Valid( raw ) { names = string( raw ) }
	return
}

func bayPartOf( device string , udev string , mounts []places.SlotMount ) ( part BayPart ) {
	number , _ := bayText( filepath.Join( device , "dev" ) )
	names := bayReadUdev( udev , number )
	label := places.Named( names , "ID_FS_LABEL_ENC" )
	if label == "" { label = places.Named( names , "ID_PART_ENTRY_NAME" ) }
	slots := []uint32{}
	for _ , mount := range mounts {
		if mount.Number == number { slots = append( slots , mount.Slot ) }
	}
	sort.Slice( slots , func( a int , b int ) bool { return slots[ a ] < slots[ b ] } )
	part = BayPart{ Device: bayFileName( device ) , Label: label , Bytes: baySize( device ) , Filesystem: places.Named( names , "ID_FS_TYPE" ) , Slots: bayUnique( slots ) }
	return
}

func bayUnique( sorted []uint32 ) ( unique []uint32 ) {
	unique = []uint32{}
	for at , one := range sorted {
		if at == 0 || sorted[ at - 1 ] != one { unique = append( unique , one ) }
	}
	return
}

// bayIsUnder says whether path is folder or something below it.
func bayIsUnder( path string , folder string ) ( under bool ) {
	under = path == folder || strings.HasPrefix( path , strings.TrimRight( folder , "/" ) + "/" )
	return
}

func bayExists( path string ) ( exists bool ) {
	_ , err := os.Stat( path )
	exists = err == nil
	return
}

func bayCanonical( path string ) ( found string , ok bool ) {
	resolved , err := filepath.EvalSymlinks( path )
	if err != nil { return }
	found , err = filepath.Abs( resolved )
	ok = err == nil
	return
}

// bayBridge is the USB bridge of a bay, by its serial number, and where it is in /sys.
type bayBridge struct {
	serial string
	path   string
}

// bayLook is the bays as /sys and udev say. mounts has the number of each
// device in a slot, such as 8:17, and the slot.
func bayLook( entries []config.BayEntry , system string , udev string , mounts []places.SlotMount ) ( found []Bay ) {
	bridges := []bayBridge{}
	for _ , device := range bayInside( filepath.Join( system , "bus/usb/devices" ) ) {
		serial , ok := bayText( filepath.Join( device , "serial" ) )
		if ok == false { continue }
		if canonical , ok := bayCanonical( device ); ok { bridges = append( bridges , bayBridge{ serial , canonical } ) }
	}
	disks := []string{}
	for _ , disk := range bayInside( filepath.Join( system , "class/block" ) ) {
		canonical , ok := bayCanonical( disk )
		if ok && bayExists( filepath.Join( canonical , "partition" ) ) == false { disks = append( disks , canonical ) }
	}
	found = []Bay{}
	for _ , entry := range entries { found = append( found , bayOne( entry , bridges , disks , udev , mounts ) ) }
	return
}

func bayOne( entry config.BayEntry , bridges []bayBridge , disks []string , udev string , mounts []places.SlotMount ) ( bay Bay ) {
	bay = Bay{ Number: entry.Number , Status: StatusOffline , Parts: []BayPart{} , Slots: []uint32{} }
	var bridge *bayBridge
	for at := range bridges {
		if bridges[ at ].serial == entry.Bridge {
			bridge = &bridges[ at ]
			break
		}
	}
	if bridge == nil { return }
	bay.Status = StatusEmpty
	if text , ok := bayText( filepath.Join( bridge.path , "speed" ) ); ok {
		if speed , ok := bayNumber( text ); ok { bay.UsbSpeed = &speed }
	}
	disk := ""
	for _ , one := range disks {
		if bayIsUnder( one , bridge.path ) {
			disk = one
			break
		}
	}
	if disk == "" { return }
	bytes := baySize( disk )
	if bytes == 0 { return }
	number , _ := bayText( filepath.Join( disk , "dev" ) )
	names := bayReadUdev( udev , number )
	model := strings.ReplaceAll( places.Named( names , "ID_MODEL" ) , "_" , " " )
	known := -1
	for at , one := range bayModels {
		if strings.Contains( model , one.name ) {
			known = at
			break
		}
	}
	if known >= 0 { bay.Kind , bay.Recording = bayModels[ known ].kind , bayModels[ known ].recording }
	if rpm , ok := bayNumber( places.Named( names , "ID_ATA_ROTATION_RATE_RPM" ) ); ok && rpm > 0 { bay.Rpm = &rpm }
	bay.Drive = &BayDrive{ Model: model , Serial: places.Named( names , "ID_SERIAL_SHORT" ) , Bytes: bytes }
	bay.Device = bayFileName( disk )
	for _ , line := range bayLines( names ) {
		if strings.HasPrefix( line , "S:bay/" ) {
			bay.FixedDevice = "/dev/" + line[ 2: ]
			break
		}
	}
	bay.Table = places.Named( names , "ID_PART_TABLE_TYPE" )
	sector := func( name string ) ( size uint64 , ok bool ) {
		text , ok := bayText( filepath.Join( disk , "queue" , name ) )
		if ok { size , ok = bayNumber( text ) }
		return
	}
	if logical , ok := sector( "logical_block_size" ); ok {
		own := logical
		if known >= 0 {
			own = bayModels[ known ].sector
		} else if physical , ok := sector( "physical_block_size" ); ok {
			own = physical
		}
		if own < logical { own = logical }
		bay.Sectors = &BaySectors{ Seen: logical , Own: own }
	}
	parts := []string{}
	for _ , part := range bayInside( disk ) {
		if bayExists( filepath.Join( part , "partition" ) ) { parts = append( parts , part ) }
	}
	for _ , part := range parts { bay.Parts = append( bay.Parts , bayPartOf( part , udev , mounts ) ) }
	if len( parts ) == 0 && places.Named( names , "ID_FS_TYPE" ) != "" { bay.Parts = append( bay.Parts , bayPartOf( disk , udev , mounts ) ) }
	all := []uint32{}
	for _ , part := range bay.Parts { all = append( all , part.Slots... ) }
	sort.Slice( all , func( a int , b int ) bool { return all[ a ] < all[ b ] } )
	bay.Slots = bayUnique( all )
	bay.Status = StatusOk
	if len( bay.Slots ) == 0 { bay.Status = StatusNotMounted }
	return
}

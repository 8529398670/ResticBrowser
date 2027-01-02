package routes

import (
	slices "slices"
	strconv "strconv"
	strings "strings"
	time "time"
	_ "time/tzdata"

	fiber "github.com/gofiber/fiber/v3"

	apidoc "resticbrowser/server/apidoc"
	disk "resticbrowser/server/disk"
	linkmsg "resticbrowser/server/linkmsg"
	places "resticbrowser/server/places"
	refusals "resticbrowser/server/refusal"
	restic "resticbrowser/server/restic"
	security "resticbrowser/server/security"
	wire "resticbrowser/server/wire"
)

// What the routes of repos, and of all that is done with them, share.

// library is the repos, for a caller who may see them: an account of the first
// instance, or of one restic.instances lists. Someone looking through a view
// link sees an account's screen, not everything that was ever backed up.
func ( handlers *Handlers ) library( c fiber.Ctx ) ( library *restic.Library , err error ) {
	actor := security.ActorFrom( c )
	if actor == nil || actor.Viewing() {
		err = refuse( fiber.StatusForbidden , "a view link does not show backups" ).coded( apidoc.CodeViewOnly )
		return
	}
	scope := security.ScopeFrom( c )
	allowed := handlers.cfg().Restic.Instances
	is_allowed := slices.Contains( allowed , scope )
	if len( allowed ) == 0 {
		all := handlers.Instances.List()
		is_allowed = len( all ) > 0 && all[ 0 ].IID == scope
	}
	if security.InControl( c ) || is_allowed == false {
		err = refuse( fiber.StatusNotFound , "not found" )
		return
	}
	library = handlers.Library
	return
}

// changed has the open pages look again at a topic.
func ( handlers *Handlers ) changed( topic string ) { handlers.Changes.TellEveryone( topic ) }

// takeUp has a background job take up something at once, and the pages look
// again. If it is just ending its last run, it does at its next.
func ( handlers *Handlers ) takeUp( job string , topic string ) {
	if handlers.Jobs != nil { _ = handlers.Jobs.RunNow( job ) }
	handlers.changed( topic )
}

// location is where something is on the server. Empty is not known.
type location struct {
	Slot       *uint32 `json:"slot" jsonschema_description:"Null for a repo listed in config.yaml, and for a remote."`
	Remote     string  `json:"remote" jsonschema_description:"The remote it is on, or the name of the linked server. Empty for a drive."`
	Server     string  `json:"server" jsonschema_description:"The ID of the linked server it is on. Empty when it is not on one."`
	Path       string  `json:"path" jsonschema_description:"The whole path on the server. On a remote, its name and the folder there: nas:backups/photos."`
	Device     string  `json:"device" jsonschema_description:"The partition, such as /dev/sdb2."`
	Label      string  `json:"label" jsonschema_description:"The name the drive was given."`
	Model      string  `json:"model"`
	Connection string  `json:"connection" jsonschema_description:"usb, nvme, sata, sd, virtual, remote or server."`
	Filesystem string  `json:"filesystem"`
	TotalBytes *uint64 `json:"total_bytes"`
	FreeBytes  *uint64 `json:"free_bytes"`
}

// newLocation is a place on a drive. folder is where this process can open it,
// to see how much room there is; empty when it cannot.
func newLocation( slot *uint32 , path string , drive places.Drive , folder string ) ( at location ) {
	at = location{
		Slot: slot , Path: path , Device: drive.Device , Label: drive.Label , Model: drive.Model,
		Connection: drive.Connection , Filesystem: drive.Filesystem,
	}
	if folder == "" { return }
	if free , total , err := disk.Space( folder ); err == nil { at.TotalBytes , at.FreeBytes = &total , &free }
	return
}

// farLocation is on a remote, with its size and free space as far as they are known.
func farLocation( remote string , folder string , total *uint64 , free *uint64 ) ( at location ) {
	at = location{ Remote: remote , Path: remote + ":" + folder , Label: remote , Connection: "remote" , TotalBytes: total , FreeBytes: free }
	return
}

// locationAt is a place something is to go to, or was.
func locationAt( library *restic.Library , place *places.Place ) ( at location ) {
	if place.Remote != "" {
		at = farLocation( place.Remote , place.Path , nil , nil )
		return
	}
	var slot *uint32
	first , _ , _ := strings.Cut( place.Path , "/" )
	if number , err := strconv.ParseUint( first , 10 , 32 ); err == nil {
		own := uint32( number )
		slot = &own
	}
	at = newLocation( slot , library.OnHost( place.Path ) , place.Drive , "" )
	return
}

// locationOf is where a repo is, or was last.
func locationOf( library *restic.Library , own *restic.Repo ) ( at location ) {
	if far := own.Far(); far != nil {
		total , free := far.Space()
		at = farLocation( far.RemoteName() , far.Folder , total , free )
		if server , is_linked := strings.CutPrefix( far.Remote , linkmsg.Prefix ); is_linked { at.Server , at.Connection = server , "server" }
		return
	}
	slot , path := library.PlaceOf( own )
	folder := ""
	if files := own.Folder(); files != nil { folder , _ = files.Folder() }
	at = newLocation( slot , path , own.Drive() , folder )
	return
}

// checkTime is for a time of day a backup, a clone or an import runs at.
func checkTime( at string ) ( err error ) {
	if _ , _ , ok := wire.Clock( at ); ok == false { err = refusals.InvalidField( "at" , "at must be a time such as 03:30" ) }
	return
}

func checkZone( zone string ) ( err error ) {
	_ , load_err := time.LoadLocation( zone )
	// Go takes these two for zones of its own.
	if load_err != nil || zone == "" || zone == "Local" { err = refusals.InvalidField( "zone" , "zone must be a time zone such as Europe/Berlin" ) }
	return
}

func checkExcludes( excludes []string ) ( err error ) {
	is_sound := len( excludes ) <= 200
	for _ , line := range excludes {
		if strings.TrimSpace( line ) == "" || len( line ) > 1000 || strings.ContainsAny( line , "\n\r\x00" ) { is_sound = false }
	}
	if is_sound == false { err = refusals.InvalidField( "excludes" , "excludes must be at most 200 patterns, one a line" ) }
	return
}

// secondsLeft is how long the rest takes at a speed, if that is known.
func secondsLeft( speed *uint64 , done uint64 , total uint64 ) ( seconds *uint64 ) {
	if speed == nil || *speed == 0 { return }
	left := uint64( 0 )
	if total > done { left = ( total - done ) / *speed }
	seconds = &left
	return
}

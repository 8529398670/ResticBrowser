package routes

import (
	io "io"
	filepath "path/filepath"
	strconv "strconv"
	time "time"

	fiber "github.com/gofiber/fiber/v3"

	apidoc "resticbrowser/server/apidoc"
	db "resticbrowser/server/db"
	encryption "resticbrowser/server/encryption"
	logs "resticbrowser/server/logs"
	mcp "resticbrowser/server/mcp"
	models "resticbrowser/server/models"
	places "resticbrowser/server/places"
	refusals "resticbrowser/server/refusal"
	restic "resticbrowser/server/restic"
	slots "resticbrowser/server/slots"
)

// Repos on the Repos screen: adding the ones on the drives in the slots,
// making a new one, and reconstruction maps.

// scan reads a repo's snapshots on a goroutine of its own. How it went shows in
// the list of repos.
func ( handlers *Handlers ) scan( own *restic.Repo ) {
	library := handlers.Library
	go func() {
		_ , _ = library.Refresh( own , handlers.reposChanged )
	}()
}

type driveSlot struct {
	Number     uint32   `json:"number"`
	Location   location `json:"location"`
	Writable   bool     `json:"writable" jsonschema_description:"The drive is mounted so that this app could write to it. It only does for repos that accept backups, but read-only is safer."`
	TakesRepos bool     `json:"takes_repos" jsonschema_description:"A new repo can be made on it."`
	FreeBytes  *uint64  `json:"free_bytes"`
}

type driveRepo struct {
	Slot        uint32  `json:"slot"`
	Path        string  `json:"path" jsonschema_description:"Below the slots folder, such as 1/backups/photos."`
	FullPath    string  `json:"full_path" jsonschema_description:"The whole path on the server."`
	StoredBytes *uint64 `json:"stored_bytes" jsonschema_description:"What it takes on the drive. Null while it was not counted yet."`
	AddedAs     *string `json:"added_as" jsonschema_description:"The name it was added under, if it was."`
	OldCopy     bool    `json:"old_copy" jsonschema_description:"It is not that repo, but the copy a move left at its old place."`
	IsClone     bool    `json:"is_clone" jsonschema_description:"It is a clone that is kept up to date (GET /api/owner/clones)."`
}

type listDrivesReply struct {
	Enabled bool        `json:"enabled" jsonschema_description:"docker.slots_dir is set."`
	Count   uint32      `json:"count" jsonschema_description:"How many slots there are, the empty ones included."`
	Slots   []driveSlot `json:"slots" jsonschema_description:"The slots with something in them."`
	Repos   []driveRepo `json:"repos"`
	Cut     bool        `json:"cut" jsonschema_description:"There were too many folders to look in all of them."`
	Bays    []bayRow    `json:"bays" jsonschema_description:"The bays of the drive enclosure, when restic.bays lists them."`
}

// bayRow is one bay of a drive enclosure.
type bayRow struct {
	Number         uint32        `json:"number"`
	Status         string        `json:"status" jsonschema_description:"offline, empty, not_mounted, not_answering or ok."`
	UsbSpeed       *uint64       `json:"usb_speed" jsonschema_description:"Megabits a second."`
	Drive          *bayDriveRow  `json:"drive"`
	Device         string        `json:"device" jsonschema_description:"Its name on the server now, such as sdb."`
	FixedDevice    string        `json:"fixed_device" jsonschema_description:"The name the bay always has, such as /dev/bay/1. Empty without a udev rule for it."`
	Table          string        `json:"table" jsonschema_description:"gpt or dos. Empty is no partition table."`
	SectorBytes    *uint64       `json:"sector_bytes" jsonschema_description:"Bytes in a sector, as computers see it."`
	OwnSectorBytes *uint64       `json:"own_sector_bytes" jsonschema_description:"Bytes in a sector, as the drive has it."`
	Parts          []bayPartRow  `json:"parts"`
	Rpm            *uint64       `json:"rpm" jsonschema_description:"Turns a minute."`
	Kind           string        `json:"kind" jsonschema_description:"server or desktop. Empty is not known."`
	Recording      string        `json:"recording" jsonschema_description:"CMR or SMR. Empty is not known."`
	Slots          []uint32      `json:"slots" jsonschema_description:"The slots its drive is in."`
	LastDrive      *bayDriveRow  `json:"last_drive" jsonschema_description:"The last drive that was in it."`
	LastSeen       *time.Time    `json:"last_seen"`
}

// bayPartRow is a partition of a drive in a bay, or the whole drive when it has none.
type bayPartRow struct {
	Device     string   `json:"device"`
	Label      string   `json:"label"`
	Bytes      uint64   `json:"bytes"`
	Filesystem string   `json:"filesystem"`
	Slots      []uint32 `json:"slots" jsonschema_description:"The slots it is in."`
}

type bayDriveRow struct {
	Model  string `json:"model"`
	Serial string `json:"serial"`
	Bytes  uint64 `json:"bytes"`
}

func newBayDriveRow( drive restic.BayDrive ) ( row *bayDriveRow ) {
	row = &bayDriveRow{ Model: drive.Model , Serial: drive.Serial , Bytes: drive.Bytes }
	return
}

// resticSlotNumbers is a list of slot numbers that is never null.
func resticSlotNumbers( numbers []uint32 ) ( all []uint32 ) {
	all = append( []uint32{} , numbers... )
	return
}

func newBayRow( bay restic.Bay ) ( row bayRow ) {
	row = bayRow{
		Number: bay.Number , Status: bay.Status.Name() , UsbSpeed: bay.UsbSpeed , Device: bay.Device , FixedDevice: bay.FixedDevice,
		Table: bay.Table , Parts: []bayPartRow{} , Rpm: bay.Rpm , Kind: bay.Kind , Recording: bay.Recording , Slots: resticSlotNumbers( bay.Slots ),
	}
	if bay.Drive != nil { row.Drive = newBayDriveRow( *bay.Drive ) }
	if bay.Sectors != nil {
		seen , own := bay.Sectors.Seen , bay.Sectors.Own
		row.SectorBytes , row.OwnSectorBytes = &seen , &own
	}
	for _ , part := range bay.Parts {
		row.Parts = append( row.Parts , bayPartRow{ Device: part.Device , Label: part.Label , Bytes: part.Bytes , Filesystem: part.Filesystem , Slots: resticSlotNumbers( part.Slots ) } )
	}
	if bay.LastSeen != nil {
		at := bay.LastSeen.At
		row.LastDrive , row.LastSeen = newBayDriveRow( bay.LastSeen.Drive ) , &at
	}
	return
}

// listDrives is the drives in the slots, and the restic repos found on them.
//
// @route("GET /api/owner/drives", summary="Drives and the repos on them",
//     tag="Backups", role=OWNER,
//     description="The drives in the slots, and the restic repos found on them.",
// )
func ( handlers *Handlers ) listDrives( c fiber.Ctx , in *apidoc.None ) ( reply *listDrivesReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	drives := library.Drives()
	var all_clones []*models.RepoClone
	err = handlers.control().Read( func( tx *db.Tx ) ( err error ) {
		all_clones , err = models.ListClones( tx )
		return
	})
	if err != nil { return }
	slots_folder , has_slots := library.Slots()
	is_clone := func( path string ) ( found bool ) {
		if has_slots == false { return }
		place := places.At( slots_folder , path )
		for _ , one := range all_clones {
			if one.To.Is( &place ) { found = true }
		}
		return
	}
	known := library.Repos()
	added := func( fingerprint string ) ( found *restic.Repo ) {
		for _ , own := range known {
			if own.IsAdded() == false { continue }
			if have , ok := own.Fingerprint(); ok && have == fingerprint {
				found = own
				return
			}
		}
		return
	}
	reply = &listDrivesReply{ Enabled: has_slots , Count: slots.Count , Slots: []driveSlot{} , Repos: []driveRepo{} , Cut: drives.Cut , Bays: []bayRow{} }
	for _ , slot := range drives.Slots {
		number := slot.Number
		var folder string
		drive := places.Drive{}
		if has_slots {
			folder = filepath.Join( slots_folder , strconv.FormatUint( uint64( number ) , 10 ) )
			drive , _ = places.DriveOf( folder )
		}
		reply.Slots = append( reply.Slots , driveSlot{
			Number: number , Location: newLocation( &number , library.OnHost( strconv.FormatUint( uint64( number ) , 10 ) ) , drive , folder ),
			Writable: slot.Writable , TakesRepos: slot.TakesRepos , FreeBytes: slot.FreeBytes,
		})
	}
	for _ , found := range drives.Repos {
		own := added( found.Fingerprint )
		row := driveRepo{ Slot: found.Slot , Path: found.Path , FullPath: library.OnHost( found.Path ) , IsClone: is_clone( found.Path ) }
		if bytes , counted := library.Sizes.Of( found.Folder ); counted { row.StoredBytes = &bytes }
		if own != nil {
			name := own.Entry.Name
			row.AddedAs , row.OldCopy = &name , own.IsKeptCopy( found.Folder )
		}
		reply.Repos = append( reply.Repos , row )
	}
	for _ , bay := range library.Bays.Look( slots_folder , has_slots ) { reply.Bays = append( reply.Bays , newBayRow( bay ) ) }
	return
}

type addRepoRequest struct {
	Name         string `json:"name" jsonschema:"maxLength=40" jsonschema_description:"1 to 40 letters, digits, - or _. No other repo may have it." error:"name must be 1 to 40 letters, digits, - or _, starting with a letter or digit"`
	Remote       string `json:"remote,omitempty" jsonschema:"default=" jsonschema_description:"The remote it is on. Empty for a drive in a slot."`
	Path         string `json:"path" jsonschema:"maxLength=4000" jsonschema_description:"As GET /api/owner/drives gave it. On a remote, the repo's folder there." error:"path is too long"`
	Password     string `json:"password" jsonschema:"maxLength=1000" jsonschema_description:"The repo's password. It is tried first, and kept encrypted." error:"password must be at most 1000 characters"`
	View         string `json:"view,omitempty" jsonschema:"enum=merged,enum=moved,enum=newest,enum=point,default=merged" jsonschema_description:"The view shown until someone picks another."`
	MissingFiles string `json:"missing_files,omitempty" jsonschema:"enum=grey,enum=hidden,default=grey"`
}

// addRepo adds a repo that is on a drive in a slot, and starts reading it.
//
// @route("POST /api/owner/repos", summary="Add a repo",
//     tag="Backups", role=OWNER, status=201, errors=(404,409),
//     description="Add a restic repo that is on a drive in a slot, and start reading it.",
// )
func ( handlers *Handlers ) addRepo( c fiber.Ctx , in *addRepoRequest ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	own , err := library.Add( &restic.NewRepo{ Name: in.Name , Remote: in.Remote , Path: in.Path , Password: in.Password , View: in.View , MissingFiles: in.MissingFiles } )
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "repo added" , fiber.Map{ "repo": in.Name , "path": in.Path } )
	handlers.reposChanged()
	handlers.scan( own )
	reply = &okReply{ Ok: true }
	return
}

type createRepoRequest struct {
	Name     string `json:"name" jsonschema:"maxLength=40" jsonschema_description:"1 to 40 letters, digits, - or _. No other repo may have it. Its folder gets this name too." error:"name must be 1 to 40 letters, digits, - or _, starting with a letter or digit"`
	Remote   string `json:"remote,omitempty" jsonschema:"default=" jsonschema_description:"The remote to make it on. Empty for a drive in a slot."`
	Slot     uint32 `json:"slot,omitempty" jsonschema:"minimum=1,maximum=10,default=1" jsonschema_description:"The slot of the drive to make it on, if it is not on a remote. The drive has to be mounted writable." error:"slot must be 1 to 10"`
	Folder   string `json:"folder,omitempty" jsonschema:"maxLength=400,default=" jsonschema_description:"The folder on the drive or remote to put it in, such as backups. Empty for the top of the drive." error:"folder is too long"`
	Password string `json:"password,omitempty" jsonschema:"maxLength=1000,default=" jsonschema_description:"The repo's password. Empty makes one." error:"password must be at most 1000 characters"`
}

type createRepoReply struct {
	Password string `json:"password" jsonschema_description:"Without it nobody can ever read the repo again. This is the only time it is shown."`
}

// createRepo makes a new, empty restic repo on a drive in a slot.
//
// @route("POST /api/owner/repos/create", summary="Make a new repo",
//     tag="Backups", role=OWNER, status=201, errors=(409,503),
//     description="Make a new, empty restic repo on a drive in a slot, for linked computers to back up to.",
// )
func ( handlers *Handlers ) createRepo( c fiber.Ctx , in *createRepoRequest ) ( reply *createRepoReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	password := in.Password
	if password == "" { password = encryption.GenerateURLToken( 24 ) }
	own , err := library.Create( &restic.FreshRepo{ Name: in.Name , Remote: in.Remote , Slot: in.Slot , Folder: in.Folder , Password: password , AcceptsBackups: true } )
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "repo made" , fiber.Map{ "repo": in.Name , "path": own.Entry.Path } )
	handlers.reposChanged()
	handlers.scan( own )
	reply = &createRepoReply{ Password: password }
	return
}

type acceptBackupsRequest struct {
	Name    string `json:"name" path:"name"`
	Accepts bool   `json:"accepts"`
}

// acceptBackups lets linked computers add snapshots to a repo, or no longer.
//
// @route("POST /api/owner/repos/{name}/accepts-backups", summary="Let computers back up to a repo",
//     tag="Backups", role=OWNER, errors=(404,409,503),
//     description="Let linked computers add snapshots to an added repo, or no longer. They can never change or "
//         "remove what is in it.",
// )
func ( handlers *Handlers ) acceptBackups( c fiber.Ctx , in *acceptBackupsRequest ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	if err = library.SetAcceptsBackups( in.Name , in.Accepts ); err != nil { return }
	what := "repo no longer accepts backups"
	if in.Accepts { what = "repo accepts backups" }
	handlers.audit( c , logs.KindAdmin , what , fiber.Map{ "repo": in.Name } )
	handlers.reposChanged()
	reply = &okReply{ Ok: true }
	return
}

type setRepoPasswordRequest struct {
	Name     string `json:"name" path:"name"`
	Password string `json:"password" jsonschema:"maxLength=1000" jsonschema_description:"It is tried first, so the drive has to be connected." error:"password must be at most 1000 characters"`
}

// setRepoPassword changes the password this app opens an added repo with.
//
// @route("POST /api/owner/repos/{name}/password", summary="Change a repo's saved password",
//     tag="Backups", role=OWNER, errors=(404,409,503),
//     description="Change the password this app opens an added repo with. The repo's own password stays as it is.",
// )
func ( handlers *Handlers ) setRepoPassword( c fiber.Ctx , in *setRepoPasswordRequest ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	own , err := library.SetPassword( in.Name , in.Password )
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "repo password changed" , fiber.Map{ "repo": in.Name } )
	handlers.scan( own )
	reply = &okReply{ Ok: true }
	return
}

type removeRepoRequest struct {
	Name string `json:"name" path:"name"`
}

// removeRepo removes an added repo from this app.
//
// @route("POST /api/owner/repos/{name}/delete", summary="Remove a repo from this app",
//     tag="Backups", role=OWNER, errors=(404,409),
//     description="Remove an added repo from this app, with its saved password and its index. Its maps stay, and the "
//         "repo itself is not touched.",
// )
func ( handlers *Handlers ) removeRepo( c fiber.Ctx , in *removeRepoRequest ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	if err = library.Remove( in.Name ); err != nil { return }
	handlers.audit( c , logs.KindAdmin , "repo removed" , fiber.Map{ "repo": in.Name } )
	handlers.reposChanged()
	reply = &okReply{ Ok: true }
	return
}

// mapRow is a reconstruction map: the repo without the contents of its files.
type mapRow struct {
	ID        string    `json:"id"`
	Repo      string    `json:"repo"`
	MadeAt    time.Time `json:"made_at"`
	Bytes     uint64    `json:"bytes"`
	Files     uint64    `json:"files"`
	Snapshots uint64    `json:"snapshots"`
}

func newMapRow( kept *restic.Kept ) ( row mapRow ) {
	row = mapRow{ ID: kept.ID , Repo: kept.Repo , MadeAt: kept.MadeAt.UTC() , Bytes: kept.Bytes , Files: kept.Files , Snapshots: kept.Snapshots }
	return
}

type listMapsReply struct {
	Maps []mapRow `json:"maps"`
	Paged
}

// listMaps is the reconstruction maps, newest first, those of removed repos included.
//
// @route("GET /api/maps", summary="The reconstruction maps",
//     tag="Backups", role=ADMIN,
//     description="The reconstruction maps, newest first, those of removed repos included. A map is everything in a "
//         "repo but the contents of the files, still encrypted with the repo's password.",
//     mcp="list_repo_maps", read_only=True,
// )
func ( handlers *Handlers ) listMaps( c fiber.Ctx , in *Page ) ( reply *listMapsReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	rows := []mapRow{}
	for _ , kept := range library.Maps.List() { rows = append( rows , newMapRow( &kept ) ) }
	reply = &listMapsReply{}
	reply.Maps , reply.Paged = cutPage( rows , *in )
	return
}

type makeMapRequest struct {
	Repo string `json:"repo"`
}

// makeMap makes a reconstruction map of a repo now, in the background.
//
// @route("POST /api/maps", summary="Make a reconstruction map",
//     tag="Backups", role=ADMIN, status=202, errors=(404,409,503),
//     description="Make a reconstruction map of a repo now. It runs in the background; list_repos shows when it is "
//         "done. No new one is made when the repo has not changed since the last.",
//     mcp="make_repo_map",
// )
func ( handlers *Handlers ) makeMap( c fiber.Ctx , in *makeMapRequest ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	own , err := library.Get( in.Repo )
	if err != nil { return }
	if own.IsConnected() == false {
		err = refusals.Unavailable( "the drive with this repo is not connected" )
		return
	}
	if own.IsMapping() {
		err = refusals.Conflict( "a map of this repo is being made now" )
		return
	}
	handlers.audit( c , logs.KindAdmin , "reconstruction map asked for" , fiber.Map{ "repo": in.Repo } )
	go func() {
		keep := int64( handlers.cfg().Restic.MapsKeep )
		_ , _ = library.MakeMap( own , keep , handlers.reposChanged )
	}()
	reply = &okReply{ Ok: true }
	return
}

type downloadMapRequest struct {
	ID string `json:"id" query:"id" jsonschema_description:"As GET /api/maps gave it."`
}

// mapFile is the name a map is downloaded as.
func mapFile( kept *restic.Kept ) ( name string ) {
	name = kept.Repo + "-" + kept.MadeAt.UTC().Format( "20060102-150405" ) + ".map.tar"
	return
}

// downloadMap streams a reconstruction map as a tar. It is packed as it is
// sent, and a map that fails half way cuts the connection off, so it never
// looks whole.
//
// @route("GET /api/maps/download", summary="Download a reconstruction map",
//     tag="Backups", role=ADMIN, errors=(404,),
//     description="A reconstruction map as a tar. Unpacked, it is a folder restic can list the files of.",
//     reply_type="application/x-tar", reply_description="The map, always as an attachment",
//     mcp="repo_map_download_url", read_only=True, call=handlers.mapAddress,
//     mcp_title="Where to download a reconstruction map",
//     mcp_description="The address of one reconstruction map as a tar. GET it over HTTP with the same Authorization: "
//         "Bearer header this MCP connection uses; the bytes do not come through MCP.",
// )
func ( handlers *Handlers ) downloadMap( c fiber.Ctx , in *downloadMapRequest ) ( err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	kept , folder , err := library.Maps.Find( in.ID )
	if err != nil { return }
	const kind = "application/x-tar"
	c.Set( fiber.HeaderContentType , kind )
	c.Set( fiber.HeaderContentDisposition , contentDisposition( mapFile( &kept ) ) )
	c.Set( fiber.HeaderCacheControl , "private, no-store" )
	c.Set( fiber.HeaderVary , "Cookie, Authorization" )
	if c.Method() == fiber.MethodHead { return }
	handlers.audit( c , logs.KindAdmin , "downloaded a reconstruction map" , fiber.Map{ "map": kept.ID } )
	reader , writer := io.Pipe()
	go func() {
		// A failure ends the stream with it: the reader then breaks the
		// connection off instead of ending the body.
		writer.CloseWithError( restic.PackMap( folder , writer ) )
	}()
	c.Response().SetBodyStream( &outgoing{ from: reader , connection: c.RequestCtx().Conn() } , -1 )
	return
}

// mapDownload is repo_map_download_url's answer.
type mapDownload struct {
	File  string `json:"file"`
	Bytes uint64 `json:"bytes"`
	URL   string `json:"url"`
}

// mapAddress is repo_map_download_url's answer: where the map's bytes are.
func ( handlers *Handlers ) mapAddress( call *mcp.Call , in *downloadMapRequest ) ( result any , err error ) {
	var reply *mapDownload
	library , err := handlers.library( call.Ctx )
	if err == nil {
		var kept restic.Kept
		if kept , _ , err = library.Maps.Find( in.ID ); err == nil {
			query := resticFormQuery( "id" , kept.ID )
			reply = &mapDownload{ File: mapFile( &kept ) , Bytes: kept.Bytes , URL: fileURL( call , "/api/maps/download?" + query ) }
		}
	}
	result , err = mcp.Answer( reply , err )
	return
}

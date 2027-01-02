package routes

import (
	json "encoding/json"
	errors "errors"
	io "io"
	math "math"
	sort "sort"
	strings "strings"
	time "time"
	utf8 "unicode/utf8"

	fiber "github.com/gofiber/fiber/v3"

	apidoc "resticbrowser/server/apidoc"
	background "resticbrowser/server/background"
	db "resticbrowser/server/db"
	index "resticbrowser/server/index"
	jobs "resticbrowser/server/jobs"
	logs "resticbrowser/server/logs"
	mcp "resticbrowser/server/mcp"
	models "resticbrowser/server/models"
	refusals "resticbrowser/server/refusal"
	restic "resticbrowser/server/restic"
	security "resticbrowser/server/security"
)

// What the repos hold. Nothing here writes to a repo.

// resticTextShown is how much of a text file a preview shows.
const resticTextShown = 1 << 20

// backupSources are the named repos, or all of them.
func ( handlers *Handlers ) backupSources( c fiber.Ctx , names string ) ( found []index.Source , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	wanted := []string{}
	for _ , name := range strings.Split( names , "," ) {
		if trimmed := strings.TrimSpace( name ); trimmed != "" { wanted = append( wanted , trimmed ) }
	}
	for _ , own := range library.Repos() {
		if len( wanted ) > 0 && resticHas( wanted , own.Entry.Name ) == false { continue }
		// One index that does not open does not hide the other repos.
		opened , index_err := resticRepoIndex( own )
		switch {
		case index_err == nil:
			found = append( found , index.Source{ Name: own.Entry.Name , Index: opened } )
		case len( wanted ) > 0:
			err = index_err
			return
		}
	}
	for _ , name := range wanted {
		if _ , err = library.Get( name ); err != nil { return }
	}
	return
}

func resticHas( all []string , wanted string ) ( has bool ) {
	for _ , one := range all {
		if one == wanted { has = true }
	}
	return
}

// resticRepoIndex is a repo's index, if it could be opened.
func resticRepoIndex( own *restic.Repo ) ( opened *index.Index , err error ) {
	if own.Index == nil {
		err = refusals.Unavailable( "this repo's index could not be opened" )
		return
	}
	opened = own.Index
	return
}

// resticCleanPath is a path with / first, no / last, and nothing that is not a name
// between. absent is no path given at all.
func resticCleanPath( path string , absent bool ) ( clean string , err error ) {
	if absent { path = "/" }
	trimmed := strings.TrimRight( path , "/" )
	is_sound := strings.HasPrefix( path , "/" ) && strings.Contains( path , "\x00" ) == false
	for _ , name := range strings.Split( trimmed , "/" )[ 1: ] {
		if name == "" || name == "." || name == ".." { is_sound = false }
	}
	if is_sound == false {
		err = refusals.InvalidField( "path" , "path must start with / and be a whole path" )
		return
	}
	clean = trimmed
	if trimmed == "" { clean = "/" }
	return
}

// resticOptionalPath is resticCleanPath for a path that may be left out.
func resticOptionalPath( path *string ) ( clean string , err error ) {
	if path == nil { return resticCleanPath( "" , true ) }
	return resticCleanPath( *path , false )
}

// resticParseMoment reads a time as jiff does for the server this one replaces: RFC
// 3339, and the same with a space or a lowercase t or z.
func resticParseMoment( text string ) ( moment time.Time , ok bool ) {
	normal := []byte( text )
	if len( normal ) > 10 && ( normal[ 10 ] == 't' || normal[ 10 ] == ' ' ) { normal[ 10 ] = 'T' }
	if last := len( normal ) - 1; last >= 0 && normal[ last ] == 'z' { normal[ last ] = 'Z' }
	for _ , layout := range []string{ time.RFC3339Nano , "2006-01-02T15:04:05.999999999Z0700" , "2006-01-02T15:04:05.999999999Z07" } {
		if parsed , err := time.Parse( layout , string( normal ) ); err == nil {
			moment , ok = parsed , true
			return
		}
	}
	return
}

// resticAskOf is what a page wants to see. at is when, for the view point.
func resticAskOf( view string , paths string , at string , missing string ) ( ask *index.Ask , err error ) {
	chosen := index.ViewMerged
	switch view {
	case "moved":
		chosen = index.ViewMoved
	case "newest":
		chosen = index.ViewNewest
	case "point":
		chosen = index.ViewPoint
	}
	moment := int64( math.MaxInt64 )
	if at != "" {
		parsed , ok := resticParseMoment( at )
		if ok == false {
			err = refusals.InvalidField( "at" , "at must be a time" )
			return
		}
		moment = parsed.UnixMilli()
	}
	ask = &index.Ask{ View: chosen , Paths: resticPathsOf( paths ) , At: moment , HideMissing: missing == "hidden" }
	return
}

func resticPathsOf( paths string ) ( chosen index.Paths ) {
	chosen = index.PathsBackup
	if paths == "full" { chosen = index.PathsFull }
	return
}

// repoRow is a repo as the list of repos shows it.
type repoRow struct {
	Name           string     `json:"name"`
	Connected      bool       `json:"connected" jsonschema_description:"The drive with the repo is there now. What was read before still shows when it is not, but nothing can be downloaded."`
	Scanning       bool       `json:"scanning"`
	FoldersRead    uint64     `json:"folders_read" jsonschema_description:"Folders the running scan has read so far."`
	Problem        *string    `json:"problem" jsonschema_description:"Why the last scan did not work."`
	Snapshots      uint64     `json:"snapshots"`
	Files          uint64     `json:"files" jsonschema_description:"Different file paths, in all snapshots together."`
	Folders        uint64     `json:"folders"`
	ScannedAt      *time.Time `json:"scanned_at" jsonschema_description:"When the last scan that found something ended."`
	ScanSeconds    uint64     `json:"scan_seconds"`
	LatestSnapshot *time.Time `json:"latest_snapshot"`
	View           string     `json:"view" jsonschema_description:"The view shown until someone picks another."`
	MissingFiles   string     `json:"missing_files" jsonschema_description:"grey or hidden, until someone picks the other."`
	Added          bool       `json:"added" jsonschema_description:"Added on the Repos screen, where it can be changed. The others are listed in config.yaml."`
	Mapping        bool       `json:"mapping" jsonschema_description:"A reconstruction map of it is being made."`
	MapProblem     *string    `json:"map_problem" jsonschema_description:"Why the last map was not made."`
	Map            *mapRow    `json:"map" jsonschema_description:"The newest reconstruction map."`
	Writable       bool       `json:"writable" jsonschema_description:"Its drive is mounted so that this app could write to it."`
	AcceptsBackups bool       `json:"accepts_backups" jsonschema_description:"Linked computers may add snapshots to it."`
	Location       *location  `json:"location" jsonschema_description:"Where it is, or was last when it is not connected. Only admins are told."`
}

type listReposReply struct {
	Repos []repoRow `json:"repos"`
}

// resticSomeText is a text that is nothing when it is empty.
func resticSomeText( text string ) ( found *string ) {
	if text != "" { found = &text }
	return
}

// listRepos is the restic repos, what is known of each, and how its scan is doing.
//
// @route("GET /api/repos", summary="The restic repos", tag="Backups",
//     description="The restic repos, what is known of each, and how its scan is doing.",
//     mcp="list_repos", read_only=True,
// )
func ( handlers *Handlers ) listRepos( c fiber.Ctx , in *apidoc.None ) ( reply *listReposReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	is_admin := security.ActorFrom( c ).IsAdmin()
	reply = &listReposReply{ Repos: []repoRow{} }
	for _ , own := range library.Repos() {
		var snapshots []index.Snapshot
		var totals index.Totals
		if own.Index != nil {
			err = own.Index.Store.Read( func( tx *db.Tx ) ( err error ) {
				if snapshots , err = own.Index.Snapshots( tx ); err != nil { return }
				totals , err = own.Index.Totals( tx )
				return
			})
			if err != nil { return }
		}
		ready := uint64( 0 )
		latest_time := int64( 0 )
		for _ , snapshot := range snapshots {
			if snapshot.Ready == false { continue }
			if ready == 0 || snapshot.Time > latest_time { latest_time = snapshot.Time }
			ready++
		}
		row := repoRow{
			Name: own.Entry.Name , Connected: own.IsConnected() , Scanning: own.IsScanning() , FoldersRead: own.FoldersRead(),
			Snapshots: ready , Files: totals.Files , Folders: totals.Folders , ScanSeconds: totals.ScanSeconds,
			View: own.Entry.View , MissingFiles: own.Entry.MissingFiles , Added: own.IsAdded() , Mapping: own.IsMapping(),
			MapProblem: resticSomeText( own.MapProblem() ) , Writable: own.IsWritable() , AcceptsBackups: own.AcceptsBackups(),
		}
		// For a remote: why it does not answer.
		row.Problem = resticSomeText( own.Problem() )
		if row.Problem == nil {
			if far := own.Far(); far != nil { row.Problem = resticSomeText( far.Problem() ) }
		}
		if totals.ScannedAt > 0 {
			at := index.TimeOf( totals.ScannedAt * 1000 )
			row.ScannedAt = &at
		}
		if ready > 0 {
			at := index.TimeOf( latest_time )
			row.LatestSnapshot = &at
		}
		if kept := library.NewestMap( own ); kept != nil {
			map_row := newMapRow( kept )
			row.Map = &map_row
		}
		if is_admin {
			at := locationOf( library , own )
			row.Location = &at
		}
		reply.Repos = append( reply.Repos , row )
	}
	return
}

// refreshRepos has the job that looks for new snapshots run at once.
//
// @route("POST /api/refresh", summary="Look for new snapshots",
//     tag="Backups", role=ADMIN, status=202, errors=(409,),
//     description="Look for new and forgotten snapshots now. It runs in the background; list_repos shows how far it "
//         "is.",
//     mcp="refresh_repos",
// )
func ( handlers *Handlers ) refreshRepos( c fiber.Ctx , in *apidoc.None ) ( reply *okReply , err error ) {
	if _ , err = handlers.library( c ); err != nil { return }
	if handlers.Jobs == nil {
		err = refusals.NotFound( "not found" )
		return
	}
	run_err := handlers.Jobs.RunNow( background.Repos )
	switch {
	case run_err == nil:
	case errors.Is( run_err , jobs.ErrUnknown ):
		err = refusals.NotFound( "not found" )
		return
	case errors.Is( run_err , jobs.ErrRunning ):
		err = refusals.Conflict( "a scan is already running" )
		return
	default:
		err = run_err
		return
	}
	handlers.audit( c , logs.KindAdmin , "looked for new snapshots" , fiber.Map{} )
	reply = &okReply{ Ok: true }
	return
}

type snapshotRow struct {
	Repo   string    `json:"repo"`
	ID     string    `json:"id"`
	Time   time.Time `json:"time"`
	Host   string    `json:"host"`
	User   string    `json:"user"`
	Tags   []string  `json:"tags"`
	Paths  []string  `json:"paths" jsonschema_description:"The folders that were backed up, as restic recorded them."`
	Tops   []string  `json:"tops" jsonschema_description:"Where those folders are in the snapshot. Not the same as paths when restic was run on a relative path."`
	Latest bool      `json:"latest" jsonschema_description:"No later snapshot has the same host and folders."`
}

type listSnapshotsRequest struct {
	Repos string `json:"repos,omitempty" query:"repos" jsonschema_description:"Repo names with commas between them. Default all."`
	Page
}

type listSnapshotsReply struct {
	Snapshots []snapshotRow `json:"snapshots"`
	Paged
}

// resticTexts is a list of texts that is never null.
func resticTexts( texts []string ) ( all []string ) {
	all = append( []string{} , texts... )
	return
}

// listSnapshots is every snapshot of the repos, newest first.
//
// @route("GET /api/snapshots", summary="The snapshots", tag="Backups",
//     description="Every snapshot of the repos, newest first.",
//     mcp="list_snapshots", read_only=True,
// )
func ( handlers *Handlers ) listSnapshots( c fiber.Ctx , in *listSnapshotsRequest ) ( reply *listSnapshotsReply , err error ) {
	found , err := handlers.backupSources( c , in.Repos )
	if err != nil { return }
	rows := []snapshotRow{}
	for _ , source := range found {
		var snapshots []index.Snapshot
		err = source.Index.Store.Read( func( tx *db.Tx ) ( err error ) {
			snapshots , err = source.Index.Snapshots( tx )
			return
		})
		if err != nil { return }
		current := map[ uint32 ]bool{}
		for _ , number := range index.Latest( snapshots , math.MaxInt64 ) { current[ number ] = true }
		for _ , snapshot := range snapshots {
			if snapshot.Ready == false { continue }
			rows = append( rows , snapshotRow{
				Repo: source.Name , ID: snapshot.ID , Time: index.TimeOf( snapshot.Time ) , Host: snapshot.Host , User: snapshot.User,
				Tags: resticTexts( snapshot.Tags ) , Paths: resticTexts( snapshot.Paths ) , Tops: resticTexts( snapshot.Tops ) , Latest: current[ snapshot.Number ],
			})
		}
	}
	sort.SliceStable( rows , func( a int , b int ) ( before bool ) {
		if rows[ a ].Time.Equal( rows[ b ].Time ) == false {
			before = rows[ a ].Time.After( rows[ b ].Time )
			return
		}
		before = rows[ a ].ID > rows[ b ].ID
		return
	})
	reply = &listSnapshotsReply{}
	reply.Snapshots , reply.Paged = cutPage( rows , in.Page )
	return
}

// backupLook is how the tree is looked at.
type backupLook struct {
	Repos   string `json:"repos,omitempty" query:"repos" jsonschema_description:"Repo names with commas between them; more than one are shown as one tree. Default all."`
	View    string `json:"view,omitempty" query:"view" jsonschema:"enum=merged,enum=moved,enum=newest,enum=point,default=merged" jsonschema_description:"merged is every file that was in any snapshot, moved the same with moved files joined to where they are now, newest the newest version of everything, and point how it was at a time."`
	Paths   string `json:"paths,omitempty" query:"paths" jsonschema:"enum=backup,enum=full,default=backup" jsonschema_description:"backup starts at the folder that was backed up, full at the top of the disk."`
	At      string `json:"at,omitempty" query:"at" jsonschema_description:"For the view point: the moment to show, such as 2025-01-31T12:00:00Z."`
	Missing string `json:"missing,omitempty" query:"missing" jsonschema:"enum=grey,enum=hidden,default=grey" jsonschema_description:"Whether files that are not in the latest snapshot are left out (hidden) or marked (grey)."`
}

func ( look *backupLook ) ask() ( ask *index.Ask , err error ) {
	ask , err = resticAskOf( look.View , look.Paths , look.At , look.Missing )
	return
}

// backupTreeRow is one file or folder.
type backupTreeRow struct {
	Path      string     `json:"path" jsonschema_description:"Where it is in the tree that was asked for."`
	Name      string     `json:"name"`
	Kind      string     `json:"kind" jsonschema_description:"folder, file, link or other."`
	Snapshots uint64     `json:"snapshots" jsonschema_description:"How many snapshots hold it."`
	Versions  uint64     `json:"versions" jsonschema_description:"How many different contents it had."`
	FirstSeen time.Time  `json:"first_seen"`
	LastSeen  time.Time  `json:"last_seen"`
	Modified  *time.Time `json:"modified" jsonschema_description:"The newest version's own date."`
	Created   *time.Time `json:"created" jsonschema_description:"When the file was created. Only backups made on Windows have it."`
	Size      uint64     `json:"size" jsonschema_description:"The newest version's size in bytes. A folder's is the total of its files."`
	Files     *uint64    `json:"files" jsonschema_description:"How many files a folder holds, in its newest version."`
	Missing   bool       `json:"missing" jsonschema_description:"It is not in the latest snapshot of its files."`
	Repos     []string   `json:"repos" jsonschema_description:"The repos that hold it."`
	MovedFrom uint64     `json:"moved_from" jsonschema_description:"How many other places it was at before, in the moved view."`
	Newest    backupPickRow    `json:"newest" jsonschema_description:"Where its newest version is, to download it."`
}

// backupPickRow is one version in one snapshot.
type backupPickRow struct {
	Repo     string `json:"repo"`
	Snapshot string `json:"snapshot" jsonschema_description:"The snapshot's id."`
	Path     string `json:"path" jsonschema_description:"The real path in the snapshot."`
}

func newBackupPickRow( pick index.Pick ) ( row backupPickRow ) {
	row = backupPickRow{ Repo: pick.Repo , Snapshot: pick.Snapshot , Path: pick.Path }
	return
}

func newBackupPickRowOf( pick *index.Pick ) ( row *backupPickRow ) {
	if pick == nil { return }
	made := newBackupPickRow( *pick )
	row = &made
	return
}

func newBackupTreeRow( found index.Row ) ( row backupTreeRow ) {
	row = backupTreeRow{
		Path: found.Path , Name: found.Name , Kind: found.Kind , Snapshots: found.Snapshots , Versions: found.Versions,
		FirstSeen: found.FirstSeen , LastSeen: found.LastSeen , Modified: found.Modified , Created: found.Created,
		Size: found.Size , Files: found.Files , Missing: found.Missing , Repos: resticTexts( found.Repos ),
		MovedFrom: found.MovedFrom , Newest: newBackupPickRow( found.Newest ),
	}
	return
}

// resticFoldersFirst keeps the order rows have, except that folders come before the
// rest.
func resticFoldersFirst[ T any ]( rows []T , is_folder func( row T ) bool ) {
	sort.SliceStable( rows , func( a int , b int ) ( before bool ) {
		before = is_folder( rows[ a ] ) && is_folder( rows[ b ] ) == false
		return
	})
}

type listFolderRequest struct {
	backupLook
	Path *string `json:"path,omitempty" query:"path" jsonschema:"type=string" jsonschema_description:"The folder to open. Default the top."`
	Sort string `json:"sort,omitempty" query:"sort" jsonschema:"enum=name,enum=size,enum=created,enum=modified,enum=snapshots,enum=versions,enum=last_seen,default=name"`
	Dir  string `json:"dir,omitempty" query:"dir" jsonschema:"enum=asc,enum=desc,default=asc"`
	Page
}

type listFolderReply struct {
	Rows []backupTreeRow `json:"rows"`
	Paged
}

// listFolder is what a folder holds, looked at through all snapshots at once.
//
// @route("GET /api/tree", summary="Open a folder", tag="Backups",
//     description="What a folder holds, looked at through all snapshots at once. Folders come first.",
//     mcp="list_backup_folder", read_only=True,
// )
func ( handlers *Handlers ) listFolder( c fiber.Ctx , in *listFolderRequest ) ( reply *listFolderReply , err error ) {
	found , err := handlers.backupSources( c , in.Repos )
	if err != nil { return }
	path , err := resticOptionalPath( in.Path )
	if err != nil { return }
	ask , err := in.ask()
	if err != nil { return }
	rows , err := index.Tree( found , ask , path )
	if err != nil { return }
	rows = sortRows( rows , "name" , false )
	if in.Sort != "name" || in.Dir == "desc" { rows = sortRows( rows , in.Sort , in.Dir == "desc" ) }
	resticFoldersFirst( rows , func( row index.Row ) bool { return row.Kind == "folder" } )
	cut , paged := cutPage( rows , in.Page )
	reply = &listFolderReply{ Rows: []backupTreeRow{} , Paged: paged }
	for _ , row := range cut { reply.Rows = append( reply.Rows , newBackupTreeRow( row ) ) }
	return
}

type searchBackupsRequest struct {
	backupLook
	Q string `json:"q" query:"q" jsonschema:"maxLength=300" jsonschema_description:"Every word has to be in the name. A word with a / in it is looked for in the whole path." error:"q must be at most 300 characters"`
	Page
}

type searchBackupsReply struct {
	Rows []backupTreeRow `json:"rows"`
	Paged
	More bool `json:"more" jsonschema_description:"There are more matches than the search looks for: use a longer word."`
}

// searchBackups finds files and folders by name, in all snapshots at once.
//
// @route("GET /api/search", summary="Find files by name", tag="Backups",
//     description="Find files and folders by name, in all snapshots at once.",
//     mcp="search_backups", read_only=True,
// )
func ( handlers *Handlers ) searchBackups( c fiber.Ctx , in *searchBackupsRequest ) ( reply *searchBackupsReply , err error ) {
	found , err := handlers.backupSources( c , in.Repos )
	if err != nil { return }
	ask , err := in.ask()
	if err != nil { return }
	rows , more , err := index.Search( found , ask , in.Q )
	if err != nil { return }
	cut , paged := cutPage( rows , in.Page )
	reply = &searchBackupsReply{ Rows: []backupTreeRow{} , Paged: paged , More: more }
	for _ , row := range cut { reply.Rows = append( reply.Rows , newBackupTreeRow( row ) ) }
	return
}

type listVersionsRequest struct {
	backupLook
	Path   string `json:"path" query:"path" jsonschema_description:"The file or folder, as list_backup_folder or search_backups gave it."`
	Folder *bool  `json:"folder,omitempty" query:"folder" jsonschema:"type=boolean" jsonschema_description:"Set for a folder."`
}

// backupVersionRow is one version of a path.
type backupVersionRow struct {
	Repo      string     `json:"repo"`
	Path      string     `json:"path" jsonschema_description:"The real path it had."`
	Kind      string     `json:"kind"`
	Size      uint64     `json:"size"`
	Files     *uint64    `json:"files"`
	Modified  *time.Time `json:"modified"`
	Created   *time.Time `json:"created" jsonschema_description:"When the file was created. Only backups made on Windows have it."`
	Snapshots []string   `json:"snapshots" jsonschema_description:"The ids of the snapshots that hold this version, oldest first."`
	LastSeen  time.Time  `json:"last_seen"`
	Content   uint64     `json:"content" jsonschema_description:"Versions with the same number have the same content."`
	Likely    bool       `json:"likely" jsonschema_description:"The content could not be compared, because each repo cuts big files its own way: the size and the date are the same, so it is likely the same."`
	Target    *string    `json:"target" jsonschema_description:"Where a link points."`
}

type listVersionsReply struct {
	Versions  []backupVersionRow `json:"versions" jsonschema_description:"Newest first."`
	MovedFrom []string     `json:"moved_from" jsonschema_description:"Where the file was before."`
	MovedTo   *string      `json:"moved_to" jsonschema_description:"Where the file is now."`
}

// listVersions is every version of one file or folder.
//
// @route("GET /api/versions", summary="The versions of a file", tag="Backups",
//     description="Every version of one file or folder, with the snapshots that hold each.",
//     mcp="list_file_versions", read_only=True,
// )
func ( handlers *Handlers ) listVersions( c fiber.Ctx , in *listVersionsRequest ) ( reply *listVersionsReply , err error ) {
	found , err := handlers.backupSources( c , in.Repos )
	if err != nil { return }
	path , err := resticCleanPath( in.Path , false )
	if err != nil { return }
	ask , err := in.ask()
	if err != nil { return }
	versions , err := index.VersionsOf( found , ask , path , in.Folder != nil && *in.Folder )
	if err != nil { return }
	reply = &listVersionsReply{ Versions: []backupVersionRow{} , MovedFrom: resticTexts( versions.MovedFrom ) , MovedTo: versions.MovedTo }
	for _ , one := range versions.Versions {
		reply.Versions = append( reply.Versions , backupVersionRow{
			Repo: one.Repo , Path: one.Path , Kind: one.Kind , Size: one.Size , Files: one.Files , Modified: one.Modified , Created: one.Created,
			Snapshots: resticTexts( one.Snapshots ) , LastSeen: one.LastSeen , Content: one.Content , Likely: one.Likely , Target: one.Target,
		})
	}
	return
}

// backupPlace is one file or folder in one snapshot.
type backupPlace struct {
	Repo     string `json:"repo" query:"repo"`
	Snapshot string `json:"snapshot" query:"snapshot" jsonschema_description:"The snapshot's id, or at least the first 8 characters of it."`
	Path     string `json:"path" query:"path" jsonschema_description:"The real path in the snapshot."`
}

// locateBackup finds a place in the index, so restic is only ever asked for
// what is there.
func ( handlers *Handlers ) locateBackup( c fiber.Ctx , place *backupPlace ) ( library *restic.Library , own *restic.Repo , found *index.Located , err error ) {
	library , err = handlers.library( c )
	if err != nil { return }
	if own , err = library.Get( place.Repo ); err != nil { return }
	path , err := resticCleanPath( place.Path , false )
	if err != nil { return }
	opened , err := resticRepoIndex( own )
	if err != nil { return }
	found , err = index.Locate( opened , place.Snapshot , path )
	return
}

// resticDump starts restic on what was located: a file, or a folder as an
// archive. Close what it answers, which ends restic.
func resticDump( library *restic.Library , own *restic.Repo , found *index.Located , archive restic.Archive ) ( dump *restic.Dump , err error ) {
	files := own.Folder()
	if files == nil {
		err = refusals.Unavailable( "the drive with this repo is not connected" )
		return
	}
	dump , err = library.Runner.Dump( &restic.Wanted{ Repo: files , Password: own.Password() , Snapshot: found.Snapshot.ID , Path: found.Path , Archive: archive } )
	return
}

// backupCopyRow is another place with the same content.
type backupCopyRow struct {
	Repo    string `json:"repo"`
	Path    string `json:"path"`
	Size    uint64 `json:"size"`
	Current bool   `json:"current" jsonschema_description:"It is in the latest snapshot there."`
	Likely  bool   `json:"likely" jsonschema_description:"Only the name, the size and the date are the same."`
}

type findCopiesReply struct {
	Copies []backupCopyRow `json:"copies"`
}

// findCopies is where else a file's content is, in any repo.
//
// @route("GET /api/copies", summary="Other copies of a file", tag="Backups",
//     description="Where else a file's content is, in any repo.",
//     mcp="find_copies", read_only=True,
// )
func ( handlers *Handlers ) findCopies( c fiber.Ctx , in *backupPlace ) ( reply *findCopiesReply , err error ) {
	_ , own , located , err := handlers.locateBackup( c , in )
	if err != nil { return }
	all , err := handlers.backupSources( c , "" )
	if err != nil { return }
	copies , err := index.Copies( all , located , own.Entry.Name )
	if err != nil { return }
	reply = &findCopiesReply{ Copies: []backupCopyRow{} }
	for _ , one := range copies { reply.Copies = append( reply.Copies , backupCopyRow{ Repo: one.Repo , Path: one.Path , Size: one.Size , Current: one.Current , Likely: one.Likely } ) }
	return
}

type downloadBackupRequest struct {
	backupPlace
	Archive string `json:"archive,omitempty" query:"archive" jsonschema:"enum=zip,enum=tar,default=zip" jsonschema_description:"How to pack a folder."`
}

// backupHeaders are the headers of a file or folder that is sent as it is
// and always as an attachment.
func backupHeaders( c fiber.Ctx , kind string , name string ) {
	c.Set( fiber.HeaderContentType , kind )
	c.Set( fiber.HeaderContentDisposition , contentDisposition( name ) )
	c.Set( fiber.HeaderCacheControl , "private, no-store" )
	c.Set( fiber.HeaderVary , "Cookie, Authorization" )
}

// resticSendDump streams what restic dumps. size is the bytes to come, or -1 when
// they are not known. The stream is closed once it is sent or the client went,
// which ends restic. A failing restic cuts the connection off, so a download
// that broke never looks whole.
func resticSendDump( c fiber.Ctx , dump *restic.Dump , size int ) {
	c.Response().SetBodyStream( &outgoing{ from: dump , connection: c.RequestCtx().Conn() } , size )
}

// downloadBackup sends a file as it was in a snapshot, or a folder as an archive.
//
// @route("GET /api/download", summary="Download a file or a folder", tag="Backups", errors=(503,),
//     description="The file's bytes as they were in that snapshot, or a folder as an archive.",
//     reply_type="application/octet-stream", reply_description="The file, always as an attachment",
//     mcp="backup_download_url", read_only=True, call=handlers.downloadAddress,
//     mcp_title="Where to download a file from a backup",
//     mcp_description="The address of one file, or of a folder as an archive, in one snapshot. GET it over HTTP with the "
//         "same Authorization: Bearer header this MCP connection uses; the bytes do not come through MCP.",
// )
func ( handlers *Handlers ) downloadBackup( c fiber.Ctx , in *downloadBackupRequest ) ( err error ) {
	library , own , found , err := handlers.locateBackup( c , &in.backupPlace )
	if err != nil { return }
	var archive restic.Archive
	switch {
	case found.Version.Kind == index.KindFolder && in.Archive == "tar":
		archive = restic.ArchiveTar
	case found.Version.Kind == index.KindFolder:
		archive = restic.ArchiveZip
	case found.Version.Kind == index.KindFile:
	default:
		err = refusals.InvalidField( "path" , "only files and folders can be downloaded" )
		return
	}
	// The name is the last one of the path, with the archive's ending.
	name := found.Path[ strings.LastIndex( found.Path , "/" ) + 1 : ]
	if archive != "" { name += "." + archive.Extension() }
	// A HEAD starts nothing: no restic, and no note in the log.
	if c.Method() == fiber.MethodHead {
		backupHeaders( c , fiber.MIMEOctetStream , name )
		if archive == "" { c.Response().Header.SetContentLength( int( found.Version.Size ) ) }
		return
	}
	dump , err := resticDump( library , own , found , archive )
	if err != nil { return }
	handlers.audit( c , logs.KindUI , "downloaded from a backup" , fiber.Map{
		"repo": own.Entry.Name , "snapshot": found.Snapshot.ID , "path": found.Path , "size": found.Version.Size , "folder": archive != "",
	})
	backupHeaders( c , fiber.MIMEOctetStream , name )
	if archive == "" {
		resticSendDump( c , dump , int( found.Version.Size ) )
		return
	}
	resticSendDump( c , dump , -1 )
	return
}

// resticFormQuery is pairs of a name and a value as a query string, the way
// application/x-www-form-urlencoded writes them: a space is a +, and only
// letters, digits and *-._ stay as they are.
func resticFormQuery( pairs ...string ) ( query string ) {
	const hex = "0123456789ABCDEF"
	var text strings.Builder
	write := func( part string ) {
		for at := 0; at < len( part ); at++ {
			value := part[ at ]
			switch {
			case value >= 'a' && value <= 'z' , value >= 'A' && value <= 'Z' , value >= '0' && value <= '9' , value == '*' , value == '-' , value == '.' , value == '_':
				text.WriteByte( value )
			case value == ' ':
				text.WriteByte( '+' )
			default:
				text.WriteByte( '%' )
				text.WriteByte( hex[ value >> 4 ] )
				text.WriteByte( hex[ value & 15 ] )
			}
		}
	}
	for at := 0; at + 1 < len( pairs ); at += 2 {
		if at > 0 { text.WriteByte( '&' ) }
		write( pairs[ at ] )
		text.WriteByte( '=' )
		write( pairs[ at + 1 ] )
	}
	query = text.String()
	return
}

// backupDownload is backup_download_url's answer.
type backupDownload struct {
	Path string `json:"path"`
	Size uint64 `json:"size"`
	URL  string `json:"url"`
}

// downloadAddress is backup_download_url's answer: where the bytes are.
func ( handlers *Handlers ) downloadAddress( call *mcp.Call , in *downloadBackupRequest ) ( result any , err error ) {
	var reply *backupDownload
	_ , _ , found , err := handlers.locateBackup( call.Ctx , &in.backupPlace )
	if err == nil {
		query := resticFormQuery( "repo" , in.Repo , "snapshot" , found.Snapshot.ID , "path" , found.Path , "archive" , in.Archive )
		reply = &backupDownload{ Path: found.Path , Size: found.Version.Size , URL: fileURL( call , "/api/download?" + query ) }
	}
	result , err = mcp.Answer( reply , err )
	return
}

// resticShownAs is what a preview may be sent as. Everything else is shown as text,
// or not at all: a backup can hold a web page or an SVG that runs scripts.
func resticShownAs( path string ) ( kind string , shown bool ) {
	name := path[ strings.LastIndex( path , "/" ) + 1 : ]
	dot := strings.LastIndex( name , "." )
	if dot < 0 { return }
	extension := []byte( name[ dot + 1 : ] )
	for at , value := range extension {
		if value >= 'A' && value <= 'Z' { extension[ at ] = value + 32 }
	}
	shown = true
	switch string( extension ) {
	case "png":
		kind = "image/png"
	case "jpg" , "jpeg" , "jfif":
		kind = "image/jpeg"
	case "gif":
		kind = "image/gif"
	case "webp":
		kind = "image/webp"
	case "avif":
		kind = "image/avif"
	case "bmp":
		kind = "image/bmp"
	case "ico":
		kind = "image/x-icon"
	case "pdf":
		kind = "application/pdf"
	default:
		shown = false
	}
	return
}

// previewHeaders are the headers of every preview: an attachment that cannot
// run anything, and is left out of search engines.
func previewHeaders( c fiber.Ctx , kind string ) {
	c.Set( fiber.HeaderContentType , kind )
	c.Set( fiber.HeaderContentDisposition , "attachment" )
	c.Set( fiber.HeaderContentSecurityPolicy , "sandbox; default-src 'none'" )
	c.Set( fiber.HeaderCacheControl , "private, no-store" )
	c.Set( fiber.HeaderVary , "Cookie, Authorization" )
	c.Set( "X-Robots-Tag" , "noindex" )
}

// previewBackup shows a picture, a PDF, or the start of a text file.
//
// @route("GET /api/preview", summary="Look at a file", tag="Backups", errors=(413,503),
//     description="A picture, a PDF, or the start of a text file. Answers 415 for a file that is none of these.",
//     reply_type="application/octet-stream", reply_description="The picture or PDF, or the first MiB of a text",
//     mcp_http="File bytes: MCP messages are JSON. backup_download_url says where to get them.",
// )
func ( handlers *Handlers ) previewBackup( c fiber.Ctx , in *backupPlace ) ( err error ) {
	library , own , found , err := handlers.locateBackup( c , in )
	if err != nil { return }
	if found.Version.Kind != index.KindFile {
		err = refusals.With( fiber.StatusUnsupportedMediaType , "only files have a preview" )
		return
	}
	kind , shown := resticShownAs( found.Path )
	most := uint64( max( handlers.cfg().Restic.PreviewMaxMB , 0 ) ) << 20
	if shown && found.Version.Size > most {
		err = refusals.With( fiber.StatusRequestEntityTooLarge , "this file is too large to preview" )
		return
	}
	const text_kind = "text/plain; charset=utf-8"
	switch {
	case c.Method() == fiber.MethodHead:
		if shown == false { kind = text_kind }
		previewHeaders( c , kind )
	case shown:
		dump , dump_err := resticDump( library , own , found , "" )
		if dump_err != nil {
			err = dump_err
			return
		}
		previewHeaders( c , kind )
		resticSendDump( c , dump , int( found.Version.Size ) )
	default:
		dump , dump_err := resticDump( library , own , found , "" )
		if dump_err != nil {
			err = dump_err
			return
		}
		defer dump.Close()
		bytes_read , read_err := io.ReadAll( io.LimitReader( dump , resticTextShown + 1 ) )
		if read_err != nil {
			err = read_err
			return
		}
		is_cut := len( bytes_read ) > resticTextShown
		if is_cut { bytes_read = bytes_read[ : resticTextShown ] }
		text , is_text := resticAsText( bytes_read , is_cut )
		if is_text == false {
			err = refusals.With( fiber.StatusUnsupportedMediaType , "this kind of file has no preview" )
			return
		}
		previewHeaders( c , text_kind )
		c.Status( fiber.StatusOK )
		c.Response().SetBodyString( text )
	}
	return
}

// resticAsText is the bytes as text, if they are text. A cut can end inside a
// character.
func resticAsText( bytes []byte , is_cut bool ) ( text string , ok bool ) {
	for _ , value := range bytes {
		if value == 0 { return }
	}
	if utf8.Valid( bytes ) {
		text , ok = string( bytes ) , true
		return
	}
	at := 0
	for at < len( bytes ) {
		found , width := utf8.DecodeRune( bytes[ at : ] )
		if found == utf8.RuneError && width <= 1 { break }
		at += width
	}
	if utf8.FullRune( bytes[ at : ] ) == false && is_cut {
		text , ok = string( bytes[ : at ] ) , true
		return
	}
	// Old text files are often Latin-1, where every byte is a letter.
	letters := make( []rune , 0 , len( bytes ) )
	for _ , value := range bytes {
		if value < 32 && value != 9 && value != 10 && value != 12 && value != 13 && value != 27 { return }
		letters = append( letters , rune( value ) )
	}
	text , ok = string( letters ) , true
	return
}

type compareSnapshotsRequest struct {
	Repo         string  `json:"repo" query:"repo" jsonschema_description:"The repo of the first snapshot."`
	Snapshot     string  `json:"snapshot" query:"snapshot"`
	WithRepo     *string `json:"with_repo,omitempty" query:"with_repo" jsonschema:"type=string" jsonschema_description:"The repo of the second snapshot. Default the same."`
	WithSnapshot string  `json:"with_snapshot" query:"with_snapshot"`
	Path *string `json:"path,omitempty" query:"path" jsonschema:"type=string" jsonschema_description:"The folder to compare. Default the top."`
	Paths        string  `json:"paths,omitempty" query:"paths" jsonschema:"enum=backup,enum=full,default=backup" jsonschema_description:"As in list_backup_folder. With backup, folders backed up from different places line up by name."`
	Page
}

// backupDifferenceRow is one path that differs between two snapshots.
type backupDifferenceRow struct {
	Path           string     `json:"path"`
	Name           string     `json:"name"`
	Kind           string     `json:"kind"`
	Status         string     `json:"status" jsonschema_description:"added, removed, changed, or likely_same when the repos cut the file differently and only its size and date could be compared."`
	SizeBefore     *uint64    `json:"size_before"`
	SizeAfter      *uint64    `json:"size_after"`
	ModifiedBefore *time.Time `json:"modified_before"`
	ModifiedAfter  *time.Time `json:"modified_after"`
	Before         *backupPickRow   `json:"before" jsonschema_description:"Where it is in the first snapshot, to download it."`
	After          *backupPickRow   `json:"after" jsonschema_description:"Where it is in the second snapshot, to download it."`
}

type compareSnapshotsReply struct {
	Rows []backupDifferenceRow `json:"rows"`
	Paged
}

// compareSnapshots is what differs between two snapshots in one folder.
//
// @route("GET /api/compare", summary="Compare two snapshots", tag="Backups",
//     description="What differs between two snapshots in one folder. A folder is listed as changed when anything "
//         "below it differs: open it to see what.",
//     mcp="compare_snapshots", read_only=True,
// )
func ( handlers *Handlers ) compareSnapshots( c fiber.Ctx , in *compareSnapshotsRequest ) ( reply *compareSnapshotsReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	side := func( name string , id string ) ( source index.Source , number uint32 , err error ) {
		own , err := library.Get( name )
		if err != nil { return }
		opened , err := resticRepoIndex( own )
		if err != nil { return }
		snapshot , err := index.SnapshotOf( opened , id )
		if err != nil { return }
		source , number = index.Source{ Name: name , Index: opened } , snapshot.Number
		return
	}
	before , before_number , err := side( in.Repo , in.Snapshot )
	if err != nil { return }
	other := in.Repo
	if in.WithRepo != nil { other = *in.WithRepo }
	after , after_number , err := side( other , in.WithSnapshot )
	if err != nil { return }
	path , err := resticOptionalPath( in.Path )
	if err != nil { return }
	rows , err := index.Differences( before , before_number , after , after_number , resticPathsOf( in.Paths ) , path )
	if err != nil { return }
	rows = sortRows( rows , "name" , false )
	resticFoldersFirst( rows , func( row index.Difference ) bool { return row.Kind == "folder" } )
	cut , paged := cutPage( rows , in.Page )
	reply = &compareSnapshotsReply{ Rows: []backupDifferenceRow{} , Paged: paged }
	for _ , row := range cut {
		reply.Rows = append( reply.Rows , backupDifferenceRow{
			Path: row.Path , Name: row.Name , Kind: row.Kind , Status: row.Status , SizeBefore: row.SizeBefore , SizeAfter: row.SizeAfter,
			ModifiedBefore: row.ModifiedBefore , ModifiedAfter: row.ModifiedAfter , Before: newBackupPickRowOf( row.Before ) , After: newBackupPickRowOf( row.After ),
		})
	}
	return
}

type duplicateRow struct {
	Repo     string   `json:"repo"`
	Size     uint64   `json:"size" jsonschema_description:"The size of one copy."`
	Count    uint64   `json:"count"`
	Waste    uint64   `json:"waste" jsonschema_description:"What the copies after the first take."`
	Paths    []string `json:"paths" jsonschema_description:"Where they are; at most 50 of them."`
	Snapshot *string  `json:"snapshot" jsonschema_description:"A snapshot that holds the first of them."`
}

type listDuplicatesRequest struct {
	Repos string `json:"repos,omitempty" query:"repos" jsonschema_description:"Repo names with commas between them. Default all."`
	Page
}

type listDuplicatesReply struct {
	Rows []duplicateRow `json:"rows"`
	Paged
}

// listDuplicates is the files that are in the latest snapshots of a repo more than once.
//
// @route("GET /api/duplicates", summary="Files kept twice", tag="Backups",
//     description="Files of 1 KiB and more that are in the latest snapshots of a repo more than once, largest waste "
//         "first. restic itself stores such copies once: the waste is on the computer that was backed up.",
//     mcp="list_backup_duplicates", read_only=True,
// )
func ( handlers *Handlers ) listDuplicates( c fiber.Ctx , in *listDuplicatesRequest ) ( reply *listDuplicatesReply , err error ) {
	found , err := handlers.backupSources( c , in.Repos )
	if err != nil { return }
	rows := []duplicateRow{}
	for _ , source := range found {
		var groups []index.Duplicate
		err = source.Index.Store.Read( func( tx *db.Tx ) ( err error ) {
			groups , err = source.Index.Duplicates( tx )
			return
		})
		if err != nil { return }
		for _ , group := range groups {
			rows = append( rows , duplicateRow{ Repo: source.Name , Size: group.Size , Count: group.Count , Waste: group.Waste() , Paths: resticTexts( group.Paths ) } )
		}
	}
	sort.SliceStable( rows , func( a int , b int ) ( before bool ) {
		before = rows[ a ].Waste > rows[ b ].Waste
		return
	})
	cut , paged := cutPage( rows , in.Page )
	for at := range cut {
		for _ , source := range found {
			if source.Name != cut[ at ].Repo || len( cut[ at ].Paths ) == 0 { continue }
			if cut[ at ].Snapshot , err = index.CurrentHolder( source.Index , cut[ at ].Paths[ 0 ] ); err != nil { return }
			break
		}
	}
	reply = &listDuplicatesReply{ Rows: cut , Paged: paged }
	return
}

// viewSettings is how an account looks at the repos. An empty value was never
// chosen.
type viewSettings struct {
	Repos   []string `json:"repos" jsonschema:"maxItems=200" jsonschema_description:"The repos shown, by name. Empty means all of them."`
	Layout  string   `json:"layout" jsonschema:"enum=,enum=separate,enum=merged" jsonschema_description:"separate shows one top folder for each repo, merged one tree of them all."`
	View    string   `json:"view" jsonschema:"enum=,enum=merged,enum=moved,enum=newest,enum=point"`
	Paths   string   `json:"paths" jsonschema:"enum=,enum=backup,enum=full" jsonschema_description:"backup starts at the folder that was backed up, full at the top of the disk."`
	Missing string   `json:"missing" jsonschema:"enum=,enum=grey,enum=hidden" jsonschema_description:"What to do with files that are not in the latest snapshot."`
	Style   string   `json:"style,omitempty" jsonschema:"enum=,enum=tree,enum=list,enum=icons,default=" jsonschema_description:"How the files are laid out: tree opens folders in place, list and icons show one folder at a time."`
	Columns []string `json:"columns,omitempty" jsonschema:"maxItems=8,default=[]" jsonschema_description:"The columns shown beside the name: snapshots, versions, size, created, modified, first_seen, last_seen and repos, or only none. Empty means the usual ones."`
}

// MarshalJSON writes every field, and the lists as lists: the settings of an
// account that never chose are all there, and empty.
func ( settings viewSettings ) MarshalJSON() ( raw []byte , err error ) {
	raw , err = json.Marshal( struct {
		Repos   []string `json:"repos"`
		Layout  string   `json:"layout"`
		View    string   `json:"view"`
		Paths   string   `json:"paths"`
		Missing string   `json:"missing"`
		Style   string   `json:"style"`
		Columns []string `json:"columns"`
	}{ resticTexts( settings.Repos ) , settings.Layout , settings.View , settings.Paths , settings.Missing , settings.Style , resticTexts( settings.Columns ) } )
	return
}

// getViewSettings is how the account looks at the repos.
//
// @route("GET /api/view-settings", summary="Your view settings", tag="Backups",
//     description="How your account looks at the repos. An empty value was never chosen.",
//     mcp="get_view_settings", read_only=True,
// )
func ( handlers *Handlers ) getViewSettings( c fiber.Ctx , in *apidoc.None ) ( reply *viewSettings , err error ) {
	if _ , err = handlers.library( c ); err != nil { return }
	var found models.ViewSettings
	err = handlers.store( c ).Read( func( tx *db.Tx ) ( err error ) {
		found , err = models.GetViewSettings( tx , security.UserFrom( c ).ID )
		return
	})
	if err != nil { return }
	reply = &viewSettings{ Repos: found.Repos , Layout: found.Layout , View: found.View , Paths: found.Paths , Missing: found.Missing , Style: found.Style , Columns: found.Columns }
	return
}

// setViewSettings keeps how the account looks at the repos.
//
// @route("POST /api/view-settings", summary="Change your view settings", tag="Backups",
//     description="Keep how your account looks at the repos. Replaces the whole set.",
//     mcp="set_view_settings",
// )
func ( handlers *Handlers ) setViewSettings( c fiber.Ctx , in *viewSettings ) ( reply *okReply , err error ) {
	if _ , err = handlers.library( c ); err != nil { return }
	settings := models.ViewSettings{ Repos: in.Repos , Layout: in.Layout , View: in.View , Paths: in.Paths , Missing: in.Missing , Style: in.Style , Columns: in.Columns }
	err = handlers.store( c ).Write( func( tx *db.Tx ) error { return models.SetViewSettings( tx , security.UserFrom( c ).ID , &settings ) } )
	if err != nil { return }
	reply = &okReply{ Ok: true }
	return
}

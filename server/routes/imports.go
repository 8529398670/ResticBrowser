package routes

import (
	strings "strings"
	time "time"

	fiber "github.com/gofiber/fiber/v3"

	apidoc "resticbrowser/server/apidoc"
	background "resticbrowser/server/background"
	db "resticbrowser/server/db"
	logs "resticbrowser/server/logs"
	models "resticbrowser/server/models"
	restic "resticbrowser/server/restic"
)

// Importing the files of a remote or a drive into a repo, on the Remotes screen.

type addImportRequest struct {
	Name     string    `json:"name" jsonschema:"minLength=1,maxLength=60" error:"name must be 1 to 60 characters"`
	Remote   string    `json:"remote,omitempty" jsonschema:"default=" jsonschema_description:"The remote to import from. Empty for a drive in a slot."`
	Folder   string    `json:"folder,omitempty" jsonschema:"maxLength=4000,default=" jsonschema_description:"The folder to import, with everything below it. On a drive it begins with the slot: 1/Photos." error:"folder is too long"`
	Repo     string    `json:"repo" jsonschema_description:"An added repo on a drive that is mounted writable."`
	Put      string    `json:"put" jsonschema:"maxLength=1000" jsonschema_description:"The folder the files get in the repo, such as /gdrive/Photos." error:"put must be at most 1000 characters"`
	Excludes []string  `json:"excludes,omitempty" jsonschema:"default=[]" jsonschema_description:"Patterns of files to leave out, as restic's --exclude takes them."`
	Skip     *[]string `json:"skip,omitempty" jsonschema_description:"Groups of the usual junk to leave out, from GET /api/owner/junk. Left out, it is the usual ones."`
	Rename   bool      `json:"rename,omitempty" jsonschema:"default=true" jsonschema_description:"Google Drive can have files with the same name in one folder. All but one get a new name in the repo, such as Essay (2).docx. Without this they are left out."`
	At       *string   `json:"at,omitempty" jsonschema_description:"HH:MM to import every day. Left out, it runs once."`
	Zone     string    `json:"zone,omitempty" jsonschema:"default=UTC" jsonschema_description:"The time zone of that time, such as Europe/Berlin."`
}

type importStartedReply struct {
	ID string `json:"id"`
}

// addImport imports a folder into a repo as a snapshot.
//
// @route("POST /api/owner/imports", summary="Import a folder into a repo",
//     tag="Backups", role=OWNER, status=202, errors=(404,409,503),
//     description="Import a folder into a repo as a snapshot, now and, if wanted, every day. Files go straight from "
//         "there into the repo. Those that did not change since the last time are not read again.",
// )
func ( handlers *Handlers ) addImport( c fiber.Ctx , in *addImportRequest ) ( reply *importStartedReply , err error ) {
	if in.At != nil {
		if err = checkTime( *in.At ); err != nil { return }
	}
	if err = checkZone( in.Zone ); err != nil { return }
	if err = checkExcludes( in.Excludes ); err != nil { return }
	library , err := handlers.library( c )
	if err != nil { return }
	skip := restic.Usual()
	if in.Skip != nil { skip = *in.Skip }
	one , err := library.AddImport( &restic.WantedImport{
		Name: strings.TrimSpace( in.Name ) , Remote: in.Remote , Folder: in.Folder , Repo: in.Repo , Put: in.Put,
		Excludes: in.Excludes , Skip: skip , Rename: in.Rename , At: in.At , Zone: in.Zone,
	})
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "import added" , fiber.Map{ "import": one.Name , "remote": one.Remote , "folder": in.Folder , "repo": one.Repo } )
	handlers.takeUp( background.Imports , restic.ImportsTopic )
	reply = &importStartedReply{ ID: one.ID }
	return
}

type importIDPath struct {
	ID string `json:"id" path:"id"`
}

type changeImportRequest struct {
	ID       string    `json:"id" path:"id"`
	Name     *string   `json:"name,omitempty" jsonschema:"minLength=1,maxLength=60" error:"name must be 1 to 60 characters"`
	At       *string   `json:"at,omitempty" jsonschema_description:"HH:MM, or empty for one that runs only when asked."`
	Zone     *string   `json:"zone,omitempty"`
	Paused   *bool     `json:"paused,omitempty"`
	Excludes *[]string `json:"excludes,omitempty" jsonschema_description:"For its next run."`
	Skip     *[]string `json:"skip,omitempty" jsonschema_description:"Groups of the usual junk to leave out from its next run on."`
	Rename   *bool     `json:"rename,omitempty" jsonschema_description:"Give files with the same name in one folder new names from its next run on."`
}

// changeImport changes an import.
//
// @route("POST /api/owner/imports/{id}", summary="Change an import",
//     tag="Backups", role=OWNER, errors=(404,),
//     description="Change an import. What is left out stays as it is.",
// )
func ( handlers *Handlers ) changeImport( c fiber.Ctx , in *changeImportRequest ) ( reply *okReply , err error ) {
	if _ , err = handlers.library( c ); err != nil { return }
	if in.At != nil && *in.At != "" {
		if err = checkTime( *in.At ); err != nil { return }
	}
	if in.Zone != nil {
		if err = checkZone( *in.Zone ); err != nil { return }
	}
	if in.Excludes != nil {
		if err = checkExcludes( *in.Excludes ); err != nil { return }
		if _ , err = restic.Patterns( *in.Excludes ); err != nil { return }
	}
	if in.Skip != nil {
		if err = restic.Check( *in.Skip ); err != nil { return }
	}
	var one *models.Import
	err = handlers.control().Write( func( tx *db.Tx ) ( err error ) {
		one , err = models.ChangeImport( tx , in.ID , func( one *models.Import ) error {
			if in.Name != nil { one.Name = strings.TrimSpace( *in.Name ) }
			if in.At != nil {
				one.At = nil
				if *in.At != "" {
					at := *in.At
					one.At = &at
				}
			}
			if in.Zone != nil { one.Zone = *in.Zone }
			if in.Paused != nil { one.Paused = *in.Paused }
			if in.Excludes != nil { one.Excludes = append( []string{} , *in.Excludes... ) }
			if in.Skip != nil { one.Skip = append( []string{} , *in.Skip... ) }
			if in.Rename != nil { one.Rename = *in.Rename }
			return nil
		})
		return
	})
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "import changed" , fiber.Map{ "import": one.Name , "paused": one.Paused } )
	handlers.changed( restic.ImportsTopic )
	reply = &okReply{ Ok: true }
	return
}

// runImport runs an import now.
//
// @route("POST /api/owner/imports/{id}/run", summary="Run an import now",
//     tag="Backups", role=OWNER, errors=(404,409),
//     description="Run an import now. A stopped or failed one goes on from where it was.",
// )
func ( handlers *Handlers ) runImport( c fiber.Ctx , in *importIDPath ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	one , err := library.StartImport( in.ID )
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "import started" , fiber.Map{ "import": one.Name } )
	handlers.takeUp( background.Imports , restic.ImportsTopic )
	reply = &okReply{ Ok: true }
	return
}

// stopImport stops an import.
//
// @route("POST /api/owner/imports/{id}/stop", summary="Stop an import",
//     tag="Backups", role=OWNER, errors=(404,409),
//     description="Stop an import. What it wrote to the repo stays, and it can go on from there.",
// )
func ( handlers *Handlers ) stopImport( c fiber.Ctx , in *importIDPath ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	if err = library.StopImport( in.ID ); err != nil { return }
	handlers.audit( c , logs.KindAdmin , "import stopped" , fiber.Map{ "import": in.ID } )
	handlers.changed( restic.ImportsTopic )
	reply = &okReply{ Ok: true }
	return
}

// deleteImport takes an import off the list.
//
// @route("POST /api/owner/imports/{id}/delete", summary="Remove an import",
//     tag="Backups", role=OWNER, errors=(404,409),
//     description="Take an import off the list. The snapshots it made stay in the repo.",
// )
func ( handlers *Handlers ) deleteImport( c fiber.Ctx , in *importIDPath ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	if err = library.RemoveImport( in.ID ); err != nil { return }
	handlers.audit( c , logs.KindAdmin , "import removed" , fiber.Map{ "import": in.ID } )
	handlers.changed( restic.ImportsTopic )
	reply = &okReply{ Ok: true }
	return
}

type skippedFile struct {
	Path    string `json:"path"`
	Problem string `json:"problem"`
}

type importRow struct {
	ID             string        `json:"id"`
	Name           string        `json:"name"`
	Remote         string        `json:"remote" jsonschema_description:"Empty for a drive."`
	Folder         string        `json:"folder" jsonschema_description:"The folder on the remote."`
	From           *location     `json:"from" jsonschema_description:"The folder on a drive. Null for a remote."`
	Repo           string        `json:"repo"`
	Put            string        `json:"put"`
	Excludes       []string      `json:"excludes"`
	Skip           []string      `json:"skip" jsonschema_description:"The groups of junk it leaves out."`
	Rename         bool          `json:"rename" jsonschema_description:"Files with the same name in one folder get new names in the repo."`
	At             *string       `json:"at"`
	Zone           string        `json:"zone"`
	Paused         bool          `json:"paused"`
	State          string        `json:"state" jsonschema_description:"running, waiting, stopped, failed or done."`
	Live           bool          `json:"live" jsonschema_description:"It works now. One that runs and is not live waits for another import."`
	Stopping       bool          `json:"stopping" jsonschema_description:"It was asked to stop and is about to."`
	Problem        string        `json:"problem" jsonschema_description:"Why it waits or failed."`
	RetryAt        *time.Time    `json:"retry_at"`
	File           string        `json:"file" jsonschema_description:"The file it reads now."`
	Folders        uint64        `json:"folders" jsonschema_description:"What this run looked at and read. A file that did not change is not read."`
	Files          uint64        `json:"files"`
	Bytes          uint64        `json:"bytes"`
	Written        uint64        `json:"written" jsonschema_description:"What of it the repo did not have yet, compressed."`
	BytesPerSecond *uint64       `json:"bytes_per_second"`
	DoneFiles      uint64        `json:"done_files" jsonschema_description:"How far it is through all there is, with the files that did not change."`
	DoneBytes      uint64        `json:"done_bytes"`
	TotalFiles     *uint64       `json:"total_files" jsonschema_description:"All there is. Null until it is counted, and when it does not run."`
	TotalBytes     *uint64       `json:"total_bytes"`
	Skipped        []skippedFile `json:"skipped" jsonschema_description:"Files that did not read: the first 200, and how many there were."`
	SkippedCount   uint64        `json:"skipped_count"`
	CanRename      bool          `json:"can_rename" jsonschema_description:"Some were left out for their name, and would not be with rename."`
	Renamed        uint64        `json:"renamed" jsonschema_description:"How many files or folders got a new name in the last run."`
	Snapshot       string        `json:"snapshot" jsonschema_description:"The newest snapshot it made."`
	Unchanged      bool          `json:"unchanged" jsonschema_description:"The last run found nothing new, so it made no snapshot."`
	StartedAt      *time.Time    `json:"started_at"`
	EndedAt        *time.Time    `json:"ended_at"`
	LastSuccess    *time.Time    `json:"last_success"`
	NextAt         *time.Time    `json:"next_at"`
}

type listImportsReply struct {
	Imports []importRow `json:"imports"`
}

func newImportRow( library *restic.Library , one *models.Import ) ( row importRow ) {
	has_same := one.Rename == false
	if has_same {
		has_same = false
		for _ , file := range one.Skipped {
			if file.Problem == restic.ImportSameName { has_same = true }
		}
	}
	row = importRow{
		ID: one.ID , Name: one.Name , Remote: one.Remote , Folder: one.Folder , Repo: one.Repo , Put: one.Put,
		Excludes: listOf( one.Excludes ) , Skip: listOf( one.Skip ) , Rename: one.Rename , At: one.At , Zone: one.Zone,
		Paused: one.Paused , State: one.State.Name() , Problem: one.Problem , RetryAt: one.RetryAt,
		Files: one.Files , Bytes: one.Bytes , Written: one.Written , Skipped: []skippedFile{} , SkippedCount: one.SkippedCount,
		CanRename: has_same && library.Remotes.TellsApart( one.Remote ) , Renamed: one.Renamed , Snapshot: one.Snapshot,
		Unchanged: one.Unchanged , StartedAt: one.StartedAt , EndedAt: one.EndedAt , LastSuccess: one.LastSuccess,
	}
	if one.State != models.StateRunning { row.NextAt = one.Next() }
	for _ , file := range one.Skipped { row.Skipped = append( row.Skipped , skippedFile{ Path: file.Path , Problem: file.Problem } ) }
	if one.Remote == "" {
		from := locationAt( library , &one.Place )
		row.From = &from
	}
	live , is_running := library.Imports.Live( one.ID )
	if is_running == false { return }
	row.Live , row.Stopping , row.File = true , live.IsStopping() , live.File()
	row.Folders , row.DoneFiles , row.DoneBytes = live.Folders.Load() , live.DoneFiles.Load() , live.DoneBytes.Load()
	row.Files , row.Bytes , row.Written = row.Files + live.Files.Load() , row.Bytes + live.Bytes.Load() , row.Written + live.Written.Load()
	row.BytesPerSecond = live.Speed()
	if total := live.Total(); total != nil { row.TotalFiles , row.TotalBytes = &total.Files , &total.Bytes }
	return
}

// listImports is the imports, and how far each is.
//
// @route("GET /api/owner/imports", summary="The imports",
//     tag="Backups", role=OWNER,
//     description="The imports, and how far each is.",
// )
func ( handlers *Handlers ) listImports( c fiber.Ctx , in *apidoc.None ) ( reply *listImportsReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	var all []*models.Import
	err = handlers.control().Read( func( tx *db.Tx ) ( err error ) {
		all , err = models.ListImports( tx )
		return
	})
	if err != nil { return }
	reply = &listImportsReply{ Imports: []importRow{} }
	for _ , one := range all { reply.Imports = append( reply.Imports , newImportRow( library , one ) ) }
	return
}

type junkGroup struct {
	ID       string   `json:"id"`
	Usual    bool     `json:"usual" jsonschema_description:"Picked for a new backup or import."`
	Patterns []string `json:"patterns" jsonschema_description:"What it leaves out, as restic's --exclude takes it."`
}

type listJunkReply struct {
	Groups []junkGroup `json:"groups"`
}

// listJunk is the groups of files that systems, apps and tools leave behind.
//
// @route("GET /api/owner/junk", summary="The usual junk to leave out",
//     tag="Backups", role=OWNER,
//     description="The groups of files that systems, apps and tools leave behind, which a backup or an import can "
//         "leave out.",
// )
func ( handlers *Handlers ) listJunk( c fiber.Ctx , in *apidoc.None ) ( reply *listJunkReply , err error ) {
	reply = &listJunkReply{ Groups: []junkGroup{} }
	for _ , group := range restic.Groups {
		reply.Groups = append( reply.Groups , junkGroup{ ID: group.ID , Usual: group.Usual , Patterns: listOf( restic.Of( []string{ group.ID } ) ) } )
	}
	return
}

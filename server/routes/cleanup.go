package routes

import (
	time "time"

	fiber "github.com/gofiber/fiber/v3"

	apidoc "resticbrowser/server/apidoc"
	background "resticbrowser/server/background"
	index "resticbrowser/server/index"
	logs "resticbrowser/server/logs"
	models "resticbrowser/server/models"
	restic "resticbrowser/server/restic"
)

// Taking snapshots off a repo's list, on the Clean up screen, and putting them
// back.

// cleanupList is a list that is never null in the reply.
func cleanupList( items []string ) ( list []string ) {
	list = items
	if list == nil { list = []string{} }
	return
}

// followCleanup has the indexes follow at once. If a scan is just running, its
// next one does.
func ( handlers *Handlers ) followCleanup() { handlers.takeUp( background.Repos , restic.ReposTopic ) }

type cleanupRepo struct {
	Name    string  `json:"name"`
	Problem *string `json:"problem" jsonschema_description:"Why nothing can be removed from it now: in_config, remote, not_connected, read_only or in_use. Null when it can."`
}

type leftoverRow struct {
	Repo         string    `json:"repo"`
	Snapshot     string    `json:"snapshot"`
	Time         time.Time `json:"time"`
	Host         string    `json:"host"`
	Paths        []string  `json:"paths"`
	Tags         []string  `json:"tags"`
	Keep         string    `json:"keep" jsonschema_description:"The snapshot of the same computer, date and folders that has everything this one has."`
	MissingFiles uint64    `json:"missing_files" jsonschema_description:"How many files that one has and this one does not."`
}

type removedRow struct {
	ID        string     `json:"id"`
	Repo      string     `json:"repo"`
	Snapshot  string     `json:"snapshot"`
	Time      time.Time  `json:"time"`
	Host      string     `json:"host"`
	Paths     []string   `json:"paths"`
	Tags      []string   `json:"tags"`
	RemovedAt *time.Time `json:"removed_at"`
}

type getCleanupReply struct {
	Repos     []cleanupRepo `json:"repos"`
	Leftovers []leftoverRow `json:"leftovers"`
	Removed   []removedRow  `json:"removed"`
}

// getCleanup is the snapshots that another one makes needless, and those that were removed.
//
// @route("GET /api/owner/cleanup", summary="Snapshots to clean up",
//     tag="Backups", role=OWNER,
//     description="The snapshots that another one makes needless, as when a backup was run again for the files it could "
//         "not read, and those that were removed and can be put back.",
// )
func ( handlers *Handlers ) getCleanup( c fiber.Ctx , in *apidoc.None ) ( reply *getCleanupReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	reply = &getCleanupReply{ Repos: []cleanupRepo{} , Leftovers: []leftoverRow{} , Removed: []removedRow{} }
	for _ , own := range library.Repos() {
		name := own.Entry.Name
		row := cleanupRepo{ Name: name }
		if problem := restic.CleanupProblem( own ); problem != "" { row.Problem = &problem }
		reply.Repos = append( reply.Repos , row )
		// One repo that does not open does not hide the others.
		found , _ := library.Leftovers( own )
		for _ , one := range found {
			reply.Leftovers = append( reply.Leftovers , leftoverRow{
				Repo: name , Snapshot: one.Snapshot.ID , Time: index.TimeOf( one.Snapshot.Time ) , Host: one.Snapshot.Host,
				Paths: cleanupList( one.Snapshot.Paths ) , Tags: cleanupList( one.Snapshot.Tags ) , Keep: one.Keep.ID , MissingFiles: one.Missing,
			})
		}
	}
	removed , err := library.RemovedSnapshots()
	if err != nil { return }
	for _ , one := range removed { reply.Removed = append( reply.Removed , newRemovedRow( one.Repo.Entry.Name , one.Snapshot ) ) }
	return
}

func newRemovedRow( repo string , one *models.RemovedSnapshot ) ( row removedRow ) {
	row = removedRow{
		ID: one.ID , Repo: repo , Snapshot: one.Snapshot , Time: index.TimeOf( one.Time ) , Host: one.Host,
		Paths: cleanupList( one.Paths ) , Tags: cleanupList( one.Tags ) , RemovedAt: one.RemovedAt,
	}
	return
}

type onlyInSnapshotRequest struct {
	Repo     string `json:"repo" query:"repo"`
	Snapshot string `json:"snapshot" query:"snapshot" jsonschema_description:"The whole id of a snapshot."`
}

type onlyInSnapshotReply struct {
	Files uint64   `json:"files" jsonschema_description:"How many files no other snapshot of the repo has, at any path."`
	Bytes uint64   `json:"bytes"`
	Some  []string `json:"some" jsonschema_description:"The paths of some of them."`
}

// onlyInSnapshot is what would be in no snapshot of its repo any more if this one was removed.
//
// @route("GET /api/owner/cleanup/only", summary="What only one snapshot has",
//     tag="Backups", role=OWNER, errors=(404,503),
//     description="What would be in no snapshot of its repo any more if this one was removed.",
// )
func ( handlers *Handlers ) onlyInSnapshot( c fiber.Ctx , in *onlyInSnapshotRequest ) ( reply *onlyInSnapshotReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	only , err := library.OnlyIn( in.Repo , in.Snapshot )
	if err != nil { return }
	reply = &onlyInSnapshotReply{ Files: only.Files , Bytes: only.Bytes , Some: cleanupList( only.Some ) }
	return
}

type removeSnapshotRequest struct {
	Repo      string `json:"repo"`
	Snapshot  string `json:"snapshot" jsonschema_description:"The whole id of the snapshot to remove."`
	Keep      string `json:"keep,omitempty" jsonschema:"default=" jsonschema_description:"The snapshot that has everything it has. restic compares the two first, and nothing is removed if that is not so. Empty to remove it whatever others have."`
	LostFiles uint64 `json:"lost_files,omitempty" jsonschema:"default=0" jsonschema_description:"Without keep: how many files that no other snapshot has may go, as GET /api/owner/cleanup/only gave it. With more than that, nothing is removed."`
}

type removeSnapshotReply struct {
	ID string `json:"id" jsonschema_description:"What puts it back."`
}

// removeSnapshot takes a snapshot off a repo's list.
//
// @route("POST /api/owner/cleanup/remove", summary="Remove a snapshot",
//     tag="Backups", role=OWNER, errors=(404,409,503),
//     description="Take a snapshot off a repo's list. No file contents are deleted, so this frees no space, and the "
//         "snapshot can be put back until somebody prunes the repo with restic.",
// )
func ( handlers *Handlers ) removeSnapshot( c fiber.Ctx , in *removeSnapshotRequest ) ( reply *removeSnapshotReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	because := restic.Because{ Accepted: in.LostFiles }
	if in.Keep != "" { because = restic.Because{ Keep: in.Keep } }
	one , err := library.RemoveSnapshot( in.Repo , in.Snapshot , because )
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "snapshot removed" , fiber.Map{ "repo": in.Repo , "snapshot": in.Snapshot , "kept": in.Keep , "paths": cleanupList( one.Paths ) } )
	handlers.followCleanup()
	reply = &removeSnapshotReply{ ID: one.ID }
	return
}

type putSnapshotBackRequest struct {
	ID string `json:"id" path:"id"`
}

// putSnapshotBack puts a removed snapshot back, with its old id.
//
// @route("POST /api/owner/cleanup/removed/{id}/put-back", summary="Put a snapshot back",
//     tag="Backups", role=OWNER, errors=(404,409,503),
//     description="Put a removed snapshot back, with its old id. It is refused when the repo no longer has all of its "
//         "files.",
// )
func ( handlers *Handlers ) putSnapshotBack( c fiber.Ctx , in *putSnapshotBackRequest ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	name , one , err := library.PutBack( in.ID )
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "snapshot put back" , fiber.Map{ "repo": name , "snapshot": one.Snapshot } )
	handlers.followCleanup()
	reply = &okReply{ Ok: true }
	return
}

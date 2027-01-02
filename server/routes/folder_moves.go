package routes

import (
	time "time"

	fiber "github.com/gofiber/fiber/v3"

	apidoc "resticbrowser/server/apidoc"
	background "resticbrowser/server/background"
	db "resticbrowser/server/db"
	logs "resticbrowser/server/logs"
	models "resticbrowser/server/models"
	restic "resticbrowser/server/restic"
)

// Moving a folder to another place inside its repo, from the Browse screen.

type moveFolderRequest struct {
	Name string `json:"name" path:"name"`
	From string `json:"from" jsonschema:"minLength=1,maxLength=4000" jsonschema_description:"The folder's whole path in the repo, such as /Misc/Notes. GET /api/tree with paths=full gives it." error:"from must be 1 to 4000 characters"`
	To   string `json:"to" jsonschema:"minLength=1,maxLength=4000" jsonschema_description:"The whole path it gets, with its name: /School/Notes. Folders on the way are made." error:"to must be 1 to 4000 characters"`
}

type comesBackRow struct {
	Kind string `json:"kind" jsonschema_description:"backup (of a linked computer), import or copy."`
	Name string `json:"name"`
}

type previewFolderMoveReply struct {
	Snapshots uint64         `json:"snapshots" jsonschema_description:"How many snapshots have the folder. Each gets one that takes its place."`
	Joined    uint64         `json:"joined" jsonschema_description:"How many of them have something at the new place already, which it is joined with."`
	Files     uint64         `json:"files" jsonschema_description:"What the newest state of the folder holds."`
	Bytes     uint64         `json:"bytes"`
	Clashes   []string       `json:"clashes" jsonschema_description:"Paths that two different files would have. With any, the move cannot be done. At most 100."`
	ComesBack []comesBackRow `json:"comes_back" jsonschema_description:"What saves to the old place, so the folder is there again after its next run."`
	Follows   []string       `json:"follows" jsonschema_description:"Imports that go to the new place from then on."`
	Clones    uint64         `json:"clones" jsonschema_description:"Clones of the repo. They keep the old snapshots beside the new ones."`
}

// previewFolderMove says what moving a folder inside its repo would do.
//
// @route("POST /api/owner/repos/{name}/folders/preview", summary="Preview a move of a folder",
//     tag="Backups", role=OWNER, errors=(404,409,503),
//     description="What moving a folder inside its repo would do. Nothing is changed.",
// )
func ( handlers *Handlers ) previewFolderMove( c fiber.Ctx , in *moveFolderRequest ) ( reply *previewFolderMoveReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	found , err := library.PreviewFolderMove( in.Name , in.From , in.To )
	if err != nil { return }
	reply = &previewFolderMoveReply{
		Snapshots: uint64( found.Snapshots ) , Joined: uint64( found.Joined ) , Files: found.Files , Bytes: found.Bytes,
		Clashes: listOf( found.Clashes ) , ComesBack: []comesBackRow{} , Follows: listOf( found.Follows ) , Clones: uint64( found.Clones ),
	}
	for _ , one := range found.ComesBack { reply.ComesBack = append( reply.ComesBack , comesBackRow{ Kind: one.Kind , Name: one.Name } ) }
	return
}

type folderMoveStartedReply struct {
	ID string `json:"id"`
}

// moveFolder moves a folder to another place inside its repo.
//
// @route("POST /api/owner/repos/{name}/folders/move", summary="Move a folder inside a repo",
//     tag="Backups", role=OWNER, status=202, errors=(404,409,503),
//     description="Move a folder to another place inside its repo, in every snapshot that has it. Each of those is "
//         "replaced by one with the same date, computer and tags, after all new ones were compared with the "
//         "old. No file contents are read or written. The old snapshots can be put back on the Clean up screen "
//         "until the repo is pruned.",
// )
func ( handlers *Handlers ) moveFolder( c fiber.Ctx , in *moveFolderRequest ) ( reply *folderMoveStartedReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	one , err := library.MoveFolder( in.Name , in.From , in.To )
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "folder move started" , fiber.Map{ "repo": one.Repo , "from": one.From , "to": one.To } )
	handlers.takeUp( background.FolderMoves , restic.FolderMovesTopic )
	reply = &folderMoveStartedReply{ ID: one.ID }
	return
}

type folderMoveIDPath struct {
	ID string `json:"id" path:"id"`
}

// stopFolderMove stops a move of a folder.
//
// @route("POST /api/owner/folder-moves/{id}/stop", summary="Stop a move of a folder",
//     tag="Backups", role=OWNER, errors=(404,409),
//     description="Stop a move of a folder. New snapshots that it made stay beside the old ones until it goes on.",
// )
func ( handlers *Handlers ) stopFolderMove( c fiber.Ctx , in *folderMoveIDPath ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	if err = library.StopFolderMove( in.ID ); err != nil { return }
	handlers.audit( c , logs.KindAdmin , "folder move stopped" , fiber.Map{ "move": in.ID } )
	handlers.changed( restic.FolderMovesTopic )
	reply = &okReply{ Ok: true }
	return
}

// continueFolderMove has a stopped or failed move of a folder go on.
//
// @route("POST /api/owner/folder-moves/{id}/continue", summary="Continue a move of a folder",
//     tag="Backups", role=OWNER, errors=(404,409),
//     description="Have a stopped or failed move of a folder go on. Snapshots that came since are moved too.",
// )
func ( handlers *Handlers ) continueFolderMove( c fiber.Ctx , in *folderMoveIDPath ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	if _ , err = library.ContinueFolderMove( in.ID ); err != nil { return }
	handlers.audit( c , logs.KindAdmin , "folder move continued" , fiber.Map{ "move": in.ID } )
	handlers.takeUp( background.FolderMoves , restic.FolderMovesTopic )
	reply = &okReply{ Ok: true }
	return
}

// deleteFolderMove takes a move of a folder off the list.
//
// @route("POST /api/owner/folder-moves/{id}/delete", summary="Remove a move of a folder from the list",
//     tag="Backups", role=OWNER, errors=(404,409),
//     description="Take a move of a folder off the list. The snapshots stay as they are.",
// )
func ( handlers *Handlers ) deleteFolderMove( c fiber.Ctx , in *folderMoveIDPath ) ( reply *okReply , err error ) {
	// Rust has no library( c ) guard here; it is one more check, which changes no answer for the owner.
	if _ , err = handlers.library( c ); err != nil { return }
	err = handlers.control().Write( func( tx *db.Tx ) error { return models.RemoveFolderMove( tx , in.ID ) } )
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "folder move removed" , fiber.Map{ "move": in.ID } )
	handlers.changed( restic.FolderMovesTopic )
	reply = &okReply{ Ok: true }
	return
}

type folderMoveRow struct {
	ID         string     `json:"id"`
	Repo       string     `json:"repo"`
	From       string     `json:"from"`
	To         string     `json:"to"`
	State      string     `json:"state" jsonschema_description:"running, waiting, stopped, failed or done."`
	Phase      *string    `json:"phase" jsonschema_description:"What it does while it runs: reading, writing, checking or replacing. Null while another goes first."`
	Stopping   bool       `json:"stopping" jsonschema_description:"It was asked to stop and is about to."`
	Problem    string     `json:"problem" jsonschema_description:"Why it waits or failed."`
	Clashes    []string   `json:"clashes" jsonschema_description:"Paths that two different files would have."`
	Snapshots  uint64     `json:"snapshots" jsonschema_description:"How many snapshots have the folder."`
	Unfinished bool       `json:"unfinished" jsonschema_description:"Some new snapshots were made, and it is not done."`
	Total      uint64     `json:"total" jsonschema_description:"Snapshots, of this phase."`
	Done       uint64     `json:"done"`
	StartedAt  *time.Time `json:"started_at"`
	EndedAt    *time.Time `json:"ended_at"`
}

type listFolderMovesReply struct {
	Moves []folderMoveRow `json:"moves"`
}

func newFolderMoveRow( library *restic.Library , one *models.FolderMove ) ( row folderMoveRow ) {
	row = folderMoveRow{
		ID: one.ID , Repo: one.Repo , From: one.From , To: one.To , State: one.State.Name() , Problem: one.Problem,
		Clashes: listOf( one.Clashes ) , Snapshots: uint64( len( one.Snapshots ) ) , StartedAt: one.StartedAt , EndedAt: one.EndedAt,
	}
	if one.State != models.StateDone {
		for _ , pair := range one.Snapshots {
			if pair.New != "" { row.Unfinished = true }
		}
	}
	live , is_running := library.Rearranges.Live( one.ID )
	if is_running == false { return }
	phase := live.Phase()
	row.Phase , row.Stopping , row.Total = &phase , live.IsStopping() , live.Total.Load()
	row.Done = min( live.Done.Load() , row.Total )
	return
}

// listFolderMoves is the moves of folders inside repos, newest first.
//
// @route("GET /api/owner/folder-moves", summary="The moves of folders",
//     tag="Backups", role=OWNER,
//     description="The moves of folders inside repos, newest first, and how far each is.",
// )
func ( handlers *Handlers ) listFolderMoves( c fiber.Ctx , in *apidoc.None ) ( reply *listFolderMovesReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	var all []*models.FolderMove
	err = handlers.control().Read( func( tx *db.Tx ) ( err error ) {
		all , err = models.ListFolderMoves( tx )
		return
	})
	if err != nil { return }
	reply = &listFolderMovesReply{ Moves: []folderMoveRow{} }
	for _ , one := range all { reply.Moves = append( reply.Moves , newFolderMoveRow( library , one ) ) }
	return
}

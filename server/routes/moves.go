package routes

import (
	time "time"

	fiber "github.com/gofiber/fiber/v3"

	apidoc "resticbrowser/server/apidoc"
	background "resticbrowser/server/background"
	db "resticbrowser/server/db"
	logs "resticbrowser/server/logs"
	models "resticbrowser/server/models"
	places "resticbrowser/server/places"
	restic "resticbrowser/server/restic"
)

// Moving a repo to another drive or folder, on the Repos screen.

type moveRepoRequest struct {
	Name    string `json:"name" path:"name"`
	Remote  string `json:"remote,omitempty" jsonschema:"default=" jsonschema_description:"The remote to move it to. Empty for a drive in a slot."`
	Slot    uint32 `json:"slot,omitempty" jsonschema:"minimum=1,maximum=10,default=1" jsonschema_description:"The slot of the drive to move it to, if not to a remote. The drive has to be mounted writable." error:"slot must be 1 to 10"`
	Folder  string `json:"folder" jsonschema:"minLength=1,maxLength=500" jsonschema_description:"The whole folder on that drive or remote, such as backups/photos. It must not be there yet." error:"folder must be 1 to 500 characters"`
	KeepOld bool   `json:"keep_old,omitempty" jsonschema:"default=false" jsonschema_description:"Leave the old copy where it is. By default it is deleted once every file of the new one was read back."`
}

type moveStartedReply struct {
	ID string `json:"id"`
}

// moveRepo moves an added repo to another drive or folder.
//
// @route("POST /api/owner/repos/{name}/move", summary="Move a repo",
//     tag="Backups", role=OWNER, status=202, errors=(404,409,413,503),
//     description="Move an added repo to another drive or folder. Every file is copied and read back from the new "
//         "place before the app uses that, and before anything is deleted. Moves run one after the other, and "
//         "go on after a restart.",
// )
func ( handlers *Handlers ) moveRepo( c fiber.Ctx , in *moveRepoRequest ) ( reply *moveStartedReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	one , err := library.MoveRepo( &restic.WantedMove{ Repo: in.Name , Remote: in.Remote , Slot: in.Slot , Folder: in.Folder , KeepOld: in.KeepOld } )
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "repo move started" , fiber.Map{ "repo": one.Repo , "from": one.From.Path , "remote": one.To.Remote , "to": one.To.Path , "keep_old": one.KeepOld } )
	handlers.takeUp( background.Moves , restic.MovesTopic )
	reply = &moveStartedReply{ ID: one.ID }
	return
}

type deleteOldCopyRequest struct {
	Name   string `json:"name" path:"name"`
	Remote string `json:"remote,omitempty" jsonschema:"default=" jsonschema_description:"The remote it is on. Empty for a drive in a slot."`
	Path   string `json:"path" jsonschema:"maxLength=4000" jsonschema_description:"As GET /api/owner/drives gave it, or the folder on the remote." error:"path is too long"`
}

// deleteOldCopy deletes the copy a move left at the old place.
//
// @route("POST /api/owner/repos/{name}/old-copy/delete", summary="Delete an old copy of a repo",
//     tag="Backups", role=OWNER, status=202, errors=(404,409),
//     description="Delete the copy a move left at the old place. Only restic's own files go, and only when the repo "
//         "has every one of them.",
// )
func ( handlers *Handlers ) deleteOldCopy( c fiber.Ctx , in *deleteOldCopyRequest ) ( reply *moveStartedReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	one , err := library.DeleteKept( in.Name , in.Remote , in.Path )
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "old copy of a repo deleted" , fiber.Map{ "repo": one.Repo , "path": in.Path } )
	handlers.takeUp( background.Moves , restic.MovesTopic )
	reply = &moveStartedReply{ ID: one.ID }
	return
}

type moveIDPath struct {
	ID string `json:"id" path:"id"`
}

// stopMove stops a move.
//
// @route("POST /api/owner/moves/{id}/stop", summary="Stop a move",
//     tag="Backups", role=OWNER, errors=(404,409),
//     description="Stop a move. What it copied stays, and it can go on from there. The repo is used where it was.",
// )
func ( handlers *Handlers ) stopMove( c fiber.Ctx , in *moveIDPath ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	if err = library.StopMove( in.ID ); err != nil { return }
	handlers.audit( c , logs.KindAdmin , "repo move stopped" , fiber.Map{ "move": in.ID } )
	handlers.changed( restic.MovesTopic )
	reply = &okReply{ Ok: true }
	return
}

// continueMove has a stopped or failed move go on.
//
// @route("POST /api/owner/moves/{id}/continue", summary="Continue a move",
//     tag="Backups", role=OWNER, errors=(404,409),
//     description="Have a stopped or failed move go on from where it was.",
// )
func ( handlers *Handlers ) continueMove( c fiber.Ctx , in *moveIDPath ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	if err = library.ContinueMove( in.ID ); err != nil { return }
	handlers.audit( c , logs.KindAdmin , "repo move continued" , fiber.Map{ "move": in.ID } )
	handlers.takeUp( background.Moves , restic.MovesTopic )
	reply = &okReply{ Ok: true }
	return
}

// deleteMove takes a move off the list.
//
// @route("POST /api/owner/moves/{id}/delete", summary="Remove a move from the list",
//     tag="Backups", role=OWNER, errors=(404,409),
//     description="Take a move off the list. An unfinished new copy is deleted; the repo stays where it is.",
// )
func ( handlers *Handlers ) deleteMove( c fiber.Ctx , in *moveIDPath ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	undoes , err := library.ForgetMove( in.ID )
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "repo move removed" , fiber.Map{ "move": in.ID , "deletes_unfinished_copy": undoes } )
	handlers.takeUp( background.Moves , restic.MovesTopic )
	reply = &okReply{ Ok: true }
	return
}

type moveRow struct {
	ID             string     `json:"id"`
	Repo           string     `json:"repo"`
	State          string     `json:"state" jsonschema_description:"running, waiting, stopped, failed or done."`
	Kind           string     `json:"kind" jsonschema_description:"move; delete, when only an old copy goes; or undo, when an unfinished new copy goes."`
	Phase          *string    `json:"phase" jsonschema_description:"What it does while it runs: copying, checking, waiting (for a backup to the repo to end), switching or deleting. Null while another move goes first."`
	Stopping       bool       `json:"stopping" jsonschema_description:"It was asked to stop and is about to."`
	Problem        string     `json:"problem" jsonschema_description:"Why it waits or failed."`
	From           *location  `json:"from" jsonschema_description:"Null when the folder was renamed, which leaves nothing at the old place."`
	To             *location  `json:"to"`
	KeepOld        bool       `json:"keep_old"`
	Moved          bool       `json:"moved" jsonschema_description:"The repo is at its new place."`
	FilesLeft      uint64     `json:"files_left" jsonschema_description:"Files in the old folder that are not restic's, and stayed."`
	Bytes          uint64     `json:"bytes" jsonschema_description:"How large the repo is."`
	TotalBytes     uint64     `json:"total_bytes" jsonschema_description:"Of this phase."`
	DoneBytes      uint64     `json:"done_bytes" jsonschema_description:"Of this phase."`
	BytesPerSecond *uint64    `json:"bytes_per_second"`
	SecondsLeft    *uint64    `json:"seconds_left"`
	StartedAt      *time.Time `json:"started_at"`
	EndedAt        *time.Time `json:"ended_at"`
}

type listMovesReply struct {
	Moves []moveRow `json:"moves"`
}

func newMoveRow( library *restic.Library , one *models.RepoMove ) ( row moveRow ) {
	is_deletion := one.To.Path == ""
	row = moveRow{
		ID: one.ID , Repo: one.Repo , State: one.State.Name() , Kind: "move" , Problem: one.Problem,
		KeepOld: one.KeepOld , FilesLeft: one.Left , Bytes: one.Bytes , StartedAt: one.StartedAt , EndedAt: one.EndedAt,
		Moved: is_deletion == false && ( one.Step == models.StepDeleting || one.State == models.StateDone ),
	}
	switch {
	case one.Step == models.StepUndoing:
		row.Kind = "undo"
	case is_deletion:
		row.Kind = "delete"
	}
	place := func( place *places.Place ) ( at *location ) {
		if place.Path == "" { return }
		found := locationAt( library , place )
		at = &found
		return
	}
	row.From , row.To = place( &one.From ) , place( &one.To )
	live , is_running := library.Moves.Live( one.ID )
	if is_running == false { return }
	phase , done , total := live.Phase().Name() , live.Done.Load() , live.Total.Load()
	row.Phase , row.Stopping , row.TotalBytes , row.DoneBytes = &phase , live.IsStopping() , total , min( done , total )
	if speed := live.Speed(); speed != nil && *speed > 0 && total > 0 {
		row.BytesPerSecond , row.SecondsLeft = speed , secondsLeft( speed , done , total )
	}
	return
}

// listMoves is the moves of repos, newest first.
//
// @route("GET /api/owner/moves", summary="The moves of repos",
//     tag="Backups", role=OWNER,
//     description="The moves of repos, newest first, and how far each is.",
// )
func ( handlers *Handlers ) listMoves( c fiber.Ctx , in *apidoc.None ) ( reply *listMovesReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	var all []*models.RepoMove
	err = handlers.control().Read( func( tx *db.Tx ) ( err error ) {
		all , err = models.ListRepoMoves( tx )
		return
	})
	if err != nil { return }
	reply = &listMovesReply{ Moves: []moveRow{} }
	for _ , one := range all { reply.Moves = append( reply.Moves , newMoveRow( library , one ) ) }
	return
}

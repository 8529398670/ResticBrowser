package routes

import (
	slices "slices"
	time "time"

	fiber "github.com/gofiber/fiber/v3"

	apidoc "resticbrowser/server/apidoc"
	background "resticbrowser/server/background"
	db "resticbrowser/server/db"
	logs "resticbrowser/server/logs"
	models "resticbrowser/server/models"
	restic "resticbrowser/server/restic"
)

// Clones of repos that are kept on another drive or remote, on the Copy screen.

type addCloneRequest struct {
	Repo   string  `json:"repo" jsonschema_description:"An added repo."`
	Remote string  `json:"remote,omitempty" jsonschema:"default=" jsonschema_description:"The remote to clone it to. Empty for a drive in a slot."`
	Slot   uint32  `json:"slot,omitempty" jsonschema:"minimum=1,maximum=10,default=1" jsonschema_description:"The slot of the drive to clone it to, if not to a remote. The drive has to be mounted writable." error:"slot must be 1 to 10"`
	Folder string  `json:"folder" jsonschema:"minLength=1,maxLength=500" jsonschema_description:"The whole folder on that drive or remote, such as backups/photos. It must not be there yet." error:"folder must be 1 to 500 characters"`
	At     *string `json:"at,omitempty" jsonschema_description:"HH:MM to bring the clone up to date every day. Left out, it is cloned once."`
	Zone   string  `json:"zone,omitempty" jsonschema:"default=UTC" jsonschema_description:"The time zone of that time, such as Europe/Berlin."`
}

type cloneStartedReply struct {
	ID string `json:"id"`
}

// addClone keeps a clone of a repo on another drive or on a remote.
//
// @route("POST /api/owner/clones", summary="Clone a repo",
//     tag="Backups", role=OWNER, status=202, errors=(404,409,413,503),
//     description="Keep a clone of a repo on another drive or on a remote, made now and, if wanted, brought up to date "
//         "every day. The first run reads every file back. Later ones send only what is new. Nothing is ever "
//         "removed from the clone.",
// )
func ( handlers *Handlers ) addClone( c fiber.Ctx , in *addCloneRequest ) ( reply *cloneStartedReply , err error ) {
	if in.At != nil {
		if err = checkTime( *in.At ); err != nil { return }
	}
	if err = checkZone( in.Zone ); err != nil { return }
	library , err := handlers.library( c )
	if err != nil { return }
	one , err := library.AddClone( &restic.WantedClone{ Repo: in.Repo , Remote: in.Remote , Slot: in.Slot , Folder: in.Folder , At: in.At , Zone: in.Zone } )
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "repo clone added" , fiber.Map{ "repo": one.Repo , "remote": one.To.Remote , "to": one.To.Path , "at": one.At } )
	handlers.reposChanged()
	handlers.takeUp( background.Clones , restic.ClonesTopic )
	reply = &cloneStartedReply{ ID: one.ID }
	return
}

type cloneIDPath struct {
	ID string `json:"id" path:"id"`
}

type changeCloneRequest struct {
	ID     string  `json:"id" path:"id"`
	At     *string `json:"at,omitempty" jsonschema_description:"HH:MM, or empty for one that is brought up to date only when asked."`
	Zone   *string `json:"zone,omitempty"`
	Paused *bool   `json:"paused,omitempty"`
}

// changeClone changes when a clone is brought up to date.
//
// @route("POST /api/owner/clones/{id}", summary="Change a clone",
//     tag="Backups", role=OWNER, errors=(404,),
//     description="Change when a clone is brought up to date. What is left out stays as it is.",
// )
func ( handlers *Handlers ) changeClone( c fiber.Ctx , in *changeCloneRequest ) ( reply *okReply , err error ) {
	if _ , err = handlers.library( c ); err != nil { return }
	if in.At != nil && *in.At != "" {
		if err = checkTime( *in.At ); err != nil { return }
	}
	if in.Zone != nil {
		if err = checkZone( *in.Zone ); err != nil { return }
	}
	var one *models.RepoClone
	err = handlers.control().Write( func( tx *db.Tx ) ( err error ) {
		one , err = models.ChangeClone( tx , in.ID , func( one *models.RepoClone ) error {
			if in.At != nil {
				one.At = nil
				if *in.At != "" {
					at := *in.At
					one.At = &at
				}
			}
			if in.Zone != nil { one.Zone = *in.Zone }
			if in.Paused != nil { one.Paused = *in.Paused }
			return nil
		})
		return
	})
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "repo clone changed" , fiber.Map{ "repo": one.Repo , "at": one.At , "paused": one.Paused } )
	handlers.changed( restic.ClonesTopic )
	reply = &okReply{ Ok: true }
	return
}

// runClone brings a clone up to date now.
//
// @route("POST /api/owner/clones/{id}/run", summary="Bring a clone up to date",
//     tag="Backups", role=OWNER, errors=(404,409),
//     description="Bring a clone up to date now. A stopped or failed one goes on from where it was.",
// )
func ( handlers *Handlers ) runClone( c fiber.Ctx , in *cloneIDPath ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	one , err := library.StartClone( in.ID )
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "repo clone started" , fiber.Map{ "repo": one.Repo } )
	handlers.takeUp( background.Clones , restic.ClonesTopic )
	reply = &okReply{ Ok: true }
	return
}

// stopClone stops cloning.
//
// @route("POST /api/owner/clones/{id}/stop", summary="Stop a clone",
//     tag="Backups", role=OWNER, errors=(404,409),
//     description="Stop cloning. What was sent stays, and it can go on from there.",
// )
func ( handlers *Handlers ) stopClone( c fiber.Ctx , in *cloneIDPath ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	if err = library.StopClone( in.ID ); err != nil { return }
	handlers.audit( c , logs.KindAdmin , "repo clone stopped" , fiber.Map{ "clone": in.ID } )
	handlers.changed( restic.ClonesTopic )
	reply = &okReply{ Ok: true }
	return
}

type deleteCloneRequest struct {
	ID          string `json:"id" path:"id"`
	DeleteFiles bool   `json:"delete_files,omitempty" jsonschema:"default=false" jsonschema_description:"Delete its files too: only restic's own, and only when the repo has every one of them. A clone that never was whole is always deleted."`
}

// deleteClone no longer keeps a clone.
//
// @route("POST /api/owner/clones/{id}/delete", summary="Remove a clone",
//     tag="Backups", role=OWNER, errors=(404,409),
//     description="No longer keep a clone. Its files stay as an old copy of the repo, unless they are to be deleted.",
// )
func ( handlers *Handlers ) deleteClone( c fiber.Ctx , in *deleteCloneRequest ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	deletes , err := library.RemoveClone( in.ID , in.DeleteFiles )
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "repo clone removed" , fiber.Map{ "clone": in.ID , "deletes_files": deletes } )
	handlers.changed( restic.ClonesTopic )
	if deletes { handlers.takeUp( background.Moves , restic.MovesTopic ) }
	reply = &okReply{ Ok: true }
	return
}

type cloneRow struct {
	ID             string     `json:"id"`
	Repo           string     `json:"repo"`
	To             location   `json:"to"`
	At             *string    `json:"at"`
	Zone           string     `json:"zone"`
	Paused         bool       `json:"paused"`
	State          string     `json:"state" jsonschema_description:"running, waiting, stopped, failed or done."`
	Phase          *string    `json:"phase" jsonschema_description:"What it does while it runs: copying or checking. Null while another clone goes first."`
	Stopping       bool       `json:"stopping" jsonschema_description:"It was asked to stop and is about to."`
	Problem        string     `json:"problem" jsonschema_description:"Why it waits or failed."`
	RetryAt        *time.Time `json:"retry_at"`
	Whole          bool       `json:"whole" jsonschema_description:"All of the repo was there once, and was read back."`
	Bytes          uint64     `json:"bytes" jsonschema_description:"How large the repo was at the last look."`
	SentFiles      uint64     `json:"sent_files" jsonschema_description:"What this run, or the last one, sent."`
	SentBytes      uint64     `json:"sent_bytes"`
	TotalBytes     uint64     `json:"total_bytes" jsonschema_description:"Of this phase."`
	DoneBytes      uint64     `json:"done_bytes"`
	BytesPerSecond *uint64    `json:"bytes_per_second"`
	SecondsLeft    *uint64    `json:"seconds_left"`
	StartedAt      *time.Time `json:"started_at"`
	EndedAt        *time.Time `json:"ended_at"`
	LastSuccess    *time.Time `json:"last_success" jsonschema_description:"The clone has all the repo had then."`
	NextAt         *time.Time `json:"next_at"`
}

// oldCopyRow is a clone a move or a removed clone left on a remote. Those on
// drives are with the drives.
type oldCopyRow struct {
	Repo   string `json:"repo"`
	Remote string `json:"remote"`
	Folder string `json:"folder"`
}

type listClonesReply struct {
	Clones       []cloneRow   `json:"clones"`
	OldOnRemotes []oldCopyRow `json:"old_on_remotes"`
}

func newCloneRow( library *restic.Library , one *models.RepoClone ) ( row cloneRow ) {
	row = cloneRow{
		ID: one.ID , Repo: one.Repo , To: locationAt( library , &one.To ) , At: one.At , Zone: one.Zone , Paused: one.Paused,
		State: one.State.Name() , Problem: one.Problem , RetryAt: one.RetryAt , Whole: one.IsWhole , Bytes: one.Bytes,
		SentFiles: one.SentFiles , SentBytes: one.SentBytes , StartedAt: one.StartedAt , EndedAt: one.EndedAt,
		LastSuccess: one.LastSuccess,
	}
	if one.State != models.StateRunning { row.NextAt = one.Next() }
	live , is_running := library.Clones.Live( one.ID )
	if is_running == false { return }
	phase , done , total := live.Phase().Name() , live.Done.Load() , live.Total.Load()
	row.Phase , row.Stopping , row.TotalBytes , row.DoneBytes = &phase , live.IsStopping() , total , min( done , total )
	if speed := live.Speed(); speed != nil && *speed > 0 && total > 0 {
		row.BytesPerSecond , row.SecondsLeft = speed , secondsLeft( speed , done , total )
	}
	return
}

// listClones is the clones of repos, and how far each is.
//
// @route("GET /api/owner/clones", summary="The clones of repos",
//     tag="Backups", role=OWNER,
//     description="The clones of repos, and how far each is.",
// )
func ( handlers *Handlers ) listClones( c fiber.Ctx , in *apidoc.None ) ( reply *listClonesReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	var all []*models.RepoClone
	err = handlers.control().Read( func( tx *db.Tx ) ( err error ) {
		all , err = models.ListClones( tx )
		return
	})
	if err != nil { return }
	reply = &listClonesReply{ Clones: []cloneRow{} , OldOnRemotes: []oldCopyRow{} }
	for _ , own := range library.Repos() {
		for _ , place := range own.Kept() {
			if place.Remote == "" { continue }
			is_clone := slices.ContainsFunc( all , func( one *models.RepoClone ) bool { return one.To.Is( &place ) } )
			if is_clone { continue }
			reply.OldOnRemotes = append( reply.OldOnRemotes , oldCopyRow{ Repo: own.Entry.Name , Remote: place.Remote , Folder: place.Path } )
		}
	}
	for _ , one := range all { reply.Clones = append( reply.Clones , newCloneRow( library , one ) ) }
	return
}

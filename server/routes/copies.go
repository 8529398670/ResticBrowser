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
	refusals "resticbrowser/server/refusal"
	repostore "resticbrowser/server/repostore"
	restic "resticbrowser/server/restic"
)

// Copying the snapshots of a repo into another one that is there already, on
// the Copy screen. The work is that of a merge (merges.go).

const copyMostSnapshots = 100_000

// copyPlanned is what of a repo is to be copied, and every snapshot it has.
func copyPlanned( own *restic.Repo , picked []string ) ( part models.MergePart , known []string , err error ) {
	name := own.Entry.Name
	not_read := func() error { return conflictField( "from" , name + " is not read yet: refresh it on the Repos screen, then try again" ) }
	if own.Index == nil {
		err = not_read()
		return
	}
	snapshots , known , err := restic.PlanCopy( own.Index , picked )
	if err != nil { return }
	if own.IsScanning() || own.IsBehind( len( known ) ) {
		err = not_read()
		return
	}
	if len( known ) == 0 {
		err = conflictField( "from" , name + " has no snapshots, so there is nothing to copy" )
		return
	}
	for _ , id := range picked {
		if slices.Contains( known , id ) == false {
			err = refusals.InvalidField( "snapshots" , "%s no longer has one of these snapshots" , name )
			return
		}
	}
	part = models.MergePart{ Repo: name , Volume: "" , Snapshots: snapshots }
	return
}

// copyNeeded is the most room it can take: all of the repo.
func copyNeeded( library *restic.Library , source *restic.Repo , snapshots int ) ( needed uint64 , err error ) {
	folder := source.Folder()
	if folder == nil {
		err = refusals.Conflict( "the drive with this repo is not connected" )
		return
	}
	size , err := library.Merges.SizeOf( folder , snapshots )
	if err != nil { return }
	needed = size + repostore.Headroom
	return
}

type previewCopyRequest struct {
	From string `json:"from" jsonschema_description:"The repo whose snapshots are copied."`
	Into string `json:"into" jsonschema_description:"The repo they are added to."`
}

type previewCopyReply struct {
	Snapshots   uint64  `json:"snapshots" jsonschema_description:"How many snapshots there are to copy."`
	NeededBytes uint64  `json:"needed_bytes" jsonschema_description:"The most room it can take, with what has to stay free on the drive."`
	FreeBytes   *uint64 `json:"free_bytes" jsonschema_description:"Not set when the place does not say."`
}

// previewCopy says whether one repo can be copied into another, and the room it can take.
//
// @route("POST /api/owner/copies/preview", summary="Preview a copy of a repo into another",
//     tag="Backups", role=OWNER, errors=(404,409),
//     description="Whether one repo can be copied into another, and the room it can take. Nothing is written.",
// )
func ( handlers *Handlers ) previewCopy( c fiber.Ctx , in *previewCopyRequest ) ( reply *previewCopyReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	source , _ , folder , err := library.Both( in.From , in.Into )
	if err != nil { return }
	_ , known , err := copyPlanned( source , nil )
	if err != nil { return }
	needed , err := copyNeeded( library , source , len( known ) )
	if err != nil { return }
	reply = &previewCopyReply{ Snapshots: uint64( len( known ) ) , NeededBytes: needed , FreeBytes: folder.FreeBytes() }
	return
}

type createCopyRequest struct {
	From      string   `json:"from" jsonschema_description:"The repo whose snapshots are copied. It is only read."`
	Into      string   `json:"into" jsonschema_description:"The repo they are added to. It keeps its password and all that is in it."`
	Snapshots []string `json:"snapshots,omitempty" jsonschema:"default=[]" jsonschema_description:"The whole IDs of the snapshots to copy. Empty for all."`
	Check     bool     `json:"check,omitempty" jsonschema:"default=true" jsonschema_description:"Read every file back at the end and compare it."`
	At        *string  `json:"at,omitempty" jsonschema_description:"Every day at this time too, HH:MM: what is new by then."`
	Zone      string   `json:"zone,omitempty" jsonschema:"default=UTC" jsonschema_description:"The time zone of that clock, such as Europe/Berlin."`
	BothWays  bool     `json:"both_ways,omitempty" jsonschema:"default=false" jsonschema_description:"Copy what the other repo has into this one too, each day. It makes a second copy, which begins when this one is done."`
}

type createCopyReply struct {
	ID string `json:"id"`
}

// createCopy copies the snapshots of a repo into another repo.
//
// @route("POST /api/owner/copies", summary="Copy a repo into another",
//     tag="Backups", role=OWNER, status=201, errors=(404,409,413),
//     description="Copy the snapshots of a repo into another repo. Files are cut again for the other repo, so what it "
//         "has already is not stored twice, and a snapshot that it has is not made twice. One copy or merge runs "
//         "at a time, and it goes on after a restart.",
// )
func ( handlers *Handlers ) createCopy( c fiber.Ctx , in *createCopyRequest ) ( reply *createCopyReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	control := handlers.control()
	if err = control.Read( models.CheckNoMergeActive ); err != nil { return }
	if len( in.Snapshots ) > copyMostSnapshots {
		err = refusals.InvalidField( "snapshots" , "at most %d snapshots" , copyMostSnapshots )
		return
	}
	if in.At != nil {
		if err = checkTime( *in.At ); err != nil { return }
	}
	if err = checkZone( in.Zone ); err != nil { return }
	if in.BothWays && in.At == nil {
		err = refusals.InvalidField( "at" , "a copy that goes both ways needs a time of the day" )
		return
	}
	source , target , folder , err := library.Both( in.From , in.Into )
	if err != nil { return }
	if in.BothWays {
		// Both can be written to.
		if _ , _ , _ , both_err := library.Both( in.Into , in.From ); both_err != nil {
			err = conflictField( "both_ways" , "it cannot go both ways: " + both_err.Error() )
			return
		}
	}
	part , known , err := copyPlanned( source , in.Snapshots )
	if err != nil { return }
	needed , err := copyNeeded( library , source , len( known ) )
	if err != nil { return }
	if err = checkMergeRoom( folder , needed ); err != nil { return }
	count := len( part.Snapshots )
	var copy *models.Merge
	err = control.Write( func( tx *db.Tx ) ( err error ) {
		copy , err = models.AddMerge( tx , &models.Merge{
			Kind: models.KindCopy , Target: target.Entry.Name , Check: in.Check , Parts: []models.MergePart{ part },
			Known: known , At: in.At , Zone: in.Zone,
		})
		if err != nil { return }
		if in.BothWays { _ , err = models.AddMergeBack( tx , copy ) }
		return
	})
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "copy started" , fiber.Map{ "copy": copy.ID , "from": in.From , "into": copy.Target , "snapshots": count , "at": copy.At , "both_ways": in.BothWays } )
	handlers.takeUp( background.Merge , restic.MergesTopic )
	reply = &createCopyReply{ ID: copy.ID }
	return
}

// copyNew copies the snapshots that were made since a copy was last started.
//
// @route("POST /api/owner/copies/{id}/new", summary="Copy what is new",
//     tag="Backups", role=OWNER, errors=(404,409,413),
//     description="Copy the snapshots that were made since a copy was last started. Those that were not picked then "
//         "stay out.",
// )
func ( handlers *Handlers ) copyNew( c fiber.Ctx , in *mergeIDPath ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	if err = handlers.control().Read( models.CheckNoMergeActive ); err != nil { return }
	count , err := library.CopyNew( in.ID )
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "copy of new snapshots started" , fiber.Map{ "copy": in.ID , "snapshots": count } )
	handlers.takeUp( background.Merge , restic.MergesTopic )
	reply = &okReply{ Ok: true }
	return
}

type scheduleCopyRequest struct {
	ID     string  `json:"id" path:"id"`
	At     *string `json:"at,omitempty" jsonschema_description:"HH:MM, or empty for a copy that runs only when asked."`
	Zone   *string `json:"zone,omitempty" jsonschema_description:"The time zone of that clock, such as Europe/Berlin."`
	Paused *bool   `json:"paused,omitempty"`
}

// scheduleCopy has a copy send what is new every day, or changes when.
//
// @route("POST /api/owner/copies/{id}/schedule", summary="Schedule a copy",
//     tag="Backups", role=OWNER, errors=(404),
//     description="Have a copy send what is new every day, or change when. What is left out stays as it is.",
// )
func ( handlers *Handlers ) scheduleCopy( c fiber.Ctx , in *scheduleCopyRequest ) ( reply *okReply , err error ) {
	if _ , err = handlers.library( c ); err != nil { return }
	if in.At != nil && *in.At != "" {
		if err = checkTime( *in.At ); err != nil { return }
	}
	if in.Zone != nil {
		if err = checkZone( *in.Zone ); err != nil { return }
	}
	var copy *models.Merge
	err = handlers.control().Write( func( tx *db.Tx ) ( err error ) {
		if _ , err = models.GetMergeOfKind( tx , models.KindCopy , in.ID ); err != nil { return }
		copy , err = models.ChangeMerge( tx , in.ID , func( copy *models.Merge ) error {
			if in.At != nil {
				var at *string
				if *in.At != "" { at = in.At }
				if ( copy.At == nil ) != ( at == nil ) || ( at != nil && *copy.At != *at ) {
					// From now on, and not for the time that went by today.
					now := time.Now().UTC()
					copy.At , copy.RetryAt , copy.LastStart = at , nil , &now
				}
			}
			if in.Zone != nil { copy.Zone = *in.Zone }
			if in.Paused != nil { copy.Paused = *in.Paused }
			return nil
		})
		return
	})
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "copy scheduled" , fiber.Map{ "copy": in.ID , "at": copy.At , "paused": copy.Paused } )
	handlers.takeUp( background.Merge , restic.MergesTopic )
	reply = &okReply{ Ok: true }
	return
}

// stopCopy stops a copy.
//
// @route("POST /api/owner/copies/{id}/stop", summary="Stop a copy",
//     tag="Backups", role=OWNER, errors=(404,409),
//     description="Stop a copy. What it copied stays, and it can go on from there.",
// )
func ( handlers *Handlers ) stopCopy( c fiber.Ctx , in *mergeIDPath ) ( reply *okReply , err error ) {
	reply , err = handlers.stopMergeOfKind( c , models.KindCopy , in.ID )
	return
}

// continueCopy has a stopped or failed copy go on.
//
// @route("POST /api/owner/copies/{id}/continue", summary="Continue a copy",
//     tag="Backups", role=OWNER, errors=(404,409),
//     description="Have a stopped or failed copy go on from where it was. Files that could not be read are tried again, "
//         "unless they are to be left out.",
// )
func ( handlers *Handlers ) continueCopy( c fiber.Ctx , in *continueMergeRequest ) ( reply *okReply , err error ) {
	reply , err = handlers.goOnMergeOfKind( c , models.KindCopy , in.ID , in.LeaveOutDamaged )
	return
}

// deleteCopy removes a copy from the list.
//
// @route("POST /api/owner/copies/{id}/delete", summary="Remove a copy from the list",
//     tag="Backups", role=OWNER, errors=(404,409),
//     description="Remove a copy from the list. The snapshots it made stay. One that is not done cannot go on "
//         "afterwards.",
// )
func ( handlers *Handlers ) deleteCopy( c fiber.Ctx , in *mergeIDPath ) ( reply *okReply , err error ) {
	reply , err = handlers.forgetMergeOfKind( c , models.KindCopy , in.ID )
	return
}

type copyRow struct {
	From         string     `json:"from" jsonschema_description:"The repo that is copied."`
	NewSnapshots uint64     `json:"new_snapshots" jsonschema_description:"How many snapshots it got since, as far as it was read."`
	At           *string    `json:"at" jsonschema_description:"When it runs each day, HH:MM. Not set when it does not."`
	Zone         string     `json:"zone"`
	Paused       bool       `json:"paused"`
	NextAt       *time.Time `json:"next_at" jsonschema_description:"When it runs next by itself. One copy or merge runs at a time, so it can be later."`
	LastStart    *time.Time `json:"last_start" jsonschema_description:"When it last ran by itself, also when nothing was new."`
	LastSuccess  *time.Time `json:"last_success" jsonschema_description:"When everything was last copied."`
	Work         mergeRow   `json:"work" jsonschema_description:"How far it is. It has one part, and no combined snapshot."`
}

type copyTarget struct {
	Repo    string  `json:"repo"`
	Problem *string `json:"problem" jsonschema_description:"Why nothing can be copied into it now: in_config, not_connected or read_only. Not set when it can."`
}

type listCopiesReply struct {
	Copies    []copyRow    `json:"copies"`
	Targets   []copyTarget `json:"targets" jsonschema_description:"Every repo, and whether it can be copied into."`
	OtherRuns bool         `json:"other_runs" jsonschema_description:"A merge runs or waits, so no copy can start."`
}

// listCopies is the copies of repos into others, newest first.
//
// @route("GET /api/owner/copies", summary="The copies of repos into others",
//     tag="Backups", role=OWNER,
//     description="The copies of repos into others, newest first, and how far each is.",
// )
func ( handlers *Handlers ) listCopies( c fiber.Ctx , in *apidoc.None ) ( reply *listCopiesReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	var all []*models.Merge
	var other_runs bool
	err = handlers.control().Read( func( tx *db.Tx ) ( err error ) {
		all , other_runs , err = mergesOfKind( tx , models.KindCopy )
		return
	})
	if err != nil { return }
	reply = &listCopiesReply{ Copies: []copyRow{} , Targets: []copyTarget{} , OtherRuns: other_runs }
	for _ , copy := range all {
		from := restic.CopySource( copy )
		new_count := uint64( 0 )
		if source , get_err := library.Get( from ); get_err == nil && source.Index != nil {
			index := source.Index
			err = index.Store.Read( func( tx *db.Tx ) ( err error ) {
				there , err := index.Snapshots( tx )
				if err != nil { return }
				for _ , one := range there {
					if one.Ready && slices.Contains( copy.Known , one.ID ) == false { new_count++ }
				}
				return
			})
			if err != nil { return nil , err }
		}
		live , _ := library.Merges.Live( copy.ID )
		reply.Copies = append( reply.Copies , copyRow{
			From: from , NewSnapshots: new_count , At: copy.At , Zone: copy.Zone , Paused: copy.Paused , NextAt: copy.Next(),
			LastStart: copy.LastStart , LastSuccess: copy.LastSuccess , Work: newMergeRow( copy , live ),
		})
	}
	for _ , own := range library.Repos() {
		target := copyTarget{ Repo: own.Entry.Name }
		if problem := restic.CopyTargetProblem( own ); problem != "" { target.Problem = &problem }
		reply.Targets = append( reply.Targets , target )
	}
	return
}

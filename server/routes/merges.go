package routes

import (
	filepath "path/filepath"
	slices "slices"
	strconv "strconv"
	strings "strings"
	time "time"

	fiber "github.com/gofiber/fiber/v3"

	apidoc "resticbrowser/server/apidoc"
	background "resticbrowser/server/background"
	db "resticbrowser/server/db"
	encryption "resticbrowser/server/encryption"
	index "resticbrowser/server/index"
	logs "resticbrowser/server/logs"
	models "resticbrowser/server/models"
	refusals "resticbrowser/server/refusal"
	repo "resticbrowser/server/repo"
	repostore "resticbrowser/server/repostore"
	restic "resticbrowser/server/restic"
	slots "resticbrowser/server/slots"
)

// Merging repos into a new one, on the Merge screen.

// mergeTopsShown is how much of a volume a preview shows.
const mergeTopsShown = 50

const mergeMostRepos = 50

// conflictField is a 409 about one request field.
func conflictField( field string , text string ) ( err error ) {
	err = refusals.Conflict( "%s" , text )
	err.( *refusals.Refusal ).Field = field
	return
}

// ---------------------------------------------------------------------------
// What a merge and a copy (copies.go) have in common

// mergesOfKind is those of a kind, newest first, and whether one of the other
// kind is active.
func mergesOfKind( tx *db.Tx , kind models.MergeKind ) ( own []*models.Merge , others_run bool , err error ) {
	all , err := models.ListMerges( tx )
	if err != nil { return }
	own = []*models.Merge{}
	for _ , one := range all {
		if one.Kind == kind {
			own = append( own , one )
		} else if one.State.IsActive() {
			others_run = true
		}
	}
	return
}

func ( handlers *Handlers ) stopMergeOfKind( c fiber.Ctx , kind models.MergeKind , id string ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	err = handlers.control().Read( func( tx *db.Tx ) ( err error ) {
		_ , err = models.GetMergeOfKind( tx , kind , id )
		return
	})
	if err != nil { return }
	if err = library.StopMerge( id ); err != nil { return }
	handlers.audit( c , logs.KindAdmin , kind.Name() + " stopped" , fiber.Map{ kind.Name(): id } )
	handlers.changed( restic.MergesTopic )
	reply = &okReply{ Ok: true }
	return
}

func ( handlers *Handlers ) goOnMergeOfKind( c fiber.Ctx , kind models.MergeKind , id string , leave_out_damaged bool ) ( reply *okReply , err error ) {
	if _ , err = handlers.library( c ); err != nil { return }
	err = handlers.control().Write( func( tx *db.Tx ) ( err error ) {
		if _ , err = models.GetMergeOfKind( tx , kind , id ); err != nil { return }
		_ , err = models.GoOnMerge( tx , id , func( merge *models.Merge ) error {
			if merge.State == models.StateDone { return refusals.Conflict( "the %s is done" , kind.Name() ) }
			if leave_out_damaged { merge.LeaveOutDamaged() }
			return nil
		})
		return
	})
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , kind.Name() + " continued" , fiber.Map{ kind.Name(): id , "leave_out_damaged": leave_out_damaged } )
	handlers.takeUp( background.Merge , restic.MergesTopic )
	reply = &okReply{ Ok: true }
	return
}

func ( handlers *Handlers ) forgetMergeOfKind( c fiber.Ctx , kind models.MergeKind , id string ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	err = handlers.control().Write( func( tx *db.Tx ) ( err error ) {
		if _ , err = models.GetMergeOfKind( tx , kind , id ); err != nil { return }
		err = models.RemoveMerge( tx , id )
		return
	})
	if err != nil { return }
	library.ForgetMerge( id )
	handlers.audit( c , logs.KindAdmin , kind.Name() + " removed" , fiber.Map{ kind.Name(): id } )
	handlers.changed( restic.MergesTopic )
	reply = &okReply{ Ok: true }
	return
}

// checkMergeRoom refuses when the drive has less room than a merge or copy can take.
func checkMergeRoom( folder *repo.Files , needed uint64 ) ( err error ) {
	free := folder.FreeBytes()
	if free != nil && *free < needed {
		gigabytes := ( needed + 999_999_999 ) / 1_000_000_000
		err = refusals.With( fiber.StatusRequestEntityTooLarge , "it may need %d GB and the drive has %d GB free" , gigabytes , *free / 1_000_000_000 )
	}
	return
}

// ---------------------------------------------------------------------------

type mergeRepoRequest struct {
	Repo   string `json:"repo"`
	Volume string `json:"volume,omitempty" jsonschema:"maxLength=450,default=" jsonschema_description:"The folder it gets in the new repo: a name, or up to 4 with / between. Not used in a blended tree. The repo's name when empty." error:"volume is too long"`
}

type mergeTop struct {
	Name   string `json:"name"`
	Folder bool   `json:"folder"`
	Files  uint64 `json:"files"`
	Bytes  uint64 `json:"bytes"`
}

type mergeVolume struct {
	Repo      string     `json:"repo"`
	Volume    string     `json:"volume" jsonschema_description:"Its folder in the new repo; empty in a blended tree."`
	Problem   *string    `json:"problem" jsonschema_description:"Why it cannot be merged now: unknown, not_connected, no_snapshots or not_read. Not set when it can."`
	Snapshots uint64     `json:"snapshots"`
	Bytes     uint64     `json:"bytes" jsonschema_description:"How large the repo is on its drive."`
	TakenFrom []string   `json:"taken_from" jsonschema_description:"The old folders whose contents are taken."`
	Inside    []mergeTop `json:"inside" jsonschema_description:"What is right in the volume, some of it."`
	More      uint64     `json:"more" jsonschema_description:"How much there is that inside leaves out."`
}

type previewMergeRequest struct {
	Layout string             `json:"layout,omitempty" jsonschema:"enum=clean,enum=full,enum=blended,default=clean"`
	Repos  []mergeRepoRequest `json:"repos"`
}

type previewMergeReply struct {
	Volumes     []mergeVolume `json:"volumes"`
	NeededBytes uint64        `json:"needed_bytes" jsonschema_description:"The most room the new repo can take, with what has to stay free on its drive."`
	Clashes     uint64        `json:"clashes" jsonschema_description:"Files of a blended tree that differ between repos. The newer one is in the combined snapshot."`
	ClashesCut  bool          `json:"clashes_cut" jsonschema_description:"There were too many files to compare all of them."`
}

// mergeAsked is one repo that was asked for.
type mergeAsked struct {
	repo   string
	volume string
}

func askedMerge( layout models.MergeLayout , repos []mergeRepoRequest , others []models.MergePart ) ( all []mergeAsked , err error ) {
	if len( repos ) == 0 || len( repos ) > mergeMostRepos {
		err = refusals.InvalidField( "repos" , "pick 1 to %d repos" , mergeMostRepos )
		return
	}
	for _ , one := range repos {
		volume := ""
		if layout != models.LayoutBlended {
			name := one.Volume
			if trimmed := strings.TrimSpace( name ); trimmed == "" { name = one.Repo }
			if volume , err = restic.Volume( name ); err != nil { return }
		}
		// What is asked so far, then the parts the merge has already.
		clash_repo , clash_volume , found := "" , "" , false
		check := func( own_repo string , own_volume string ) {
			if found { return }
			if own_repo == one.Repo || ( layout != models.LayoutBlended && restic.VolumesOverlap( own_volume , volume ) ) {
				clash_repo , clash_volume , found = own_repo , own_volume , true
			}
		}
		for _ , own := range all { check( own.repo , own.volume ) }
		for _ , own := range others { check( own.Repo , own.Volume ) }
		if found {
			if clash_repo == one.Repo {
				err = refusals.InvalidField( "volume" , "%s is in this merge already" , clash_repo )
			} else {
				err = refusals.InvalidField( "volume" , "the volumes %s and %s are the same or one is inside the other" , clash_volume , volume )
			}
			return
		}
		all = append( all , mergeAsked{ repo: one.Repo , volume: volume } )
	}
	return
}

// mergePlanned is what of a repo goes where, or why it cannot be merged now.
func mergePlanned( library *restic.Library , layout models.MergeLayout , one mergeAsked ) ( own *restic.Repo , part models.MergePart , problem string , err error ) {
	found , get_err := library.Get( one.repo )
	if get_err != nil {
		problem = "unknown"
		return
	}
	if found.IsConnected() == false {
		problem = "not_connected"
		return
	}
	if found.Index == nil {
		problem = "not_read"
		return
	}
	snapshots , err := restic.PlanMergeOf( layout , one.volume , found.Index )
	if err != nil { return }
	if found.IsScanning() || found.IsBehind( len( snapshots ) ) {
		problem = "not_read"
		return
	}
	if len( snapshots ) == 0 {
		problem = "no_snapshots"
		return
	}
	own , part = found , models.MergePart{ Repo: one.repo , Volume: one.volume , Snapshots: snapshots }
	return
}

func mergeSizeOf( library *restic.Library , own *restic.Repo , part *models.MergePart ) ( size uint64 , err error ) {
	folder := own.Folder()
	if folder == nil {
		err = refusals.Conflict( "the drive with this repo is not connected" )
		return
	}
	size , err = library.Merges.SizeOf( folder , len( part.Snapshots ) )
	return
}

// previewMerge shows what a merge would look like. Nothing is written.
//
// @route("POST /api/owner/merges/preview", summary="Preview a merge of repos",
//     tag="Backups", role=OWNER,
//     description="What a merge would look like. Nothing is written.",
// )
func ( handlers *Handlers ) previewMerge( c fiber.Ctx , in *previewMergeRequest ) ( reply *previewMergeReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	layout := models.ParseMergeLayout( in.Layout )
	asked , err := askedMerge( layout , in.Repos , nil )
	if err != nil { return }
	volumes , needed , repos := []mergeVolume{} , uint64( 0 ) , []*restic.Repo{}
	for _ , one := range asked {
		row := mergeVolume{ Repo: one.repo , Volume: one.volume , TakenFrom: []string{} , Inside: []mergeTop{} }
		own , part , problem , plan_err := mergePlanned( library , layout , one )
		if plan_err != nil { return nil , plan_err }
		if problem != "" {
			row.Problem = &problem
			volumes = append( volumes , row )
			continue
		}
		if row.Bytes , err = mergeSizeOf( library , own , &part ); err != nil { return }
		row.Snapshots = uint64( len( part.Snapshots ) )
		needed += row.Bytes
		for _ , copied := range part.Snapshots {
			if slices.Contains( row.TakenFrom , copied.Strip ) == false { row.TakenFrom = append( row.TakenFrom , copied.Strip ) }
		}
		if own.Index != nil {
			tops , tops_err := restic.MergeTops( restic.NewestCopied( []models.MergePart{ part } ) , own.Index )
			if tops_err != nil { return nil , tops_err }
			if len( tops ) > mergeTopsShown { row.More = uint64( len( tops ) - mergeTopsShown ) }
			for at , top := range tops {
				if at >= mergeTopsShown { break }
				row.Inside = append( row.Inside , mergeTop{ Name: top.Name , Folder: top.IsFolder , Files: top.Files , Bytes: top.Bytes } )
			}
		}
		repos = append( repos , own )
		volumes = append( volumes , row )
	}
	indexes := []*index.Index{}
	for _ , own := range repos {
		if own.Index != nil { indexes = append( indexes , own.Index ) }
	}
	clashes , clashes_cut := uint64( 0 ) , false
	if layout == models.LayoutBlended && len( indexes ) > 1 {
		if clashes , clashes_cut , err = restic.MergeClashes( indexes ); err != nil { return }
	}
	reply = &previewMergeReply{ Volumes: volumes , NeededBytes: needed + repostore.Headroom , Clashes: clashes , ClashesCut: clashes_cut }
	return
}

// mergePartsOf is the parts of a merge that can start now, and how much room they can take.
func mergePartsOf( library *restic.Library , layout models.MergeLayout , asked []mergeAsked ) ( parts []models.MergePart , needed uint64 , err error ) {
	parts , needed = []models.MergePart{} , repostore.Headroom
	for _ , one := range asked {
		own , part , problem , plan_err := mergePlanned( library , layout , one )
		if plan_err != nil {
			err = plan_err
			return
		}
		if problem != "" {
			why := "is not read yet: refresh it on the Repos screen, then try again"
			switch problem {
			case "unknown":
				why = "is not in this app"
			case "not_connected":
				why = "is on a drive that is not connected"
			case "no_snapshots":
				why = "has no snapshots, so there is nothing to merge"
			}
			err = conflictField( "repos" , one.repo + " " + why )
			return
		}
		size , size_err := mergeSizeOf( library , own , &part )
		if size_err != nil {
			err = size_err
			return
		}
		needed += size
		parts = append( parts , part )
	}
	return
}

type createMergeRequest struct {
	Name     string             `json:"name" jsonschema:"maxLength=40" jsonschema_description:"The new repo's name: 1 to 40 letters, digits, - or _. Its folder gets this name too." error:"name must be 1 to 40 letters, digits, - or _, starting with a letter or digit"`
	Slot     uint32             `json:"slot" jsonschema:"minimum=1,maximum=10" jsonschema_description:"The slot of the drive to make it on. The drive has to be mounted writable." error:"slot must be 1 to 10"`
	Folder   string             `json:"folder,omitempty" jsonschema:"maxLength=400,default=" jsonschema_description:"The folder on the drive to put it in, such as backups. Empty for the top of the drive." error:"folder is too long"`
	Password string             `json:"password,omitempty" jsonschema:"maxLength=1000,default=" jsonschema_description:"The new repo's password. Empty makes one." error:"password must be at most 1000 characters"`
	Layout   string             `json:"layout,omitempty" jsonschema:"enum=clean,enum=full,enum=blended,default=clean" jsonschema_description:"clean: a folder for each repo, without the old path above its files. full: a folder for each repo, with the whole old path in it. blended: the old paths of all repos in one tree."`
	Check    bool               `json:"check,omitempty" jsonschema:"default=true" jsonschema_description:"Read every file back at the end and compare it."`
	Repos    []mergeRepoRequest `json:"repos"`
}

type createMergeReply struct {
	ID       string `json:"id"`
	Password string `json:"password" jsonschema_description:"Of the new repo. Without it nobody can ever read that repo. This is the only time it is shown."`
}

// createMerge makes a new repo and merges others into it.
//
// @route("POST /api/owner/merges", summary="Merge repos into a new one",
//     tag="Backups", role=OWNER, status=201, errors=(409,413),
//     description="Make a new repo and merge others into it. Every snapshot is copied, and one more holds the newest "
//         "state of all. The old repos are only read. One merge runs at a time, and it goes on after a restart.",
// )
func ( handlers *Handlers ) createMerge( c fiber.Ctx , in *createMergeRequest ) ( reply *createMergeReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	layout := models.ParseMergeLayout( in.Layout )
	asked , err := askedMerge( layout , in.Repos , nil )
	if err != nil { return }
	control := handlers.control()
	if err = control.Read( models.CheckNoMergeActive ); err != nil { return }
	parts , needed , err := mergePartsOf( library , layout , asked )
	if err != nil { return }
	root , has_root := library.Slots()
	if has_root == false {
		err = refusals.Conflict( "docker.slots_dir is not set" )
		return
	}
	if slices.ContainsFunc( slots.Look( root ).Slots , func( slot slots.Slot ) bool { return slot.Number == in.Slot } ) == false {
		err = conflictField( "slot" , "there is no drive in this slot" )
		return
	}
	if err = checkMergeRoom( repo.InFolder( filepath.Join( root , strconv.FormatUint( uint64( in.Slot ) , 10 ) ) ) , needed ); err != nil { return }
	password := in.Password
	if password == "" { password = encryption.GenerateURLToken( 24 ) }
	_ , err = library.Create( &restic.FreshRepo{ Remote: "" , Name: in.Name , Slot: in.Slot , Folder: in.Folder , Password: password , AcceptsBackups: false } )
	if err != nil { return }
	handlers.reposChanged()
	var merge *models.Merge
	err = control.Write( func( tx *db.Tx ) ( err error ) {
		merge , err = models.AddMerge( tx , &models.Merge{ Target: in.Name , Layout: layout , Check: in.Check , Parts: parts } )
		return
	})
	if err != nil { return }
	names := []string{}
	for _ , part := range merge.Parts { names = append( names , part.Repo ) }
	handlers.audit( c , logs.KindAdmin , "merge started" , fiber.Map{ "merge": merge.ID , "into": merge.Target , "repos": names , "layout": layout.Name() } )
	handlers.takeUp( background.Merge , restic.MergesTopic )
	reply = &createMergeReply{ ID: merge.ID , Password: password }
	return
}

type mergeIDPath struct {
	ID string `json:"id" path:"id"`
}

// stopMerge stops a merge.
//
// @route("POST /api/owner/merges/{id}/stop", summary="Stop a merge",
//     tag="Backups", role=OWNER, errors=(404,409),
//     description="Stop a merge. What it copied stays, and it can go on from there.",
// )
func ( handlers *Handlers ) stopMerge( c fiber.Ctx , in *mergeIDPath ) ( reply *okReply , err error ) {
	reply , err = handlers.stopMergeOfKind( c , models.KindMerge , in.ID )
	return
}

type continueMergeRequest struct {
	ID              string `json:"id" path:"id"`
	LeaveOutDamaged bool   `json:"leave_out_damaged,omitempty" jsonschema:"default=false" jsonschema_description:"Go on without the files that could not be read. The merge keeps a list of them."`
}

// continueMerge has a stopped or failed merge go on.
//
// @route("POST /api/owner/merges/{id}/continue", summary="Continue a merge",
//     tag="Backups", role=OWNER, errors=(404,409),
//     description="Have a stopped or failed merge go on from where it was. Files that could not be read are tried "
//         "again, unless they are to be left out.",
// )
func ( handlers *Handlers ) continueMerge( c fiber.Ctx , in *continueMergeRequest ) ( reply *okReply , err error ) {
	reply , err = handlers.goOnMergeOfKind( c , models.KindMerge , in.ID , in.LeaveOutDamaged )
	return
}

type addToMergeRequest struct {
	ID    string             `json:"id" path:"id"`
	Repos []mergeRepoRequest `json:"repos"`
}

// addToMerge merges more repos into the new repo of a merge that is done.
//
// @route("POST /api/owner/merges/{id}/add", summary="Add repos to a merge",
//     tag="Backups", role=OWNER, errors=(404,409,413),
//     description="Merge more repos into the new repo of a merge that is done. It gets one more combined snapshot; the "
//         "one before stays.",
// )
func ( handlers *Handlers ) addToMerge( c fiber.Ctx , in *addToMergeRequest ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	control := handlers.control()
	var merge *models.Merge
	err = control.Read( func( tx *db.Tx ) ( err error ) {
		merge , err = models.GetMergeOfKind( tx , models.KindMerge , in.ID )
		return
	})
	if err != nil { return }
	if err = control.Read( models.CheckNoMergeActive ); err != nil { return }
	target , err := library.Get( merge.Target )
	if err != nil { return }
	folder := target.Folder()
	if folder == nil {
		err = refusals.Conflict( "the drive with the new repo is not connected" )
		return
	}
	asked , err := askedMerge( merge.Layout , in.Repos , merge.Parts )
	if err != nil { return }
	for _ , one := range asked {
		if one.repo == merge.Target {
			err = refusals.Invalid( "a repo cannot be merged into itself" )
			return
		}
	}
	parts , needed , err := mergePartsOf( library , merge.Layout , asked )
	if err != nil { return }
	if err = checkMergeRoom( folder , needed ); err != nil { return }
	if err = library.SetAcceptsBackups( merge.Target , false ); err != nil { return }
	err = control.Write( func( tx *db.Tx ) ( err error ) {
		_ , err = models.GoOnMerge( tx , in.ID , func( merge *models.Merge ) error {
			if merge.State != models.StateDone { return refusals.Conflict( "finish this merge first" ) }
			merge.Parts = append( merge.Parts , parts... )
			merge.Combined = ""
			return nil
		})
		return
	})
	if err != nil { return }
	names := []string{}
	for _ , one := range asked { names = append( names , one.repo ) }
	handlers.audit( c , logs.KindAdmin , "repos added to a merge" , fiber.Map{ "merge": in.ID , "repos": names } )
	handlers.reposChanged()
	handlers.takeUp( background.Merge , restic.MergesTopic )
	reply = &okReply{ Ok: true }
	return
}

// deleteMerge removes a merge from the list.
//
// @route("POST /api/owner/merges/{id}/delete", summary="Remove a merge from the list",
//     tag="Backups", role=OWNER, errors=(404,409),
//     description="Remove a merge from the list. The new repo stays with all that is in it, and so do the old ones. One "
//         "that is not done cannot go on afterwards.",
// )
func ( handlers *Handlers ) deleteMerge( c fiber.Ctx , in *mergeIDPath ) ( reply *okReply , err error ) {
	reply , err = handlers.forgetMergeOfKind( c , models.KindMerge , in.ID )
	return
}

type mergeFile struct {
	Path    string `json:"path" jsonschema_description:"Where it would be in the new repo."`
	Problem string `json:"problem"`
}

type mergePartRow struct {
	Repo       string      `json:"repo"`
	Volume     string      `json:"volume"`
	State      string      `json:"state" jsonschema_description:"queued, reading, copying, checking or done."`
	Snapshots  uint64      `json:"snapshots"`
	Copied     uint64      `json:"copied" jsonschema_description:"How many of them are in the new repo."`
	Checked    uint64      `json:"checked" jsonschema_description:"How many were compared with the old ones."`
	Files      uint64      `json:"files"`
	TotalBytes uint64      `json:"total_bytes" jsonschema_description:"How much there is to read, and to read back where that was asked for. 0 until it was counted."`
	DoneBytes  uint64      `json:"done_bytes"`
	Damaged    []mergeFile `json:"damaged" jsonschema_description:"Files that could not be read."`
	LeftOut    []mergeFile `json:"left_out" jsonschema_description:"Such files that the merge goes on without."`
}

type mergeRow struct {
	ID             string         `json:"id"`
	Into           string         `json:"into" jsonschema_description:"The name of the new repo."`
	Layout         string         `json:"layout"`
	Check          bool           `json:"check"`
	State          string         `json:"state" jsonschema_description:"running, waiting, stopped, failed or done."`
	Phase          *string        `json:"phase" jsonschema_description:"What it does while it runs: reading, copying, checking, combining or closing."`
	Stopping       bool           `json:"stopping" jsonschema_description:"It was asked to stop and is about to."`
	Problem        string         `json:"problem" jsonschema_description:"Why it waits or failed."`
	Parts          []mergePartRow `json:"parts"`
	TotalBytes     uint64         `json:"total_bytes"`
	DoneBytes      uint64         `json:"done_bytes"`
	File           string         `json:"file" jsonschema_description:"The file it reads now."`
	Folders        uint64         `json:"folders" jsonschema_description:"Folder lists read so far, while it counts."`
	BytesPerSecond *uint64        `json:"bytes_per_second"`
	SecondsLeft    *uint64        `json:"seconds_left"`
	WrittenBytes   uint64         `json:"written_bytes" jsonschema_description:"How much was written to the new repo."`
	SavedBytes     uint64         `json:"saved_bytes" jsonschema_description:"How much did not have to be written, as it was there already."`
	Combined       *string        `json:"combined" jsonschema_description:"The snapshot that holds the newest state of everything, once it is made."`
	StartedAt      *time.Time     `json:"started_at"`
	EndedAt        *time.Time     `json:"ended_at"`
}

type listMergesReply struct {
	Merges    []mergeRow `json:"merges"`
	OtherRuns bool       `json:"other_runs" jsonschema_description:"A copy of a repo into another runs or waits, so no merge can start."`
}

func mergeFiles( all [][]models.Damaged ) ( files []mergeFile ) {
	files = []mergeFile{}
	for _ , damaged := range all {
		for _ , one := range damaged { files = append( files , mergeFile{ Path: one.Path , Problem: one.Problem } ) }
	}
	return
}

// mergeProgress is how far a snapshot is, with what was read of it since the
// record was saved. just_phase says what that was.
func mergeProgress( one *models.MergeCopied , check bool , has_just bool , just_phase restic.MergePhase , just_bytes uint64 ) ( done uint64 ) {
	read_now := func( wanted restic.MergePhase ) ( bytes uint64 ) {
		if has_just && just_phase == wanted { bytes = just_bytes }
		return
	}
	copied := one.Bytes
	if one.Made == "" { copied = min( one.Read + read_now( restic.MergeCopying ) , one.Bytes ) }
	checked := one.Bytes
	if one.Checked == false { checked = min( read_now( restic.MergeChecking ) , one.Bytes ) }
	done = copied
	if check { done = copied + checked }
	return
}

func newMergePartRow( part *models.MergePart , number int , check bool , live *restic.MergeLive ) ( row mergePartRow ) {
	var now restic.MergeNow
	var just_read uint64
	has_now := false
	if live != nil {
		now , just_read = live.Now() , live.JustRead()
		has_now = now.Part == number
	}
	done , total , copied , checked , files := uint64( 0 ) , uint64( 0 ) , uint64( 0 ) , uint64( 0 ) , uint64( 0 )
	damaged , left_out := [][]models.Damaged{} , [][]models.Damaged{}
	for at := range part.Snapshots {
		one := &part.Snapshots[ at ]
		has_just := has_now && now.Snapshot == at
		done += mergeProgress( one , check , has_just , now.Phase , just_read )
		total += one.Bytes
		files += one.Files
		if one.Made != "" { copied++ }
		if one.Checked { checked++ }
		damaged , left_out = append( damaged , one.Damaged ) , append( left_out , one.LeftOut )
	}
	state := "queued"
	switch {
	case part.IsDone():
		state = "done"
	case has_now && ( now.Phase == restic.MergeReading || now.Phase == restic.MergeCopying || now.Phase == restic.MergeChecking ):
		state = now.Phase.Name()
	}
	if check { total *= 2 }
	row = mergePartRow{
		Repo: part.Repo , Volume: part.Volume , State: state , Snapshots: uint64( len( part.Snapshots ) ) , Copied: copied , Checked: checked,
		Files: files , TotalBytes: total , DoneBytes: done , Damaged: mergeFiles( damaged ) , LeftOut: mergeFiles( left_out ),
	}
	return
}

// newMergeRow is how far a merge or copy is. live is nil when it does not run.
func newMergeRow( merge *models.Merge , live *restic.MergeLive ) ( row mergeRow ) {
	parts := []mergePartRow{}
	total , done := uint64( 0 ) , uint64( 0 )
	for number := range merge.Parts {
		part := newMergePartRow( &merge.Parts[ number ] , number , merge.Check , live )
		total , done = total + part.TotalBytes , done + part.DoneBytes
		parts = append( parts , part )
	}
	var now restic.MergeNow
	var speed *uint64
	if live != nil { now , speed = live.Now() , live.Speed() }
	is_moving := live != nil && ( now.Phase == restic.MergeCopying || now.Phase == restic.MergeChecking )
	// What a stopped step had read is read again, and is not saved for that.
	saved := uint64( 0 )
	for _ , part := range merge.Parts {
		for _ , one := range part.Snapshots { saved += satSub( min( one.Read , one.Bytes ) , one.Added ) }
	}
	row = mergeRow{
		ID: merge.ID , Into: merge.Target , Layout: merge.Layout.Name() , Check: merge.Check , State: merge.State.Name(),
		Problem: merge.Problem , Parts: parts , TotalBytes: total , DoneBytes: done , WrittenBytes: merge.Written,
		SavedBytes: saved , StartedAt: merge.StartedAt , EndedAt: merge.EndedAt,
	}
	if live != nil {
		phase := now.Phase.Name()
		row.Phase , row.Stopping , row.File , row.Folders = &phase , live.IsStopping() , now.File , live.Folders()
		row.WrittenBytes += live.JustWritten()
	}
	if is_moving && speed != nil {
		row.BytesPerSecond = speed
		if *speed > 0 { row.SecondsLeft = secondsLeft( speed , done , total ) }
	}
	if merge.Combined != "" {
		combined := merge.Combined
		row.Combined = &combined
	}
	return
}

// satSub is a - b, or 0 when b is more.
func satSub( a uint64 , b uint64 ) ( difference uint64 ) {
	if a > b { difference = a - b }
	return
}

// listMerges is the merges, newest first, and how far each is.
//
// @route("GET /api/owner/merges", summary="The merges of repos",
//     tag="Backups", role=OWNER,
//     description="The merges, newest first, and how far each is.",
// )
func ( handlers *Handlers ) listMerges( c fiber.Ctx , in *apidoc.None ) ( reply *listMergesReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	var merges []*models.Merge
	var other_runs bool
	err = handlers.control().Read( func( tx *db.Tx ) ( err error ) {
		merges , other_runs , err = mergesOfKind( tx , models.KindMerge )
		return
	})
	if err != nil { return }
	reply = &listMergesReply{ Merges: []mergeRow{} , OtherRuns: other_runs }
	for _ , merge := range merges {
		live , _ := library.Merges.Live( merge.ID )
		reply.Merges = append( reply.Merges , newMergeRow( merge , live ) )
	}
	return
}

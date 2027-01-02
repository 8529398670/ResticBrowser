package routes

import (
	math "math"
	sort "sort"
	strings "strings"
	time "time"

	fiber "github.com/gofiber/fiber/v3"

	apidoc "resticbrowser/server/apidoc"
	db "resticbrowser/server/db"
	index "resticbrowser/server/index"
	restic "resticbrowser/server/restic"
)

// Restic jobs that run on the host beside this app, and how much room the
// backups take. Only to look at.

type resticJobStep struct {
	ID         string     `json:"id"`
	Title      string     `json:"title"`
	Status     string     `json:"status" jsonschema_description:"pending, running, interrupted, failed or done."`
	Percent    *float64   `json:"percent" jsonschema_description:"Null while restic is still working it out."`
	Started    *time.Time `json:"started"`
	Ended      *time.Time `json:"ended"`
	Finish     *time.Time `json:"finish" jsonschema_description:"When it is likely to be done."`
	Part       *uint64    `json:"part" jsonschema_description:"Which snapshot it is at, when it goes through several."`
	Parts      *uint64    `json:"parts"`
	CountDone  *uint64    `json:"count_done"`
	CountTotal *uint64    `json:"count_total"`
	CountOf    string     `json:"count_of" jsonschema_description:"What is counted, such as files."`
	BytesDone  *uint64    `json:"bytes_done"`
	BytesTotal *uint64    `json:"bytes_total"`
	Errors     uint64     `json:"errors" jsonschema_description:"How many files could not be read so far."`
	Warning    *string    `json:"warning" jsonschema_description:"What went wrong in a step that is done all the same."`
	Files      *uint64    `json:"files" jsonschema_description:"How many files a backup went through."`
	BytesRead  *uint64    `json:"bytes_read"`
	BytesAdded *uint64    `json:"bytes_added"`
	BytesSaved *uint64    `json:"bytes_saved" jsonschema_description:"What did not have to be stored, as the repo had it already or it was compressed."`
}

type resticJob struct {
	Name    string          `json:"name"`
	Title   string          `json:"title"`
	Status  string          `json:"status" jsonschema_description:"running, waiting, stopped, failed, silent or done. A silent one should be running, but no longer tells how it goes."`
	Message *string         `json:"message"`
	Updated time.Time       `json:"updated"`
	Steps   []resticJobStep `json:"steps"`
}

type repoStored struct {
	Name        string  `json:"name"`
	Backups     uint64  `json:"backups"`
	HeldBytes   uint64  `json:"held_bytes" jsonschema_description:"The size of the files in all backups together."`
	StoredBytes *uint64 `json:"stored_bytes" jsonschema_description:"What the repo takes on its drive. Null while it was not counted, and for a remote."`
}

type listResticJobsReply struct {
	Enabled bool         `json:"enabled" jsonschema_description:"docker.restic_jobs_dir is set."`
	Jobs    []resticJob  `json:"jobs"`
	Repos   []repoStored `json:"repos"`
}

// listResticJobs is the restic jobs that run on the server beside this app, and
// what each repo holds.
//
// @route("GET /api/owner/restic-jobs", summary="Restic jobs on the server",
//     tag="Backups", role=OWNER,
//     description="The restic jobs that run on the server beside this app, and what each repo holds.",
// )
func ( handlers *Handlers ) listResticJobs( c fiber.Ctx , in *apidoc.None ) ( reply *listResticJobsReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	root , has_root := restic.OutsideJobsRoot( handlers.cfg() )
	now := float64( time.Now().UnixMilli() ) / 1000.0
	reply = &listResticJobsReply{ Enabled: has_root , Jobs: []resticJob{} , Repos: []repoStored{} }
	if has_root {
		for _ , job := range restic.OutsideJobs( root ) { reply.Jobs = append( reply.Jobs , resticJobShown( job , now ) ) }
	}
	for _ , own := range library.Repos() {
		var snapshots []index.Snapshot
		if own.Index != nil {
			err = own.Index.Store.Read( func( tx *db.Tx ) ( err error ) {
				snapshots , err = own.Index.Snapshots( tx )
				return
			})
			if err != nil { return }
		}
		backups , held_bytes := resticHeld( snapshots )
		row := repoStored{ Name: own.Entry.Name , Backups: backups , HeldBytes: held_bytes }
		if files := own.LastFolder(); files != nil {
			if folder , ok := files.Folder(); ok {
				if bytes , counted := library.Sizes.Of( folder ); counted { row.StoredBytes = &bytes }
			}
		}
		reply.Repos = append( reply.Repos , row )
	}
	sort.SliceStable( reply.Repos , func( a int , b int ) ( before bool ) {
		before = strings.ToLower( reply.Repos[ a ].Name ) < strings.ToLower( reply.Repos[ b ].Name )
		return
	})
	return
}

// resticHeld is how many backups there are, and the size of their files. A
// backup that ran again leaves a second snapshot with the same date and
// folders: it is one.
func resticHeld( snapshots []index.Snapshot ) ( backups uint64 , bytes uint64 ) {
	type backup struct {
		second int64
		host   string
		paths  string
		count  int
	}
	sizes := map[ backup ]uint64{}
	for _ , snapshot := range snapshots {
		// Whole seconds, rounded down like div_euclid.
		second := snapshot.Time / 1000
		if snapshot.Time % 1000 < 0 { second-- }
		// A path cannot hold a NUL, so the list joins without doubt.
		key := backup{ second: second , host: snapshot.Host , paths: strings.Join( snapshot.Paths , "\x00" ) , count: len( snapshot.Paths ) }
		size := uint64( 0 )
		if snapshot.Size != nil { size = *snapshot.Size }
		sizes[ key ] = max( sizes[ key ] , size )
	}
	backups = uint64( len( sizes ) )
	for _ , size := range sizes { bytes += size }
	return
}

// resticMoment is a time given as seconds since 1970, with fractions. One out
// of range is held inside it, and not a number is the start.
func resticMoment( seconds float64 ) ( moment time.Time ) {
	milliseconds := int64( 0 )
	switch scaled := seconds * 1000.0; {
	case scaled != scaled:
	case scaled >= math.MaxInt64:
		milliseconds = math.MaxInt64
	case scaled <= math.MinInt64:
		milliseconds = math.MinInt64
	default:
		milliseconds = int64( scaled )
	}
	moment = index.TimeOf( milliseconds )
	return
}

func resticMomentOf( seconds *float64 ) ( moment *time.Time ) {
	if seconds == nil { return }
	made := resticMoment( *seconds )
	moment = &made
	return
}

func resticJobShown( job restic.Job , now float64 ) ( shown resticJob ) {
	is_live := job.IsLive( now )
	is_running := is_live && job.Status == "running"
	shown = resticJob{ Name: job.Name , Title: job.Title , Status: "silent" , Message: job.Message , Updated: resticMoment( job.Updated ) , Steps: []resticJobStep{} }
	if is_live { shown.Status = job.Status }
	for _ , step := range job.Steps { shown.Steps = append( shown.Steps , resticJobShownStep( step , is_running ) ) }
	return
}

func resticJobShownStep( step restic.JobStep , is_running bool ) ( shown resticJobStep ) {
	shown = resticJobStep{
		ID: step.ID , Title: step.Title , Status: step.Status,
		Started: resticMomentOf( step.Started ) , Ended: resticMomentOf( step.Ended ) , Finish: resticMomentOf( step.Finish ),
		Warning: step.Warning,
	}
	if step.Status == "running" && is_running == false { shown.Status = "interrupted" }
	if step.Percent != nil && math.IsInf( *step.Percent , 0 ) == false && math.IsNaN( *step.Percent ) == false {
		percent := min( max( *step.Percent , 0.0 ) , 100.0 )
		shown.Percent = &percent
	}
	if step.Part != nil {
		part , parts := step.Part[ 0 ] , step.Part[ 1 ]
		shown.Part , shown.Parts = &part , &parts
	}
	if step.Count != nil {
		done , total := step.Count.Done , step.Count.Total
		shown.CountDone , shown.CountTotal , shown.CountOf = &done , &total , step.Count.Of
	}
	if step.Bytes != nil {
		done , total := step.Bytes[ 0 ] , step.Bytes[ 1 ]
		shown.BytesDone , shown.BytesTotal = &done , &total
	}
	if step.Errors != nil { shown.Errors = *step.Errors }
	summary := step.Summary
	if summary == nil { return }
	files , read := summary.TotalFilesProcessed , summary.TotalBytesProcessed
	added := summary.DataAdded
	if summary.DataAddedPacked != nil { added = *summary.DataAddedPacked }
	shown.Files , shown.BytesRead , shown.BytesAdded = &files , &read , &added
	// With unchanged files in it, the sums are not of the same files.
	if summary.FilesUnmodified == 0 && summary.DataAddedPacked != nil && summary.TotalBytesProcessed >= *summary.DataAddedPacked {
		if saved := summary.TotalBytesProcessed - *summary.DataAddedPacked; saved > 0 { shown.BytesSaved = &saved }
	}
	return
}

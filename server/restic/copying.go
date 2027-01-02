package restic

import (
	context "context"
	fmt "fmt"
	slices "slices"
	sort "sort"
	time "time"

	archive "resticbrowser/server/archive"
	db "resticbrowser/server/db"
	models "resticbrowser/server/models"
	refusal "resticbrowser/server/refusal"
	repo "resticbrowser/server/repo"
)

// Copies of one repo into another that run each day by themselves, and what is
// new for any copy. The copying itself is that of a merge.

// copyRetryMinutes is how long a daily copy waits for a repo that is not there.
const copyRetryMinutes = 5

// CopyTargetProblem is why nothing can be added to this repo now, or empty.
func CopyTargetProblem( own *Repo ) ( problem string ) {
	if own.IsAdded() == false { return "in_config" }
	files := own.Folder()
	if files == nil { return "not_connected" }
	if files.CheckWritable() != nil { problem = "read_only" }
	return
}

// snapshotMark is what is the same in a snapshot and its copies.
type snapshotMark struct {
	first string
	time  int64
	host  string
	paths string
}

func markOf( one *archive.Snapshot ) ( mark snapshotMark ) {
	mark = snapshotMark{ first: one.First().String() , time: one.Time.UnixMilli() , host: one.Hostname , paths: shownPaths( one.Paths ) }
	return
}

// CopyPlan is what a copy has to do to be up to date.
type CopyPlan struct {
	// Snapshots are those it had, without what is gone, and then the new ones,
	// oldest first.
	Snapshots []models.MergeCopied
	// Known is every snapshot the repo has.
	Known []string
	// New is how many are to be copied that were not there when it last ran.
	New int
}

func ( plan *CopyPlan ) putIn( copy *models.Merge , from string ) {
	copy.Parts = []models.MergePart{ { Repo: from , Snapshots: plan.Snapshots } }
	copy.Known = plan.Known
}

// CopySource is the repo a copy reads.
func CopySource( copy *models.Merge ) ( name string ) {
	if len( copy.Parts ) > 0 { name = copy.Parts[ 0 ].Repo }
	return
}

// allSnapshots is every snapshot a repo has now, oldest first.
func allSnapshots( own *Repo ) ( all []*archive.Snapshot , err error ) {
	files := own.Folder()
	if files == nil {
		err = refusal.Conflict( "the drive with %s is not connected" , own.Entry.Name )
		return
	}
	opened , err := repo.Open( files , own.Password() )
	if err != nil { return }
	defer opened.Close()
	all , err = archive.LoadAll( context.Background() , opened.Repo )
	if err != nil { return }
	sort.Slice( all , func( i int , j int ) bool {
		if all[ i ].Time.Equal( all[ j ].Time ) == false { return all[ i ].Time.Before( all[ j ].Time ) }
		return all[ i ].ID.String() < all[ j ].ID.String()
	})
	return
}

// Both is the two repos of a copy, once both are as they have to be.
func ( library *Library ) Both( from string , into string ) ( source *Repo , target *Repo , files *repo.Files , err error ) {
	source , err = library.Get( from )
	if err != nil { return }
	target , err = library.Get( into )
	if err != nil { return }
	// One can be here twice, as when its clone was added too.
	fingerprint , ok := source.Fingerprint()
	if from == into || ( ok && target.isTheRepo( fingerprint ) ) {
		err = refusal.InvalidField( "into" , "that is the same repo: pick another one to copy into" )
		return
	}
	if source.IsConnected() == false {
		err = conflictAt( "from" , "the drive with %s is not connected" , from )
		return
	}
	if problem := CopyTargetProblem( target ); problem != "" {
		why := "cannot be written to: its drive is mounted read-only, or its remote takes nothing now"
		switch {
		case problem == "in_config": why = "is listed in config.yaml, and those are only read"
		case problem == "not_connected": why = "is on a drive that is not connected"
		case target.IsLinked(): why = "cannot be written to: the linked server shares it to read only, or is almost full"
		}
		err = conflictAt( "into" , "%s %s" , into , why )
		return
	}
	files = target.Folder()
	if files == nil { err = refusal.Conflict( "the drive with %s is not connected" , into ) }
	return
}

// PlanNew looks into both repos for what a copy has not taken yet. A snapshot
// that the other repo has already, as when it came from there, is not copied,
// but is what the next ones go on from.
func ( library *Library ) PlanNew( copy *models.Merge ) ( plan *CopyPlan , err error ) {
	source , target , _ , err := library.Both( CopySource( copy ) , copy.Target )
	if err != nil { return }
	there , err := allSnapshots( source )
	if err != nil { return }
	own , err := allSnapshots( target )
	if err != nil { return }
	ids , marks := map[ string ]bool{} , map[ snapshotMark ]string{}
	for _ , one := range own { ids[ one.ID.String() ] , marks[ markOf( one ) ] = true , one.ID.String() }
	known , is_there := []string{} , map[ string ]bool{}
	for _ , one := range there {
		known = append( known , one.ID.String() )
		is_there[ one.ID.String() ] = true
	}
	found := &CopyPlan{ Snapshots: []models.MergeCopied{} , Known: known }
	// What is gone from the one cannot be read again. What was deleted from the
	// other stays deleted, and nothing can go on from it.
	for _ , part := range copy.Parts {
		for _ , one := range part.Snapshots {
			if is_there[ one.ID ] && ( one.Made == "" || ids[ one.Made ] ) { found.Snapshots = append( found.Snapshots , one ) }
		}
	}
	for _ , one := range there {
		id := one.ID.String()
		if slices.Contains( copy.Known , id ) { continue }
		made := marks[ markOf( one ) ]
		if made == "" { found.New++ }
		paths := []string{}
		for _ , path := range one.Paths { paths = append( paths , repo.FromWindows( path ) ) }
		found.Snapshots = append( found.Snapshots , models.MergeCopied{
			ID: id , Host: one.Hostname , Time: one.Time.UnixMilli() , Strip: "/" , Put: "/" , Paths: paths , Checked: made != "" , Made: made,
		})
	}
	plan = found
	return
}

// CopyNew has a copy that is done send what is new.
func ( library *Library ) CopyNew( id string ) ( count int , err error ) {
	var copy *models.Merge
	err = library.store.Read( func( tx *db.Tx ) ( err error ) {
		copy , err = models.GetMergeOfKind( tx , models.KindCopy , id )
		return
	})
	if err != nil { return }
	if copy.State != models.StateDone {
		err = refusal.Conflict( "finish this copy first" )
		return
	}
	from := CopySource( copy )
	plan , err := library.PlanNew( copy )
	if err != nil { return }
	if plan.New == 0 {
		err = refusal.Conflict( "%s has no new snapshots" , from )
		return
	}
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		_ , err = models.GoOnMerge( tx , id , func( now *models.Merge ) ( err error ) {
			if now.State != models.StateDone || slices.Equal( now.Known , copy.Known ) == false { return refusal.Conflict( "the copy was changed meanwhile" ) }
			plan.putIn( now , from )
			return
		})
		return
	})
	if err == nil { count = plan.New }
	return
}

// startDueCopy starts the daily copy that has been due the longest and has
// something to do. It answers whether one was started. One runs at a time, so
// the others wait.
func ( library *Library ) startDueCopy() ( started bool , err error ) {
	var due []*models.Merge
	err = library.store.Read( func( tx *db.Tx ) ( err error ) {
		due , err = models.ListMerges( tx )
		return
	})
	if err != nil { return }
	if slices.ContainsFunc( due , func( one *models.Merge ) bool { return one.State.IsActive() } ) { return }
	due = slices.DeleteFunc( due , func( one *models.Merge ) bool { return one.IsDue() == false } )
	sort.SliceStable( due , func( i int , j int ) bool {
		a , b := due[ i ] , due[ j ]
		if ( a.RetryAt != nil ) != ( b.RetryAt != nil ) { return a.RetryAt == nil }
		if a.LastStart == nil || b.LastStart == nil { return a.LastStart == nil && b.LastStart != nil }
		return a.LastStart.Before( *b.LastStart )
	})
	for _ , copy := range due {
		if library.stop.Load() { return }
		if started , err = library.startDaily( copy ); err != nil || started { return }
	}
	return
}

func ( library *Library ) startDaily( copy *models.Merge ) ( started bool , err error ) {
	from := CopySource( copy )
	plan , plan_err := library.PlanNew( copy )
	is_away := plan_err != nil && ( library.isThereNow( from ) == false || library.isThereNow( copy.Target ) == false )
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		now , err := models.GetMerge( tx , copy.ID )
		if err != nil { return }
		// The owner did something meanwhile.
		if now.IsDue() == false || now.State != copy.State || slices.Equal( now.Known , copy.Known ) == false { return }
		if plan_err != nil { return putOff( tx , copy.ID , plan_err.Error() , is_away ) }
		active , err := models.ActiveMerge( tx )
		if err != nil || active != nil { return }
		time_now := time.Now().UTC()
		if slices.ContainsFunc( plan.Snapshots , func( one models.MergeCopied ) bool { return one.Checked == false } ) {
			_ , go_err := models.GoOnMerge( tx , copy.ID , func( now *models.Merge ) ( err error ) {
				plan.putIn( now , from )
				now.LastStart , now.RetryAt = &time_now , nil
				return
			})
			// A move of one of them can be on its way: later, then.
			if go_err != nil { return putOff( tx , copy.ID , go_err.Error() , true ) }
			started = true
			return
		}
		_ , err = models.ChangeMerge( tx , copy.ID , func( now *models.Merge ) ( err error ) {
			plan.putIn( now , from )
			now.State , now.Problem = models.StateDone , ""
			now.LastStart , now.RetryAt , now.LastSuccess = &time_now , nil , &time_now
			if now.EndedAt == nil { now.EndedAt = &time_now }
			return
		})
		return
	})
	if err != nil { started = false }
	return
}

// isThereNow says whether a repo is there. A remote or a linked server is
// asked, as it can have gone since the last look.
func ( library *Library ) isThereNow( name string ) ( there bool ) {
	own , err := library.Get( name )
	if err != nil { return }
	// One failure can be a broken connection.
	if far := own.Far(); far != nil && far.Look() != nil { _ = far.Look() }
	there = own.IsConnected()
	return
}

// putOff notes why a daily copy did not start. It is tried again soon, or on
// the next day.
func putOff( tx *db.Tx , id string , problem string , soon bool ) ( err error ) {
	_ , err = models.ChangeMerge( tx , id , func( now *models.Merge ) ( err error ) {
		now.State , now.Problem , now.RetryAt = models.StateFailed , problem , nil
		if soon {
			now.RetryAt = copyRetryAt()
		} else {
			time_now := time.Now().UTC()
			now.LastStart = &time_now
		}
		return
	})
	if err != nil { err = fmt.Errorf( "putting off a copy: %w" , err ) }
	return
}

// copyRetryAt is when a daily copy that a repo went away from is tried again.
func copyRetryAt() ( at *time.Time ) {
	later := time.Now().UTC().Add( copyRetryMinutes * time.Minute )
	at = &later
	return
}

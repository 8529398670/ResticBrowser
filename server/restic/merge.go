package restic

import (
	context "context"
	errors "errors"
	fmt "fmt"
	os "os"
	filepath "path/filepath"
	slices "slices"
	strings "strings"
	time "time"

	archive "resticbrowser/server/archive"
	db "resticbrowser/server/db"
	encryption "resticbrowser/server/encryption"
	models "resticbrowser/server/models"
	names "resticbrowser/server/names"
	refusal "resticbrowser/server/refusal"
	repo "resticbrowser/server/repo"
	repostore "resticbrowser/server/repostore"
	repository "resticbrowser/third_party/restic/repository"
	restic "resticbrowser/third_party/restic/restic"
)

// Merges old repos into a new one. The files are read from the old repos and
// cut anew, so the same content is there only once, whichever repo it came
// from. The old repos are only read.
//
// Large snapshots are copied in steps. What a step copied is in the new repo
// for good; the next step takes the step's snapshot as its parent and does not
// read those files again. A step's snapshot is kept in this app's folder, so
// the new repo only ever has whole ones.

// mergeStepBytes is about how many bytes of files one step copies.
const mergeStepBytes uint64 = 25_000_000_000

// begin takes the active merge, if there is one that nothing runs yet.
func ( merger *Merger ) begin( store *db.Store , changed func() ) ( merge *models.Merge , live *MergeLive , err error ) {
	merger.mutex.Lock()
	defer merger.mutex.Unlock()
	if merger.now != nil { return }
	err = store.Read( func( tx *db.Tx ) ( err error ) {
		merge , err = models.ActiveMerge( tx )
		return
	})
	if err != nil || merge == nil { return }
	live = &MergeLive{}
	live.begin( merge.ID , changed )
	merger.now = live
	return
}

// SizeOf is how large a repo is on its drive.
func ( merger *Merger ) SizeOf( files *repo.Files , snapshots int ) ( size uint64 , err error ) {
	key := sizeKey{ folder: files.String() , snapshots: snapshots }
	merger.sizes_mutex.Lock()
	known , ok := merger.sizes[ key ]
	merger.sizes_mutex.Unlock()
	if ok {
		size = known
		return
	}
	listed , err := files.List( repostore.Data )
	if err != nil { return }
	for _ , entry := range listed { size += entry.Size }
	merger.sizes_mutex.Lock()
	defer merger.sizes_mutex.Unlock()
	if merger.sizes == nil { merger.sizes = map[ sizeKey ]uint64{} }
	merger.sizes[ key ] = size
	return
}

func ( library *Library ) mergeFolder( id string ) ( folder string ) {
	folder = filepath.Join( library.folder , "merge" , id )
	return
}

// ForgetMerge removes what is kept for a merge that will not go on.
func ( library *Library ) ForgetMerge( id string ) { _ = os.RemoveAll( library.mergeFolder( id ) ) }

// StopMerge has a merge stop: at once when it only waits, or soon when it runs.
func ( library *Library ) StopMerge( id string ) ( err error ) {
	library.Merges.mutex.Lock()
	defer library.Merges.mutex.Unlock()
	if live := library.Merges.now; live != nil && live.ID == id {
		live.halt( true )
		return
	}
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		merge , err := models.GetMerge( tx , id )
		if err != nil { return }
		if merge.State.IsActive() == false {
			err = refusal.Conflict( "the %s is not running" , merge.Kind.Name() )
			return
		}
		merge.State , merge.Problem = models.StateStopped , ""
		err = models.SaveMerge( tx , merge )
		return
	})
	return
}

// RunMerge runs the active merge to its end. It answers at once when there is
// none, or when it is running already.
func ( library *Library ) RunMerge( changed func() ) ( state models.JobState , err error ) {
	state , err = library.runMergeBy( mergeStepBytes , changed )
	return
}

func ( library *Library ) runMergeBy( step uint64 , changed func() ) ( state models.JobState , err error ) {
	state = models.StateDone
	if library.Merges.isIdle() {
		if _ , err = library.startDueCopy(); err != nil { return }
	}
	merge , live , err := library.Merges.begin( library.store , changed )
	if err != nil || live == nil { return }
	defer library.Merges.end( live )
	save := func() ( err error ) {
		err = library.store.Write( func( tx *db.Tx ) error { return models.SaveMerge( tx , merge ) } )
		return
	}
	if name := library.missingFor( merge ); name != "" {
		problem := name + " is not connected"
		is_new := merge.State != models.StateWaiting || merge.Problem != problem
		goneAway( merge , problem )
		// The owner may have stopped it just now.
		if live.by_owner.Load() { merge.State , merge.Problem = models.StateStopped , "" }
		err = save()
		library.Merges.end( live )
		if is_new { changed() }
		state = merge.State
		return
	}
	merge.State , merge.Problem = models.StateRunning , ""
	work := &mergeWork{ library: library , live: live , step: step , merge: merge }
	work_err := work.runGuarded()
	merge.Written += live.written.Swap( 0 )
	switch {
	case work_err == nil:
		now := time.Now().UTC()
		merge.State = models.StateDone
		merge.EndedAt , merge.LastSuccess = &now , &now
		library.ForgetMerge( merge.ID )
	case live.IsStopping():
		// At the end of this program it stays as it is, to go on at the next start.
		if live.by_owner.Load() { merge.State = models.StateStopped }
	default:
		if name := library.goneFrom( merge ); name != "" {
			goneAway( merge , name + " is not connected" )
		} else {
			merge.State , merge.Problem = models.StateFailed , work_err.Error()
		}
	}
	err = save()
	library.Merges.end( live )
	changed()
	state = merge.State
	if err != nil { return }
	if merge.State == models.StateFailed && merge.RetryAt == nil { err = fmt.Errorf( "%s into %s: %s" , merge.Kind.Name() , merge.Target , merge.Problem ) }
	return
}

// goneFrom is missingFor after a failure, which can be because one just went away.
func ( library *Library ) goneFrom( merge *models.Merge ) ( name string ) {
	for _ , part := range merge.Parts { library.isThereNow( part.Repo ) }
	library.isThereNow( merge.Target )
	name = library.missingFor( merge )
	return
}

// missingFor is a repo this merge still needs that is not there now, or empty.
func ( library *Library ) missingFor( merge *models.Merge ) ( name string ) {
	needed := []string{ merge.Target }
	for at := range merge.Parts {
		if merge.Parts[ at ].IsDone() == false { needed = append( needed , merge.Parts[ at ].Repo ) }
	}
	for _ , one := range needed {
		if own , err := library.Get( one ); err != nil || own.IsConnected() == false {
			name = one
			return
		}
	}
	return
}

// goneAway is what becomes of a merge whose repo is not there. It waits, and
// nothing else runs. A daily copy lets others go first and tries again later.
func goneAway( merge *models.Merge , problem string ) {
	merge.Problem = problem
	if merge.At != nil {
		merge.State , merge.RetryAt = models.StateFailed , copyRetryAt()
	} else {
		merge.State , merge.RetryAt = models.StateWaiting , nil
	}
}

type mergeWork struct {
	library *Library
	live    *MergeLive
	step    uint64
	merge   *models.Merge
	hashes  *mergeHashes
}

// oldRepo is a repo that is read from, with its index loaded.
type oldRepo struct {
	repo      *repository.Repository
	snapshots map[ string ]*archive.Snapshot
}

func ( work *mergeWork ) runGuarded() ( err error ) {
	defer func() {
		if reason := recover(); reason != nil { err = fmt.Errorf( "the merge ended in a panic: %v" , reason ) }
	}()
	err = work.run()
	return
}

func ( work *mergeWork ) folder() ( folder string ) { return work.library.mergeFolder( work.merge.ID ) }

func ( work *mergeWork ) cache() ( folder string ) { return filepath.Join( work.folder() , "cache" ) }

func ( work *mergeWork ) steps() ( folder string ) { return filepath.Join( work.folder() , "steps" ) }

func ( work *mergeWork ) save() ( err error ) {
	work.merge.Written += work.live.written.Swap( 0 )
	err = work.library.store.Write( func( tx *db.Tx ) error { return models.SaveMerge( tx , work.merge ) } )
	return
}

func ( work *mergeWork ) goOn() ( err error ) {
	if work.live.IsStopping() { err = errMergeStopped }
	return
}

func ( work *mergeWork ) repo( name string ) ( own *Repo , files *repo.Files , err error ) {
	own , err = work.library.Get( name )
	if err != nil { return }
	files = own.Folder()
	if files == nil { err = fmt.Errorf( "the drive with %s is not connected" , name ) }
	return
}

func ( work *mergeWork ) openOld( name string ) ( old *oldRepo , err error ) {
	own , files , err := work.repo( name )
	if err != nil { return }
	opened , err := repo.Unlock( repo.NewReadOnly( files ) , own.Password() , work.cache() )
	if err != nil { return }
	all , err := archive.LoadAll( context.Background() , opened )
	if err != nil { return }
	if err = opened.LoadIndex( context.Background() , nil ); err != nil { return }
	old = &oldRepo{ repo: opened , snapshots: map[ string ]*archive.Snapshot{} }
	for _ , one := range all { old.snapshots[ one.ID.String() ] = one }
	return
}

func ( old *oldRepo ) found( one *models.MergeCopied ) ( from *archive.Snapshot , err error ) {
	from = old.snapshots[ one.ID ]
	if from == nil { err = fmt.Errorf( "the old repo no longer has the snapshot %s" , one.ID[ :min( 8 , len( one.ID ) ) ] ) }
	return
}

func ( old *oldRepo ) topOf( one *models.MergeCopied ) ( tree restic.ID , node *restic.Node , err error ) {
	from , err := old.found( one )
	if err != nil { return }
	tree , node , err = treeAt( old.repo , from.Tree , one.Strip )
	return
}

// target is the repo that is written to. with_cache is for when its index is
// loaded.
func ( work *mergeWork ) target( with_cache bool ) ( be *target , opened *repository.Repository , err error ) {
	own , files , err := work.repo( work.merge.Target )
	if err != nil { return }
	be = newTarget( files , work.steps() , work.live.wrote )
	cache := ""
	if with_cache { cache = work.cache() }
	opened , err = unlockTarget( be , own.Password() , cache )
	return
}

func ( work *mergeWork ) run() ( err error ) {
	library , merge := work.library , work.merge
	if err = os.MkdirAll( work.folder() , 0o700 ); err != nil { return }
	if err = work.count(); err != nil { return }
	key := encryption.SubKey( library.root , "restic-merge-" + merge.ID )
	work.hashes , err = openMergeHashes( filepath.Join( work.folder() , "hashes.db" ) , key , library.encrypt )
	if err != nil { return }
	defer work.hashes.close()
	for part := range merge.Parts {
		if merge.Parts[ part ].IsDone() { continue }
		if err = work.runPart( part ); err != nil { return }
	}
	if merge.Kind == models.KindMerge && merge.Combined == "" {
		if err = work.combine(); err != nil { return }
	}
	if err = work.goOn(); err != nil { return }
	work.live.enter( MergeClosing , 0 , 0 )
	own , files , err := work.repo( merge.Target )
	if err != nil { return }
	if err = library.Runner.Check( files , own.Password() , &work.live.stop ); err != nil { return }
	_ , _ = library.Refresh( own , work.live.changed )
	return
}

func ( work *mergeWork ) runPart( part int ) ( err error ) {
	// Loading its index can take a while.
	work.live.enter( MergeCopying , part , 0 )
	old , err := work.openOld( work.merge.Parts[ part ].Repo )
	if err != nil { return }
	defer old.repo.Close()
	snapshots := work.merge.Parts[ part ].Snapshots
	for at := range snapshots {
		if snapshots[ at ].Made != "" { continue }
		was_there , copy_err := work.copy( old , part , at )
		if copy_err != nil { return copy_err }
		if was_there && work.merge.Kind == models.KindCopy {
			if err = work.lookAgain( old , part , at ); err != nil { return }
		}
	}
	for at := range snapshots {
		if snapshots[ at ].Checked { continue }
		if err = work.check( old , part , at ); err != nil { return }
	}
	return
}

// ---------------------------------------------------------------------------
// Counting

// count counts what each snapshot adds to the one before it.
func ( work *mergeWork ) count() ( err error ) {
	for part := range work.merge.Parts {
		snapshots := work.merge.Parts[ part ].Snapshots
		if slices.ContainsFunc( snapshots , func( one models.MergeCopied ) bool { return one.Counted == false } ) == false { continue }
		if err = work.countPart( part , snapshots ); err != nil { return }
		if err = work.save(); err != nil { return }
	}
	return
}

func ( work *mergeWork ) countPart( part int , snapshots []models.MergeCopied ) ( err error ) {
	work.live.enter( MergeReading , part , 0 )
	old , err := work.openOld( work.merge.Parts[ part ].Repo )
	if err != nil { return }
	defer old.repo.Close()
	var before *restic.ID
	for at := range snapshots {
		one := &snapshots[ at ]
		tree , _ , top_err := old.topOf( one )
		if top_err != nil { return top_err }
		count := &mergeCount{ repo: old.repo , live: work.live }
		if err = count.folder( before , tree ); err != nil { return }
		if count.alone {
			count.files , count.bytes = 0 , 0
			if err = count.folder( nil , tree ); err != nil { return }
		}
		one.Files , one.Bytes , one.Alone , one.Counted = count.files , count.bytes , count.alone , true
		before = &tree
	}
	return
}

type mergeCount struct {
	repo  *repository.Repository
	live  *MergeLive
	files uint64
	bytes uint64
	// alone says a file changed and nothing but its content tells.
	alone bool
}

func ( count *mergeCount ) folder( before *restic.ID , now restic.ID ) ( err error ) {
	if count.live.IsStopping() { return errMergeStopped }
	if before != nil && *before == now { return }
	count.live.folders.Add( 1 )
	count.live.tell()
	// One that does not read is told of when it is copied.
	tree , load_err := restic.LoadTree( context.Background() , count.repo , now )
	if load_err != nil { return }
	old := map[ string ]*restic.Node{}
	if before != nil {
		if old_tree , old_err := restic.LoadTree( context.Background() , count.repo , *before ); old_err == nil {
			for _ , node := range old_tree.Nodes { old[ node.Name ] = node }
		}
	}
	for _ , node := range tree.Nodes {
		was := old[ node.Name ]
		if was != nil && was.Type != node.Type { was = nil }
		if node.Subtree != nil {
			var was_tree *restic.ID
			if was != nil { was_tree = was.Subtree }
			if err = count.folder( was_tree , *node.Subtree ); err != nil { return }
			continue
		}
		if node.Type != restic.NodeTypeFile { continue }
		if was != nil && archive.Alike( was , node ) {
			if slices.Equal( was.Content , node.Content ) == false { count.alone = true }
			continue
		}
		count.files++
		count.bytes += node.Size
	}
	return
}

// ---------------------------------------------------------------------------
// Copying

// copy copies one snapshot. It answers whether it was there already.
func ( work *mergeWork ) copy( old *oldRepo , part int , at int ) ( was_there bool , err error ) {
	one := &work.merge.Parts[ part ].Snapshots[ at ]
	from , err := old.found( one )
	if err != nil { return }
	tree , node , err := old.topOf( one )
	if err != nil { return }
	made , err := work.madeBefore( one , from )
	if err != nil { return }
	if made != "" {
		one.Made , was_there = made , true
		err = work.save()
		return
	}
	// A new try, now that files are left out or the drive was looked at.
	one.Damaged = nil
	for {
		is_done , step_err := work.copyStep( old , part , at , from , tree , node )
		if step_err != nil || is_done { return false , step_err }
	}
}

// copyStep copies a part of a snapshot, or all of a small one. It answers
// whether that was the last.
func ( work *mergeWork ) copyStep( old *oldRepo , part int , at int , from *archive.Snapshot , tree restic.ID , node *restic.Node ) ( is_done bool , err error ) {
	if err = work.goOn(); err != nil { return }
	live , merge := work.live , work.merge
	old_name := merge.Parts[ part ].Repo
	one := &merge.Parts[ part ].Snapshots[ at ]
	live.enter( MergeCopying , part , at )
	before := ""
	if at > 0 && one.Alone == false { before = merge.Parts[ part ].Snapshots[ at - 1 ].Made }
	step := &mergeStep{ repo: old.repo , live: live , hashes: work.hashes , left_out: pathsOf( one.LeftOut ) }
	limit := one.Reached + work.step
	if limit < one.Reached { limit = ^uint64( 0 ) }
	source := newMergeSource( step , tree , node , names.ToOS( one.Put ) , limit )
	options := archive.Options{}
	for _ , id := range []string{ one.Held , before } {
		if id != "" { options.Parents = append( options.Parents , id ) }
	}
	for _ , path := range one.Paths { options.Paths = append( options.Paths , names.ToOS( path ) ) }
	var like archive.Snapshot
	if merge.Kind == models.KindMerge { like = freshSnapshot( from , old_name ) } else { like = sameSnapshot( from ) }

	be , opened , err := work.target( true )
	if err != nil { return }
	defer opened.Close()
	if err = opened.LoadIndex( context.Background() , nil ); err != nil { return }
	made , made_err := archive.Make( context.Background() , opened , source , like , options )
	if err = work.hashes.flush(); err != nil { return }
	if made_err != nil {
		err = made_err
		if problem := be.problem(); problem != nil { err = problem }
		return
	}
	is_whole := step.is_whole.Load()
	damaged := step.takeDamaged()
	// With its drive gone, every file is one that did not read.
	if _ , _ , err = work.repo( old_name ); err != nil { return }
	if made.Errors > 0 && len( damaged ) == 0 && live.IsStopping() == false {
		err = fmt.Errorf( "%d files could not be copied" , made.Errors )
		return
	}

	one.Read += live.read.Load()
	one.Added += made.AddedFiles
	last := one.Held
	one.Held = be.lastSnapshot()
	one.Damaged = append( one.Damaged , damaged... )
	if live.IsStopping() == false {
		one.Reached = limit
		if is_whole { one.Reached = 0 }
	}
	count , held := len( one.Damaged ) , one.Held
	if is_whole && count == 0 && live.IsStopping() == false {
		final := *made.Snapshot
		final.Parent , final.Parents = nil , nil
		if id , id_err := restic.ParseID( before ); id_err == nil { final.Parent , final.Parents = &id , []restic.ID{ id } }
		if merge.Kind == models.KindCopy { final.Paths = from.Paths }
		be.makeFinal()
		if err = final.Save( context.Background() , opened ); err != nil { return }
		one.Made , one.Held = be.lastSnapshot() , ""
	}
	if err = work.save(); err != nil { return }
	// Only now, or the page would show less than before for a moment.
	live.read.Store( 0 )
	done_with := []string{ last }
	if is_whole && count == 0 { done_with = append( done_with , held ) }
	for _ , id := range done_with {
		if id != "" && id != one.Held { _ = os.Remove( filepath.Join( work.steps() , id ) ) }
	}
	if err = work.goOn(); err != nil || is_whole == false { return }
	if count > 0 {
		files := "1 file"
		if count > 1 { files = fmt.Sprintf( "%d files" , count ) }
		err = fmt.Errorf( "%s of %s could not be read" , files , old_name )
		return
	}
	is_done = true
	return
}

func pathsOf( damaged []models.Damaged ) ( paths map[ string ]bool ) {
	paths = map[ string ]bool{}
	for _ , file := range damaged { paths[ file.Path ] = true }
	return
}

// madeBefore is the new snapshot of an old one, if it was made and this program
// ended before it could note so. For a copy it is also one that was there
// already.
func ( work *mergeWork ) madeBefore( one *models.MergeCopied , from *archive.Snapshot ) ( made string , err error ) {
	if one.Anew { return }
	is_it := func( now *archive.Snapshot ) bool {
		if work.merge.Kind == models.KindMerge { return now.Original != nil && now.Original.String() == one.ID }
		// A merge puts the files in other folders, and names those.
		return now.First() == from.First() && now.Time.Equal( from.Time ) && now.Hostname == from.Hostname && shownPaths( now.Paths ) == shownPaths( from.Paths )
	}
	known := map[ string ]bool{}
	for _ , part := range work.merge.Parts {
		for _ , copied := range part.Snapshots { known[ copied.Made ] = true }
	}
	_ , opened , err := work.target( false )
	if err != nil { return }
	defer opened.Close()
	all , err := archive.LoadAll( context.Background() , opened )
	if err != nil { return }
	for _ , now := range all {
		id := now.ID.String()
		if is_it( now ) == false || known[ id ] { continue }
		if _ , held_err := os.Stat( filepath.Join( work.steps() , id ) ); held_err == nil { continue }
		made = id
		return
	}
	return
}

// shownPaths is the folders of a snapshot in one text: each once, in order.
func shownPaths( paths []string ) ( text string ) {
	own := slices.Clone( paths )
	slices.Sort( own )
	text = strings.Join( slices.Compact( own ) , "," )
	return
}

// ---------------------------------------------------------------------------
// Checking and combining

// lookAgain checks a snapshot that was in the repo already before anything is
// built on it. One that is not the same, as files were left out of it, is made
// anew.
func ( work *mergeWork ) lookAgain( old *oldRepo , part int , at int ) ( err error ) {
	check_err := work.check( old , part , at )
	if check_err == nil { return }
	if err = work.goOn(); err != nil { return }
	// With a drive gone nothing is the same.
	for _ , name := range []string{ work.merge.Target , work.merge.Parts[ part ].Repo } {
		_ , files , repo_err := work.repo( name )
		if repo_err != nil { return repo_err }
		if files.IsThere() == false { return check_err }
	}
	one := &work.merge.Parts[ part ].Snapshots[ at ]
	one.Made , one.Anew = "" , true
	if err = work.save(); err != nil { return }
	_ , err = work.copy( old , part , at )
	return
}

func ( work *mergeWork ) check( old *oldRepo , part int , at int ) ( err error ) {
	if err = work.goOn(); err != nil { return }
	work.live.enter( MergeChecking , part , at )
	one := &work.merge.Parts[ part ].Snapshots[ at ]
	tree , _ , err := old.topOf( one )
	if err != nil { return }
	_ , opened , err := work.target( true )
	if err != nil { return }
	defer opened.Close()
	made_id , err := restic.ParseID( one.Made )
	if err != nil { return }
	made , err := archive.Load( context.Background() , opened , made_id )
	if err != nil { return fmt.Errorf( "the new snapshot is gone: %w" , err ) }
	if err = opened.LoadIndex( context.Background() , nil ); err != nil { return }
	new_tree , _ , err := treeAt( opened , made.Tree , one.Put )
	if err != nil { return }
	check := &mergeCheck{ old: old.repo , now: opened , live: work.live , hashes: work.hashes , left_out: pathsOf( one.LeftOut ) , every_byte: work.merge.Check }
	var check_err error
	if check.left_out[ one.Put ] == false { check_err = check.folder( names.ToOS( one.Put ) , tree , new_tree ) }
	if err = work.hashes.flush(); err != nil { return }
	if check_err != nil { return check_err }
	one.Checked = true
	err = work.save()
	return
}

// combine makes the snapshot that holds the newest state of everything.
func ( work *mergeWork ) combine() ( err error ) {
	if err = work.goOn(); err != nil { return }
	work.live.enter( MergeCombining , 0 , 0 )
	newest := newestCopied( work.merge.Parts )
	if len( newest ) == 1 {
		work.merge.Combined = newest[ 0 ].Made
		return work.save()
	}
	be , opened , err := work.target( true )
	if err != nil { return }
	defer opened.Close()
	be.makeFinal()
	there , err := archive.LoadAll( context.Background() , opened )
	if err != nil { return }
	if len( there ) == 0 { return errors.New( "there is nothing to combine" ) }
	trees := []restic.ID{}
	for _ , one := range newest {
		found := slices.IndexFunc( there , func( own *archive.Snapshot ) bool { return own.ID.String() == one.Made } )
		if found < 0 { return fmt.Errorf( "the new snapshot %s is gone" , one.Made ) }
		trees = append( trees , there[ found ].Tree )
	}
	if err = opened.LoadIndex( context.Background() , nil ); err != nil { return }
	all := &archive.Snapshot{ ProgramVersion: archive.Program }
	err = archive.Write( context.Background() , opened , func( ctx context.Context ) ( err error ) {
		all.Tree , err = archive.Merge( ctx , opened , trees , &restic.SnapshotSummary{} )
		return
	})
	if err != nil {
		if problem := be.problem(); problem != nil { err = problem }
		return
	}
	// This program ended before it could note that it was made.
	for _ , one := range there {
		if ( one.Original == nil || *one.Original == one.ID ) && one.Tree == all.Tree {
			work.merge.Combined = one.ID.String()
			return work.save()
		}
	}
	// A little later than the newest, so that it is the latest.
	for _ , one := range there {
		if one.Time.After( all.Time ) { all.Time = one.Time }
	}
	all.Time = all.Time.Add( time.Second )
	all.Hostname = "merged"
	// Everything there is, so that the volumes are what Browse starts with.
	all.Paths = []string{ "/" }
	all.Tags = []string{ "combined" }
	words := "The newest state of everything that was merged"
	all.Description = &words
	if err = all.Save( context.Background() , opened ); err != nil { return }
	work.merge.Combined = be.lastSnapshot()
	err = work.save()
	return
}

// freshSnapshot is the old snapshot's own facts, for the new one.
func freshSnapshot( from *archive.Snapshot , name string ) ( made archive.Snapshot ) {
	made = *from
	made.ProgramVersion = archive.Program
	made.Parent , made.Parents , made.Summary , made.ID = nil , nil , nil , restic.ID{}
	original := from.ID
	made.Original = &original
	words := fmt.Sprintf( "From %s, where it was %s" , name , shownPaths( from.Paths ) )
	if from.Description != nil { words = *from.Description + "\n" + words }
	made.Description = &words
	return
}

// sameSnapshot is a snapshot as it was, for another repo.
func sameSnapshot( from *archive.Snapshot ) ( made archive.Snapshot ) {
	made = *from
	made.Parent , made.Parents , made.Summary , made.ID = nil , nil , nil , restic.ID{}
	original := from.First()
	made.Original = &original
	return
}

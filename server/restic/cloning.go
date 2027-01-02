package restic

// Keeps clones of repos on another drive or on a remote. A run only adds
// files, what a file needs always before it, so the clone is a sound repo at
// every moment once it was whole. Nothing is removed from it: what is pruned
// from the repo stays there.
//
// The first run reads every file back. Later ones read back what they sent.

import (
	errors "errors"
	fmt "fmt"
	os "os"
	slices "slices"
	strings "strings"
	time "time"

	db "resticbrowser/server/db"
	models "resticbrowser/server/models"
	places "resticbrowser/server/places"
	refusal "resticbrowser/server/refusal"
	repo "resticbrowser/server/repo"
)

const (
	// cloneRetryMinutes is how long a remote that does not answer is not asked again.
	cloneRetryMinutes = 10
	// cloneMostDamaged is how many damaged files are named.
	cloneMostDamaged = 20
)

// cloneAway is something the clone needs that is not there now. soon is for
// what this app notices by itself, such as a drive.
type cloneAway struct {
	problem string
	soon    bool
}

func ( away *cloneAway ) Error() ( text string ) { return away.problem }

func cloneSoon( problem string ) ( away *cloneAway ) {
	away = &cloneAway{ problem: problem , soon: true }
	return
}

// WantedClone is what the owner says of a new clone.
type WantedClone struct {
	Repo string
	// Remote is empty for a drive in a slot.
	Remote string
	Slot   uint32
	// Folder is the whole folder: backups/photos.
	Folder string
	At     *string
	Zone   string
}

// AddClone adds a clone, and notes its place as a copy that is not the repo.
func ( library *Library ) AddClone( wanted *WantedClone ) ( added *models.RepoClone , err error ) {
	own , err := library.getAdded( wanted.Repo )
	if err != nil { return }
	source := own.Folder()
	if source == nil {
		err = errNotConnected()
		return
	}
	above , name , err := wholeFolder( wanted.Folder )
	if err != nil { return }
	to , target , err := library.newPlace( wanted.Remote , wanted.Slot , above , name )
	if err != nil { return }
	for _ , other := range library.Repos() {
		if files := other.Folder(); files != nil && files.Overlaps( target ) {
			err = refusal.InvalidField( "folder" , "that folder is inside a repo" )
			return
		}
	}
	total , err := sizeOf( source )
	if err != nil { return }
	if err = checkRoom( target , total ); err != nil { return }
	one := &models.RepoClone{ Repo: own.Entry.Name , To: to , At: wanted.At , Zone: wanted.Zone , Bytes: total }
	// It has the repo's fingerprint, and must never be taken for it.
	kept := slices.DeleteFunc( own.Kept() , func( copy places.Place ) bool { return copy.Is( &to ) } )
	kept = append( kept , to )
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		if err = models.CheckRepoMoveFree( tx , own.Entry.Name ); err != nil { return }
		err = models.ChangeResticRepoKept( tx , own.Entry.Name , func( all *[]places.Place ) { *all = slices.Clone( kept ) } )
		if err != nil { return }
		added , err = models.AddClone( tx , one )
		return
	})
	if err != nil {
		added = nil
		return
	}
	own.setKept( kept )
	return
}

// StartClone has a clone brought up to date now. A stopped or failed one goes on.
func ( library *Library ) StartClone( id string ) ( started *models.RepoClone , err error ) {
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		started , err = models.ChangeClone( tx , id , func( one *models.RepoClone ) error {
			if one.State == models.StateRunning { return refusal.Conflict( "the clone runs already" ) }
			one.Begin()
			return nil
		})
		return
	})
	if err != nil { started = nil }
	return
}

// StopClone has a clone stop: at once when it only waits, or soon when it runs.
func ( library *Library ) StopClone( id string ) ( err error ) {
	library.Clones.mutex.Lock()
	defer library.Clones.mutex.Unlock()
	if live := library.Clones.now; live != nil && live.ID == id {
		live.halt( true )
		return
	}
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		_ , err = models.ChangeClone( tx , id , func( one *models.RepoClone ) error {
			if one.State.IsActive() == false { return refusal.Conflict( "the clone is not running" ) }
			one.State , one.Problem , one.EndedAt = models.StateStopped , "" , moveNow()
			return nil
		})
		return
	})
	return
}

// RemoveClone no longer keeps a clone. A whole one can stay where it is, as an
// old copy; one that never was whole is of no use and always goes. It answers
// whether files are deleted, which RunMoves does.
func ( library *Library ) RemoveClone( id string , delete bool ) ( deletes bool , err error ) {
	var one *models.RepoClone
	err = library.store.Read( func( tx *db.Tx ) ( err error ) {
		one , err = models.GetClone( tx , id )
		return
	})
	if err != nil { return }
	own , err := library.getAdded( one.Repo )
	if err != nil { return }
	deletes = delete || one.IsWhole == false
	kept := own.Kept()
	if one.IsWhole == false {
		kept = slices.DeleteFunc( kept , func( copy places.Place ) bool { return copy.Is( &one.To ) } )
	}
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		removed , err := models.RemoveClone( tx , id )
		if err != nil { return }
		err = models.ChangeResticRepoKept( tx , removed.Repo , func( all *[]places.Place ) { *all = slices.Clone( kept ) } )
		if err != nil { return }
		if deletes {
			gone := &models.RepoMove{ Repo: removed.Repo , Step: models.StepUndoing , To: removed.To }
			if removed.IsWhole { gone = &models.RepoMove{ Repo: removed.Repo , Step: models.StepDeleting , From: removed.To } }
			_ , err = models.AddRepoMove( tx , gone )
		}
		return
	})
	if err != nil {
		deletes = false
		return
	}
	own.setKept( kept )
	return
}

// RunClones brings every clone up to date that is due, one after the other. It
// answers at once when they run already.
func ( library *Library ) RunClones( changed func() ) ( done string , err error ) {
	seen , notes , problems := []string{} , []string{} , []string{}
	for {
		one , live , next_err := library.nextClone( seen , changed )
		if next_err != nil {
			err = next_err
			return
		}
		if one == nil { break }
		changed()
		seen = append( seen , one.ID )
		note , run_err := library.runOneClone( one , live , changed )
		if run_err != nil {
			problems = append( problems , run_err.Error() )
		} else {
			notes = append( notes , note )
		}
	}
	if len( problems ) > 0 {
		err = errors.New( strings.Join( problems , "; " ) )
		return
	}
	done = "nothing to clone"
	if len( notes ) > 0 { done = strings.Join( notes , "; " ) }
	return
}

// nextClone makes the next clone that is due the one that runs, or answers
// nil. The holder's lock is held over the reads and the write, as it is to be
// the only one to start one.
func ( library *Library ) nextClone( seen []string , changed func() ) ( one *models.RepoClone , live *MoveLive , err error ) {
	library.Clones.mutex.Lock()
	defer library.Clones.mutex.Unlock()
	if library.Clones.now != nil || library.stop.Load() { return }
	var all []*models.RepoClone
	err = library.store.Read( func( tx *db.Tx ) ( err error ) {
		all , err = models.ListClones( tx )
		return
	})
	if err != nil { return }
	var due *models.RepoClone
	for _ , next := range all {
		if next.IsDue() && slices.Contains( seen , next.ID ) == false {
			due = next
			break
		}
	}
	if due == nil { return }
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		one , err = models.ChangeClone( tx , due.ID , func( saved *models.RepoClone ) error {
			if saved.State.IsActive() { saved.State = models.StateRunning } else { saved.Begin() }
			return nil
		})
		return
	})
	if err != nil {
		one = nil
		return
	}
	live = newMoveLive( one.ID , changed )
	library.Clones.now = live
	return
}

// runOneClone runs it, and lets the next one run after, whatever happens.
func ( library *Library ) runOneClone( one *models.RepoClone , live *MoveLive , changed func() ) ( note string , err error ) {
	defer func() {
		library.Clones.end( live )
		changed()
	}()
	note , err = library.runClone( one , live )
	return
}

func ( library *Library ) runClone( one *models.RepoClone , live *MoveLive ) ( note string , err error ) {
	result := library.bringUpToDateSafely( one , live )
	// A panic must not leave the repo marked as being cloned.
	if own , get_err := library.Get( one.Repo ); get_err == nil { own.cloning.Store( false ) }
	switch {
	case result == nil:
		one.State , one.Problem , one.EndedAt = models.StateDone , "" , moveNow()
	// At the end of this program it stays as it is, to go on at the next start.
	case live.IsStopping():
		if live.by_owner.Load() { one.State , one.Problem , one.EndedAt = models.StateStopped , "" , moveNow() }
	default:
		if away := library.whyAway( one , result ); away != nil {
			one.State , one.Problem = models.StateWaiting , away.problem
			one.RetryAt = nil
			if away.soon == false {
				retry := time.Now().UTC().Add( cloneRetryMinutes * time.Minute )
				one.RetryAt = &retry
			}
		} else {
			one.State , one.Problem , one.EndedAt = models.StateFailed , result.Error() , moveNow()
		}
	}
	if err = library.saveClone( one ); err != nil { return }
	if one.State == models.StateFailed {
		err = fmt.Errorf( "cloning %s: %s" , one.Repo , one.Problem )
		return
	}
	note = fmt.Sprintf( "%s: %s" , one.Repo , one.State.Name() )
	return
}

// bringUpToDateSafely makes a panic an error.
func ( library *Library ) bringUpToDateSafely( one *models.RepoClone , live *MoveLive ) ( err error ) {
	defer func() {
		if reason := recover(); reason != nil {
			fmt.Fprintf( os.Stderr , "[restic] the clone ended in a panic: %v\n" , reason )
			err = errors.New( "the clone ended in a panic" )
		}
	}()
	err = library.bringUpToDate( one , live )
	return
}

// whyAway is set when it ended for something that is not there now, and that
// it can wait for.
func ( library *Library ) whyAway( one *models.RepoClone , err error ) ( away *cloneAway ) {
	var found *cloneAway
	if errors.As( err , &found ) {
		away = &cloneAway{ problem: found.problem , soon: found.soon }
		return
	}
	own , get_err := library.Get( one.Repo )
	if get_err != nil { return }
	is_far := one.To.Remote != "" || own.Far() != nil
	var refused *refusal.Refusal
	if is_far && errors.As( err , &refused ) && refused.Status == 503 {
		away = &cloneAway{ problem: err.Error() }
		return
	}
	// With a drive gone, whatever was being read or written failed.
	if own.IsConnected() == false {
		away = cloneSoon( "the drive with " + one.Repo + " is not connected" )
		return
	}
	if library.folderOf( &one.To ) == nil { away = cloneSoon( "the drive for the clone is not connected" ) }
	return
}

// saveClone writes down what a run changes, and leaves what the owner may have
// changed meanwhile.
func ( library *Library ) saveClone( one *models.RepoClone ) ( err error ) {
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		_ , err = models.ChangeClone( tx , one.ID , func( saved *models.RepoClone ) error {
			merged := *one
			merged.At , merged.Zone , merged.Paused = saved.At , saved.Zone , saved.Paused
			*saved = merged
			return nil
		})
		return
	})
	return
}

func ( library *Library ) bringUpToDate( one *models.RepoClone , live *MoveLive ) ( err error ) {
	one.Problem , one.RetryAt = "" , nil
	library.Drives()
	own , err := library.getAdded( one.Repo )
	if err != nil { return }
	// In this order, as a move looks at the two in the other.
	own.cloning.Store( true )
	go_on := func() ( err error ) {
		if err = live.goOn(); err != nil { return }
		if own.IsClosing() { err = cloneSoon( own.Entry.Name + " is on its way to another place" ) }
		return
	}
	if err = go_on(); err != nil { return }
	source := own.Folder()
	if source == nil {
		err = cloneSoon( "the drive with " + one.Repo + " is not connected" )
		return
	}
	target := library.folderOf( &one.To )
	if target == nil {
		err = cloneSoon( "the drive for the clone is not connected" )
		return
	}
	if err = target.Look(); err != nil { return }
	if target.Overlaps( source ) {
		err = errors.New( "that is where the repo is now" )
		return
	}
	fingerprint , has_fingerprint := target.Fingerprint()
	repo_fingerprint , repo_has := own.Fingerprint()
	if has_fingerprint && ( repo_has == false || fingerprint != repo_fingerprint ) {
		err = errors.New( "there is another repo in the folder of the clone" )
		return
	}
	if one.IsWhole && has_fingerprint == false {
		err = errors.New( "the clone is not there any more: remove it here, and make a new one" )
		return
	}
	if err = target.CheckWritable(); err != nil { return }

	live.enter( MoveCopying , 0 , 0 )
	all , err := source.All()
	if err != nil { return }
	one.Bytes = 0
	for _ , file := range all { one.Bytes += file.Size }
	in_target , err := target.All()
	if err != nil { return }
	there := sizesByLabel( in_target )
	missing := []repo.Sized{}
	needed := uint64( 0 )
	for _ , file := range all {
		if size , has := there[ moveLabel( file.Name ) ]; has == false || size != file.Size {
			missing = append( missing , file )
			needed += file.Size
		}
	}
	if needed > 0 {
		if err = checkRoom( target , needed ); err != nil { return }
	}
	if err = target.BeginCopy(); err != nil { return }
	live.enter( MoveCopying , 0 , needed )
	damaged := []string{}
	for _ , file := range missing {
		if err = go_on(); err != nil { return }
		content , whole_err := source.Whole( file.Name )
		if whole_err != nil {
			err = whole_err
			return
		}
		if content == nil {
			damaged = append( damaged , moveLabel( file.Name ) )
			continue
		}
		// One of another length is a leftover of an earlier try.
		if _ , has := there[ moveLabel( file.Name ) ]; has {
			if err = target.RemoveFromCopy( file.Name ); err != nil { return }
		}
		if err = target.AddToCopy( file.Name , content ); err != nil { return }
		if one.IsWhole || one.Checked != "" {
			is_sound , sound_err := target.IsSound( file.Name )
			if sound_err != nil {
				err = sound_err
				return
			}
			if is_sound == false {
				if err = target.RemoveFromCopy( file.Name ); err != nil { return }
				err = fmt.Errorf( "%s does not read back from the clone as it was written" , moveLabel( file.Name ) )
				return
			}
		}
		one.SentFiles++
		one.SentBytes += file.Size
		live.did( file.Size )
	}
	if err = library.saveClone( one ); err != nil { return }
	if one.IsWhole == false {
		checked := one.Checked
		one.Checked = ""
		result := checkCopy( live , source , target , &checked , func( checked string ) ( err error ) {
			one.Checked = checked
			if err = library.saveClone( one ); err != nil { return }
			err = go_on()
			return
		})
		one.Checked = checked
		if result != nil {
			err = result
			return
		}
		if has_fingerprint == false {
			config_name , name_err := moveConfig()
			if name_err != nil {
				err = name_err
				return
			}
			content , read_err := source.ReadAll( config_name )
			if read_err != nil {
				err = read_err
				return
			}
			if err = target.AddConfig( content ); err != nil { return }
		}
		// Damaged files are missing from it, which is said below.
		if len( damaged ) == 0 {
			if err = library.Runner.Check( target , own.Password() , &live.stop ); err != nil { return }
		}
		if err = live.goOn(); err != nil { return }
		one.IsWhole = true
		one.Checked = ""
		if err = library.saveClone( one ); err != nil { return }
	}
	if len( damaged ) > 0 {
		named := damaged
		if len( named ) > cloneMostDamaged { named = named[ :cloneMostDamaged ] }
		err = fmt.Errorf( "%d files of the repo are damaged and were not cloned; all others were: %s" , len( damaged ) , strings.Join( named , ", " ) )
		return
	}
	one.LastSuccess = one.StartedAt
	return
}

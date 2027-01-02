package restic

import (
	errors "errors"
	fmt "fmt"
	os "os"
	slices "slices"
	strings "strings"
	time "time"

	db "resticbrowser/server/db"
	models "resticbrowser/server/models"
	refusal "resticbrowser/server/refusal"
)

// RunMoves does every move that is to be done, the oldest first. It answers at
// once when they run already.
func ( library *Library ) RunMoves( changed func() ) ( done string , err error ) {
	seen , notes , problems := []string{} , []string{} , []string{}
	for {
		one , live , next_err := library.nextMove( seen , changed )
		if next_err != nil {
			err = next_err
			return
		}
		if one == nil { break }
		seen = append( seen , one.ID )
		note , run_err := library.runOneMove( one , live , changed )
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
	done = "nothing to move"
	if len( notes ) > 0 { done = strings.Join( notes , "; " ) }
	return
}

// nextMove makes the next move that is due the one that runs, or answers nil.
// The holder's lock is held over the read of the list, as it is to be the only
// one to start one.
func ( library *Library ) nextMove( seen []string , changed func() ) ( one *models.RepoMove , live *MoveLive , err error ) {
	library.Moves.mutex.Lock()
	defer library.Moves.mutex.Unlock()
	if library.Moves.now != nil || library.stop.Load() { return }
	var all []*models.RepoMove
	err = library.store.Read( func( tx *db.Tx ) ( err error ) {
		all , err = models.ListRepoMoves( tx )
		return
	})
	if err != nil { return }
	// The list is newest first.
	for at := len( all ) - 1 ; at >= 0 ; at-- {
		next := all[ at ]
		if next.State.IsActive() == false { continue }
		if next.RetryAt != nil && next.RetryAt.Before( time.Now() ) == false { continue }
		if slices.Contains( seen , next.ID ) { continue }
		one = next
		break
	}
	if one == nil { return }
	live = newMoveLive( one.ID , changed )
	library.Moves.now = live
	return
}

// runOneMove runs it, and lets the next one run after, whatever happens.
func ( library *Library ) runOneMove( one *models.RepoMove , live *MoveLive , changed func() ) ( note string , err error ) {
	defer func() {
		library.Moves.end( live )
		changed()
	}()
	note , err = library.runMove( one , live )
	return
}

func ( library *Library ) runMove( one *models.RepoMove , live *MoveLive ) ( note string , err error ) {
	library.Drives()
	undoes := one.Step == models.StepUndoing
	result := library.workOnMove( one , live )
	// A panic must not leave the repo closed or the move running for ever: it
	// ended as an error above, and this clears what it held.
	if own , get_err := library.Get( one.Repo ); get_err == nil {
		own.moving.Store( false )
		own.closing.Store( false )
	}
	switch {
	case result == nil && undoes:
		err = library.store.Write( func( tx *db.Tx ) error { return models.RemoveRepoMove( tx , one.ID ) } )
		if err != nil { return }
		note = one.Repo + ": the unfinished copy was deleted"
		return
	case result == nil:
		one.State , one.Problem , one.EndedAt = models.StateDone , "" , moveNow()
	// At the end of this program it stays as it is, to go on at the next start.
	case live.IsStopping():
		if live.by_owner.Load() { one.State , one.Problem = models.StateStopped , "" }
	default:
		library.moveFailed( one , result )
	}
	if err = library.store.Write( func( tx *db.Tx ) error { return models.SaveRepoMove( tx , one ) } ); err != nil { return }
	if one.State == models.StateFailed {
		err = fmt.Errorf( "moving %s: %s" , one.Repo , one.Problem )
		return
	}
	note = fmt.Sprintf( "%s: %s" , one.Repo , one.State.Name() )
	return
}

// workOnMove does what the step of the move says. A panic is an error.
func ( library *Library ) workOnMove( one *models.RepoMove , live *MoveLive ) ( err error ) {
	defer func() {
		if reason := recover(); reason != nil {
			fmt.Fprintf( os.Stderr , "[restic] the move ended in a panic: %v\n" , reason )
			err = errors.New( "the move ended in a panic" )
		}
	}()
	work := &moveWork{ library: library , live: live , one: one }
	err = work.run()
	return
}

// moveFailed notes why a move ended, which is a wait when a drive is away.
func ( library *Library ) moveFailed( one *models.RepoMove , err error ) {
	// With a drive gone, whatever was being read or written failed.
	problem , is_away := "" , false
	var away *moveAway
	if errors.As( err , &away ) {
		problem , is_away = away.problem , true
	} else {
		problem , is_away = library.away( one )
	}
	// A connection that breaks is nothing the owner has to see to.
	is_far := one.From.Remote != "" || one.To.Remote != ""
	if is_far == false {
		if own , get_err := library.Get( one.Repo ); get_err == nil && own.Far() != nil { is_far = true }
	}
	var refused *refusal.Refusal
	is_broken := is_far && errors.As( err , &refused ) && refused.Status == 503
	if is_away == false && is_broken { problem , is_away = err.Error() , true }
	one.RetryAt = nil
	if is_far && is_away {
		retry := time.Now().UTC().Add( moveRetryMinutes * time.Minute )
		one.RetryAt = &retry
	}
	if is_away {
		one.State , one.Problem = models.StateWaiting , problem
	} else {
		one.State , one.Problem = models.StateFailed , err.Error()
	}
}

// away is the drive that a move needs and that is not there.
func ( library *Library ) away( one *models.RepoMove ) ( problem string , is_away bool ) {
	own , get_err := library.Get( one.Repo )
	if get_err == nil {
		if far := own.Far(); far != nil && far.Look() != nil {
			problem , is_away = far.Remote + " does not answer: " + far.Problem() , true
			return
		}
	}
	if get_err != nil || own.IsConnected() == false {
		problem , is_away = "the drive with " + one.Repo + " is not connected" , true
		return
	}
	place , which := &one.To , "new"
	if one.Step == models.StepDeleting { place , which = &one.From , "old" }
	if library.folderOf( place ) == nil { problem , is_away = "the " + which + " drive is not connected" , true }
	return
}

// moveNow is the time a record gets for when something ended.
func moveNow() ( now *time.Time ) {
	at := time.Now().UTC()
	now = &at
	return
}

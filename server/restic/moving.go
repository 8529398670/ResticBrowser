package restic

// Moves a repo to another folder or drive. The files are copied, each is read
// back from the new place, and only then does the app use that. The old copy is
// deleted last, if it is to go at all.
//
// A copy has no config until everything else in it was checked, so a half of
// one is never taken for a repo. Backups go on meanwhile: only for the last
// look at what came in since do they wait.

import (
	errors "errors"
	fmt "fmt"
	os "os"
	filepath "path/filepath"
	slices "slices"
	strconv "strconv"
	strings "strings"
	time "time"

	db "resticbrowser/server/db"
	models "resticbrowser/server/models"
	places "resticbrowser/server/places"
	refusal "resticbrowser/server/refusal"
	repo "resticbrowser/server/repo"
	repostore "resticbrowser/server/repostore"
	slots "resticbrowser/server/slots"
)

const (
	// moveRetryMinutes is how long a remote that does not answer is not asked again.
	moveRetryMinutes = 10
	// moveSaveEvery is how often it is written down which files were read back.
	moveSaveEvery = 20 * time.Second
	// moveMostDamaged is how many damaged files are looked for before it gives up.
	moveMostDamaged = 20
)

// moveAway is a drive it needs that is not there. It goes on once it is.
type moveAway struct{ problem string }

func ( away *moveAway ) Error() ( text string ) { return away.problem }

// WantedMove is what the owner says of a repo to move.
type WantedMove struct {
	Repo string
	// Remote is empty for a drive in a slot.
	Remote string
	Slot   uint32
	// Folder is the whole folder on the drive or remote: backups/photos.
	Folder  string
	KeepOld bool
}

// MoveRepo puts a move on the list. RunMoves does it.
func ( library *Library ) MoveRepo( wanted *WantedMove ) ( added *models.RepoMove , err error ) {
	own , err := library.getAdded( wanted.Repo )
	if err != nil { return }
	if own.IsLinked() {
		err = refusal.Conflict( "this repo is on a linked server: move it there" )
		return
	}
	folder := own.Folder()
	if folder == nil {
		err = errNotConnected()
		return
	}
	above , name , err := wholeFolder( wanted.Folder )
	if err != nil { return }
	to , target , err := library.newPlace( wanted.Remote , wanted.Slot , above , name )
	if err != nil { return }
	if target_folder , ok := target.Folder(); ok {
		for _ , other := range library.Repos() {
			files := other.Folder()
			if files == nil { continue }
			if own_folder , has_folder := files.Folder(); has_folder {
				if _ , is_inside := pathBelow( own_folder , target_folder ); is_inside {
					err = refusal.InvalidField( "folder" , "that folder is inside a repo" )
					return
				}
			}
		}
	}
	if wanted.KeepOld == false && folder.CheckWritable() != nil {
		message := "the drive it is on is mounted read-only, so the old copy cannot be deleted: keep it, or mount the drive with --writable first"
		err = conflictAt( "keep_old" , "%s" , message )
		return
	}
	from , err := library.placeAt( folder )
	if err != nil { return }
	total , err := sizeOf( folder )
	if err != nil { return }
	is_rename := wanted.KeepOld == false && from.Remote == "" && storage( &from ) == storage( &to )
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		if err = models.CheckMergeRepoFree( tx , wanted.Repo ); err != nil { return }
		all , err := models.ListRepoMoves( tx )
		if err != nil { return }
		queued := []*models.RepoMove{}
		for _ , one := range all {
			if one.State != models.StateDone { queued = append( queued , one ) }
		}
		for _ , one := range queued {
			if one.Step == models.StepCopying && one.To.Is( &to ) {
				err = conflictAt( "folder" , "another repo is on its way there" )
				return
			}
		}
		if is_rename == false {
			// What those before it still take is not known to the drive yet.
			others := uint64( 0 )
			for _ , one := range queued {
				if one.Step == models.StepCopying && storage( &one.To ) == storage( &to ) { others += one.Bytes }
			}
			if err = checkRoom( target , total + others ); err != nil { return }
		}
		added , err = models.AddRepoMove( tx , &models.RepoMove{ Repo: own.Entry.Name , KeepOld: wanted.KeepOld , From: from , To: to , Bytes: total } )
		return
	})
	if err != nil { added = nil }
	return
}

// newPlace is where a new copy of a repo can go, checked to be free.
func ( library *Library ) newPlace( remote string , slot uint32 , above []string , name string ) ( to places.Place , target *repo.Files , err error ) {
	if remote != "" {
		path , files , place_err := library.freeFarPlace( remote , above , name )
		if place_err != nil {
			err = atField( place_err , "folder" )
			return
		}
		to , target = places.Far( remote , path ) , files
		return
	}
	root , ok := library.Slots()
	if ok == false {
		err = refusal.Conflict( "docker.slots_dir is not set" )
		return
	}
	path , folder , place_err := library.freePlace( slot , above , name )
	if place_err != nil {
		err = atField( place_err , "folder" )
		return
	}
	to , target = places.At( root , path ) , repo.InFolder( folder )
	return
}

// DeleteKept has a copy that a move left behind deleted.
func ( library *Library ) DeleteKept( name string , remote string , path string ) ( added *models.RepoMove , err error ) {
	own , err := library.getAdded( name )
	if err != nil { return }
	root , ok := library.Slots()
	if ok == false {
		err = refusal.Conflict( "docker.slots_dir is not set" )
		return
	}
	wanted := places.At( root , path )
	if remote != "" { wanted = places.Far( remote , path ) }
	var from *places.Place
	for _ , copy := range own.Kept() {
		if copy.Is( &wanted ) {
			found := copy
			from = &found
			break
		}
	}
	if from == nil {
		err = refusal.NotFound( "there is no old copy there" )
		return
	}
	var all []*models.RepoClone
	err = library.store.Read( func( tx *db.Tx ) ( err error ) {
		all , err = models.ListClones( tx )
		return
	})
	if err != nil { return }
	for _ , one := range all {
		if one.To.Is( from ) {
			err = refusal.Conflict( "that clone is kept up to date: remove it from the clones" )
			return
		}
	}
	if remote == "" {
		if err = slots.Writable( filepath.Join( root , path ) ); err != nil { return }
	}
	from.Path = path
	one := &models.RepoMove{ Repo: own.Entry.Name , Step: models.StepDeleting , From: *from }
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		if err = models.CheckMergeRepoFree( tx , name ); err != nil { return }
		added , err = models.AddRepoMove( tx , one )
		return
	})
	if err != nil { added = nil }
	return
}

// StopMove has a move stop: at once when it only waits, or soon when it runs.
func ( library *Library ) StopMove( id string ) ( err error ) {
	library.Moves.mutex.Lock()
	defer library.Moves.mutex.Unlock()
	if live := library.Moves.now; live != nil && live.ID == id {
		live.halt( true )
		return
	}
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		one , err := models.GetRepoMove( tx , id )
		if err != nil { return }
		if one.State.IsActive() == false {
			err = refusal.Conflict( "the move is not running" )
			return
		}
		one.State , one.Problem = models.StateStopped , ""
		err = models.SaveRepoMove( tx , one )
		return
	})
	return
}

func ( library *Library ) ContinueMove( id string ) ( err error ) {
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		one , err := models.GetRepoMove( tx , id )
		if err != nil { return }
		if one.State.IsActive() || one.State == models.StateDone {
			err = refusal.Conflict( "the move is running or done" )
			return
		}
		if err = models.CheckMergeRepoFree( tx , one.Repo ); err != nil { return }
		one.State , one.Problem , one.EndedAt , one.RetryAt = models.StateRunning , "" , nil , nil
		err = models.SaveRepoMove( tx , one )
		return
	})
	return
}

// ForgetMove takes a move off the list. It answers whether an unfinished copy
// is there, which RunMoves then deletes first.
func ( library *Library ) ForgetMove( id string ) ( deletes bool , err error ) {
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		one , err := models.GetRepoMove( tx , id )
		if err != nil { return }
		if one.State.IsActive() {
			err = refusal.Conflict( "stop the move first" )
			return
		}
		// A remote is not asked here, in the middle of the database's turn.
		is_there := func() ( there bool ) {
			files := library.folderOf( &one.To )
			if files == nil { return }
			if folder , ok := files.Folder(); ok {
				_ , stat_err := os.Stat( folder )
				there = stat_err == nil
				return
			}
			there = true
			return
		}
		if one.State == models.StateDone || one.Step == models.StepDeleting || is_there() == false {
			err = models.RemoveRepoMove( tx , id )
			return
		}
		one.State , one.Step , one.Problem = models.StateRunning , models.StepUndoing , ""
		if err = models.SaveRepoMove( tx , one ); err != nil { return }
		deletes = true
		return
	})
	if err != nil { deletes = false }
	return
}

// placeAt is where the files are, as a place.
func ( library *Library ) placeAt( files *repo.Files ) ( place places.Place , err error ) {
	if far := files.Far(); far != nil {
		place = places.Far( far.Remote , far.Folder )
		return
	}
	root , ok := library.Slots()
	if ok == false {
		err = errors.New( "there are no slots" )
		return
	}
	folder , _ := files.Folder()
	below , is_below := pathBelow( root , folder )
	if is_below == false {
		err = errors.New( "prefix not found" )
		return
	}
	place = places.At( root , below )
	return
}

// folderOf is where a place is now: its drive can be in another slot, or in
// none. The folder itself does not have to be there.
func ( library *Library ) folderOf( place *places.Place ) ( files *repo.Files ) {
	if place.Remote != "" {
		files = repo.OnRemote( library.Far( place.Remote , place.Path ) )
		return
	}
	root , ok := library.Slots()
	if ok == false { return }
	slot , below , _ := strings.Cut( place.Path , "/" )
	numbers := []string{ slot }
	if place.IsKnown() {
		for number := 1 ; number <= slots.Count ; number++ { numbers = append( numbers , strconv.Itoa( number ) ) }
	} else if slices.ContainsFunc( slots.Look( root ).Slots , func( one slots.Slot ) bool { return strconv.FormatUint( uint64( one.Number ) , 10 ) == slot } ) == false {
		// Without the drive's id, at least there has to be one.
		return
	}
	for _ , number := range numbers {
		if facts , stat_err := os.Stat( filepath.Join( root , number ) ); stat_err != nil || facts.IsDir() == false { continue }
		path := number
		if below != "" { path = number + "/" + below }
		now := places.At( root , path )
		// A slot whose drive is out is a folder of another drive.
		if now.IsKnown() == place.IsKnown() && now.Is( place ) {
			files = repo.InFolder( filepath.Join( root , path ) )
			return
		}
	}
	return
}

// atField says which request field an error is about, if it is a refusal.
func atField( err error , field string ) ( changed error ) {
	changed = err
	var found *refusal.Refusal
	if errors.As( err , &found ) {
		found.Field = field
		changed = found
	}
	return
}

// checkRoom refuses a copy that would leave the drive without its 5 GB to spare.
func checkRoom( files *repo.Files , bytes uint64 ) ( err error ) {
	free := files.FreeBytes()
	if free == nil || *free >= bytes + repostore.Headroom { return }
	needed := ( bytes + repostore.Headroom + ( 1 << 30 ) - 1 ) >> 30
	message := fmt.Sprintf( "it needs %d GB, with 5 GB to spare, and the drive has %d GB free" , needed , *free >> 30 )
	err = &refusal.Refusal{ Status: 413 , Message: message , Field: "slot" }
	return
}

// storage is the slot or remote a place is on.
func storage( place *places.Place ) ( on [ 2 ]string ) {
	on[ 0 ] = place.Remote
	if place.Remote == "" { on[ 1 ] , _ , _ = strings.Cut( place.Path , "/" ) }
	return
}

func sizeOf( files *repo.Files ) ( total uint64 , err error ) {
	all , err := files.All()
	if err != nil { return }
	for _ , one := range all { total += one.Size }
	return
}

package restic

import (
	errors "errors"
	fmt "fmt"
	os "os"
	filepath "path/filepath"
	slices "slices"
	sort "sort"
	strings "strings"
	sync "sync"
	time "time"

	db "resticbrowser/server/db"
	models "resticbrowser/server/models"
	places "resticbrowser/server/places"
	repo "resticbrowser/server/repo"
	repostore "resticbrowser/server/repostore"
)

// moveConfig is the name of a repo's config file.
func moveConfig() ( name repostore.Name , err error ) {
	name , err = repostore.NewName( "config" , "config" )
	return
}

func moveLabel( name repostore.Name ) ( label string ) {
	label = name.Kind.Folder() + "/" + name.ID()
	return
}

// sizesByLabel is the size of each file, by its label.
func sizesByLabel( all []repo.Sized ) ( sizes map[ string ]uint64 ) {
	sizes = map[ string ]uint64{}
	for _ , one := range all { sizes[ moveLabel( one.Name ) ] = one.Size }
	return
}

// checkCopy reads every file of a copy back, but for those up to checked, and
// says now and then how far it is.
func checkCopy( live *MoveLive , source *repo.Files , target *repo.Files , checked *string , save func( checked string ) error ) ( err error ) {
	all , err := target.All()
	if err != nil { return }
	sort.SliceStable( all , func( a int , b int ) bool { return moveLabel( all[ a ].Name ) < moveLabel( all[ b ].Name ) } )
	total , done := uint64( 0 ) , uint64( 0 )
	for _ , one := range all {
		total += one.Size
		if moveLabel( one.Name ) <= *checked { done += one.Size }
	}
	live.enter( MoveChecking , done , total )
	saved := time.Now()
	for _ , one := range all {
		label := moveLabel( one.Name )
		if label <= *checked { continue }
		if err = live.goOn(); err != nil { return }
		is_sound , sound_err := target.IsSound( one.Name )
		if sound_err != nil {
			err = sound_err
			return
		}
		if is_sound == false {
			// Once more, as a single bad write is no reason to begin again.
			if err = target.RemoveFromCopy( one.Name ); err != nil { return }
			content , whole_err := source.Whole( one.Name )
			if whole_err != nil {
				err = whole_err
				return
			}
			if content == nil {
				err = fmt.Errorf( "%s of the repo is damaged" , label )
				return
			}
			if err = target.AddToCopy( one.Name , content ); err != nil { return }
			if is_sound , err = target.IsSound( one.Name ); err != nil { return }
			if is_sound == false {
				err = fmt.Errorf( "%s does not read back from the new place as it was written" , label )
				return
			}
		}
		*checked = label
		live.did( one.Size )
		if time.Since( saved ) > moveSaveEvery {
			if err = save( *checked ); err != nil { return }
			saved = time.Now()
		}
	}
	return
}

// moveWork is one move, being done.
type moveWork struct {
	library *Library
	live    *MoveLive
	one     *models.RepoMove
}

func ( work *moveWork ) save() ( err error ) {
	err = work.library.store.Write( func( tx *db.Tx ) error { return models.SaveRepoMove( tx , work.one ) } )
	return
}

func ( work *moveWork ) repoAndFolder() ( own *Repo , folder *repo.Files , err error ) {
	own , err = work.library.getAdded( work.one.Repo )
	if err != nil { return }
	folder = own.Folder()
	if folder == nil {
		own , err = nil , &moveAway{ problem: "the drive with " + work.one.Repo + " is not connected" }
	}
	return
}

func ( work *moveWork ) run() ( err error ) {
	work.one.State , work.one.Problem , work.one.RetryAt = models.StateRunning , "" , nil
	if work.one.Step == models.StepCopying {
		if err = work.bring(); err != nil { return }
		if work.one.KeepOld || work.one.From == ( places.Place{} ) { return }
		work.one.Step = models.StepDeleting
		if err = work.save(); err != nil { return }
	}
	undoes := work.one.Step == models.StepUndoing
	place := work.one.From
	if undoes { place = work.one.To }
	err = work.delete( &place , undoes )
	return
}

// -----------------------------------------------------------------------
// To the new place

func ( work *moveWork ) bring() ( err error ) {
	own , source , err := work.repoAndFolder()
	if err != nil { return }
	target := work.library.folderOf( &work.one.To )
	if target == nil {
		err = &moveAway{ problem: "the new drive is not connected" }
		return
	}
	// This program ended right before it could note that the repo is there. It
	// was found by itself since.
	if source.Is( target ) {
		if work.one.Renaming {
			work.one.From = places.Place{}
		} else if err = work.library.Runner.Check( target , own.Password() , &work.live.stop ); err != nil {
			return
		}
		err = work.switchTo( own , target )
		return
	}
	if err = target.CheckWritable(); err != nil { return }
	if _ , has_folder := target.Folder(); work.one.KeepOld == false && has_folder {
		exists , exists_err := target.Exists()
		if exists_err != nil {
			err = exists_err
			return
		}
		if exists == false {
			renamed , rename_err := work.rename( own , source , target )
			if rename_err != nil {
				err = rename_err
				return
			}
			if renamed { return }
		}
	}
	there := uint64( 0 )
	exists , err := target.Exists()
	if err != nil { return }
	if exists {
		if there , err = sizeOf( target ); err != nil { return }
	}
	needed := uint64( 0 )
	if work.one.Bytes > there { needed = work.one.Bytes - there }
	if err = checkRoom( target , needed ); err != nil { return }
	if err = target.BeginCopy(); err != nil { return }
	// From a try that was cut off right before its end. Until all is checked
	// again it is no repo.
	config_name , err := moveConfig()
	if err != nil { return }
	if err = target.RemoveFromCopy( config_name ); err != nil { return }

	if err = work.copy( source , target , false ); err != nil { return }
	if err = work.check( source , target ); err != nil { return }
	if err = work.close( own ); err != nil { return }
	if err = work.copy( source , target , true ); err != nil { return }
	if err = work.compare( source , target ); err != nil { return }
	if config_name , err = moveConfig(); err != nil { return }
	content , err := source.ReadAll( config_name )
	if err != nil { return }
	if err = target.AddConfig( content ); err != nil { return }
	checked := work.library.Runner.Check( target , own.Password() , &work.live.stop )
	if checked != nil {
		if config_name , err = moveConfig(); err == nil { _ = target.RemoveFromCopy( config_name ) }
		err = checked
		return
	}
	if err = work.live.goOn(); err != nil { return }
	err = work.switchTo( own , target )
	return
}

// rename: within one drive nothing has to be copied. It answers whether that
// worked.
func ( work *moveWork ) rename( own *Repo , source *repo.Files , target *repo.Files ) ( renamed bool , err error ) {
	from , is_from := source.Folder()
	to , is_to := target.Folder()
	if is_from == false || is_to == false { return }
	if storage( &work.one.From ) != storage( &work.one.To ) {
		return
	}
	if _ , is_inside := pathBelow( from , to ); is_inside { return }
	if err = work.close( own ); err != nil { return }
	if err = os.MkdirAll( filepath.Dir( to ) , 0o777 ); err != nil { return }
	release := sync.OnceFunc( own.quiet() )
	defer release()
	work.library.Runner.WaitIdle( &work.live.stop )
	if err = work.live.goOn(); err != nil { return }
	work.one.Renaming = true
	if err = work.save(); err != nil { return }
	rename_err := os.Rename( from , to )
	release()
	if rename_err != nil {
		work.one.Renaming = false
		own.moving.Store( false )
		own.closing.Store( false )
		return
	}
	work.one.From = places.Place{}
	if err = work.switchTo( own , target ); err != nil { return }
	renamed = true
	return
}

// copy copies what the new place does not have yet. closely reads each file
// back at once.
func ( work *moveWork ) copy( source *repo.Files , target *repo.Files , closely bool ) ( err error ) {
	all , err := source.All()
	if err != nil { return }
	in_target , err := target.All()
	if err != nil { return }
	there := sizesByLabel( in_target )
	is_there := func( one repo.Sized ) ( found bool ) {
		size , has := there[ moveLabel( one.Name ) ]
		found = has && size == one.Size
		return
	}
	work.one.Bytes = 0
	done := uint64( 0 )
	for _ , one := range all {
		work.one.Bytes += one.Size
		if is_there( one ) { done += one.Size }
	}
	if closely == false { work.live.enter( MoveCopying , done , work.one.Bytes ) }
	damaged := []string{}
	for _ , one := range all {
		if is_there( one ) { continue }
		if err = work.live.goOn(); err != nil { return }
		content , whole_err := source.Whole( one.Name )
		if whole_err != nil {
			err = whole_err
			return
		}
		if content == nil {
			damaged = append( damaged , moveLabel( one.Name ) )
			if len( damaged ) == moveMostDamaged { break }
			continue
		}
		// One of another length is a leftover of an earlier try.
		if err = target.RemoveFromCopy( one.Name ); err != nil { return }
		if err = target.AddToCopy( one.Name , content ); err != nil { return }
		if closely || work.one.Checked != "" {
			is_sound , sound_err := target.IsSound( one.Name )
			if sound_err != nil {
				err = sound_err
				return
			}
			if is_sound == false {
				err = fmt.Errorf( "%s does not read back from the new drive as it was written" , moveLabel( one.Name ) )
				return
			}
		}
		work.live.did( one.Size )
	}
	if len( damaged ) > 0 {
		least := ""
		if len( damaged ) == moveMostDamaged { least = "at least " }
		err = fmt.Errorf( "%s%d files of the repo are damaged, so it was not moved and nothing was deleted: %s" , least , len( damaged ) , strings.Join( damaged , ", " ) )
		return
	}
	err = work.save()
	return
}

// check reads every file back from the new place.
func ( work *moveWork ) check( source *repo.Files , target *repo.Files ) ( err error ) {
	checked := work.one.Checked
	work.one.Checked = ""
	result := checkCopy( work.live , source , target , &checked , func( checked string ) error {
		work.one.Checked = checked
		return work.save()
	})
	work.one.Checked = checked
	if result != nil {
		err = result
		return
	}
	err = work.save()
	return
}

// close holds up new backups, and waits for the ones that run.
func ( work *moveWork ) close( own *Repo ) ( err error ) {
	own.closing.Store( true )
	// In a turn with those that start one, so none slips through.
	is_busy := func() ( busy bool , err error ) {
		var runs []*models.ClientRun
		err = work.library.store.Write( func( tx *db.Tx ) ( err error ) {
			runs , err = models.ListOpenClientRuns( tx )
			return
		})
		if err != nil { return }
		busy = own.importing.Load() || own.cloning.Load() || own.isAddedTo()
		for _ , run := range runs {
			if run.Repo == work.one.Repo { busy = true }
		}
		return
	}
	busy , err := is_busy()
	if err != nil { return }
	if busy {
		work.live.enter( MoveWaiting , 0 , 0 )
		for {
			if busy , err = is_busy(); err != nil { return }
			if busy == false { break }
			if err = work.live.goOn(); err != nil { return }
			time.Sleep( time.Second )
		}
	}
	own.moving.Store( true )
	work.live.enter( MoveSwitching , 0 , 0 )
	err = work.live.goOn()
	return
}

// compare says everything that is in the old place is in the new one.
func ( work *moveWork ) compare( source *repo.Files , target *repo.Files ) ( err error ) {
	in_target , err := target.All()
	if err != nil { return }
	there := sizesByLabel( in_target )
	all , err := source.All()
	if err != nil { return }
	for _ , one := range all {
		size , has := there[ moveLabel( one.Name ) ]
		if has == false || size != one.Size {
			err = fmt.Errorf( "%s is not at the new place as it is at the old one" , moveLabel( one.Name ) )
			return
		}
	}
	return
}

// switchTo: from here on the repo is at its new place.
func ( work *moveWork ) switchTo( own *Repo , target *repo.Files ) ( err error ) {
	place , err := work.library.placeAt( target )
	if err != nil { return }
	kept := []places.Place{}
	for _ , copy := range own.Kept() {
		if copy.Is( &place ) == false && copy.Is( &work.one.From ) == false { kept = append( kept , copy ) }
	}
	if work.one.From != ( places.Place{} ) { kept = append( kept , work.one.From ) }
	release := own.quiet()
	defer release()
	work.one.To = place
	err = work.library.store.Write( func( tx *db.Tx ) ( err error ) {
		if err = models.SetResticRepoPlace( tx , work.one.Repo , &place ); err != nil { return }
		err = models.ChangeResticRepoKept( tx , work.one.Repo , func( all *[]places.Place ) { *all = slices.Clone( kept ) } )
		if err != nil { return }
		if work.one.KeepOld == false && work.one.From != ( places.Place{} ) { work.one.Step = models.StepDeleting }
		err = models.SaveRepoMove( tx , work.one )
		return
	})
	if err != nil { return }
	if far := target.Far(); far != nil { _ = far.Look() }
	own.nowAt( target , &place , kept )
	own.moving.Store( false )
	own.closing.Store( false )
	return
}

// -----------------------------------------------------------------------
// The copy that is to go

// delete deletes a copy of the repo that is not the repo: only the files
// restic names, and only while the repo itself has every one of them.
func ( work *moveWork ) delete( place *places.Place , undoes bool ) ( err error ) {
	own , current , err := work.repoAndFolder()
	if err != nil { return }
	which := "old"
	if undoes { which = "new" }
	folder := work.library.folderOf( place )
	if folder == nil {
		err = &moveAway{ problem: "the " + which + " drive is not connected" }
		return
	}
	exists , err := folder.Exists()
	if err != nil { return }
	if exists {
		if err = work.deleteFiles( own , current , folder , place , undoes , which ); err != nil { return }
	}
	if undoes { return }
	kept := []places.Place{}
	for _ , copy := range own.Kept() {
		if copy.Is( place ) == false { kept = append( kept , copy ) }
	}
	err = work.library.store.Write( func( tx *db.Tx ) error {
		return models.ChangeResticRepoKept( tx , work.one.Repo , func( all *[]places.Place ) { *all = slices.Clone( kept ) } )
	})
	if err != nil { return }
	own.setKept( kept )
	return
}

// deleteFiles removes the files of the copy that is there.
func ( work *moveWork ) deleteFiles( own *Repo , current *repo.Files , folder *repo.Files , place *places.Place , undoes bool , which string ) ( err error ) {
	if folder.Overlaps( current ) {
		err = errors.New( "that is where the repo is now, so nothing was deleted" )
		return
	}
	if undoes == false && slices.ContainsFunc( own.Kept() , func( copy places.Place ) bool { return copy.Is( place ) } ) == false {
		err = errors.New( "that is not an old copy of the repo, so nothing was deleted" )
		return
	}
	if err = folder.Look(); err != nil { return }
	fingerprint , has_fingerprint := folder.Fingerprint()
	repo_fingerprint , repo_has := own.Fingerprint()
	is_other := has_fingerprint && ( repo_has == false || fingerprint != repo_fingerprint )
	if is_other || ( has_fingerprint == false && undoes == false && work.one.Deleting == false ) {
		err = errors.New( "there is another repo or none at the " + which + " place, so nothing was deleted" )
		return
	}
	if err = folder.CheckWritable(); err != nil { return }
	work.live.enter( MoveDeleting , 0 , 0 )
	in_repo , err := current.All()
	if err != nil { return }
	there := sizesByLabel( in_repo )
	all , err := folder.All()
	if err != nil { return }
	for _ , one := range all {
		size , has := there[ moveLabel( one.Name ) ]
		if has == false || size != one.Size {
			err = fmt.Errorf( "%s is only in the %s copy, so nothing was deleted" , moveLabel( one.Name ) , which )
			return
		}
	}
	// What reads the old copy now may finish.
	own.quiet()()
	work.library.Runner.WaitIdle( &work.live.stop )
	if err = work.live.goOn(); err != nil { return }
	work.one.Deleting = true
	if err = work.save(); err != nil { return }
	total := uint64( 0 )
	for _ , one := range all { total += one.Size }
	work.live.enter( MoveDeleting , 0 , total )
	// The config first: without it nobody takes the rest for a repo.
	config_name , err := moveConfig()
	if err != nil { return }
	if err = folder.RemoveFromCopy( config_name ); err != nil { return }
	for at := len( all ) - 1 ; at >= 0 ; at-- {
		if err = work.live.goOn(); err != nil { return }
		if err = folder.RemoveFromCopy( all[ at ].Name ); err != nil { return }
		work.live.did( all[ at ].Size )
	}
	locks , list_err := folder.List( repostore.Lock )
	if list_err != nil { locks = nil }
	for _ , lock := range locks {
		name , name_err := repostore.NewName( "locks" , lock.Name )
		if name_err != nil {
			err = name_err
			return
		}
		if err = folder.RemoveFromCopy( name ); err != nil { return }
	}
	work.one.Left , err = folder.RemoveFolders()
	return
}

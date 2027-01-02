package restic

import (
	bytes "bytes"
	hex "encoding/hex"
	errors "errors"
	fmt "fmt"
	os "os"

	db "resticbrowser/server/db"
	index "resticbrowser/server/index"
	models "resticbrowser/server/models"
	refusal "resticbrowser/server/refusal"
	repo "resticbrowser/server/repo"
	repostore "resticbrowser/server/repostore"
	restic "resticbrowser/third_party/restic/restic"
)

// Snapshots are taken off a repo's list, and put back. The files a snapshot
// stands for are never touched: they stay in the repo until its owner prunes it
// with restic. Until then what is kept of the snapshot is enough to have it
// again.

// Because is why a snapshot may go. Keep is the id of one that has everything
// it has; empty means the owner accepted that Accepted files are nowhere else
// in the repo.
type Because struct {
	Keep     string
	Accepted uint64
}

// CleanupProblem is why nothing can be taken off this repo's list now: in_config,
// remote, not_connected, read_only or in_use. Empty when nothing is in the way.
func CleanupProblem( own *Repo ) ( problem string ) {
	if own.IsAdded() == false {
		problem = "in_config"
		return
	}
	if own.Far() != nil {
		problem = "remote"
		return
	}
	files := own.Folder()
	if files == nil {
		problem = "not_connected"
		return
	}
	if files.CheckWritable() != nil {
		problem = "read_only"
		return
	}
	locks , err := files.List( repostore.Lock )
	if err != nil || len( locks ) != 0 { problem = "in_use" }
	return
}

func cleanupIndexOf( own *Repo ) ( found *index.Index , err error ) {
	if own.Index == nil {
		err = refusal.Unavailable( "this repo's index could not be opened" )
		return
	}
	found = own.Index
	return
}

// cleanupThere is the snapshots the repo has now, whatever the index knows of them.
func cleanupThere( files *repo.Files ) ( there map[ string ]bool , err error ) {
	listed , err := files.List( repostore.Snapshot )
	if err != nil { return }
	there = make( map[ string ]bool , len( listed ) )
	for _ , entry := range listed { there[ entry.Name ] = true }
	return
}

func cleanupName( id string ) ( name repostore.Name , err error ) {
	name , err = repostore.NewName( "snapshots" , id )
	return
}

// Leftovers is the snapshots of a repo that another one makes needless.
func ( library *Library ) Leftovers( own *Repo ) ( found []index.Leftover , err error ) {
	files := own.Folder()
	if files == nil {
		found = []index.Leftover{}
		return
	}
	kept , err := cleanupIndexOf( own )
	if err != nil { return }
	there , err := cleanupThere( files )
	if err != nil { return }
	found , err = index.Leftovers( kept , there )
	return
}

// OnlyIn is what would be in no snapshot of the repo without this one.
func ( library *Library ) OnlyIn( name string , id string ) ( only index.Only , err error ) {
	own , err := library.Get( name )
	if err != nil { return }
	files := own.Folder()
	if files == nil {
		err = refusal.Unavailable( "the drive with this repo is not connected" )
		return
	}
	kept , err := cleanupIndexOf( own )
	if err != nil { return }
	there , err := cleanupThere( files )
	if err != nil { return }
	only , err = index.OnlyIn( kept , there , id )
	return
}

// freeToClean is the repo's folder, once nothing in this app is at work on it.
func ( library *Library ) freeToClean( own *Repo ) ( files *repo.Files , err error ) {
	name := own.Entry.Name
	switch CleanupProblem( own ) {
	case "":
	case "in_config":
		err = refusal.Conflict( "%s is listed in config.yaml, and those are only read" , name )
		return
	case "remote":
		err = refusal.Conflict( "this works only for repos on a drive in a slot" )
		return
	case "not_connected":
		err = refusal.Unavailable( "the drive with this repo is not connected" )
		return
	case "read_only":
		err = refusal.Conflict( "this drive is mounted read-only: docker/slots.sh mounts it with --writable" )
		return
	default:
		err = refusal.Conflict( "something else is using %s now, so nothing was changed: try again when it is done" , name )
		return
	}
	var runs []*models.ClientRun
	err = library.store.Read( func( tx *db.Tx ) ( err error ) {
		if err = models.CheckMergeRepoFree( tx , name ); err != nil { return }
		if err = models.CheckRepoMoveFree( tx , name ); err != nil { return }
		runs , err = models.ListOpenClientRuns( tx )
		return
	})
	if err != nil { return }
	is_run := false
	for _ , run := range runs {
		if run.Repo == name { is_run = true }
	}
	if is_run || own.isWorkedOn() {
		err = refusal.Conflict( "a backup, import or clone of %s runs now, so nothing was changed: try again when it is done" , name )
		return
	}
	files = own.Folder()
	if files == nil { err = refusal.Unavailable( "the drive with this repo is not connected" ) }
	return
}

// RemoveSnapshot takes a snapshot off a repo's list. It is kept here first, to
// be put back.
func ( library *Library ) RemoveSnapshot( name string , id string , because Because ) ( removed *models.RemovedSnapshot , err error ) {
	library.cleaning.Lock()
	defer library.cleaning.Unlock()
	own , err := library.Get( name )
	if err != nil { return }
	files , err := library.freeToClean( own )
	if err != nil { return }
	password := own.Password()
	there , err := cleanupThere( files )
	if err != nil { return }
	if there[ id ] == false {
		err = refusal.NotFound( "this repo has no such snapshot" )
		return
	}
	if because.Keep != "" {
		if because.Keep == id || there[ because.Keep ] == false {
			err = refusal.Conflict( "the snapshot that was to be kept is not there, so nothing was removed" )
			return
		}
		// The index can be behind, so restic itself has the last word.
		lost , is_lost , lost_err := library.Runner.FirstLost( files , password , id , because.Keep )
		if lost_err != nil {
			err = lost_err
			return
		}
		if is_lost {
			err = refusal.Conflict( "the snapshot that is kept does not have everything this one has, so nothing was removed: %s" , lost )
			return
		}
	} else {
		kept , index_err := cleanupIndexOf( own )
		if index_err != nil {
			err = index_err
			return
		}
		only , only_err := index.OnlyIn( kept , there , id )
		if only_err != nil {
			err = only_err
			return
		}
		if only.Files > because.Accepted {
			err = refusal.Conflict( "more files would be lost than you were shown, so nothing was removed: look again" )
			return
		}
	}
	opened , err := repo.Open( files , password )
	if err != nil { return }
	all , err := opened.Snapshots()
	opened.Close()
	if err != nil { return }
	var found *repo.Found
	for at := range all {
		if all[ at ].ID == id {
			found = &all[ at ]
			break
		}
	}
	if found == nil {
		err = refusal.NotFound( "this repo has no such snapshot" )
		return
	}
	removed , err = library.takeOff( files , password , found )
	return
}

// takeOff takes a snapshot off the list once it is sure that it may go. The
// caller sees to it that nothing else is at work on the repo.
func ( library *Library ) takeOff( files *repo.Files , password repo.Password , found *repo.Found ) ( removed *models.RemovedSnapshot , err error ) {
	id := found.ID
	name , err := cleanupName( id )
	if err != nil { return }
	content , err := files.Whole( name )
	if err != nil { return }
	if content == nil {
		err = errors.New( "the snapshot's own file is damaged, so nothing was removed" )
		return
	}
	fingerprint , _ := files.Fingerprint()
	one := &models.RemovedSnapshot{
		Fingerprint: fingerprint,
		Snapshot:    id,
		Content:     hex.EncodeToString( content ),
		Tree:        found.Tree.String(),
		Time:        found.Time,
		Host:        found.Host,
		Paths:       found.Paths,
		Tags:        found.Tags,
	}
	var kept *models.RemovedSnapshot
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		kept , err = models.AddRemovedSnapshot( tx , one )
		return
	})
	if err != nil { return }
	done := library.Runner.Forget( files , password , id )
	if files.Has( "snapshots" , id ) {
		err = library.store.Write( func( tx *db.Tx ) error { return models.RemoveRemovedSnapshot( tx , kept.ID ) } )
		if err != nil { return }
		if done != nil {
			err = done
		} else {
			err = errors.New( "restic did not remove the snapshot" )
		}
		return
	}
	// It is gone, whatever restic says of the rest.
	if done != nil { fmt.Fprintf( os.Stderr , "[restic] a snapshot was removed, but: %v\n" , done ) }
	removed = kept
	return
}

// RemovedIn is a snapshot that was taken off a list, with the repo it was in.
type RemovedIn struct {
	Repo     *Repo
	Snapshot *models.RemovedSnapshot
}

// RemovedSnapshots is what was removed from the repos of this app and is not
// back, with the repo of each.
func ( library *Library ) RemovedSnapshots() ( found []RemovedIn , err error ) {
	repos := library.Repos()
	var all []*models.RemovedSnapshot
	err = library.store.Read( func( tx *db.Tx ) ( err error ) {
		all , err = models.ListRemovedSnapshots( tx )
		return
	})
	if err != nil { return }
	found = []RemovedIn{}
	for _ , one := range all {
		var own *Repo
		for _ , candidate := range repos {
			if fingerprint , ok := candidate.Fingerprint(); ok && fingerprint == one.Fingerprint {
				own = candidate
				break
			}
		}
		if own == nil { continue }
		if files := own.Folder(); files != nil && files.Has( "snapshots" , one.Snapshot ) { continue }
		found = append( found , RemovedIn{ Repo: own , Snapshot: one } )
	}
	return
}

// PutBack puts a removed snapshot back, if the repo still has all of its files.
// It answers the name of the repo.
func ( library *Library ) PutBack( id string ) ( name string , removed *models.RemovedSnapshot , err error ) {
	library.cleaning.Lock()
	defer library.cleaning.Unlock()
	var one *models.RemovedSnapshot
	err = library.store.Read( func( tx *db.Tx ) ( err error ) {
		one , err = models.GetRemovedSnapshot( tx , id )
		return
	})
	if err != nil { return }
	var own *Repo
	for _ , candidate := range library.Repos() {
		if fingerprint , ok := candidate.Fingerprint(); ok && fingerprint == one.Fingerprint {
			own = candidate
			break
		}
	}
	if own == nil {
		err = refusal.Conflict( "the repo of this snapshot is not in this app" )
		return
	}
	files , err := library.freeToClean( own )
	if err != nil { return }
	has_all , err := cleanupHasAll( files , own , one.Tree )
	if err != nil { return }
	if has_all == false {
		err = refusal.Conflict( "the repo was pruned since, and no longer has all files of this snapshot: it cannot be put back" )
		return
	}
	content , err := hex.DecodeString( one.Content )
	if err != nil { return }
	is_free := func() ( err error ) {
		if CleanupProblem( own ) != "" { err = refusal.Conflict( "something else is using this repo now, so nothing was changed: try again when it is done" ) }
		return
	}
	snapshot_name , err := cleanupName( one.Snapshot )
	if err != nil { return }
	if _ , err = files.Add( snapshot_name , bytes.NewReader( content ) , is_free ); err != nil { return }
	err = library.store.Write( func( tx *db.Tx ) error { return models.RemoveRemovedSnapshot( tx , one.ID ) } )
	if err != nil { return }
	name , removed = own.Entry.Name , one
	return
}

// cleanupHasAll says whether the repo has every folder and every part of a file
// below tree.
func cleanupHasAll( files *repo.Files , own *Repo , tree string ) ( has_all bool , err error ) {
	opened , err := repo.Open( files , own.Password() )
	if err != nil { return }
	defer opened.Close()
	listings , err := opened.Listings( false )
	if err != nil { return }
	top , err := restic.ParseID( tree )
	if err != nil { return }
	waiting := []restic.ID{ top }
	seen := map[ restic.ID ]bool{ top: true }
	parts := map[ restic.ID ]bool{}
	for len( waiting ) > 0 {
		next := waiting[ len( waiting ) - 1 ]
		waiting = waiting[ : len( waiting ) - 1 ]
		if _ , has := opened.Repo.LookupBlobSize( restic.TreeBlob , next ); has == false { return }
		listed , read_err := listings.Read( next )
		if read_err != nil {
			err = read_err
			return
		}
		for _ , entry := range listed {
			node := entry.Node
			if node.Subtree != nil && seen[ *node.Subtree ] == false {
				seen[ *node.Subtree ] = true
				waiting = append( waiting , *node.Subtree )
			}
			for _ , part := range node.Content {
				if parts[ part ] { continue }
				parts[ part ] = true
				if _ , has := opened.Repo.LookupBlobSize( restic.DataBlob , part ); has == false { return }
			}
		}
	}
	has_all = true
	return
}

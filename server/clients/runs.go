package clients

import (
	fmt "fmt"
	log "log"

	db "resticbrowser/server/db"
	models "resticbrowser/server/models"
	repostore "resticbrowser/server/repostore"
	restic "resticbrowser/server/restic"
	wire "resticbrowser/server/wire"
)

// Runs ends the backups of linked computers.
type Runs struct {
	Hub     *Hub
	Store   *db.Store
	Library *restic.Library
	// ReposChanged and ClientsChanged tell the pages.
	ReposChanged   func()
	ClientsChanged func()
}

// Finish writes down how a run ended, and has its new snapshot show in Browse.
// ended, when there is one, is called once it is written down: reading the
// snapshot can take minutes.
func ( runs *Runs ) Finish( id string , progress wire.Progress , ended func() ) ( err error ) {
	var run *models.ClientRun
	err = runs.Store.Write( func( tx *db.Tx ) ( err error ) {
		run , err = models.EndClientRun( tx , id , progress )
		return
	})
	if err != nil { return }
	runs.Clear( run )
	if ended != nil { ended() }
	if progress.State != wire.Done && progress.State != wire.Partial { return }
	if own , get_err := runs.Library.Get( run.Repo ); get_err == nil { _ , _ = runs.Library.Refresh( own , runs.ReposChanged ) }
	return
}

// Clear removes the locks a run left, and forgets it.
func ( runs *Runs ) Clear( run *models.ClientRun ) {
	if own , err := runs.Library.Get( run.Repo ); err == nil {
		if files , err := own.FolderToAddTo(); err == nil {
			for _ , id := range run.Locks {
				name , err := repostore.NewName( "locks" , id )
				if err != nil { continue }
				if err = files.RemoveLock( name ); err != nil { log.Printf( "[clients] a lock in %s was not removed: %v" , run.Repo , err ) }
			}
		}
	}
	runs.Hub.forgetRun( run.Client , run.ID )
	// It says at once when its next backup is.
	runs.Hub.Wake( run.Client )
	runs.ClientsChanged()
}

// EndSilent ends the runs of computers that went away in the middle of them.
func ( runs *Runs ) EndSilent() ( note string , err error ) {
	var open []*models.ClientRun
	err = runs.Store.Read( func( tx *db.Tx ) ( err error ) {
		open , err = models.ListOpenClientRuns( tx )
		return
	})
	if err != nil { return }
	count := 0
	for _ , run := range open {
		if runs.Hub.isSilent( run.ID ) == false { continue }
		progress := wire.Progress{}
		if known := runs.Hub.Progress( run.ID ); known != nil { progress = *known }
		progress.State , progress.Problem = wire.Failed , "the computer went away before it was done"
		if err = runs.Finish( run.ID , progress , nil ); err != nil { return }
		count++
	}
	note = "nothing new"
	if count > 0 { note = fmt.Sprintf( "%d runs ended" , count ) }
	return
}

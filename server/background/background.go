// Package background is what this app does by itself: it looks for new
// snapshots, and runs the copies, moves, clones and imports that are due.
package background

import (
	time "time"

	changes "resticbrowser/server/changes"
	clients "resticbrowser/server/clients"
	config "resticbrowser/server/config"
	jobs "resticbrowser/server/jobs"
	remotes "resticbrowser/server/remotes"
	restic "resticbrowser/server/restic"
)

// The names of the jobs that a route can start.
const (
	// Repos looks for new snapshots.
	Repos = "repos"
	// Merge runs the merge or copy of repos that is to run.
	Merge = "merge"
	// Moves moves repos to another place.
	Moves = "moves"
	// FolderMoves moves folders inside repos.
	FolderMoves = "folder-moves"
	// Remotes looks whether the repos on remotes are there.
	Remotes = "remotes"
	// Clones keeps clones of repos up to date.
	Clones = "clones"
	// Imports imports files into repos.
	Imports = "imports"
	sizes   = "sizes"
)

// The topics open pages watch.
const (
	ReposTopic   = restic.ReposTopic
	ClientsTopic = clients.Topic
	ServersTopic = remotes.Topic
)

const (
	// slotsEvery is how soon a drive that was put in a slot is noticed.
	slotsEvery = 30 * time.Second
	// remotesEvery is how soon a sign-in that rclone renewed is saved.
	remotesEvery = time.Minute
	// clientsEvery is how soon a backup is given up whose computer went away.
	clientsEvery = 5 * time.Minute
	// sizesEvery is how soon the room a repo takes follows a change.
	sizesEvery = 5 * time.Minute
)

// Work is what the jobs work with.
type Work struct {
	Library  *restic.Library
	Runs     *clients.Runs
	Changes  *changes.Notifier
	Settings *config.Holder
}

// telling has the open pages look again at a topic.
func ( work *Work ) telling( topic string ) ( tell func() ) {
	tell = func() { work.Changes.TellEveryone( topic ) }
	return
}

// then is a run, after which the repos changed unless it did nothing.
func ( work *Work ) then( run func( changed func() ) ( string , error ) , topic string , nothing string ) ( job jobs.Func ) {
	job = func() ( note string , err error ) {
		note , err = run( work.telling( topic ) )
		if err != nil || note != nothing { work.telling( ReposTopic )() }
		return
	}
	return
}

// Register adds the jobs.
func ( work *Work ) Register( registry *jobs.Registry ) {
	library := work.Library
	repos_changed := work.telling( ReposTopic )
	// It looks every hour, and makes a map only where one is due.
	registry.Register( "maps" , time.Hour , func() ( note string , err error ) {
		cfg := work.Settings.Get()
		note , err = library.MakeDueMaps( int64( cfg.Restic.MapIntervalHours ) , int64( cfg.Restic.MapsKeep ) , repos_changed )
		return
	})
	registry.Register( sizes , sizesEvery , func() ( note string , err error ) {
		note = library.CountSizes()
		return
	})
	if _ , has_slots := library.Slots(); has_slots {
		registry.Register( "slots" , slotsEvery , func() ( string , error ) { return library.FollowMounts( repos_changed ) } )
		registry.Register( Moves , slotsEvery , work.then( library.RunMoves , restic.MovesTopic , "nothing to move" ) )
		registry.Register( FolderMoves , slotsEvery , work.then( library.RunFolderMoves , restic.FolderMovesTopic , "nothing to move" ) )
		registry.Register( Imports , slotsEvery , work.then( library.RunImports , restic.ImportsTopic , "nothing to import" ) )
		registry.Register( Clones , slotsEvery , func() ( string , error ) { return library.RunClones( work.telling( restic.ClonesTopic ) ) } )
	}
	// These need no slots: a linked server can have the repos. This often, as one
	// that waits goes on once its drive is back.
	registry.Register( Merge , slotsEvery , func() ( note string , err error ) {
		state , err := library.RunMerge( work.telling( restic.MergesTopic ) )
		if err != nil { return }
		repos_changed()
		note = state.Name()
		return
	})
	registry.Register( Remotes , remotesEvery , func() ( note string , err error ) {
		if err = library.Remotes.KeepSignIns(); err != nil { return }
		is_new , err := library.Remotes.Links.GreetAll()
		if err != nil { return }
		if is_new { work.telling( ServersTopic )() }
		note , err = library.LookAtRemotes( repos_changed )
		return
	})
	registry.Register( "clients" , clientsEvery , work.Runs.EndSilent )
	minutes := work.Settings.Boot().Restic.RefreshMinutes
	if minutes < 1 { minutes = 60 }
	registry.Register( Repos , time.Duration( minutes ) * time.Minute , func() ( string , error ) { return library.RefreshAll( repos_changed ) } )
}

// AtStart runs what should not wait until it is due. Repos on remotes count as
// away until they were looked at.
func ( work *Work ) AtStart( registry *jobs.Registry ) {
	for _ , name := range []string{ Repos , Merge , Moves , FolderMoves , Imports , sizes , Remotes } { _ = registry.RunNow( name ) }
}

// PublicURL is the address of server.public_url, or nothing when the one in use
// comes from elsewhere.
func PublicURL( cfg *config.Config ) ( url string ) {
	if cfg.URLSource == "server.public_url" { url = cfg.URL }
	return
}

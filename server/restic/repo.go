package restic

import (
	errors "errors"
	path "path"
	filepath "path/filepath"
	strings "strings"
	sync "sync"
	atomic "sync/atomic"

	config "resticbrowser/server/config"
	index "resticbrowser/server/index"
	places "resticbrowser/server/places"
	refusal "resticbrowser/server/refusal"
	repo "resticbrowser/server/repo"
	repostore "resticbrowser/server/repostore"
	reposettings "resticbrowser/server/reposettings"
)

// spot is where a repo is: where its entry in config.yaml says, or on whatever
// slot its drive is in now, if it is in one.
type spot struct {
	// fixed is for a repo of config.yaml. The rest is for any other.
	fixed       *repo.Files
	fingerprint string
	slots       string

	mutex sync.Mutex
	now   *repo.Files
	drive places.Drive
	// kept are copies that are not the repo, though they look it.
	kept []places.Place
}

// Repo is a repo of this app.
type Repo struct {
	Entry reposettings.RepoEntry
	// Index is nil when it could not be opened; Problem says why.
	Index *index.Index
	spot  spot

	// mutex guards the password and the problems.
	mutex       sync.Mutex
	password    repo.Password
	problem     string
	map_problem string

	accepts_backups atomic.Bool
	// closing says it is about to change places: no backup to it may start.
	closing atomic.Bool
	// importing says an import adds to it now.
	importing atomic.Bool
	// cloning says a clone is made of it now.
	cloning atomic.Bool
	// adding is how many files linked servers add to it now.
	adding atomic.Int64
	// moving says it changes places now: nothing may be added.
	moving atomic.Bool
	// turn is held for the length of a scan, and map_turn while a map is made.
	turn         sync.Mutex
	map_turn     sync.Mutex
	stop         atomic.Bool
	scanning     atomic.Bool
	mapping      atomic.Bool
	folders_read atomic.Uint64
}

// Folder is where the repo is, or nil if it is not there now.
func ( own *Repo ) Folder() ( files *repo.Files ) {
	if own.spot.fixed != nil {
		if own.spot.fixed.IsThere() { files = own.spot.fixed }
		return
	}
	last := own.LastFolder()
	if last == nil { return }
	// Another drive can be in the slot by now.
	if fingerprint , ok := last.Fingerprint(); ok == false || fingerprint != own.spot.fingerprint { return }
	if folder , ok := last.Folder(); ok && own.IsKeptCopy( folder ) { return }
	files = last
	return
}

// Kept is the copies that moves left behind.
func ( own *Repo ) Kept() ( kept []places.Place ) {
	own.spot.mutex.Lock()
	defer own.spot.mutex.Unlock()
	kept = append( []places.Place{} , own.spot.kept... )
	return
}

// IsKeptCopy says it is a copy that a move left behind, which is not the repo.
func ( own *Repo ) IsKeptCopy( folder string ) ( is_kept bool ) {
	kept := own.Kept()
	if len( kept ) == 0 { return }
	below , ok := pathBelow( own.spot.slots , folder )
	if ok == false { return }
	place := places.At( own.spot.slots , below )
	for at := range kept {
		if kept[ at ].Is( &place ) {
			is_kept = true
			return
		}
	}
	return
}

// pathBelow is the part of folder that is below top, with / in it.
func pathBelow( top string , folder string ) ( below string , ok bool ) {
	relative , err := filepath.Rel( top , folder )
	if top == "" || err != nil || relative == ".." || strings.HasPrefix( relative , ".." + string( filepath.Separator ) ) { return }
	if relative != "." { below = filepath.ToSlash( relative ) }
	ok = true
	return
}

// nowAt sets its new place, once it is there whole.
func ( own *Repo ) nowAt( folder *repo.Files , place *places.Place , all_kept []places.Place ) {
	if own.IsAdded() == false { return }
	own.spot.mutex.Lock()
	defer own.spot.mutex.Unlock()
	own.spot.kept , own.spot.now , own.spot.drive = all_kept , folder , place.Drive
}

func ( own *Repo ) setKept( all []places.Place ) {
	if own.IsAdded() == false { return }
	own.spot.mutex.Lock()
	defer own.spot.mutex.Unlock()
	own.spot.kept = all
}

// quiet waits for the scan and the map that run. None starts until release is called.
func ( own *Repo ) quiet() ( release func() ) {
	own.turn.Lock()
	own.map_turn.Lock()
	release = func() {
		own.map_turn.Unlock()
		own.turn.Unlock()
	}
	return
}

// IsClosing says no backup to it may start now. One that is refused is tried
// again later.
func ( own *Repo ) IsClosing() ( closing bool ) { return own.closing.Load() }

// Adding is held while a linked server adds a file, from before it is asked
// whether the repo is closing: a move waits for it. Call done once, at the end.
func ( own *Repo ) Adding() ( done func() ) {
	own.adding.Add( 1 )
	done = sync.OnceFunc( func() { own.adding.Add( -1 ) } )
	return
}

func ( own *Repo ) isAddedTo() ( is_added_to bool ) { return own.adding.Load() > 0 }

// isWorkedOn says this app adds to it, reads all of it or changes its place now.
func ( own *Repo ) isWorkedOn() ( worked_on bool ) {
	worked_on = own.closing.Load() || own.importing.Load() || own.cloning.Load() || own.moving.Load() || own.isAddedTo()
	return
}

func ( own *Repo ) IsConnected() ( connected bool ) { return own.Folder() != nil }

// Far is the remote it is on, whether or not that answers. Nil for a drive.
func ( own *Repo ) Far() ( far *repo.Far ) {
	if last := own.LastFolder(); last != nil { far = last.Far() }
	return
}

// IsLinked says it is on a linked server.
func ( own *Repo ) IsLinked() ( linked bool ) {
	far := own.Far()
	linked = far != nil && far.IsLinked()
	return
}

// LastFolder is where it is, or was last, as this process sees it.
func ( own *Repo ) LastFolder() ( files *repo.Files ) {
	if own.spot.fixed != nil {
		files = own.spot.fixed
		return
	}
	own.spot.mutex.Lock()
	defer own.spot.mutex.Unlock()
	files = own.spot.now
	return
}

// Drive is the one it is on, or was on last.
func ( own *Repo ) Drive() ( drive places.Drive ) {
	if files := own.Folder(); files != nil {
		if folder , ok := files.Folder(); ok {
			if found , known := places.DriveOf( folder ); known {
				drive = found
				return
			}
		}
	}
	own.spot.mutex.Lock()
	defer own.spot.mutex.Unlock()
	drive = own.spot.drive
	return
}

// IsWritable says its drive is mounted so that this app could write to it.
// Outside the container there is nothing to say: the files are the user's own.
func ( own *Repo ) IsWritable() ( writable bool ) {
	if config.InContainer() == false || own.IsAdded() == false { return }
	files := own.Folder()
	writable = files != nil && files.IsMountedWritable()
	return
}

// IsBehind says it does not have as many snapshots as were read: ready of them.
func ( own *Repo ) IsBehind( ready int ) ( behind bool ) {
	files := own.Folder()
	if files == nil { return }
	there , err := files.List( repostore.Snapshot )
	behind = err == nil && len( there ) != ready
	return
}

// AcceptsBackups says the owner lets linked computers add snapshots to it.
func ( own *Repo ) AcceptsBackups() ( accepts bool ) { return own.accepts_backups.Load() }

// FolderToAddTo is where to add files, while the repo accepts them.
func ( own *Repo ) FolderToAddTo() ( files *repo.Files , err error ) {
	if own.AcceptsBackups() == false {
		err = refusal.Conflict( "%s does not accept backups" , own.Entry.Name )
		return
	}
	files , err = own.FolderForAdditions()
	return
}

// FolderForAdditions is the same for a linked server, whose share says that it
// may add.
func ( own *Repo ) FolderForAdditions() ( files *repo.Files , err error ) {
	if own.moving.Load() {
		err = refusal.Unavailable( "%s is on its way to another drive" , own.Entry.Name )
		return
	}
	found := own.Folder()
	if found == nil {
		err = errNotConnected()
		return
	}
	if err = found.CheckWritable(); err != nil { return }
	files = found
	return
}

func errNotConnected() ( err error ) {
	err = refusal.Unavailable( "the drive with this repo is not connected" )
	return
}

// IsAdded says it was added on the Repos screen, and is not listed in config.yaml.
func ( own *Repo ) IsAdded() ( added bool ) { return own.spot.fixed == nil }

// Fingerprint is what tells it from any other repo. Not ok when that is not
// known now.
func ( own *Repo ) Fingerprint() ( fingerprint string , ok bool ) {
	if own.spot.fixed != nil {
		fingerprint , ok = own.spot.fixed.Fingerprint()
		return
	}
	fingerprint , ok = own.spot.fingerprint , true
	return
}

// isTheRepo says it has this fingerprint.
func ( own *Repo ) isTheRepo( fingerprint string ) ( same bool ) {
	known , ok := own.Fingerprint()
	same = ok && known == fingerprint
	return
}

func ( own *Repo ) Password() ( password repo.Password ) {
	own.mutex.Lock()
	defer own.mutex.Unlock()
	password = own.password
	return
}

func ( own *Repo ) IsScanning() ( scanning bool ) { return own.scanning.Load() }

func ( own *Repo ) IsMapping() ( mapping bool ) { return own.mapping.Load() }

func ( own *Repo ) FoldersRead() ( count uint64 ) { return own.folders_read.Load() }

// Problem is why the last scan did not work, or empty.
func ( own *Repo ) Problem() ( problem string ) {
	own.mutex.Lock()
	defer own.mutex.Unlock()
	problem = own.problem
	return
}

// MapProblem is why the last map was not made, or empty.
func ( own *Repo ) MapProblem() ( problem string ) {
	own.mutex.Lock()
	defer own.mutex.Unlock()
	problem = own.map_problem
	return
}

func ( own *Repo ) setProblem( into *string , err error ) {
	own.mutex.Lock()
	defer own.mutex.Unlock()
	*into = ""
	if err != nil { *into = err.Error() }
}

func ( own *Repo ) here() ( files *repo.Files , err error ) {
	files = own.Folder()
	if files == nil { err = errors.New( "the repo is not there: is the drive connected?" ) }
	return
}

// joined is a path below the slots, of its parts.
func joined( parts []string ) ( text string ) { return path.Join( parts... ) }

// Package restic is the repos of this app and everything it does with them:
// scans, maps, merges, copies, moves, clones and imports.
package restic

import (
	errors "errors"
	fmt "fmt"
	fs "io/fs"
	os "os"
	filepath "path/filepath"
	slices "slices"
	sort "sort"
	strings "strings"
	sync "sync"
	atomic "sync/atomic"
	time "time"
	unicode "unicode"

	config "resticbrowser/server/config"
	db "resticbrowser/server/db"
	disk "resticbrowser/server/disk"
	encryption "resticbrowser/server/encryption"
	index "resticbrowser/server/index"
	linkmsg "resticbrowser/server/linkmsg"
	models "resticbrowser/server/models"
	places "resticbrowser/server/places"
	refusal "resticbrowser/server/refusal"
	remotes "resticbrowser/server/remotes"
	repo "resticbrowser/server/repo"
	reposettings "resticbrowser/server/reposettings"
	slots "resticbrowser/server/slots"
	repository "resticbrowser/third_party/restic/repository"
)

// ReposTopic is told to pages when a repo or a scan changed.
const ReposTopic = "repos"

// NewRepo is what the owner says of a repo to add.
type NewRepo struct {
	Name string
	// Remote is empty for a drive in a slot.
	Remote string
	// Path is below the slots folder, as Library.Drives gave it. On a remote, the
	// repo's folder there.
	Path         string
	Password     string
	View         string
	MissingFiles string
}

// FreshRepo is what the owner says of a repo to make.
type FreshRepo struct {
	Name string
	// Remote is empty for a drive in a slot.
	Remote string
	Slot   uint32
	// Folder is the one on the drive or remote to make the repo's own folder in.
	// Empty for the top of it.
	Folder   string
	Password string
	// AcceptsBackups lets linked computers back up to it at once.
	AcceptsBackups bool
}

// Library is the repos of config.yaml and those added on the Repos screen,
// their indexes and maps, and the scans that keep the indexes current.
type Library struct {
	repos atomic.Pointer[ []*Repo ]
	// changing is held while the list of repos changes.
	changing sync.Mutex
	store    *db.Store
	folder   string
	root     string
	encrypt  bool
	// slots is empty when there are none.
	slots string
	// slots_on_host is the same folder as the host names it.
	slots_on_host string
	// mounts is what was mounted at the last look in the slots.
	mounts_mutex sync.Mutex
	mounts       *string

	Maps       *Maps
	Runner     *Runner
	Merges     Merger
	Moves      Mover
	Rearranges Rearranger
	Imports    Importer
	Clones     Cloner
	Remotes    *remotes.Remotes
	Sizes      Sizes
	Bays       *Bays
	// cleaning is held while a snapshot is taken off a list or put back.
	cleaning sync.Mutex
	stop     atomic.Bool
}

// KeepPacksIn has packs put together in the data folder before they are
// saved: in the container, the system's folder for temporary files is too
// small. Call it once, before anything is written to a repo.
func KeepPacksIn( app_dir string ) ( err error ) {
	folder := filepath.Join( app_dir , "restic" , "packs" )
	if err = os.RemoveAll( folder ); err != nil { return }
	if err = os.MkdirAll( folder , 0o700 ); err != nil { return }
	repository.PackTempDir = folder
	return
}

// OpenLibrary opens it. store is the control database, root the app's key.
func OpenLibrary( cfg *config.Config , app_dir string , root string , store *db.Store ) ( library *Library ) {
	folder := filepath.Join( app_dir , "restic" )
	repo.SweepFar( filepath.Join( folder , "remote" ) )
	binary := cfg.Restic.Binary
	if config.InContainer() { binary = "/usr/local/bin/restic" }
	// Checked when the file was read, like the repos below.
	bays , _ := config.ReadBays( cfg.Restic.Bays )
	library = &Library{
		store:         store,
		folder:        folder,
		root:          root,
		encrypt:       cfg.EncryptAtRest,
		slots_on_host: cfg.Docker.SlotsDir,
		Maps:          NewMaps( filepath.Join( folder , "maps" ) ),
		Runner:        NewRunner( binary , filepath.Join( folder , "cache" ) , cfg.Restic.MaxProcesses ),
		Remotes:       remotes.New( cfg , store , remotes.NewLinks( cfg , app_dir , store ) ),
		Bays:          NewBays( bays , filepath.Join( folder , "bays.json" ) ),
	}
	if slots_root , ok := slots.Root( cfg ); ok { library.slots = slots_root }
	all := []*Repo{}
	entries , _ := reposettings.Read( cfg.Restic.Repos )
	for _ , entry := range entries {
		one := library.open( entry , repo.Password{ File: entry.Password() } )
		one.spot.fixed = repo.InFolder( entry.Folder() )
		all = append( all , one )
	}
	var saved []*models.OpenedRepo
	err := store.Read( func( tx *db.Tx ) ( err error ) {
		saved , err = models.ListResticRepos( tx )
		return
	})
	if err != nil { fmt.Fprintf( os.Stderr , "[restic] the added repos do not read: %v\n" , err ) }
	for _ , one := range saved {
		if isTaken( all , one.Repo.Name ) {
			fmt.Fprintf( os.Stderr , "[restic] config.yaml has a repo named %s too: the added one is left out\n" , one.Repo.Name )
			continue
		}
		all = append( all , library.added( one.Repo , one.Password ) )
	}
	library.repos.Store( &all )
	return
}

// Close ends what runs and closes the indexes. Nothing may use it after.
func ( library *Library ) Close() {
	library.Stop()
	library.changing.Lock()
	defer library.changing.Unlock()
	for _ , own := range library.Repos() {
		release := own.quiet()
		if own.Index != nil { own.Index.Store.Close() }
		release()
	}
	// rclone is a program of its own, and would go on without this one.
	library.Remotes.Stop()
	library.Remotes.Links.Close()
}

func ( library *Library ) indexFile( name string ) ( file string ) {
	file = filepath.Join( library.folder , "index" , name + ".db" )
	return
}

// open makes a repo with its index. Where it is, is for the caller to set.
func ( library *Library ) open( entry reposettings.RepoEntry , password repo.Password ) ( own *Repo ) {
	own = &Repo{ Entry: entry , password: password }
	key := encryption.SubKey( library.root , "restic-index-" + entry.Name )
	opened , err := index.Open( library.indexFile( entry.Name ) , key , library.encrypt )
	if err != nil {
		own.problem = "opening the index: " + err.Error()
		return
	}
	own.Index = opened
	return
}

func ( library *Library ) added( saved *models.SavedRepo , password string ) ( own *Repo ) {
	entry := reposettings.RepoEntry{ Name: saved.Name , Path: saved.Path , View: saved.View , MissingFiles: saved.MissingFiles }
	own = library.open( entry , repo.Password{ Text: password } )
	own.spot.fingerprint = saved.Fingerprint
	own.spot.slots = library.slots
	own.spot.drive = saved.Drive
	own.spot.kept = saved.Kept
	if saved.Remote != "" {
		own.spot.now = repo.OnRemote( library.Far( saved.Remote , saved.Path ) )
	} else if library.slots != "" {
		own.spot.now = repo.InFolder( filepath.Join( library.slots , filepath.FromSlash( saved.Path ) ) )
	}
	own.accepts_backups.Store( saved.AcceptsBackups )
	return
}

// Far is a folder on a remote. What it says of itself is not known yet.
func ( library *Library ) Far( remote string , folder string ) ( far *repo.Far ) {
	far = repo.NewFar( library.Remotes , remote , folder , filepath.Join( library.folder , "remote" ) )
	return
}

// LookAtRemotes asks the remotes whether the repos on them are there. It
// answers what changed, and scans those that are back.
func ( library *Library ) LookAtRemotes( changed func() ) ( done string , err error ) {
	back , notes , is_new := []string{} , []string{} , false
	// Those of other servers last, so a slow one holds up no remote.
	all := slices.Clone( library.Repos() )
	sort.SliceStable( all , func( i int , j int ) bool { return all[ i ].IsLinked() == false && all[ j ].IsLinked() } )
	for _ , own := range all {
		far := own.Far()
		if far == nil { continue }
		was_there , old_problem := own.IsConnected() , far.Problem()
		far.LookIfDue()
		is_there , problem := own.IsConnected() , far.Problem()
		if was_there != is_there || old_problem != problem { is_new = true }
		if was_there == is_there { continue }
		if is_there {
			notes = append( notes , own.Entry.Name + ": connected" )
			back = append( back , own.Entry.Name )
		} else {
			notes = append( notes , own.Entry.Name + ": " + problem )
		}
	}
	if is_new { changed() }
	// Other servers added to these.
	for _ , name := range library.Remotes.Links.TakeTouched() {
		if slices.Contains( back , name ) == false { back = append( back , name ) }
	}
	if len( back ) > 0 {
		if _ , err = library.refreshSome( func( own *Repo ) bool { return slices.Contains( back , own.Entry.Name ) } , changed ); err != nil { return }
	}
	done = strings.Join( notes , "; " )
	return
}

// Repos is all of them. The list is never changed, only replaced.
func ( library *Library ) Repos() ( all []*Repo ) { return *library.repos.Load() }

func ( library *Library ) Get( name string ) ( own *Repo , err error ) {
	for _ , one := range library.Repos() {
		if one.Entry.Name == name {
			own = one
			return
		}
	}
	err = refusal.NotFound( "no such repo" )
	return
}

// Offers is what a linked server is told of the repos that are shared with it.
// One that was replaced by another is left out.
func ( library *Library ) Offers( shares []models.Share ) ( offers []linkmsg.Shared ) {
	offers = []linkmsg.Shared{}
	for _ , share := range shares {
		own , err := library.Get( share.Repo )
		if err != nil { continue }
		if fingerprint , ok := own.Fingerprint(); ok && fingerprint != share.Fingerprint { continue }
		offer := linkmsg.Shared{ Repo: share.Repo }
		if files := own.Folder(); files != nil {
			offer.IsThere = true
			// Its drive can be mounted read-only by now.
			offer.CanAdd = share.CanAdd && files.CheckWritable() == nil
			if folder , ok := files.Folder(); ok {
				if free , total , space_err := disk.Space( folder ); space_err == nil { offer.TotalBytes , offer.FreeBytes = &total , &free }
			} else {
				offer.TotalBytes , offer.FreeBytes = files.Far().Space()
			}
		}
		offers = append( offers , offer )
	}
	return
}

// Share is a share of a repo with a linked server.
func ( library *Library ) Share( name string , can_add bool ) ( share models.Share , err error ) {
	own , err := library.Get( name )
	if err != nil { return }
	if own.IsLinked() {
		err = refusal.Conflict( "%s is on a linked server itself: share it from there" , name )
		return
	}
	if can_add {
		if _ , err = library.getAdded( name ); err != nil { return }
		if err = library.store.Read( func( tx *db.Tx ) error { return models.CheckMergeRepoFree( tx , name ) } ); err != nil { return }
	}
	fingerprint , ok := own.Fingerprint()
	if ok == false {
		err = refusal.Unavailable( "the drive with %s is not connected" , name )
		return
	}
	share = models.Share{ Repo: name , Fingerprint: fingerprint , CanAdd: can_add }
	return
}

func ( library *Library ) getAdded( name string ) ( own *Repo , err error ) {
	own , err = library.Get( name )
	if err != nil { return }
	if own.IsAdded() == false { own , err = nil , refusal.Conflict( "this repo is listed in config.yaml: change it there" ) }
	return
}

// Stop ends the running scans, maps and merge soon. What they wrote stays.
func ( library *Library ) Stop() {
	library.stop.Store( true )
	library.Merges.Stop()
	library.Moves.Stop()
	library.Rearranges.Stop()
	library.Imports.Stop()
	library.Clones.Stop()
	for _ , own := range library.Repos() { own.stop.Store( true ) }
}

// Add adds a repo that is on a drive in a slot or on a remote, once its
// password has opened it.
func ( library *Library ) Add( wanted *NewRepo ) ( own *Repo , err error ) {
	if err = checkName( wanted.Name ); err != nil { return }
	if err = checkPassword( wanted.Password ); err != nil { return }
	library.changing.Lock()
	defer library.changing.Unlock()
	own , err = library.addInTurn( wanted , false )
	return
}

// Create makes a new, empty repo on a drive in a slot or on a remote.
func ( library *Library ) Create( fresh *FreshRepo ) ( own *Repo , err error ) {
	if err = checkName( fresh.Name ); err != nil { return }
	if err = checkPassword( fresh.Password ); err != nil { return }
	below , err := folderBelow( fresh.Folder )
	if err != nil { return }
	library.changing.Lock()
	defer library.changing.Unlock()
	if isTaken( library.Repos() , fresh.Name ) {
		err = errNameTaken()
		return
	}
	var path string
	var files *repo.Files
	if fresh.Remote == "" {
		var folder string
		path , folder , err = library.freePlace( fresh.Slot , below , fresh.Name )
		files = repo.InFolder( folder )
	} else {
		path , files , err = library.freeFarPlace( fresh.Remote , below , fresh.Name )
	}
	if err != nil { return }
	if err = library.Runner.Init( files , fresh.Password ); err != nil { return }
	wanted := &NewRepo{ Name: fresh.Name , Remote: fresh.Remote , Path: path , Password: fresh.Password , View: "merged" , MissingFiles: "grey" }
	own , err = library.addInTurn( wanted , fresh.AcceptsBackups )
	return
}

// SetAcceptsBackups lets linked computers add to a repo, or no longer.
func ( library *Library ) SetAcceptsBackups( name string , accepts bool ) ( err error ) {
	library.changing.Lock()
	defer library.changing.Unlock()
	own , err := library.getAdded( name )
	if err != nil { return }
	if accepts {
		if own.IsLinked() {
			err = refusal.Conflict( "this repo is on a linked server: have the computers back up to that server" )
			return
		}
		if err = library.store.Read( func( tx *db.Tx ) error { return models.CheckMergeRepoFree( tx , name ) } ); err != nil { return }
		files := own.Folder()
		if files == nil {
			err = errNotConnected()
			return
		}
		if err = files.CheckWritable(); err != nil { return }
	}
	if err = library.store.Write( func( tx *db.Tx ) error { return models.SetResticRepoAcceptsBackups( tx , name , accepts ) } ); err != nil { return }
	own.accepts_backups.Store( accepts )
	return
}

func ( library *Library ) addInTurn( wanted *NewRepo , accepts_backups bool ) ( own *Repo , err error ) {
	all := library.Repos()
	if isTaken( all , wanted.Name ) {
		err = errNameTaken()
		return
	}
	var place places.Place
	var fingerprint string
	var files *repo.Files
	if wanted.Remote == "" {
		// Only a path that was found is ever opened.
		drives := library.Drives()
		at := slices.IndexFunc( drives.Repos , func( found slots.OnDrive ) bool { return found.Path == wanted.Path } )
		if at < 0 {
			err = refusal.NotFound( "that repo is not on a drive in a slot now" )
			return
		}
		found := drives.Repos[ at ]
		drive , _ := places.DriveOf( found.Folder )
		place , fingerprint , files = places.Place{ Path: found.Path , Drive: drive } , found.Fingerprint , repo.InFolder( found.Folder )
	} else {
		if strings.HasPrefix( wanted.Remote , linkmsg.Prefix ) == false {
			if _ , err = library.Remotes.Get( wanted.Remote ); err != nil { return }
		}
		var clean string
		if clean , err = remotes.Clean( wanted.Path ); err != nil { return }
		far := library.Far( wanted.Remote , clean )
		if look_err := far.Look(); look_err != nil {
			problem := far.Problem()
			if problem == "" { problem = look_err.Error() }
			err = conflictAt( "path" , "%s: %s" , far.RemoteName() , problem )
			return
		}
		place , files = places.Far( wanted.Remote , far.Folder ) , repo.OnRemote( far )
		fingerprint , _ = far.Fingerprint()
	}
	for _ , one := range all {
		if one.IsAdded() && one.isTheRepo( fingerprint ) {
			err = refusal.Conflict( "this repo is here already, as %s" , one.Entry.Name )
			return
		}
	}
	if err = opens( files , wanted.Password ); err != nil { return }
	now := time.Now().UTC()
	saved := &models.SavedRepo{
		Name:           wanted.Name,
		Remote:         place.Remote,
		Path:           place.Path,
		Fingerprint:    fingerprint,
		View:           wanted.View,
		MissingFiles:   wanted.MissingFiles,
		AcceptsBackups: accepts_backups,
		Drive:          place.Drive,
		CreatedAt:      &now,
	}
	if err = library.store.Write( func( tx *db.Tx ) error { return models.SaveResticRepo( tx , saved , wanted.Password ) } ); err != nil { return }
	own = library.added( saved , wanted.Password )
	if far := own.Far(); far != nil { _ = far.Look() }
	all = append( slices.Clone( all ) , own )
	library.repos.Store( &all )
	return
}

func ( library *Library ) SetPassword( name string , password string ) ( own *Repo , err error ) {
	if err = checkPassword( password ); err != nil { return }
	library.changing.Lock()
	defer library.changing.Unlock()
	one , err := library.getAdded( name )
	if err != nil { return }
	files := one.Folder()
	if files == nil {
		err = errNotConnected()
		return
	}
	if err = opens( files , password ); err != nil { return }
	if err = library.store.Write( func( tx *db.Tx ) error { return models.SetResticRepoPassword( tx , name , password ) } ); err != nil { return }
	one.mutex.Lock()
	one.password = repo.Password{ Text: password }
	one.mutex.Unlock()
	own = one
	return
}

// Remove forgets an added repo: its password and its index. Its maps stay, and
// nothing in the repo is touched.
func ( library *Library ) Remove( name string ) ( err error ) {
	library.changing.Lock()
	defer library.changing.Unlock()
	own , err := library.getAdded( name )
	if err != nil { return }
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		for _ , step := range []func( tx *db.Tx , repo string ) error{
			models.CheckMergeRepoFree , models.CheckRepoMoveFree , models.CheckImportRepoFree,
			models.ForgetCloneRepo , models.ForgetLinkRepo , models.ForgetMergeRepo , models.RemoveResticRepo,
		} {
			if err = step( tx , name ); err != nil { return }
		}
		return
	})
	if err != nil { return }
	rest := slices.DeleteFunc( slices.Clone( library.Repos() ) , func( one *Repo ) bool { return one == own } )
	library.repos.Store( &rest )
	own.stop.Store( true )
	release := own.quiet()
	defer release()
	// Who still has the repo reads nothing more of it: another can get its name.
	if own.Index != nil { own.Index.Store.Close() }
	if err = os.Remove( library.indexFile( name ) ); errors.Is( err , fs.ErrNotExist ) { err = nil }
	return
}

// isTaken tells no case apart: a name is a file on disk, and some disks do not either.
func isTaken( all []*Repo , name string ) ( taken bool ) {
	taken = slices.ContainsFunc( all , func( own *Repo ) bool { return strings.EqualFold( own.Entry.Name , name ) } )
	return
}

// conflictAt is a conflict about one request field.
func conflictAt( field string , format string , values ...any ) ( err error ) {
	err = refusal.Conflict( format , values... )
	err.( *refusal.Refusal ).Field = field
	return
}

func errNameTaken() ( err error ) {
	err = conflictAt( "name" , "there is a repo with this name already" )
	return
}

func checkName( name string ) ( err error ) {
	if reposettings.ValidName( name ) == false {
		err = refusal.InvalidField( "name" , "name must be 1 to 40 letters, digits, - or _, starting with a letter or digit" )
	}
	return
}

// wholeFolder is a repo's own folder, given as backups/photos: those above it,
// and its name.
func wholeFolder( text string ) ( above []string , name string , err error ) {
	text = strings.TrimRight( text , "/" )
	before , last := "" , text
	if at := strings.LastIndexByte( text , '/' ); at >= 0 { before , last = text[ :at ] , text[ at + 1: ] }
	own , err := folderBelow( last )
	if err != nil { return }
	if len( own ) != 1 {
		err = refusal.InvalidField( "folder" , "say which folder the repo is to be in" )
		return
	}
	above , err = folderBelow( before )
	name = own[ 0 ]
	return
}

// folderBelow is the parts of a folder on a drive. Only as deep as a repo is
// looked for.
func folderBelow( text string ) ( parts []string , err error ) {
	parts = []string{}
	is_sound := true
	for _ , part := range strings.Split( text , "/" ) {
		part = strings.TrimSpace( part )
		if part == "" { continue }
		if len( part ) > 100 || part[ 0 ] == '.' || part[ 0 ] == '$' || strings.ContainsAny( part , "\\:*?\"<>|" ) || strings.ContainsFunc( part , unicode.IsControl ) { is_sound = false }
		parts = append( parts , part )
	}
	if len( parts ) >= slots.Depth || is_sound == false {
		parts , err = nil , refusal.InvalidField( "folder" , "folder has to be a plain folder at most 3 deep" )
	}
	return
}

// checkPassword refuses what could not work: restic reads one line.
func checkPassword( password string ) ( err error ) {
	if password == "" || strings.ContainsAny( password , "\n\r\x00" ) { err = refusal.InvalidField( "password" , "password must be one line and not empty" ) }
	return
}

func opens( files *repo.Files , password string ) ( err error ) {
	opened , err := repo.Open( files , repo.Password{ Text: password } )
	if errors.Is( err , repo.ErrWrongPassword ) { err = refusal.InvalidField( "password" , "the password does not open this repo" ) }
	if err == nil { opened.Close() }
	return
}

package restic

// Imports the files of a remote or a drive into a repo. Each file goes from
// there into the repo as it is read; no copy of it is made on the way.
//
// Like a merge it goes in steps, whose snapshots are not put in the repo, so
// one that was cut off goes on. The last snapshot is what a new run compares
// with: a file of the same size and date is not read again.

import (
	context "context"
	errors "errors"
	fmt "fmt"
	fs "io/fs"
	os "os"
	filepath "path/filepath"
	strconv "strconv"
	strings "strings"
	time "time"
	unicode "unicode"

	archive "resticbrowser/server/archive"
	db "resticbrowser/server/db"
	models "resticbrowser/server/models"
	places "resticbrowser/server/places"
	refusal "resticbrowser/server/refusal"
	remote "resticbrowser/server/remote"
	remotes "resticbrowser/server/remotes"
	repo "resticbrowser/server/repo"
	names "resticbrowser/server/names"
	restic "resticbrowser/third_party/restic/restic"
)

const (
	// importStepBytes is about how many bytes one step reads. A connection is
	// slower than a drive, so it is less than in a merge.
	importStepBytes uint64 = 5_000_000_000
	// importRetryMinutes: a remote that does not answer is not asked again
	// before. Some lock an account after a few wrong passwords.
	importRetryMinutes = 10
)

// importAway says something the import needs is not there now. soon is for
// what this app notices by itself, such as a drive.
type importAway struct {
	problem string
	soon    bool
}

func ( away *importAway ) Error() ( text string ) {
	text = away.problem
	return
}

// WantedImport is what the owner says of a new import.
type WantedImport struct {
	Name string
	// Remote is empty for a drive.
	Remote string
	// Folder on a drive begins with the slot: 1/Photos.
	Folder string
	Repo   string
	Put    string
	Excludes []string
	// Skip is groups of junk.
	Skip []string
	// Rename says files that share their name get new ones.
	Rename bool
	At     *string
	Zone   string
}

// importPutAt is the folder in the repo, written the one way restic has.
func importPutAt( text string ) ( put string , err error ) {
	parts := []string{}
	for _ , part := range strings.Split( text , "/" ) {
		if part != "" { parts = append( parts , part ) }
	}
	is_bad := false
	for _ , part := range parts {
		if part == "." || part == ".." || strings.ContainsFunc( part , unicode.IsControl ) { is_bad = true }
	}
	if len( text ) > 1000 || is_bad {
		err = refusal.InvalidField( "put" , "that is no folder" )
		return
	}
	put = "/" + strings.Join( parts , "/" )
	return
}

// importCanonical is the real path of something that is there.
func importCanonical( path string ) ( real string , err error ) {
	whole , err := filepath.Abs( path )
	if err != nil { return }
	real , err = filepath.EvalSymlinks( whole )
	return
}

// importStartsWith says the path is the prefix or is below it.
func importStartsWith( path string , prefix string ) ( starts bool ) {
	if path == prefix {
		starts = true
		return
	}
	starts = strings.HasPrefix( path , strings.TrimRight( prefix , string( filepath.Separator ) ) + string( filepath.Separator ) )
	return
}

// DriveFolder is the folder on a drive that an owner named: 1/Photos.
func ( library *Library ) DriveFolder( path string ) ( folder string , err error ) {
	root , ok := library.Slots()
	if ok == false {
		err = refusal.Conflict( "docker.slots_dir is not set" )
		return
	}
	wrong := func() error { return refusal.InvalidField( "folder" , "that folder is not on a drive in a slot" ) }
	parts := []string{}
	for _ , part := range strings.Split( path , "/" ) {
		if part != "" { parts = append( parts , part ) }
	}
	if len( parts ) == 0 {
		err = wrong()
		return
	}
	for _ , part := range parts {
		if part == "." || part == ".." || strings.Contains( part , "\x00" ) {
			err = wrong()
			return
		}
	}
	folder = filepath.Join( root , names.ToOS( strings.Join( parts , "/" ) ) )
	// A link could lead anywhere on this computer.
	real , canonical_err := importCanonical( folder )
	if canonical_err != nil {
		folder , err = "" , refusal.InvalidField( "folder" , "that folder is not there" )
		return
	}
	slot , err := importCanonical( filepath.Join( root , parts[ 0 ] ) )
	if err != nil {
		folder = ""
		return
	}
	facts , stat_err := os.Stat( real )
	is_dir := stat_err == nil && facts.IsDir()
	is_slot := false
	for _ , one := range library.Drives().Slots {
		if strconv.FormatUint( uint64( one.Number ) , 10 ) == parts[ 0 ] { is_slot = true }
	}
	if importStartsWith( real , slot ) == false || is_dir == false || is_slot == false {
		folder , err = "" , wrong()
	}
	return
}

// AddImport adds an import to the list, once its folder, its repo and its
// patterns were looked at.
func ( library *Library ) AddImport( wanted *WantedImport ) ( added *models.Import , err error ) {
	own , err := library.getAdded( wanted.Repo )
	if err != nil { return }
	target := own.Folder()
	if target == nil {
		err = refusal.Unavailable( "the drive with this repo is not connected" )
		return
	}
	if err = target.CheckWritable(); err != nil { return }
	if _ , err = Patterns( wanted.Excludes ); err != nil { return }
	if err = Check( wanted.Skip ); err != nil { return }
	put , err := importPutAt( wanted.Put )
	if err != nil { return }
	one := &models.Import{
		Name:     wanted.Name,
		Remote:   wanted.Remote,
		Repo:     own.Entry.Name,
		Put:      put,
		Excludes: wanted.Excludes,
		Skip:     wanted.Skip,
		Rename:   wanted.Rename,
		At:       wanted.At,
		Zone:     wanted.Zone,
	}
	if wanted.Remote == "" {
		var folder , real string
		if folder , err = library.DriveFolder( wanted.Folder ); err != nil { return }
		if real , err = importCanonical( folder ); err != nil { return }
		if target_folder , is_folder := target.Folder(); is_folder {
			var inside string
			if inside , err = importCanonical( target_folder ); err != nil { return }
			if importStartsWith( inside , real ) || importStartsWith( real , inside ) {
				err = refusal.InvalidField( "folder" , "the repo itself is in that folder" )
				return
			}
		}
		root , ok := library.Slots()
		if ok == false {
			err = errors.New( "there are no slots" )
			return
		}
		one.Place = places.At( root , strings.Trim( wanted.Folder , "/" ) )
	} else {
		if one.Folder , err = remotes.Clean( wanted.Folder ); err != nil { return }
		if _ , list_err := library.Remotes.List( wanted.Remote , one.Folder ); list_err != nil {
			if failed := remote.AsFailed( list_err ); failed != nil {
				err = conflictAt( "folder" , "%s does not open: %s" , wanted.Remote , failed.Message )
			} else {
				err = list_err
			}
			return
		}
	}
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		if err = models.CheckMergeRepoFree( tx , one.Repo ); err != nil { return }
		added , err = models.AddImport( tx , one )
		return
	})
	return
}

func ( library *Library ) importFolder( id string ) ( folder string ) {
	folder = filepath.Join( library.folder , "import" , id )
	return
}

// RemoveImport removes an import from the list. Its snapshots stay in the repo.
func ( library *Library ) RemoveImport( id string ) ( err error ) {
	if err = library.store.Write( func( tx *db.Tx ) error { return models.RemoveImport( tx , id ) } ); err != nil { return }
	_ = os.RemoveAll( library.importFolder( id ) )
	return
}

// SourceAt is a folder an owner looks into, before it is imported. It is nil
// for the list of slots.
func ( library *Library ) SourceAt( name string , path string ) ( from *ImportFrom , err error ) {
	if name != "" {
		if _ , err = library.Remotes.Get( name ); err != nil { return }
		folder , clean_err := remotes.Clean( path )
		if clean_err != nil {
			err = clean_err
			return
		}
		from = newImportRemote( library.Remotes , name , folder , "" )
		return
	}
	if strings.Trim( path , "/" ) == "" { return }
	folder , err := library.DriveFolder( path )
	if err != nil { return }
	from = &ImportFrom{ is_local: true , local: folder }
	return
}

// StartImport has an import run now. A stopped or failed one goes on.
func ( library *Library ) StartImport( id string ) ( started *models.Import , err error ) {
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		started , err = models.ChangeImport( tx , id , func( one *models.Import ) error {
			switch {
			case one.State == models.StateRunning:
				return refusal.Conflict( "the import runs already" )
			case one.State == models.StateWaiting:
			case ( one.State == models.StateStopped || one.State == models.StateFailed ) && one.Held != "":
				one.Problem , one.EndedAt = "" , nil
			default:
				one.Begin()
			}
			one.State , one.RetryAt = models.StateRunning , nil
			return nil
		})
		return
	})
	return
}

// StopImport has an import stop: at once when it only waits, or soon when it
// runs.
func ( library *Library ) StopImport( id string ) ( err error ) {
	library.Imports.mutex.Lock()
	defer library.Imports.mutex.Unlock()
	if live := library.Imports.now; live != nil && live.ID == id {
		live.halt( true )
		return
	}
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		_ , err = models.ChangeImport( tx , id , func( one *models.Import ) error {
			if one.State.IsActive() == false { return refusal.Conflict( "the import is not running" ) }
			one.State , one.Problem , one.EndedAt = models.StateStopped , "" , importNow()
			return nil
		})
		return
	})
	return
}

func importNow() ( now *time.Time ) {
	at := time.Now().UTC()
	now = &at
	return
}

// RunImports does every import that is due, one after the other. It answers at
// once when they run already.
func ( library *Library ) RunImports( changed func() ) ( done string , err error ) {
	done , err = library.runImportsBy( importStepBytes , changed )
	return
}

// nextImport makes the next import that is due the one that runs, or answers
// nil. The holder's lock is held over the read of the list.
func ( library *Library ) nextImport( seen []string , changed func() ) ( one *models.Import , live *ImportLive , err error ) {
	library.Imports.mutex.Lock()
	defer library.Imports.mutex.Unlock()
	if library.Imports.now != nil || library.stop.Load() { return }
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		all , err := models.ListImports( tx )
		if err != nil { return }
		var next *models.Import
		for _ , each := range all {
			if each.IsDue() && isNotSeen( seen , each.ID ) {
				next = each
				break
			}
		}
		if next == nil { return }
		one , err = models.ChangeImport( tx , next.ID , func( one *models.Import ) error {
			if one.State.IsActive() { one.State = models.StateRunning } else { one.Begin() }
			return nil
		})
		return
	})
	if err != nil || one == nil { return }
	live = &ImportLive{}
	live.begin( one.ID , changed )
	library.Imports.now = live
	return
}

func isNotSeen( seen []string , id string ) ( not_seen bool ) {
	not_seen = true
	for _ , each := range seen {
		if each == id { not_seen = false }
	}
	return
}

func ( library *Library ) runImportsBy( step uint64 , changed func() ) ( done string , err error ) {
	seen , notes , problems := []string{} , []string{} , []string{}
	for {
		one , live , next_err := library.nextImport( seen , changed )
		if next_err != nil {
			err = next_err
			return
		}
		if one == nil { break }
		changed()
		seen = append( seen , one.ID )
		note , run_err := library.runOneImport( one , live , step )
		library.Imports.end( live )
		changed()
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
	done = "nothing to import"
	if len( notes ) > 0 { done = strings.Join( notes , "; " ) }
	return
}

// workOnImport runs the work of an import. A panic is an error.
func ( library *Library ) workOnImport( one *models.Import , live *ImportLive , step uint64 ) ( err error ) {
	defer func() {
		if reason := recover(); reason != nil {
			fmt.Fprintf( os.Stderr , "[restic] the import ended in a panic: %v\n" , reason )
			err = errors.New( "the import ended in a panic" )
		}
	}()
	work := &importWork{ library: library , live: live , one: one }
	err = work.run( step )
	return
}

func ( library *Library ) runOneImport( one *models.Import , live *ImportLive , step uint64 ) ( note string , err error ) {
	result := library.workOnImport( one , live , step )
	switch {
	case result == nil:
		one.State , one.EndedAt , one.LastSuccess = models.StateDone , importNow() , importNow()
		_ = os.RemoveAll( library.importFolder( one.ID ) )
	// At the end of this program it stays as it is, to go on at the next start.
	case live.IsStopping():
		if live.by_owner.Load() { one.State , one.EndedAt = models.StateStopped , importNow() }
	default:
		var away *importAway
		if errors.As( result , &away ) {
			one.State , one.Problem , one.RetryAt = models.StateWaiting , away.problem , nil
			if away.soon == false {
				at := time.Now().UTC().Add( importRetryMinutes * time.Minute )
				one.RetryAt = &at
			}
		} else {
			one.State , one.Problem , one.EndedAt = models.StateFailed , result.Error() , importNow()
		}
	}
	if err = library.saveImport( one , live ); err != nil { return }
	if one.State == models.StateFailed {
		err = fmt.Errorf( "importing %s: %s" , one.Name , one.Problem )
		return
	}
	note = fmt.Sprintf( "%s: %s" , one.Name , one.State.Name() )
	return
}

// saveImport writes down what a run changes, and leaves what the owner may
// have changed meanwhile.
func ( library *Library ) saveImport( one *models.Import , live *ImportLive ) ( err error ) {
	one.Files += live.Files.Swap( 0 )
	one.Bytes += live.Bytes.Swap( 0 )
	one.Written += live.Written.Swap( 0 )
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		_ , err = models.ChangeImport( tx , one.ID , func( saved *models.Import ) error {
			owned := *saved
			next := *one
			next.Name , next.At , next.Zone , next.Paused = owned.Name , owned.At , owned.Zone , owned.Paused
			next.Excludes , next.Skip , next.Rename = owned.Excludes , owned.Skip , owned.Rename
			*saved = next
			return nil
		})
		return
	})
	return
}

// importWork is one run of an import.
type importWork struct {
	library *Library
	live    *ImportLive
	one     *models.Import
}

func ( work *importWork ) goOn() ( err error ) {
	if work.live.IsStopping() { err = errImportStopped }
	return
}

func ( work *importWork ) repo() ( own *Repo , folder *repo.Files , err error ) {
	own , err = work.library.getAdded( work.one.Repo )
	if err != nil { return }
	folder = own.Folder()
	if folder == nil {
		own , err = nil , &importAway{ problem: "the drive with " + work.one.Repo + " is not connected" , soon: true }
	}
	return
}

// from is where the files are.
func ( work *importWork ) from() ( from *ImportFrom , err error ) {
	if work.one.Remote != "" {
		aside := filepath.Join( work.library.importFolder( work.one.ID ) , "copies" )
		from = newImportRemote( work.library.Remotes , work.one.Remote , work.one.Folder , aside )
		return
	}
	var folder string
	ok := false
	if files := work.library.folderOf( &work.one.Place ); files != nil { folder , ok = files.Folder() }
	if ok == false {
		err = &importAway{ problem: "the drive to import from is not connected" , soon: true }
		return
	}
	from = &ImportFrom{ is_local: true , local: folder }
	return
}

// look says the place to import from answers, or why not.
func ( work *importWork ) look( from *ImportFrom ) ( err error ) {
	list_err := importListError( from )
	if list_err == nil { return }
	// The folder of a drive went with its drive.
	if _ , err = work.from(); err != nil { return }
	if remote.IsMissing( list_err ) || errors.Is( list_err , fs.ErrNotExist ) {
		err = errors.New( "the folder to import is not there any more" )
		return
	}
	named := "the drive"
	if work.one.Remote != "" { named = work.one.Remote }
	err = &importAway{ problem: named + " does not open: " + list_err.Error() , soon: false }
	return
}

func importListError( from *ImportFrom ) ( err error ) {
	_ , err = from.List( "" )
	return
}

func ( work *importWork ) run( limit uint64 ) ( err error ) {
	one , live := work.one , work.live
	one.Problem , one.RetryAt = "" , nil
	own , folder , err := work.repo()
	if err != nil { return }
	if err = folder.CheckWritable(); err != nil { return }
	check_err := work.library.store.Read( func( tx *db.Tx ) error { return models.CheckMergeRepoFree( tx , one.Repo ) } )
	if check_err != nil {
		err = &importAway{ problem: check_err.Error() , soon: true }
		return
	}
	// In this order, as a move looks at the two in the other.
	own.importing.Store( true )
	defer own.importing.Store( false )
	if own.IsClosing() {
		err = &importAway{ problem: one.Repo + " is being moved, or a folder in it" , soon: true }
		return
	}

	inside := work.library.importFolder( one.ID )
	aside , cache := filepath.Join( inside , "steps" ) , filepath.Join( inside , "cache" )
	if err = os.MkdirAll( inside , 0o777 ); err != nil { return }
	// Of a run that was cut off.
	_ = os.RemoveAll( filepath.Join( inside , "copies" ) )
	if one.Held != "" {
		if facts , stat_err := os.Stat( filepath.Join( aside , one.Held ) ); stat_err != nil || facts.Mode().IsRegular() == false { one.Held = "" }
	}
	from , err := work.from()
	if err != nil { return }
	if err = work.look( from ); err != nil { return }
	top := one.Folder
	if one.Remote == "" { top = one.Place.Path }
	excludes , err := Patterns( one.Excludes )
	if err != nil { return }
	junk , err := Patterns( Of( one.Skip ) )
	if err != nil { return }
	leave := &Leave{ Excludes: excludes , Junk: junk , Top: strings.Trim( top , "/" ) }
	var sizes models.ImportSizes
	err = work.library.store.Read( func( tx *db.Tx ) ( err error ) {
		sizes , err = models.GetImportSizes( tx , one.ID )
		return
	})
	if err != nil { return }
	step := newImportStep( from , live , leave , one.Rename , limit , sizes )
	go step.count()
	defer step.has_ended.Store( true )
	ctx := context.Background()
	for {
		if err = work.goOn(); err != nil { return }
		step.restart()
		// The owner may have removed the last one from the repo since.
		last := ""
		if one.Snapshot != "" && folder.Has( "snapshots" , one.Snapshot ) { last = one.Snapshot }
		parents := []string{}
		for _ , id := range []string{ one.Held , last } {
			if id != "" { parents = append( parents , id ) }
		}
		source := newImportSource( step , one.Put )
		be := newTarget( folder , aside , func( bytes uint64 ) { live.Written.Add( bytes ) } )
		opened , open_err := unlockTarget( be , own.Password() , cache )
		if open_err != nil {
			err = open_err
			return
		}
		if err = opened.LoadIndex( ctx , nil ); err != nil {
			opened.Close()
			return
		}
		made , make_err := archive.Make( ctx , opened , source , work.fresh() , archive.Options{ Parents: parents , Paths: []string{ one.Put } } )
		opened.Close()
		if make_err != nil {
			if _ , _ , err = work.repo(); err != nil { return }
			if problem := be.problem(); problem != nil {
				err = problem
				return
			}
			err = make_err
			return
		}
		before := one.Held
		one.Held = be.lastSnapshot()
		if before != "" && before != one.Held { _ = os.Remove( filepath.Join( aside , before ) ) }
		if err = work.library.saveImport( one , live ); err != nil { return }
		step.sizes_mutex.Lock()
		kept := make( models.ImportSizes , len( step.sizes ) )
		for path , size := range step.sizes { kept[ path ] = size }
		step.sizes_mutex.Unlock()
		if len( kept ) > 0 {
			err = work.library.store.Write( func( tx *db.Tx ) error { return models.SaveImportSizes( tx , one.ID , kept ) } )
			if err != nil { return }
		}
		if err = work.goOn(); err != nil { return }
		if step.skipped_count.Load() > 0 {
			if err = work.look( step.from ); err != nil { return }
		}
		if step.isBroken() {
			step.skipped_mutex.Lock()
			first := ""
			if len( step.skipped ) > 0 { first = step.skipped[ len( step.skipped ) - 1 ].Problem }
			step.skipped_mutex.Unlock()
			err = &importAway{ problem: "too many files in a row did not read: " + first , soon: false }
			return
		}
		if step.is_whole.Load() == false { continue }

		one.Skipped , one.SkippedCount = step.leftOut()
		one.Renamed = step.renamedCount()
		var known *restic.ID
		if last != "" {
			again , unlock_err := unlockTarget( be , own.Password() , cache )
			if unlock_err != nil {
				err = unlock_err
				return
			}
			id , parse_err := restic.ParseID( last )
			if parse_err != nil {
				again.Close()
				err = parse_err
				return
			}
			snapshot , load_err := archive.Load( ctx , again , id )
			again.Close()
			if load_err != nil {
				err = load_err
				return
			}
			known = &snapshot.Tree
		}
		one.Unchanged = known != nil && *known == made.Snapshot.Tree
		if one.Unchanged == false {
			made.Snapshot.Parent , made.Snapshot.Parents = nil , nil
			if id , parse_err := restic.ParseID( last ); last != "" && parse_err == nil {
				made.Snapshot.Parent , made.Snapshot.Parents = &id , []restic.ID{ id }
			}
			be.makeFinal()
			saving , unlock_err := unlockTarget( be , own.Password() , cache )
			if unlock_err != nil {
				err = unlock_err
				return
			}
			err = made.Snapshot.Save( ctx , saving )
			saving.Close()
			if err != nil { return }
			one.Snapshot = be.lastSnapshot()
		}
		one.Held = ""
		if err = work.library.saveImport( one , live ); err != nil { return }
		_ , _ = work.library.Refresh( own , live.changed )
		return
	}
}

// fresh is what a snapshot of this import says of itself.
func ( work *importWork ) fresh() ( like archive.Snapshot ) {
	one := work.one
	var host , place string
	if one.Remote == "" {
		host = one.Place.Drive.Label
		first , _ , _ := strings.Cut( one.Place.Path , "/" )
		if host == "" { host = "slot-" + first }
		place = one.Place.Path
	} else {
		host , place = one.Remote , one.Remote + ":" + one.Folder
	}
	description := "Imported from " + place
	like = archive.Snapshot{
		Time:           time.Now().UTC(),
		ProgramVersion: archive.Program,
		Hostname:       host,
		Tags:           []string{ "import" },
		Description:    &description,
	}
	return
}

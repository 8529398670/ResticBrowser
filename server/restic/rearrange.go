package restic

import (
	context "context"
	bytes "bytes"
	errors "errors"
	fmt "fmt"
	path "path/filepath"
	slices "slices"
	sort "sort"
	strings "strings"
	time "time"

	archive "resticbrowser/server/archive"
	db "resticbrowser/server/db"
	index "resticbrowser/server/index"
	models "resticbrowser/server/models"
	refusal "resticbrowser/server/refusal"
	repo "resticbrowser/server/repo"
	restic "resticbrowser/third_party/restic/restic"
)

// Moves a folder to another place inside its repo, in every snapshot that has
// it. A snapshot cannot be changed, so each gets one that takes its place: with
// the same date, computer and tags, and new listings of the folders on the way.
// Those point at the files that are there, so no contents are read or written.
//
// All new snapshots are made and checked before an old one goes, and cleanup
// keeps the old ones to be put back.

// folderKept is how many listings are kept in memory, as every snapshot has
// mostly the same.
const folderKept = 4000

// folderMoveAway says something it needs is not there now, or is used. It is
// tried again soon.
type folderMoveAway struct {
	text string
}

func ( away *folderMoveAway ) Error() ( text string ) {
	text = away.text
	return
}

func newAway( format string , values ...any ) ( away *folderMoveAway ) {
	away = &folderMoveAway{ text: fmt.Sprintf( format , values... ) }
	return
}

// folderClash says two different files would have the same path.
type folderClash struct {
	paths []string
}

func ( clash *folderClash ) Error() ( text string ) {
	text = "two different files would have the same path"
	return
}

// ComesBack is what brings the old folder back when it runs next, as it saves
// to its own path.
type ComesBack struct {
	// Kind is backup, import or copy.
	Kind string
	Name string
}

// FolderMovePreview is what a move would do.
type FolderMovePreview struct {
	// Snapshots is how many have the folder.
	Snapshots int
	// Joined is how many of those have something at the new place already.
	Joined int
	// Files and Bytes are what the newest state of the folder holds.
	Files     uint64
	Bytes     uint64
	Clashes   []string
	ComesBack []ComesBack
	// Follows are the imports that go to the new place from then on.
	Follows []string
	Clones  int
}

// folderCleaned is a folder of the repo as one path, beginning with /.
func folderCleaned( field string , text string ) ( clean string , err error ) {
	parts := []string{}
	for _ , part := range strings.Split( text , "/" ) {
		if part != "" { parts = append( parts , part ) }
	}
	bad := len( parts ) == 0 || len( text ) > 4000
	for _ , part := range parts {
		if part == "." || part == ".." || strings.Contains( part , "\x00" ) { bad = true }
	}
	if bad {
		err = refusal.InvalidField( field , "that is no folder in the repo" )
		return
	}
	clean = "/" + strings.Join( parts , "/" )
	return
}

// folderPlaces is the two paths of a move, once they make sense.
func folderPlaces( from string , to string ) ( clean_from string , clean_to string , err error ) {
	clean_from , err = folderCleaned( "from" , from )
	if err != nil { return }
	clean_to , err = folderCleaned( "to" , to )
	if err != nil { return }
	if clean_from == clean_to {
		err = refusal.InvalidField( "to" , "the folder is there already" )
		return
	}
	if folderIsInside( clean_to , clean_from ) {
		err = refusal.InvalidField( "to" , "a folder cannot go into itself" )
	}
	return
}

// folderInTree is a backed-up folder as the tree has it.
func folderInTree( backed_up string ) ( in_tree string ) {
	text := repo.FromWindows( backed_up )
	for strings.HasPrefix( text , "./" ) { text = text[ 2: ] }
	in_tree = "/" + strings.Trim( text , "/" )
	return
}

// folderSet is a sorted list without doubles, as restic keeps paths and tags.
func folderSet( values []string ) ( set []string ) {
	set = slices.Clone( values )
	slices.Sort( set )
	set = slices.Compact( set )
	if set == nil { set = []string{} }
	return
}

// folderShort is the beginning of an id, to show.
func folderShort( id string ) ( short string ) {
	short = id
	if len( short ) > 8 { short = short[ :8 ] }
	return
}

// folderSuccessor is the snapshot that takes the place of another.
func folderSuccessor( old *archive.Snapshot , tree restic.ID , from string , to string ) ( successor *archive.Snapshot ) {
	made := *old
	made.Tree = tree
	original := old.First()
	made.Original = &original
	made.Parent , made.Parents = nil , nil
	made.ID = restic.ID{}
	shown := folderSet( old.Paths )
	own := make( []string , len( shown ) )
	for at , text := range shown { own[ at ] = folderInTree( text ) }
	moves := func( text string ) ( moved bool ) {
		moved = folderIsInside( text , from )
		return
	}
	paths := make( []string , len( shown ) )
	is_moved , is_outside := false , false
	for at := range shown {
		if moves( own[ at ] ) {
			is_moved = true
			paths[ at ] = folderNowAt( own[ at ] , from , to )
		} else {
			paths[ at ] = shown[ at ]
			if folderIsInside( from , own[ at ] ) { is_outside = true }
		}
	}
	// It went out of a folder that was backed up whole, so that one no longer says
	// that it is there.
	has_all := is_moved && is_outside == false
	is_covered := has_all
	for _ , text := range paths {
		if folderIsInside( to , folderInTree( text ) ) { is_covered = true }
	}
	if is_covered == false { paths = append( paths , to ) }
	made.Paths = folderSet( paths )
	made.Tags = folderSet( old.Tags )
	if len( made.Tags ) == 0 { made.Tags = nil }
	successor = &made
	return
}

// folderIsSame says it was made by an earlier run that was cut off.
func folderIsSame( a *archive.Snapshot , b *archive.Snapshot ) ( same bool ) {
	same_original := a.Original == b.Original || ( a.Original != nil && b.Original != nil && *a.Original == *b.Original )
	same = a.Tree == b.Tree && a.Time.Equal( b.Time ) && same_original && a.Hostname == b.Hostname && a.Username == b.Username &&
		slices.Equal( folderSet( a.Paths ) , folderSet( b.Paths ) ) && slices.Equal( folderSet( a.Tags ) , folderSet( b.Tags ) )
	return
}

// folderReader reads listings, and keeps some.
type folderReader struct {
	from treeReader
	kept map[ restic.ID ][]*restic.Node
}

func newFolderReader( from treeReader ) ( reader *folderReader ) {
	reader = &folderReader{ from: from , kept: map[ restic.ID ][]*restic.Node{} }
	return
}

func ( reader *folderReader ) read( id restic.ID ) ( nodes []*restic.Node , err error ) {
	if kept , has := reader.kept[ id ]; has {
		nodes = kept
		return
	}
	nodes , err = reader.from( id )
	if err != nil { return }
	if len( reader.kept ) >= folderKept { reader.kept = map[ restic.ID ][]*restic.Node{} }
	reader.kept[ id ] = nodes
	return
}

// folderListings reads listings of an opened repo, for reading only.
func folderListings( listings *repo.Listings ) ( read treeReader ) {
	read = func( id restic.ID ) ( nodes []*restic.Node , err error ) {
		listed , err := listings.Read( id )
		if err != nil { return }
		nodes = make( []*restic.Node , 0 , len( listed ) )
		for _ , entry := range listed { nodes = append( nodes , entry.Node ) }
		return
	}
	return
}

// withFolderStack runs something that can go as deep as the folders do. A panic
// ends it as an error. Go stacks grow as far as they need.
func withFolderStack( work func() error ) ( err error ) {
	defer func() {
		if recovered := recover(); recovered != nil { err = errors.New( "the move ended in a panic" ) }
	}()
	err = work()
	return
}

// toRearrange is the repo, if a folder in it can be moved at all.
func ( library *Library ) toRearrange( name string ) ( own *Repo , err error ) {
	found , err := library.getAdded( name )
	if err != nil { return }
	switch CleanupProblem( found ) {
	// These pass by themselves.
	case "" , "in_use":
		own = found
	case "remote":
		err = refusal.Conflict( "this works only for repos on a drive in a slot" )
	case "not_connected":
		err = refusal.Unavailable( "the drive with this repo is not connected" )
	default:
		err = refusal.Conflict( "this drive is mounted read-only: docker/slots.sh mounts it with --writable" )
	}
	return
}

// PreviewFolderMove is what a move of a folder would do. Nothing is changed.
func ( library *Library ) PreviewFolderMove( name string , from string , to string ) ( preview *FolderMovePreview , err error ) {
	from , to , err = folderPlaces( from , to )
	if err != nil { return }
	own , err := library.toRearrange( name )
	if err != nil { return }
	name = own.Entry.Name
	files := own.Folder()
	if files == nil {
		err = refusal.Unavailable( "the drive with this repo is not connected" )
		return
	}
	snapshots , joined := 0 , 0
	clashes := []string{}
	err = withFolderStack( func() ( err error ) {
		opened , err := repo.Open( files , own.Password() )
		if err != nil { return }
		defer opened.Close()
		all , err := opened.Snapshots()
		if err != nil { return }
		listings , err := opened.Listings( false )
		if err != nil { return }
		reader := newFolderReader( folderListings( listings ) )
		trees := newFolderTrees( reader.read , from , to )
		for _ , one := range all {
			top , rearranged_err := trees.rearranged( one.Tree )
			if rearranged_err != nil {
				err = rearranged_err
				return
			}
			if top == nil { continue }
			snapshots++
			there , at_err := trees.at( one.Tree , to )
			if at_err != nil {
				err = at_err
				return
			}
			if there != nil { joined++ }
		}
		clashes = append( clashes , trees.clashes... )
		return
	})
	if err != nil { return }
	if snapshots == 0 {
		err = refusal.NotFound( "no snapshot of this repo has that folder" )
		return
	}
	made := &FolderMovePreview{ Snapshots: snapshots , Joined: joined , Clashes: clashes , ComesBack: []ComesBack{} , Follows: []string{} }
	if own.Index != nil {
		var found []index.Child
		err = own.Index.Store.Read( func( tx *db.Tx ) ( err error ) {
			found , err = own.Index.At( tx , from )
			return
		})
		if err != nil { return }
		// The last of equals is the newest, as max_by_key has it. A version with no
		// snapshot is smaller than any.
		var newest *index.Version
		newest_key , has_newest := uint32( 0 ) , false
		for child := range found {
			for at := range found[ child ].Versions {
				version := &found[ child ].Versions[ at ]
				key , has_key := uint32( 0 ) , false
				for number := range version.Runs.All() {
					if has_key == false || number > key { key , has_key = number , true }
				}
				is_smaller := newest != nil && ( ( has_key == false && has_newest ) || ( has_key && has_newest && key < newest_key ) )
				if is_smaller == false { newest , newest_key , has_newest = version , key , has_key }
			}
		}
		if newest != nil {
			made.Bytes = newest.Size
			if newest.Files != nil {
				made.Files = *newest.Files
			} else if newest.Kind == index.KindFile {
				made.Files = 1
			}
		}
	}
	err = library.store.Read( func( tx *db.Tx ) ( err error ) {
		tasks , err := models.ListClientTasks( tx )
		if err != nil { return }
		for _ , task := range tasks {
			if task.Repo != name { continue }
			text := folderInTree( task.Path )
			if folderIsInside( text , from ) || folderIsInside( from , text ) {
				made.ComesBack = append( made.ComesBack , ComesBack{ Kind: "backup" , Name: task.Name } )
			}
		}
		imports , err := models.ListImports( tx )
		if err != nil { return }
		for _ , one := range imports {
			if one.Repo != name { continue }
			if folderIsInside( one.Put , from ) {
				made.Follows = append( made.Follows , one.Name )
			} else if folderIsInside( from , one.Put ) {
				made.ComesBack = append( made.ComesBack , ComesBack{ Kind: "import" , Name: one.Name } )
			}
		}
		merges , err := models.ListMerges( tx )
		if err != nil { return }
		for _ , one := range merges {
			if one.Target != name || one.At == nil { continue }
			source := ""
			if len( one.Parts ) > 0 { source = one.Parts[ 0 ].Repo }
			made.ComesBack = append( made.ComesBack , ComesBack{ Kind: "copy" , Name: source } )
		}
		clones , err := models.ListClones( tx )
		if err != nil { return }
		for _ , one := range clones {
			if one.Repo == name { made.Clones++ }
		}
		return
	})
	if err != nil { return }
	preview = made
	return
}

// MoveFolder puts a move of a folder on the list. RunFolderMoves does it.
func ( library *Library ) MoveFolder( name string , from string , to string ) ( added *models.FolderMove , err error ) {
	from , to , err = folderPlaces( from , to )
	if err != nil { return }
	own , err := library.toRearrange( name )
	if err != nil { return }
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		added , err = models.AddFolderMove( tx , &models.FolderMove{ Repo: own.Entry.Name , From: from , To: to } )
		return
	})
	return
}

// ContinueFolderMove has a stopped or failed move go on.
func ( library *Library ) ContinueFolderMove( id string ) ( one *models.FolderMove , err error ) {
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		one , err = models.GoOnFolderMove( tx , id )
		return
	})
	return
}

// StopFolderMove has one stop: at once when it only waits, or soon when it runs.
func ( library *Library ) StopFolderMove( id string ) ( err error ) {
	library.Rearranges.mutex.Lock()
	defer library.Rearranges.mutex.Unlock()
	if live := library.Rearranges.now; live != nil && live.ID == id {
		live.halt( true )
		return
	}
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		one , err := models.GetFolderMove( tx , id )
		if err != nil { return }
		if one.State.IsActive() == false {
			err = refusal.Conflict( "the move is not running" )
			return
		}
		ended := time.Now().UTC()
		one.State , one.Problem , one.EndedAt = models.StateStopped , "" , &ended
		err = models.SaveFolderMove( tx , one )
		return
	})
	return
}

// nextFolderMove makes the next move that is due the one that runs, or answers
// nil. The holder's lock is held over the read of the list.
func ( library *Library ) nextFolderMove( seen []string , changed func() ) ( one *models.FolderMove , live *FolderMoveLive , err error ) {
	library.Rearranges.mutex.Lock()
	defer library.Rearranges.mutex.Unlock()
	if library.Rearranges.now != nil || library.stop.Load() { return }
	var all []*models.FolderMove
	err = library.store.Read( func( tx *db.Tx ) ( err error ) {
		all , err = models.ListFolderMoves( tx )
		return
	})
	if err != nil { return }
	// The list is newest first.
	for at := len( all ) - 1 ; at >= 0 ; at-- {
		next := all[ at ]
		if next.State.IsActive() && slices.Contains( seen , next.ID ) == false {
			one = next
			break
		}
	}
	if one == nil { return }
	live = &FolderMoveLive{ phase: "reading" }
	live.begin( one.ID , changed )
	library.Rearranges.now = live
	return
}

// RunFolderMoves does every move of a folder that is to be done, the oldest
// first. It answers at once when they run already.
func ( library *Library ) RunFolderMoves( changed func() ) ( done string , err error ) {
	seen , notes , problems := []string{} , []string{} , []string{}
	for {
		one , live , next_err := library.nextFolderMove( seen , changed )
		if next_err != nil {
			err = next_err
			return
		}
		if one == nil { break }
		changed()
		seen = append( seen , one.ID )
		note , run_err := library.runFolderMove( one , live )
		library.Rearranges.end( live )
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
	done = "nothing to move"
	if len( notes ) > 0 { done = strings.Join( notes , "; " ) }
	return
}

func ( library *Library ) runFolderMove( one *models.FolderMove , live *FolderMoveLive ) ( note string , err error ) {
	library.Drives()
	result := func() ( err error ) {
		own , err := library.getAdded( one.Repo )
		if err != nil { return }
		// No backup, import or move of the whole repo starts from here on.
		if own.closing.Swap( true ) {
			err = newAway( "%s is being moved" , one.Repo )
			return
		}
		err = func() error {
			defer own.closing.Store( false )
			return withFolderStack( func() error { return ( &folderWork{ library: library , live: live , own: own , one: one } ).run() } )
		}()
		if err == nil { _ , _ = library.Refresh( own , live.changed ) }
		return
	}()
	ended := time.Now().UTC()
	switch {
	case result == nil:
		one.State , one.Problem , one.EndedAt = models.StateDone , "" , &ended
	// At the end of this program it stays as it is, to go on at the next start.
	case live.IsStopping():
		if live.by_owner.Load() { one.State , one.Problem , one.EndedAt = models.StateStopped , "" , &ended }
	default:
		// With its drive gone, whatever was being read or written failed.
		is_there := false
		if found , get_err := library.Get( one.Repo ); get_err == nil { is_there = found.IsConnected() }
		var away *folderMoveAway
		var clash *folderClash
		if errors.As( result , &away ) {
			one.State , one.Problem = models.StateWaiting , away.text
		} else if is_there == false {
			one.State , one.Problem = models.StateWaiting , fmt.Sprintf( "the drive with %s is not connected" , one.Repo )
		} else {
			if errors.As( result , &clash ) { one.Clashes = slices.Clone( clash.paths ) }
			one.State , one.Problem , one.EndedAt = models.StateFailed , result.Error() , &ended
		}
	}
	err = library.store.Write( func( tx *db.Tx ) error { return models.SaveFolderMove( tx , one ) } )
	if err != nil { return }
	if one.State == models.StateFailed {
		err = fmt.Errorf( "moving %s in %s: %s" , one.From , one.Repo , one.Problem )
		return
	}
	note = fmt.Sprintf( "%s in %s: %s" , one.From , one.Repo , one.State.Name() )
	return
}

// folderWork is one move that runs.
type folderWork struct {
	library *Library
	live    *FolderMoveLive
	own     *Repo
	one     *models.FolderMove
}

func ( work *folderWork ) save() ( err error ) {
	err = work.library.store.Write( func( tx *db.Tx ) error { return models.SaveFolderMove( tx , work.one ) } )
	return
}

// free is the repo's folder, once nothing else is at work on it.
func ( work *folderWork ) free() ( files *repo.Files , err error ) {
	name := work.one.Repo
	switch CleanupProblem( work.own ) {
	case "":
	case "not_connected":
		err = newAway( "the drive with %s is not connected" , name )
		return
	case "in_use":
		err = newAway( "something else is using %s" , name )
		return
	case "remote":
		err = errors.New( "this works only for repos on a drive in a slot" )
		return
	default:
		err = fmt.Errorf( "the drive with %s is mounted read-only" , name )
		return
	}
	var runs []*models.ClientRun
	var imports []*models.Import
	err = work.library.store.Read( func( tx *db.Tx ) ( err error ) {
		if runs , err = models.ListOpenClientRuns( tx ); err != nil { return }
		imports , err = models.ListImports( tx )
		return
	})
	if err != nil { return }
	is_busy := work.own.importing.Load() || work.own.cloning.Load() || work.own.moving.Load() || work.own.isAddedTo()
	for _ , one := range imports {
		if one.Repo == name && one.State == models.StateRunning { is_busy = true }
	}
	for _ , run := range runs {
		if run.Repo == name { is_busy = true }
	}
	if is_busy {
		err = newAway( "a backup, import or clone of %s is running" , name )
		return
	}
	files = work.own.Folder()
	if files == nil { err = newAway( "the drive with %s is not connected" , name ) }
	return
}

func ( work *folderWork ) run() ( err error ) {
	files , err := work.free()
	if err != nil { return }
	err = work.library.store.Read( func( tx *db.Tx ) error { return models.CheckFolderMoveSettled( tx , work.one.Repo ) } )
	if err != nil { return }
	if err = work.makeNew( files ); err != nil { return }
	if err = work.check( files ); err != nil { return }
	err = work.replace( files )
	return
}

// made is a new snapshot, and which pair of the move it is for.
type folderMade struct {
	at       int
	snapshot *archive.Snapshot
}

// makeNew makes the new snapshots that are not there yet. The new listings and
// snapshots go through a target that reads each pack back before it counts, so
// no index names a pack that is not there whole.
func ( work *folderWork ) makeNew( files *repo.Files ) ( err error ) {
	library , live , one := work.library , work.live , work.one
	from , to := one.From , one.To
	ctx := context.Background()
	target := newTarget( files , path.Join( library.folder , "rearrange" ) , func( uint64 ) {} )
	target.reads_back = true
	target.makeFinal()
	opened , err := unlockTarget( target , work.own.Password() , "" )
	if err != nil { return }
	defer opened.Close()
	all , err := archive.LoadAll( ctx , opened )
	if err != nil { return }
	sort.SliceStable( all , func( a int , b int ) ( less bool ) {
		if all[ a ].Time.Equal( all[ b ].Time ) == false { return all[ a ].Time.Before( all[ b ].Time ) }
		return bytes.Compare( all[ a ].ID[ : ] , all[ b ].ID[ : ] ) < 0
	})
	if err = opened.LoadIndex( ctx , nil ); err != nil { return }
	reader := newFolderReader( func( id restic.ID ) ( nodes []*restic.Node , err error ) {
		tree , err := restic.LoadTree( ctx , opened , id )
		if err != nil { return }
		nodes = tree.Nodes
		return
	})

	// Ones that came since an earlier run have the folder at its old place, too.
	// What that run made can have one there as well, when a folder went up a level.
	known := map[ string ]bool{}
	for _ , pair := range one.Snapshots { known[ pair.Old ] , known[ pair.New ] = true , true }
	for _ , snapshot := range all {
		if known[ snapshot.ID.String() ] { continue }
		found , at_err := folderAt( reader.read , snapshot.Tree , from )
		if at_err != nil {
			err = at_err
			return
		}
		if found != nil { one.Snapshots = append( one.Snapshots , models.FolderPair{ Old: snapshot.ID.String() } ) }
	}
	old := make( map[ string ]*archive.Snapshot , len( all ) )
	for _ , snapshot := range all { old[ snapshot.ID.String() ] = snapshot }
	live.enter( "reading" , len( one.Snapshots ) )
	trees := newFolderTrees( reader.read , from , to )
	wanted := map[ string ]*archive.Snapshot{}
	for _ , pair := range one.Snapshots {
		if _ , is_made_already := old[ pair.New ]; is_made_already == false {
			if snapshot := old[ pair.Old ]; snapshot != nil {
				tree , tree_err := trees.rearranged( snapshot.Tree )
				if tree_err != nil {
					err = tree_err
					return
				}
				if tree != nil { wanted[ pair.Old ] = folderSuccessor( snapshot , *tree , from , to ) }
			}
		}
		if err = live.didOne(); err != nil { return }
	}
	// One that was made, and could not be noted before the end of that run.
	kept := one.Snapshots[ :0 ]
	for _ , pair := range one.Snapshots {
		is_made := false
		if snapshot := old[ pair.Old ]; snapshot != nil {
			for id , new := range wanted {
				if id != pair.Old && folderIsSame( snapshot , new ) { is_made = true }
			}
		}
		if pair.New != "" || is_made == false { kept = append( kept , pair ) }
	}
	one.Snapshots = kept
	if len( one.Snapshots ) == 0 {
		err = errors.New( "no snapshot of this repo has that folder" )
		return
	}
	made := []folderMade{}
	for at := range one.Snapshots {
		pair := &one.Snapshots[ at ]
		new := wanted[ pair.Old ]
		if new == nil { continue }
		delete( wanted , pair.Old )
		there := slices.IndexFunc( all , func( snapshot *archive.Snapshot ) bool { return folderIsSame( snapshot , new ) } )
		if there >= 0 {
			pair.New = all[ there ].ID.String()
		} else {
			made = append( made , folderMade{ at: at , snapshot: new } )
		}
	}
	if err = work.save(); err != nil { return }
	if len( trees.clashes ) > 0 {
		err = &folderClash{ paths: trees.clashes }
		return
	}
	if _ , err = work.free(); err != nil { return }
	live.enter( "writing" , len( made ) )
	type newTree struct {
		id      restic.ID
		content []byte
	}
	fresh := []newTree{}
	for id , content := range trees.made {
		if _ , has := opened.LookupBlobSize( restic.TreeBlob , id ); has == false { fresh = append( fresh , newTree{ id: id , content: content } ) }
	}
	sort.Slice( fresh , func( a int , b int ) bool { return bytes.Compare( fresh[ a ].id[ : ] , fresh[ b ].id[ : ] ) < 0 } )
	if len( fresh ) > 0 {
		write_err := archive.Write( ctx , opened , func( ctx context.Context ) ( err error ) {
			for _ , tree := range fresh {
				saved , _ , _ , save_err := opened.SaveBlob( ctx , restic.TreeBlob , tree.content , restic.ID{} , false )
				if save_err != nil {
					err = save_err
					return
				}
				if saved != tree.id {
					err = errors.New( "a folder was saved under another id than it has" )
					return
				}
			}
			return
		})
		if problem := target.problem(); problem != nil {
			err = problem
			return
		}
		if write_err != nil {
			err = write_err
			return
		}
	}
	for _ , each := range made {
		saved := each.snapshot.Save( ctx , opened )
		if problem := target.problem(); problem != nil {
			err = problem
			return
		}
		if saved != nil {
			err = saved
			return
		}
		one.Snapshots[ each.at ].New = target.lastSnapshot()
		if err = work.save(); err != nil { return }
		if err = live.didOne(); err != nil { return }
	}
	err = work.save()
	return
}

// check reads the new snapshots back and compares each with its old one.
func ( work *folderWork ) check( files *repo.Files ) ( err error ) {
	password := work.own.Password()
	opened , err := repo.Open( files , password )
	if err != nil { return }
	defer opened.Close()
	found , err := opened.Snapshots()
	if err != nil { return }
	trees := make( map[ string ]restic.ID , len( found ) )
	for _ , one := range found { trees[ one.ID ] = one.Tree }
	listings , err := opened.Listings( false )
	if err != nil { return }
	reader := newFolderReader( folderListings( listings ) )
	check := newFolderCheck( reader.read , work.one.From , work.one.To )
	work.live.enter( "checking" , len( work.one.Snapshots ) )
	for _ , pair := range work.one.Snapshots {
		// One that is gone was replaced before this run was cut off.
		if old , has := trees[ pair.Old ]; has {
			new , is_there := trees[ pair.New ]
			if is_there == false {
				err = fmt.Errorf( "the new snapshot of %s is not there" , folderShort( pair.Old ) )
				return
			}
			if check_err := check.run( old , new ); check_err != nil {
				err = fmt.Errorf( "the new snapshot of %s is not right, so nothing was replaced: %w" , folderShort( pair.Old ) , check_err )
				return
			}
		}
		if err = work.live.didOne(); err != nil { return }
	}
	if err = work.library.Runner.Check( files , password , &work.live.stop ); err != nil { return }
	err = work.live.goOn()
	return
}

// replace takes the old snapshots off the list.
func ( work *folderWork ) replace( files *repo.Files ) ( err error ) {
	library , one := work.library , work.one
	from , to := one.From , one.To
	library.cleaning.Lock()
	defer library.cleaning.Unlock()
	has_followed := false
	err = library.store.Write( func( tx *db.Tx ) ( err error ) {
		has_followed , err = models.FollowFolderMove( tx , one , func( put string ) string { return folderNowAt( put , from , to ) } )
		return
	})
	if err != nil { return }
	if has_followed == false {
		err = newAway( "an import into %s is running" , one.Repo )
		return
	}
	work.live.enter( "replacing" , len( one.Snapshots ) )
	password := work.own.Password()
	opened , err := repo.Open( files , password )
	if err != nil { return }
	all , err := opened.Snapshots()
	opened.Close()
	if err != nil { return }
	found := make( map[ string ]*repo.Found , len( all ) )
	for at := range all { found[ all[ at ].ID ] = &all[ at ] }
	for _ , pair := range one.Snapshots {
		if old , has := found[ pair.Old ]; has {
			delete( found , pair.Old )
			folder , free_err := work.free()
			if free_err != nil {
				err = free_err
				return
			}
			if pair.New == "" || folder.Has( "snapshots" , pair.New ) == false {
				err = errors.New( "a new snapshot is not there any more, so its old one stays" )
				return
			}
			if _ , err = library.takeOff( folder , password , old ); err != nil { return }
		}
		if err = work.live.didOne(); err != nil { return }
	}
	return
}

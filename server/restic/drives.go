package restic

import (
	errors "errors"
	fmt "fmt"
	fs "io/fs"
	os "os"
	filepath "path/filepath"
	slices "slices"
	strconv "strconv"
	strings "strings"

	db "resticbrowser/server/db"
	models "resticbrowser/server/models"
	places "resticbrowser/server/places"
	refusal "resticbrowser/server/refusal"
	repo "resticbrowser/server/repo"
	slots "resticbrowser/server/slots"
)

// Slots is the folder of the slots. Not ok when there is none.
func ( library *Library ) Slots() ( folder string , ok bool ) {
	folder , ok = library.slots , library.slots != ""
	return
}

// OnHost is the path on the host of a folder in a slot, given as
// 1/backups/photos.
func ( library *Library ) OnHost( path string ) ( on_host string ) {
	if library.slots == "" {
		on_host = path
		return
	}
	slot , below , _ := strings.Cut( path , "/" )
	on_host = places.OnHost( library.slots_on_host , library.slots , slot )
	if below != "" { on_host += "/" + below }
	return
}

// PlaceOf is where a repo is on the host, or was last, and in which slot. slot
// is nil for one that is in none.
func ( library *Library ) PlaceOf( own *Repo ) ( slot *uint32 , on_host string ) {
	path := own.Entry.Path
	if own.IsAdded() == false {
		on_host = path
		return
	}
	if files := own.LastFolder(); files != nil && library.slots != "" {
		if folder , ok := files.Folder(); ok {
			if below , is_below := pathBelow( library.slots , folder ); is_below { path = below }
		}
	}
	first , _ , _ := strings.Cut( path , "/" )
	if number , err := strconv.ParseUint( first , 10 , 32 ); err == nil {
		small := uint32( number )
		slot = &small
	}
	on_host = library.OnHost( path )
	return
}

// Drives looks what is in the slots now, and where the added repos are.
func ( library *Library ) Drives() ( drives slots.Drives ) {
	if library.slots == "" { return }
	mounts := slots.Mounts( library.slots )
	library.mounts_mutex.Lock()
	library.mounts = &mounts
	library.mounts_mutex.Unlock()
	drives = slots.Look( library.slots )
	for _ , own := range library.Repos() {
		if own.IsAdded() == false { continue }
		// Where it was, unless it is only somewhere else: a drive and its
		// copy can both be in.
		old := own.LastFolder()
		if old != nil && old.Far() != nil { continue }
		var found *slots.OnDrive
		is_same := false
		for at := range drives.Repos {
			one := &drives.Repos[ at ]
			if one.Fingerprint != own.spot.fingerprint || own.IsKeptCopy( one.Folder ) { continue }
			if old != nil {
				if folder , _ := old.Folder(); folder == one.Folder {
					found , is_same = one , true
					break
				}
			}
			if found == nil { found = one }
		}
		if found == nil { continue }
		drive , _ := places.DriveOf( found.Folder )
		own.spot.mutex.Lock()
		is_known := is_same && own.spot.drive == drive
		// A move may have given it its new place while this looked.
		is_old := own.spot.now == old
		if is_known == false && is_old {
			if is_same == false { own.spot.now = repo.InFolder( found.Folder ) }
			own.spot.drive = drive
		}
		own.spot.mutex.Unlock()
		if is_known || is_old == false { continue }
		place := &places.Place{ Path: found.Path , Drive: drive }
		err := library.store.Write( func( tx *db.Tx ) error { return models.SetResticRepoPlace( tx , own.Entry.Name , place ) } )
		if err != nil { fmt.Fprintf( os.Stderr , "[restic] %s: its new place was not kept: %v\n" , own.Entry.Name , err ) }
	}
	return
}

// CountSizes counts how much room the repos in the slots take, those that changed.
func ( library *Library ) CountSizes() ( done string ) {
	folders := []string{}
	if library.slots != "" {
		for _ , found := range slots.Look( library.slots ).Repos { folders = append( folders , found.Folder ) }
	}
	for _ , own := range library.Repos() {
		if own.IsAdded() { continue }
		files := own.Folder()
		if files == nil { continue }
		if folder , ok := files.Folder(); ok { folders = append( folders , folder ) }
	}
	done = fmt.Sprintf( "%d repos counted" , library.Sizes.Refresh( folders , &library.stop ) )
	return
}

// FollowMounts scans the added repos that are there again, after a drive was
// mounted or unmounted.
func ( library *Library ) FollowMounts( changed func() ) ( done string , err error ) {
	if library.slots == "" {
		done = "off"
		return
	}
	now := slots.Mounts( library.slots )
	library.mounts_mutex.Lock()
	is_same := library.mounts != nil && *library.mounts == now
	library.mounts_mutex.Unlock()
	if is_same {
		done = "nothing new"
		return
	}
	drives := library.Drives()
	changed()
	if _ , err = library.refreshSome( ( *Repo ).IsAdded , changed ); err != nil { return }
	done = fmt.Sprintf( "%d drives, %d repos" , len( drives.Slots ) , len( drives.Repos ) )
	return
}

// freePlace is a folder on a drive in a slot that a repo can be put in: not
// there yet, and with no link on the way to it.
func ( library *Library ) freePlace( slot uint32 , below []string , name string ) ( path string , folder string , err error ) {
	if library.slots == "" {
		err = refusal.Conflict( "docker.slots_dir is not set" )
		return
	}
	if slices.ContainsFunc( slots.Look( library.slots ).Slots , func( one slots.Slot ) bool { return one.Number == slot } ) == false {
		err = refusal.Unavailable( "there is no drive in this slot" )
		return
	}
	top := strconv.FormatUint( uint64( slot ) , 10 )
	parts := append( []string{ top } , below... )
	// Down one folder at a time, so no link leads off the drive.
	down := library.slots
	for _ , part := range parts {
		down = filepath.Join( down , part )
		facts , stat_err := os.Lstat( down )
		if errors.Is( stat_err , fs.ErrNotExist ) { break }
		if stat_err != nil {
			err = stat_err
			return
		}
		if facts.IsDir() == false {
			err = refusal.InvalidField( "folder" , "folder has to be a folder on the drive" )
			return
		}
	}
	if err = slots.Writable( filepath.Join( library.slots , top ) ); err != nil { return }
	path = joined( append( parts , name ) )
	folder = filepath.Join( library.slots , filepath.FromSlash( path ) )
	if _ , stat_err := os.Lstat( folder ); stat_err == nil {
		err = conflictAt( "name" , "there is a folder %s already" , path )
	}
	return
}

// freeFarPlace is a folder on a remote that a repo can be put in: not there
// yet, and not in another repo.
func ( library *Library ) freeFarPlace( remote string , below []string , name string ) ( path string , files *repo.Files , err error ) {
	if _ , err = library.Remotes.Get( remote ); err != nil { return }
	path = joined( append( slices.Clone( below ) , name ) )
	far := library.Far( remote , path )
	for _ , own := range library.Repos() {
		if other := own.Far(); other != nil && other.Overlaps( far ) {
			err = conflictAt( "folder" , "that folder has a repo, or is inside one" )
			return
		}
	}
	exists , err := far.Exists()
	if err != nil { return }
	if exists {
		err = conflictAt( "name" , "there is a folder %s on %s already" , path , remote )
		return
	}
	files = repo.OnRemote( far )
	return
}

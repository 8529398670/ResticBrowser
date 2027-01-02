package restic

import (
	slices "slices"
	sort "sort"
	strings "strings"
	unicode "unicode"

	db "resticbrowser/server/db"
	index "resticbrowser/server/index"
	models "resticbrowser/server/models"
	refusal "resticbrowser/server/refusal"
)

// Where the files of an old repo go in the new one.

const (
	// volumeDepth is how deep a volume can be.
	volumeDepth = 4
	// clashesLookedAt is how many folders and files a count of clashes looks at.
	clashesLookedAt = 200_000
)

// Volume is a volume's name, cleaned: Dropbox/School.
func Volume( text string ) ( clean string , err error ) {
	parts := []string{}
	is_sound := true
	for _ , part := range strings.Split( text , "/" ) {
		part = strings.TrimSpace( part )
		if part == "" { continue }
		if len( part ) > 100 || part == "." || part == ".." || strings.ContainsAny( part , "\\:*?\"<>|" ) || strings.ContainsFunc( part , unicode.IsControl ) { is_sound = false }
		parts = append( parts , part )
	}
	if len( parts ) == 0 || len( parts ) > volumeDepth || is_sound == false {
		err = refusal.InvalidField( "volume" , "a volume has to be a plain folder name, or up to 4 of them with / between" )
		return
	}
	clean = strings.Join( parts , "/" )
	return
}

// VolumesOverlap says one is the other or inside it. Some systems that files
// are restored on do not tell case apart.
func VolumesOverlap( a string , b string ) ( overlap bool ) {
	a , b = strings.ToLower( a ) + "/" , strings.ToLower( b ) + "/"
	overlap = strings.HasPrefix( a , b ) || strings.HasPrefix( b , a )
	return
}

func parentPath( path string ) ( parent string ) {
	parent = "/"
	if folder , _ , ok := index.Split( path ); ok { parent = folder }
	return
}

func basePath( path string ) ( base string ) {
	if _ , name , ok := index.Split( path ); ok { base = name }
	return
}

func isInside( path string , folder string ) ( inside bool ) {
	inside = folder == "/" || path == folder || strings.HasPrefix( path , folder + "/" )
	return
}

// commonFolder is the deepest folder that has all of them in it.
func commonFolder( paths []string ) ( shared string ) {
	shared = "/"
	if len( paths ) > 0 { shared = paths[ 0 ] }
	for slices.ContainsFunc( paths , func( path string ) bool { return isInside( path , shared ) == false } ) { shared = parentPath( shared ) }
	return
}

// MovedPath is path with strip taken off and put in its place.
func MovedPath( path string , strip string , put string ) ( moved string ) {
	rest := path
	if strip != "/" { rest = strings.TrimPrefix( path , strip ) }
	moved = strings.TrimRight( strings.TrimRight( put , "/" ) + "/" + strings.TrimLeft( rest , "/" ) , "/" )
	if moved == "" { moved = "/" }
	return
}

// pathKind says whether a path is a folder. Not ok when nothing is there.
type pathKind func( snapshot *index.Snapshot , path string ) ( is_folder bool , ok bool )

// foldersInTree is a snapshot's backed-up folders, by their paths in its tree,
// and the folder they have in common. A backup of a relative path keeps only
// the end of it in the tree.
func foldersInTree( snapshot *index.Snapshot , kind pathKind ) ( paths []string , top string ) {
	tops := []string{}
	for _ , path := range snapshot.Paths {
		if len( path ) > 1 { path = strings.TrimRight( path , "/" ) }
		found , is_folder := "/" , true
		// /home/me/notes , then /me/notes and /notes.
		for at := range len( path ) {
			if path[ at ] != '/' { continue }
			if folder , ok := kind( snapshot , path[ at: ] ); ok {
				found , is_folder = path[ at: ] , folder
				break
			}
		}
		paths = append( paths , found )
		if is_folder { tops = append( tops , found ) } else { tops = append( tops , parentPath( found ) ) }
	}
	top = commonFolder( tops )
	return
}

// planMerge is what to make of each snapshot.
func planMerge( layout models.MergeLayout , volume string , snapshots []index.Snapshot , kind pathKind ) ( plan []models.MergeCopied ) {
	paths , tops , last := [][]string{} , []string{} , map[ string ]bool{}
	for at := range snapshots {
		own , top := foldersInTree( &snapshots[ at ] , kind )
		paths , tops = append( paths , own ) , append( tops , top )
		last[ strings.ToLower( basePath( top ) ) ] = true
	}
	shared := commonFolder( tops )
	put := "/" + volume
	if layout == models.LayoutBlended { put = "/" }
	plan = []models.MergeCopied{}
	for at := range snapshots {
		strip := "/"
		switch {
		case layout != models.LayoutClean:
		// The same folder each time, maybe from another drive.
		case len( last ) == 1: strip = tops[ at ]
		// Or one has the others in it, and their levels have to line up.
		case shared != "/" || slices.Contains( tops , shared ): strip = shared
		default: strip = parentPath( tops[ at ] )
		}
		moved := []string{}
		for _ , path := range paths[ at ] { moved = append( moved , MovedPath( path , strip , put ) ) }
		plan = append( plan , models.MergeCopied{ ID: snapshots[ at ].ID , Host: snapshots[ at ].Host , Time: snapshots[ at ].Time , Strip: strip , Put: put , Paths: moved } )
	}
	return
}

// readySnapshots is those whose scan is done.
func readySnapshots( from *index.Index , tx *db.Tx ) ( ready []index.Snapshot , err error ) {
	all , err := from.Snapshots( tx )
	if err != nil { return }
	ready = slices.DeleteFunc( all , func( one index.Snapshot ) bool { return one.Ready == false } )
	return
}

// PlanMergeOf is what to make of the snapshots an index has.
func PlanMergeOf( layout models.MergeLayout , volume string , from *index.Index ) ( plan []models.MergeCopied , err error ) {
	err = from.Store.Read( func( tx *db.Tx ) ( err error ) {
		snapshots , err := readySnapshots( from , tx )
		if err != nil { return }
		plan = planMerge( layout , volume , snapshots , func( snapshot *index.Snapshot , path string ) ( is_folder bool , ok bool ) {
			if path == "/" { return true , true }
			found , at_err := from.At( tx , path )
			if at_err != nil { return }
			for _ , child := range found {
				for _ , version := range child.Versions {
					if version.Runs.Has( snapshot.Number ) { return version.Kind == index.KindFolder , true }
				}
			}
			return
		})
		return
	})
	return
}

// PlanCopy is what to make of the snapshots of a repo that is copied as it is:
// these, or all when none are named. known is every snapshot it has.
func PlanCopy( from *index.Index , picked []string ) ( plan []models.MergeCopied , known []string , err error ) {
	plan , known = []models.MergeCopied{} , []string{}
	err = from.Store.Read( func( tx *db.Tx ) ( err error ) {
		snapshots , err := readySnapshots( from , tx )
		if err != nil { return }
		for _ , one := range snapshots {
			known = append( known , one.ID )
			if len( picked ) > 0 && slices.Contains( picked , one.ID ) == false { continue }
			plan = append( plan , models.MergeCopied{ ID: one.ID , Host: one.Host , Time: one.Time , Strip: "/" , Put: "/" , Paths: one.Paths } )
		}
		return
	})
	return
}

// MergeTop is something right in a volume.
type MergeTop struct {
	Name     string
	IsFolder bool
	Files    uint64
	Bytes    uint64
}

// MergeTops is what the newest snapshots have where their contents are taken
// from, by name.
func MergeTops( copies []*models.MergeCopied , from *index.Index ) ( tops []MergeTop , err error ) {
	found := map[ string ]MergeTop{}
	err = from.Store.Read( func( tx *db.Tx ) ( err error ) {
		snapshots , err := from.Snapshots( tx )
		if err != nil { return }
		numbers := map[ string ]uint32{}
		for _ , one := range snapshots { numbers[ one.ID ] = one.Number }
		for _ , one := range copies {
			number , ok := numbers[ one.ID ]
			if ok == false { continue }
			children , folder_err := from.Folder( tx , one.Strip )
			if folder_err != nil { return folder_err }
			for _ , child := range children {
				at := slices.IndexFunc( child.Versions , func( version index.Version ) bool { return version.Runs.Has( number ) } )
				if at < 0 { continue }
				now := child.Versions[ at ]
				top := MergeTop{ Name: child.Name , IsFolder: now.Kind == index.KindFolder , Files: 1 , Bytes: now.Size }
				if now.Files != nil { top.Files = *now.Files }
				// Two snapshots can both have some of a folder: the one with more tells more.
				if own , has := found[ child.Name ]; has == false || own.Files < top.Files { found[ child.Name ] = top }
			}
		}
		return
	})
	if err != nil { return }
	tops = []MergeTop{}
	for _ , top := range found { tops = append( tops , top ) }
	sort.Slice( tops , func( i int , j int ) bool { return tops[ i ].Name < tops[ j ].Name } )
	return
}

// newestCopied is the snapshots that together hold everything: of each repo the
// newest of each computer and place, without those a newer one covers.
func newestCopied( parts []models.MergePart ) ( all []*models.MergeCopied ) {
	for part := range parts {
		snapshots := []*models.MergeCopied{}
		for at := range parts[ part ].Snapshots { snapshots = append( snapshots , &parts[ part ].Snapshots[ at ] ) }
		sort.SliceStable( snapshots , func( i int , j int ) bool { return snapshots[ i ].Time > snapshots[ j ].Time } )
		kept := []*models.MergeCopied{}
		for _ , one := range snapshots {
			is_covered := slices.ContainsFunc( kept , func( newer *models.MergeCopied ) bool {
				if newer.Host != one.Host { return false }
				for _ , path := range one.Paths {
					if slices.ContainsFunc( newer.Paths , func( own string ) bool { return isInside( path , own ) } ) == false { return false }
				}
				return true
			})
			if is_covered == false { kept = append( kept , one ) }
		}
		all = append( all , kept... )
	}
	return
}

// NewestCopied is newestCopied for the pages.
func NewestCopied( parts []models.MergePart ) ( all []*models.MergeCopied ) { return newestCopied( parts ) }

type clashFile struct {
	size    uint64
	content string
}

type clashName struct {
	// folders are the repos with a folder of this name there.
	folders []int
	files   []clashFile
}

type clashFolder struct {
	path    string
	members []int
}

// MergeClashes is the files of a blended tree that are in the newest snapshots
// of two repos and differ. more says there are more than were counted.
func MergeClashes( indexes []*index.Index ) ( count uint64 , more bool , err error ) {
	last , members := []map[ uint32 ]bool{} , []int{}
	for member , one := range indexes {
		numbers := map[ uint32 ]bool{}
		err = one.Store.Read( func( tx *db.Tx ) ( err error ) {
			snapshots , err := one.Snapshots( tx )
			if err != nil { return }
			for _ , number := range index.Latest( snapshots , 1 << 63 - 1 ) { numbers[ number ] = true }
			return
		})
		if err != nil { return }
		last , members = append( last , numbers ) , append( members , member )
	}
	looked_at := 0
	waiting := []clashFolder{ { path: "/" , members: members } }
	for len( waiting ) > 0 {
		folder := waiting[ len( waiting ) - 1 ]
		waiting = waiting[ :len( waiting ) - 1 ]
		found := map[ string ]*clashName{}
		for _ , member := range folder.members {
			var children []index.Child
			err = indexes[ member ].Store.Read( func( tx *db.Tx ) ( err error ) {
				children , err = indexes[ member ].Folder( tx , folder.path )
				return
			})
			if err != nil { return }
			for _ , child := range children {
				looked_at++
				at := slices.IndexFunc( child.Versions , func( version index.Version ) bool {
					return version.Runs.Any( func( number uint32 ) bool { return last[ member ][ number ] } )
				})
				if at < 0 { continue }
				now := child.Versions[ at ]
				entry := found[ child.Name ]
				if entry == nil {
					entry = &clashName{}
					found[ child.Name ] = entry
				}
				if now.Kind == index.KindFolder {
					entry.folders = append( entry.folders , member )
				} else {
					file := clashFile{ size: now.Size }
					if now.Content != nil { file.content = *now.Content }
					entry.files = append( entry.files , file )
				}
			}
		}
		if looked_at > clashesLookedAt {
			more = true
			return
		}
		all := make( []string , 0 , len( found ) )
		for name := range found { all = append( all , name ) }
		sort.Strings( all )
		for _ , name := range all {
			entry := found[ name ]
			differs := slices.ContainsFunc( entry.files , func( file clashFile ) bool {
				first := entry.files[ 0 ]
				// Repos cut large files differently, so only sizes can be compared.
				return file.size != first.size || ( file.size < index.NeverCut && file.content != first.content )
			})
			if ( len( entry.files ) > 0 && len( entry.folders ) > 0 ) || differs { count++ }
			if len( entry.folders ) > 1 { waiting = append( waiting , clashFolder{ path: index.Join( folder.path , name ) , members: entry.folders } ) }
		}
	}
	return
}

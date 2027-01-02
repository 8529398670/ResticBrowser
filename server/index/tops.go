package index

import (
	slices "slices"
	strings "strings"

	db "resticbrowser/server/db"
)

// Where the backed-up folders of a snapshot are in its tree. A backup of a
// relative path records the whole path, but its tree has only the end of it,
// and a backup of . has only what was in the folder.

// fillTops works out the tops of every scanned snapshot that has none yet: new
// ones, and those of an index made before they were kept.
func fillTops( index *Index , tx *db.Tx ) ( err error ) {
	look := &topsLook{ index: index , tx: tx , read: map[ string ][]Child{} }
	snapshots , err := index.Snapshots( tx )
	if err != nil { return }
	for _ , snapshot := range snapshots {
		if isWaiting( snapshot ) == false { continue }
		if snapshot.Tops , err = look.tops( snapshot ) ; err != nil { return }
		if err = tx.Put( db.BucketResticSnapshots , snapshotKey( snapshot.Number ) , snapshot ) ; err != nil { return }
	}
	return
}

// isWaiting says a snapshot is scanned and its tops are not worked out.
func isWaiting( snapshot Snapshot ) ( waiting bool ) {
	waiting = snapshot.Ready && snapshot.Tops == nil
	return
}

type topsLook struct {
	index *Index
	tx    *db.Tx
	// read are the folders already read: most snapshots ask for the same ones.
	read map[ string ][]Child
}

func ( look *topsLook ) folder( path string ) ( children []Child , err error ) {
	if known , found := look.read[ path ] ; found {
		children = known
		return
	}
	if children , err = look.index.Folder( look.tx , path ) ; err != nil { return }
	look.read[ path ] = children
	return
}

func ( look *topsLook ) has( number uint32 , path string ) ( result bool , err error ) {
	folder , name , ok := Split( path )
	if ok == false {
		result = path == "/"
		return
	}
	children , err := look.folder( folder )
	if err != nil { return }
	for _ , child := range children {
		if child.Name == name && holds( child , number ) {
			result = true
			return
		}
	}
	return
}

// endOf is the longest end of a path that the snapshot has.
func ( look *topsLook ) endOf( number uint32 , path string ) ( end string , found bool , err error ) {
	for at := 0; at < len( path ); at++ {
		if path[ at ] != '/' { continue }
		var has bool
		if has , err = look.has( number , path[ at: ] ) ; err != nil { return }
		if has {
			end , found = path[ at: ] , true
			return
		}
	}
	return
}

func ( look *topsLook ) tops( snapshot Snapshot ) ( tops []string , err error ) {
	tops = []string{}
	all_there := true
	for _ , recorded := range snapshot.Paths {
		for strings.HasPrefix( recorded , "./" ) {
			recorded = recorded[ 2: ]
		}
		path := "/" + strings.Trim( recorded , "/" )
		end , found , end_err := look.endOf( snapshot.Number , path )
		if end_err != nil {
			err = end_err
			return
		}
		all_there = all_there && found && end == path
		if found { tops = append( tops , end ) }
	}
	if all_there == false {
		// Whatever is outside the folders found was backed up too.
		top , top_err := look.folder( "/" )
		if top_err != nil {
			err = top_err
			return
		}
		for _ , child := range top {
			if holds( child , snapshot.Number ) == false { continue }
			own := Join( "/" , child.Name )
			below := own + "/"
			covered := slices.ContainsFunc( tops , func( top string ) ( result bool ) {
				result = top == "/" || top == own || strings.HasPrefix( top , below )
				return
			})
			if covered == false { tops = append( tops , own ) }
		}
	}
	slices.Sort( tops )
	tops = slices.Compact( tops )
	return
}

// holds says a child has a version in the snapshot.
func holds( child Child , number uint32 ) ( result bool ) {
	for _ , version := range child.Versions {
		if version.Runs.Has( number ) {
			result = true
			return
		}
	}
	return
}

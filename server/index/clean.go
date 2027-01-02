package index

import (
	slices "slices"
	strconv "strconv"
	strings "strings"

	db "resticbrowser/server/db"
	refusal "resticbrowser/server/refusal"
)

// Which snapshots add nothing to another one, and what would be gone with one.

// namedFiles is how many of the files only one snapshot has are named.
const namedFiles = 5

// Leftover is a snapshot that has nothing another one of the same backup does
// not have.
type Leftover struct {
	Snapshot Snapshot
	// Keep is the one that has everything.
	Keep Snapshot
	// Missing is how many files Keep has besides.
	Missing uint64
}

// Only is the files that no other snapshot has.
type Only struct {
	Files uint64
	Bytes uint64
	// Some are the paths of some of them.
	Some []string
}

func holdsVersion( version Version , number uint32 ) ( result bool ) {
	result = version.Runs.Has( number )
	return
}

// versionOf is the first version of a child that a snapshot is in.
func versionOf( child Child , number uint32 ) ( found *Version ) {
	for at := range child.Versions {
		if holdsVersion( child.Versions[ at ] , number ) {
			found = &child.Versions[ at ]
			return
		}
	}
	return
}

// missing is how many files keep has that less does not, or ok false when less
// has anything of its own. Only for two backups of the same folders.
func missing( index *Index , tx *db.Tx , less uint32 , keep uint32 ) ( found uint64 , ok bool , err error ) {
	folders := []string{ "/" }
	for len( folders ) > 0 {
		folder := folders[ len( folders ) - 1 ]
		folders = folders[ :len( folders ) - 1 ]
		children , folder_err := index.Folder( tx , folder )
		if folder_err != nil {
			err = folder_err
			return
		}
		for _ , child := range children {
			one , more := versionOf( child , less ) , versionOf( child , keep )
			switch {
			case one == nil && more == nil:
			case one != nil && more == nil:
				return
			case one == nil && more != nil:
				if more.Kind == KindFolder {
					if more.Files != nil { found += *more.Files }
				} else {
					found++
				}
			default:
				is_same := one.Kind == more.Kind && one.Size == more.Size && equalText( one.Content , more.Content ) && equalText( one.Target , more.Target )
				// A folder's content covers everything below it.
				if is_same { continue }
				if one.Kind != KindFolder || more.Kind != KindFolder { return }
				folders = append( folders , Join( folder , child.Name ) )
			}
		}
	}
	ok = true
	return
}

// present is the snapshots that are there and read, oldest first.
func present( index *Index , tx *db.Tx , there map[ string ]bool ) ( found []Snapshot , err error ) {
	all , err := index.Snapshots( tx )
	if err != nil { return }
	for _ , one := range all {
		if one.Ready && there[ one.ID ] {
			found = append( found , one )
		}
	}
	return
}

// Leftovers are the snapshots of one backup that another one of the same
// computer, date and folders makes needless, as when it was run again for what
// could not be read. there are the ids the repo has now.
func Leftovers( index *Index , there map[ string ]bool ) ( found []Leftover , err error ) {
	err = index.Store.Read( func( tx *db.Tx ) ( tx_err error ) {
		type group struct {
			time      int64
			host      string
			paths     []string
			snapshots []Snapshot
		}
		snapshots , tx_err := present( index , tx , there )
		if tx_err != nil { return }
		at := map[ string ]int{}
		var same []group
		for _ , snapshot := range snapshots {
			paths := slices.Clone( snapshot.Paths )
			slices.Sort( paths )
			var id strings.Builder
			id.WriteString( strconv.FormatInt( snapshot.Time , 10 ) + "/" + strconv.Itoa( len( snapshot.Host ) ) + ":" + snapshot.Host )
			for _ , path := range paths {
				id.WriteString( "," + strconv.Itoa( len( path ) ) + ":" + path )
			}
			if known , ok := at[ id.String() ] ; ok {
				same[ known ].snapshots = append( same[ known ].snapshots , snapshot )
				continue
			}
			at[ id.String() ] = len( same )
			same = append( same , group{ time: snapshot.Time , host: snapshot.Host , paths: paths , snapshots: []Snapshot{ snapshot } } )
		}
		slices.SortFunc( same , func( a group , b group ) ( order int ) {
			switch {
			case a.time < b.time:
				order = -1
			case a.time > b.time:
				order = 1
			default:
				if order = strings.Compare( a.host , b.host ) ; order == 0 {
					order = slices.Compare( a.paths , b.paths )
				}
			}
			return
		})
		for _ , each := range same {
			left := each.snapshots
			covering := func( one Snapshot , others []Snapshot ) ( keep *Snapshot , count uint64 , cover_err error ) {
				for _ , other := range others {
					if other.Number == one.Number { continue }
					extra , ok , missing_err := missing( index , tx , one.Number , other.Number )
					if missing_err != nil {
						cover_err = missing_err
						return
					}
					if ok {
						kept := other
						keep , count = &kept , extra
						return
					}
				}
				return
			}
			// Each is held against those still left, so one of two equal ones stays.
			var needless []Snapshot
			for position := 0; position < len( left ); {
				keep , _ , cover_err := covering( left[ position ] , left )
				if cover_err != nil {
					tx_err = cover_err
					return
				}
				if keep != nil {
					needless = append( needless , left[ position ] )
					left = slices.Delete( left , position , position + 1 )
				} else {
					position++
				}
			}
			// Only now is it known which ones stay.
			for _ , snapshot := range needless {
				keep , count , cover_err := covering( snapshot , left )
				if cover_err != nil {
					tx_err = cover_err
					return
				}
				if keep != nil {
					found = append( found , Leftover{ Snapshot: snapshot , Keep: *keep , Missing: count } )
				}
			}
		}
		return
	})
	return
}

// OnlyIn is what no other snapshot of the repo has, wherever it is there.
func OnlyIn( index *Index , there map[ string ]bool , id string ) ( only Only , err error ) {
	only.Some = []string{}
	err = index.Store.Read( func( tx *db.Tx ) ( tx_err error ) {
		all , tx_err := present( index , tx , there )
		if tx_err != nil { return }
		at := slices.IndexFunc( all , func( one Snapshot ) ( result bool ) {
			result = one.ID == id
			return
		})
		if at < 0 {
			tx_err = refusal.NotFound( "no such snapshot" )
			return
		}
		own := all[ at ].Number
		others := map[ uint32 ]bool{}
		for _ , one := range all {
			if one.Number != own { others[ one.Number ] = true }
		}
		is_elsewhere := func( runs Runs ) ( result bool ) {
			result = runs.Any( func( number uint32 ) ( inside bool ) {
				inside = others[ number ]
				return
			})
			return
		}
		folders := []string{ "/" }
		for len( folders ) > 0 {
			folder := folders[ len( folders ) - 1 ]
			folders = folders[ :len( folders ) - 1 ]
			children , folder_err := index.Folder( tx , folder )
			if folder_err != nil {
				tx_err = folder_err
				return
			}
			for _ , child := range children {
				version := versionOf( child , own )
				if version == nil || is_elsewhere( version.Runs ) { continue }
				path := Join( folder , child.Name )
				if version.Kind == KindFolder {
					folders = append( folders , path )
					continue
				}
				// An empty file has no content to lose.
				if version.Content == nil { continue }
				places , places_err := index.places( tx , *version.Content )
				if places_err != nil {
					tx_err = places_err
					return
				}
				if slices.ContainsFunc( places , func( one place ) ( result bool ) {
					result = is_elsewhere( one.Runs )
					return
				}) {
					continue
				}
				only.Files++
				only.Bytes += version.Size
				if len( only.Some ) < namedFiles {
					only.Some = append( only.Some , path )
				}
			}
		}
		return
	})
	return
}

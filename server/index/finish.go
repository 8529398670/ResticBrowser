package index

import (
	cmp "cmp"
	atomic "sync/atomic"
	bytes "bytes"
	hex "encoding/hex"
	slices "slices"
	time "time"

	db "resticbrowser/server/db"
	encryption "resticbrowser/server/encryption"
)

// What is worked out once after a scan, so no page has to wait for it: the rows
// search walks, the duplicates, and which files moved where.

// groups is how many groups of duplicates are kept, and places how many places
// of each.
const (
	groups = 2000
	placesKept = 50
	// worthListing: files smaller than this are not worth listing as duplicates.
	worthListing uint64 = 1024
	movesAtOnce = 5000
)

// finish works out what a scan leaves to be worked out, and marks the index
// as finished. start is when the scan began.
func finish( index *Index , start time.Time , stop *atomic.Bool ) ( err error ) {
	var snapshots []Snapshot
	err = index.Store.Read( func( tx *db.Tx ) ( tx_err error ) {
		snapshots , tx_err = index.Snapshots( tx )
		return
	})
	if err != nil { return }
	current := map[ uint32 ]bool{}
	for _ , number := range Latest( snapshots , int64( 1 << 63 - 1 ) ) { current[ number ] = true }
	files , folders , err := nameRows( index , stop )
	if err != nil { return }
	moves := map[ string ]string{}
	duplicates := []Duplicate{}
	for first := 0; first <= 255; first++ {
		if stop.Load() {
			err = errStopped
			return
		}
		err = index.Store.Read( func( tx *db.Tx ) ( tx_err error ) {
			rows , tx_err := entriesFrom[ place ]( tx , db.BucketResticContent , []byte{ byte( first ) } )
			if tx_err != nil { return }
			// The rows are in key order, so the places of one content follow each other.
			for from := 0; from < len( rows ); {
				to := from + 1
				for to < len( rows ) && bytes.Equal( rows[ to ].Key[ :16 ] , rows[ from ].Key[ :16 ] ) { to++ }
				if to - from > 1 {
					places := make( []place , 0 , to - from )
					for _ , row := range rows[ from:to ] { places = append( places , row.Value ) }
					if found := duplicate( places , current ) ; found != nil {
						duplicates = append( duplicates , *found )
					}
					if tx_err = findMoves( index , tx , hex.EncodeToString( rows[ from ].Key[ :16 ] ) , places , snapshots , current , moves ) ; tx_err != nil { return }
				}
				from = to
			}
			return
		})
		if err != nil { return }
		slices.SortStableFunc( duplicates , func( a Duplicate , b Duplicate ) ( order int ) {
			order = cmp.Compare( b.Waste() , a.Waste() )
			return
		})
		if len( duplicates ) > groups { duplicates = duplicates[ :groups ] }
	}
	if err = writeMoves( index , moves ) ; err != nil { return }
	err = index.Store.Write( func( tx *db.Tx ) ( tx_err error ) {
		if tx_err = tx.Put( db.BucketResticFacts , []byte( "duplicates" ) , duplicates ) ; tx_err != nil { return }
		totals := Totals{
			Files: files ,
			Folders: folders ,
			ScanSeconds: uint64( time.Since( start ) / time.Second ) ,
			ScannedAt: time.Now().Unix() ,
			Finished: true ,
		}
		tx_err = tx.Put( db.BucketResticFacts , []byte( "totals" ) , totals )
		return
	})
	return
}

// nameRows makes the rows search walks, and counts what is in them.
func nameRows( index *Index , stop *atomic.Bool ) ( files uint64 , folders uint64 , err error ) {
	var blocks uint32
	var rows []nameRow
	put := func( rows []nameRow , block uint32 ) ( put_err error ) {
		put_err = index.Store.Write( func( tx *db.Tx ) ( tx_err error ) {
			tx_err = tx.Put( db.BucketResticNames , encryption.Uint64ToBytes( uint64( block ) ) , rows )
			return
		})
		return
	}
	for first := 0; first <= 255; first++ {
		if stop.Load() {
			err = errStopped
			return
		}
		var parts []Entry[ folderPart ]
		err = index.Store.Read( func( tx *db.Tx ) ( tx_err error ) {
			parts , tx_err = entriesFrom[ folderPart ]( tx , db.BucketResticFolders , []byte{ byte( first ) } )
			return
		})
		if err != nil { return }
		for _ , part := range parts {
			for _ , child := range part.Value.Children {
				is_folder := child.IsFolder()
				if is_folder { folders++ } else { files++ }
				rows = append( rows , nameRow{ Path: Join( part.Value.Path , child.Name ) , IsFolder: is_folder } )
			}
			if len( rows ) >= PART {
				taken := rows
				rows = nil
				if err = put( taken , blocks ) ; err != nil { return }
				blocks++
			}
		}
	}
	if len( rows ) > 0 {
		if err = put( rows , blocks ) ; err != nil { return }
		blocks++
	}
	err = index.Store.Write( func( tx *db.Tx ) ( tx_err error ) {
		before , tx_err := get[ uint32 ]( tx , db.BucketResticFacts , []byte( "name-blocks" ) )
		if tx_err != nil { return }
		if before != nil {
			for left := blocks; left < *before; left++ {
				if tx_err = tx.Delete( db.BucketResticNames , encryption.Uint64ToBytes( uint64( left ) ) ) ; tx_err != nil { return }
			}
		}
		tx_err = tx.Put( db.BucketResticFacts , []byte( "name-blocks" ) , blocks )
		return
	})
	return
}

// duplicate is a group of places of one content as a duplicate, or nil when
// it is too small, or when fewer than two are in the latest snapshots.
func duplicate( places []place , current map[ uint32 ]bool ) ( found *Duplicate ) {
	size := places[ 0 ].Size
	if size < worthListing { return }
	paths := []string{}
	for _ , one := range places {
		if one.Runs.Any( func( number uint32 ) ( is bool ) {
			is = current[ number ]
			return
		}) {
			paths = append( paths , one.Path )
		}
	}
	count := uint64( len( paths ) )
	slices.Sort( paths )
	if len( paths ) > placesKept { paths = paths[ :placesKept ] }
	if count > 1 {
		found = &Duplicate{ Size: size , Count: count , Paths: paths }
	}
	return
}

// findMoves finds the files that moved. A file moved when it is gone from where
// it was, and the same content first turned up somewhere else in a later
// snapshot. A copy that was already there is a copy.
func findMoves( index *Index , tx *db.Tx , content string , places []place , snapshots []Snapshot , current map[ uint32 ]bool , moves map[ string ]string ) ( err error ) {
	times := map[ uint32 ]int64{}
	for _ , snapshot := range snapshots {
		if snapshot.Ready { times[ snapshot.Number ] = snapshot.Time }
	}
	// timeOf is the first and the last time a place had the content.
	timeOf := func( one place ) ( first int64 , last int64 , ok bool ) {
		for number := range one.Runs.All() {
			at , known := times[ number ]
			if known == false { continue }
			if ok == false || at < first { first = at }
			if ok == false || at > last { last = at }
			ok = true
		}
		return
	}
	for _ , gone := range places {
		if gone.Runs.Any( func( number uint32 ) ( is bool ) {
			is = current[ number ]
			return
		}) {
			continue
		}
		_ , last , ok := timeOf( gone )
		if ok == false { continue }
		_ , name , _ := Split( gone.Path )
		var next *place
		var next_first int64
		var next_keeps bool
		for at := range places {
			candidate := &places[ at ]
			if candidate.Path == gone.Path { continue }
			first , _ , seen := timeOf( *candidate )
			if seen == false || first <= last { continue }
			_ , other , has_name := Split( candidate.Path )
			keeps_name := has_name && other == name
			// The smallest of ( first , not keeping the name , path ): the first of equals.
			better := next == nil
			if next != nil {
				switch {
				case first != next_first:
					better = first < next_first
				case keeps_name != next_keeps:
					better = keeps_name
				default:
					better = candidate.Path < next.Path
				}
			}
			if better {
				next , next_first , next_keeps = candidate , first , keeps_name
			}
		}
		if next == nil { continue }
		// Only what the file held last says where it went: an older content
		// that turns up elsewhere is someone else's copy.
		children , at_err := index.At( tx , gone.Path )
		if at_err != nil {
			err = at_err
			return
		}
		held_last := false
		for _ , child := range children {
			var newest *Version
			var newest_last int64
			for at := range child.Versions {
				version := &child.Versions[ at ]
				var last_seen int64
				seen := false
				for number := range version.Runs.All() {
					if when , known := times[ number ] ; known && ( seen == false || when > last_seen ) {
						last_seen , seen = when , true
					}
				}
				// Of equal ones the last wins, as max_by_key does.
				if seen && ( newest == nil || last_seen >= newest_last ) {
					newest , newest_last = version , last_seen
				}
			}
			if newest != nil && newest.Content != nil && *newest.Content == content {
				held_last = true
				break
			}
		}
		if held_last {
			moves[ gone.Path ] = next.Path
		}
	}
	return
}

// writeMoves writes where files went, and where they came from.
func writeMoves( index *Index , moves map[ string ]string ) ( err error ) {
	records := map[ string ]*Moved{}
	record := func( path string ) ( moved *Moved ) {
		if records[ path ] == nil { records[ path ] = &Moved{ From: []string{} } }
		moved = records[ path ]
		return
	}
	for start := range moves {
		// A file that moved twice is where it is now.
		end := start
		passed := map[ string ]bool{}
		for {
			next , ok := moves[ end ]
			if ok == false { break }
			if passed[ end ] { break }
			passed[ end ] = true
			end = next
		}
		if _ , more := moves[ end ] ; end == start || more { continue }
		to := end
		record( start ).To = &to
		record( end ).From = append( record( end ).From , start )
	}
	err = index.Store.Write( func( tx *db.Tx ) ( tx_err error ) {
		keys , tx_err := keysFrom( tx , db.BucketResticMoves , nil )
		if tx_err != nil { return }
		for _ , key := range keys {
			if tx_err = tx.Delete( db.BucketResticMoves , key ) ; tx_err != nil { return }
		}
		return
	})
	if err != nil { return }
	paths := make( []string , 0 , len( records ) )
	for path , moved := range records {
		slices.Sort( moved.From )
		paths = append( paths , path )
	}
	slices.Sort( paths )
	for from := 0; from < len( paths ); from += movesAtOnce {
		some := paths[ from:min( from + movesAtOnce , len( paths ) ) ]
		err = index.Store.Write( func( tx *db.Tx ) ( tx_err error ) {
			for _ , path := range some {
				if tx_err = tx.Put( db.BucketResticMoves , index.key( path ) , records[ path ] ) ; tx_err != nil { return }
			}
			return
		})
		if err != nil { return }
	}
	return
}

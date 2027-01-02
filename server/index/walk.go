package index

import (
	bytes "bytes"
	errors "errors"

	db "resticbrowser/server/db"
)

// Walks over the records whose key starts with a prefix. An index is made of
// such walks: all the parts of a folder, all the places of a content.

// Entry is one record with its key.
type Entry[ T any ] struct {
	Key   []byte
	Value T
}

// entriesFrom is every record of a bucket whose key starts with prefix, with
// its key, in key order. The records are decoded before it answers, so a
// caller may write to the bucket it has walked.
func entriesFrom[ T any ]( tx *db.Tx , bucket string , prefix []byte ) ( found []Entry[ T ] , err error ) {
	err = tx.WalkFrom( bucket , prefix , func( key []byte , decode func( out any ) error ) ( err error ) {
		entry := Entry[ T ]{ Key: bytes.Clone( key ) }
		if err = decode( &entry.Value ); err != nil { return }
		found = append( found , entry )
		return
	})
	return
}

// countFrom is how many records of a bucket have a key that starts with
// prefix, without reading any of them.
func countFrom( tx *db.Tx , bucket string , prefix []byte ) ( count int , err error ) {
	err = tx.WalkFrom( bucket , prefix , func( _ []byte , _ func( out any ) error ) error {
		count++
		return nil
	})
	return
}

// keysFrom is the keys of a bucket that start with prefix.
func keysFrom( tx *db.Tx , bucket string , prefix []byte ) ( keys [][]byte , err error ) {
	err = tx.WalkFrom( bucket , prefix , func( key []byte , _ func( out any ) error ) error {
		keys = append( keys , bytes.Clone( key ) )
		return nil
	})
	return
}

// get is a record, or nil when there is none.
func get[ T any ]( tx *db.Tx , bucket string , key []byte ) ( found *T , err error ) {
	var record T
	err = tx.Get( bucket , key , &record )
	if errors.Is( err , db.ErrNotFound ) {
		err = nil
		return
	}
	if err != nil { return }
	found = &record
	return
}

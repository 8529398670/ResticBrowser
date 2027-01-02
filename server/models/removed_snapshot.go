package models

import (
	json "encoding/json"
	sort "sort"
	time "time"

	db "resticbrowser/server/db"
	refusal "resticbrowser/server/refusal"
)

// Snapshots that were taken off a repo's list. Their files are still in the
// repo until somebody prunes it, so with what is kept here each can be put
// back. All of it is in control.db.

// RemovedSnapshot is one that was taken off a list.
type RemovedSnapshot struct {
	ID string `json:"id"`
	// Fingerprint is of the repo it was in, whatever that is called now.
	Fingerprint string `json:"fingerprint"`
	Snapshot    string `json:"snapshot"`
	// Content is the snapshot's file as the repo had it, in hex.
	Content string `json:"content"`
	// Tree is the top of its folders, to see whether they are still there.
	Tree string `json:"tree"`
	// Time is in milliseconds since 1970.
	Time      int64      `json:"time"`
	Host      string     `json:"host"`
	Paths     []string   `json:"paths"`
	Tags      []string   `json:"tags"`
	RemovedAt *time.Time `json:"removed_at"`
}

// MarshalJSON writes the lists as lists, never null.
func ( one RemovedSnapshot ) MarshalJSON() ( raw []byte , err error ) {
	type plain RemovedSnapshot
	one.Paths = nonNil( one.Paths )
	one.Tags = nonNil( one.Tags )
	raw , err = json.Marshal( plain( one ) )
	return
}

// ListRemovedSnapshots is every one, the last removed first.
func ListRemovedSnapshots( tx *db.Tx ) ( all []*RemovedSnapshot , err error ) {
	all , err = listRecords[ RemovedSnapshot ]( tx , db.BucketRemovedSnapshots )
	if err != nil { return }
	sort.SliceStable( all , func( i int , j int ) bool {
		if order := compareTimes( all[ j ].RemovedAt , all[ i ].RemovedAt ); order != 0 { return order < 0 }
		return all[ j ].ID < all[ i ].ID
	})
	return
}

func GetRemovedSnapshot( tx *db.Tx , id string ) ( one *RemovedSnapshot , err error ) {
	one , err = getRecord[ RemovedSnapshot ]( tx , db.BucketRemovedSnapshots , []byte( id ) )
	if err == nil && one == nil { err = refusal.NotFound( "no such removed snapshot" ) }
	return
}

// AddRemovedSnapshot keeps one, in place of an older record of the same snapshot.
func AddRemovedSnapshot( tx *db.Tx , one *RemovedSnapshot ) ( added *RemovedSnapshot , err error ) {
	all , err := ListRemovedSnapshots( tx )
	if err != nil { return }
	for _ , old := range all {
		if old.Fingerprint == one.Fingerprint && old.Snapshot == one.Snapshot {
			if err = RemoveRemovedSnapshot( tx , old.ID ); err != nil { return }
		}
	}
	kept := *one
	kept.ID = randomToken( 9 )
	kept.RemovedAt = timePointer( nowUTC() )
	if err = tx.Put( db.BucketRemovedSnapshots , []byte( kept.ID ) , &kept ); err != nil { return }
	added = &kept
	return
}

func RemoveRemovedSnapshot( tx *db.Tx , id string ) ( err error ) {
	err = tx.Delete( db.BucketRemovedSnapshots , []byte( id ) )
	return
}

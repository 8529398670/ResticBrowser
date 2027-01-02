package models

import (
	testing "testing"

	db "resticbrowser/server/db"
)

func TestARemovedSnapshotReplacesAnOlderRecordOfTheSame( t *testing.T ) {
	store := testStore( t )
	var first , second , other *RemovedSnapshot
	inWrite( t , store , func( tx *db.Tx ) ( err error ) {
		if first , err = AddRemovedSnapshot( tx , &RemovedSnapshot{ Fingerprint: "f" , Snapshot: "s1" , Paths: []string{ "/a" } } ); err != nil { return }
		if other , err = AddRemovedSnapshot( tx , &RemovedSnapshot{ Fingerprint: "g" , Snapshot: "s1" } ); err != nil { return }
		second , err = AddRemovedSnapshot( tx , &RemovedSnapshot{ Fingerprint: "f" , Snapshot: "s1" } )
		return
	})
	if first.ID == second.ID || first.RemovedAt == nil { t.Fatalf( "%+v %+v" , first , second ) }
	store.Read( func( tx *db.Tx ) error {
		all , err := ListRemovedSnapshots( tx )
		if err != nil || len( all ) != 2 { t.Fatalf( "%v %v" , all , err ) }
		// The last removed first.
		if all[ 0 ].ID != second.ID || all[ 1 ].ID != other.ID { t.Errorf( "order %s %s" , all[ 0 ].ID , all[ 1 ].ID ) }
		_ , err = GetRemovedSnapshot( tx , first.ID )
		mustRefuse( t , err , 404 )
		if got , err := GetRemovedSnapshot( tx , second.ID ); err != nil || got.Snapshot != "s1" { t.Errorf( "%v %v" , got , err ) }
		return nil
	})
	inWrite( t , store , func( tx *db.Tx ) error { return RemoveRemovedSnapshot( tx , second.ID ) } )
}

func TestARemovedSnapshotRoundTripsAsSerdeWritesIt( t *testing.T ) {
	roundTrip( t , `{"id":"x","fingerprint":"f","snapshot":"s","content":"00ff","tree":"t","time":-1700000000123,"host":"h","paths":["/a"],"tags":[],"removed_at":"2026-07-01T06:00:00Z"}` , &RemovedSnapshot{} )
	defaults( t , `{"id":"","fingerprint":"","snapshot":"","content":"","tree":"","time":0,"host":"","paths":[],"tags":[],"removed_at":null}` , &RemovedSnapshot{} )
}

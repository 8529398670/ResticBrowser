package models

import (
	fmt "fmt"
	testing "testing"

	db "resticbrowser/server/db"
)

func TestASavedRemoteKeepsItsSectionSealed( t *testing.T ) {
	store := testStore( t )
	inWrite( t , store , func( tx *db.Tx ) error { return SaveRemote( tx , "GDrive" , "[gdrive]\ntoken = x" , "backups" , true ) } )
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { return SaveRemote( tx , "gdrive" , "" , "" , true ) } ) , 409 )
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { return SaveRemote( tx , "other" , "" , "" , false ) } ) , 404 )
	var first *SavedRemote
	store.Read( func( tx *db.Tx ) error {
		all , err := ListRemotes( tx )
		if err != nil || len( all ) != 1 || all[ 0 ].Section != "[gdrive]\ntoken = x" || all[ 0 ].Root != "backups" || all[ 0 ].CreatedAt == nil { t.Fatalf( "%v %v" , all , err ) }
		first = all[ 0 ]
		stored := &SavedRemote{}
		if err = tx.Get( db.BucketRemotes , []byte( "gdrive" ) , stored ); err != nil || stored.Section == first.Section { t.Errorf( "not sealed: %v %v" , stored , err ) }
		return nil
	})
	inWrite( t , store , func( tx *db.Tx ) error { return SaveRemote( tx , "gdrive" , "[gdrive]\ntoken = y" , "" , false ) } )
	store.Read( func( tx *db.Tx ) error {
		all , _ := ListRemotes( tx )
		if all[ 0 ].Section != "[gdrive]\ntoken = y" || all[ 0 ].Name != "gdrive" || all[ 0 ].CreatedAt.Equal( *first.CreatedAt ) == false { t.Errorf( "%+v" , all[ 0 ] ) }
		return nil
	})
	inWrite( t , store , func( tx *db.Tx ) error {
		for at := 1; at < MostRemotes; at++ {
			if err := SaveRemote( tx , fmt.Sprintf( "r%d" , at ) , "s" , "" , true ); err != nil { return err }
		}
		return nil
	})
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { return SaveRemote( tx , "one-too-many" , "s" , "" , true ) } ) , 409 )
	inWrite( t , store , func( tx *db.Tx ) error { return RemoveRemote( tx , "GDRIVE" ) } )
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { return RemoveRemote( tx , "gdrive" ) } ) , 404 )
}

func TestASavedRemoteRoundTripsAsSerdeWritesIt( t *testing.T ) {
	roundTrip( t , `{"name":"gdrive","section":"c2VhbGVk","root":"backups","created_at":"2026-07-01T06:00:00Z"}` , &SavedRemote{} )
	defaults( t , `{"name":"","section":"","root":"","created_at":null}` , &SavedRemote{} )
}

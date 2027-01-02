package models

import (
	strings "strings"
	testing "testing"

	db "resticbrowser/server/db"
	places "resticbrowser/server/places"
)

func TestASavedRepoKeepsItsPasswordSealedAndIsFoundByAnyCase( t *testing.T ) {
	store := testStore( t )
	inWrite( t , store , func( tx *db.Tx ) error {
		if err := SaveResticRepo( tx , &SavedRepo{ Name: "Photos" , Path: "1/photos" , CreatedAt: at( "2026-01-02T00:00:00Z" ) } , "hunter2" ); err != nil { return err }
		return SaveResticRepo( tx , &SavedRepo{ Name: "Archive" , Remote: "nas" , CreatedAt: at( "2026-01-01T00:00:00Z" ) } , "secret" )
	})
	store.Read( func( tx *db.Tx ) error {
		all , err := ListResticRepos( tx )
		if err != nil || len( all ) != 2 || all[ 0 ].Repo.Name != "Archive" || all[ 0 ].Password != "secret" || all[ 1 ].Password != "hunter2" { t.Fatalf( "%v %v" , all , err ) }
		if all[ 1 ].Repo.Password == "hunter2" || strings.Contains( all[ 1 ].Repo.Password , "hunter2" ) { t.Error( "the password is not sealed" ) }
		stored := &SavedRepo{}
		if err = tx.Get( db.BucketResticRepos , []byte( "photos" ) , stored ); err != nil || stored.Name != "Photos" { t.Errorf( "key: %v %v" , stored , err ) }
		return nil
	})
	inWrite( t , store , func( tx *db.Tx ) error {
		if err := SetResticRepoPassword( tx , "PHOTOS" , "changed" ); err != nil { return err }
		if err := SetResticRepoAcceptsBackups( tx , "photos" , true ); err != nil { return err }
		if err := SetResticRepoPlace( tx , "photos" , &places.Place{ Remote: "nas" , Path: "x" , Drive: places.Drive{ Label: "L" } } ); err != nil { return err }
		if err := SetResticRepoPlace( tx , "nobody" , &places.Place{} ); err != nil { return err }
		return ChangeResticRepoKept( tx , "photos" , func( kept *[]places.Place ) { *kept = append( *kept , places.Place{ Remote: "far" , Path: "old" } ) } )
	})
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { return SetResticRepoPassword( tx , "nobody" , "x" ) } ) , 404 )
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { return SetResticRepoAcceptsBackups( tx , "nobody" , true ) } ) , 404 )
	store.Read( func( tx *db.Tx ) error {
		all , _ := ListResticRepos( tx )
		photos := all[ 1 ]
		if photos.Password != "changed" || photos.Repo.AcceptsBackups == false || photos.Repo.Remote != "nas" || photos.Repo.Drive.Label != "L" || len( photos.Repo.Kept ) != 1 { t.Errorf( "%+v %+v" , photos , photos.Repo )  }
		mustRefuse( t , CheckResticRepoRemoteFree( tx , "nas" ) , 409 )
		mustRefuse( t , CheckResticRepoRemoteFree( tx , "far" ) , 409 )
		if err := CheckResticRepoRemoteFree( tx , "other" ); err != nil { t.Error( err ) }
		return nil
	})
	inWrite( t , store , func( tx *db.Tx ) error { return RemoveResticRepo( tx , "Photos" ) } )
	store.Read( func( tx *db.Tx ) error {
		all , _ := ListResticRepos( tx )
		if len( all ) != 1 { t.Errorf( "%d repos" , len( all ) ) }
		return nil
	})
}

func TestNamesAreKeysInLowerCaseAsRustMakesThem( t *testing.T ) {
	for name , key := range map[ string ]string{ "Photos" : "photos" , "ΟΔΟΣ" : "οδος" , "ΑΣ Β" : "ας β" , "Σ" : "σ" , "İx" : "i\u0307x" , "Straße" : "straße" } {
		if got := lowerKey( name ); got != key { t.Errorf( "%q became %q, not %q" , name , got , key ) }
	}
}

func TestASavedRepoRoundTripsAsSerdeWritesIt( t *testing.T ) {
	roundTrip( t , `{"name":"Photos","remote":"","path":"1/backups/photos","fingerprint":"ab12","view":"merged","missing_files":"grey","password":"c2VhbGVk","accepts_backups":true,"drive":{"device":"/dev/sdb2","label":"Backup","model":"Elements","connection":"usb","filesystem":"ext4","uuid":"1234"},"kept":[{"remote":"nas","path":"old/photos","inside":"","drive":{"device":"","label":"","model":"","connection":"","filesystem":"","uuid":""}}],"created_at":"2026-07-01T06:00:00.123456789Z"}` , &SavedRepo{} )
	defaults( t , `{"name":"","remote":"","path":"","fingerprint":"","view":"","missing_files":"","password":"","accepts_backups":false,"drive":{"device":"","label":"","model":"","connection":"","filesystem":"","uuid":""},"kept":[],"created_at":null}` , &SavedRepo{} )
}

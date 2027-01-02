package models

import (
	testing "testing"
	time "time"

	db "resticbrowser/server/db"
)

func at( text string ) ( moment *time.Time ) {
	parsed , err := time.Parse( time.RFC3339Nano , text )
	if err != nil { panic( err ) }
	parsed = parsed.UTC()
	moment = &parsed
	return
}

func sameTime( a *time.Time , b *time.Time ) ( same bool ) {
	same = compareTimes( a , b ) == 0
	return
}

func text( value string ) ( pointer *string ) {
	pointer = &value
	return
}

func TestADailyImportIsDueByTheClockOfItsZone( t *testing.T ) {
	one := &Import{ At: text( "03:00" ) , Zone: "America/New_York" , State: StateDone , StartedAt: at( "2026-07-01T06:00:00Z" ) }
	// 02:00 there, so it is due that night, an hour later.
	if got := one.Next(); sameTime( got , at( "2026-07-01T07:00:00Z" ) ) == false { t.Fatalf( "next %v" , got ) }
	one.StartedAt = one.Next()
	if got := one.Next(); sameTime( got , at( "2026-07-02T07:00:00Z" ) ) == false { t.Fatalf( "next %v" , got ) }
	if one.IsDue() == false { t.Error( "not due" ) }
	one.Paused = true
	if one.IsDue() { t.Error( "a paused one is due" ) }
	// An hour that the clocks skip.
	one.Paused = false
	one.At , one.StartedAt = text( "02:30" ) , at( "2026-03-08T05:00:00Z" )
	if got := one.Next(); sameTime( got , at( "2026-03-08T07:30:00Z" ) ) == false { t.Fatalf( "skipped hour: %v" , got ) }
	one.At = nil
	if one.IsDue() { t.Error( "one with no time is due" ) }
}

func TestAnHourThatTheClocksShowTwiceIsTheFirst( t *testing.T ) {
	// 01:30 happens at 05:30Z and again at 06:30Z on 2026-11-01 in New York.
	got := nextDay( "01:30" , "America/New_York" , *at( "2026-11-01T04:00:00Z" ) )
	if sameTime( got , at( "2026-11-01T05:30:00Z" ) ) == false { t.Errorf( "got %v" , got ) }
	// A zone that is not known is UTC, and so is none.
	for _ , zone := range []string{ "" , "Nowhere/Land" , "Local" } {
		if got := nextDay( "06:00" , zone , *at( "2026-07-01T05:00:00Z" ) ); sameTime( got , at( "2026-07-01T06:00:00Z" ) ) == false { t.Errorf( "%q: %v" , zone , got ) }
	}
	if nextDay( "24:00" , "" , time.Now() ) != nil || nextDay( "6:00" , "" , time.Now() ) != nil { t.Error( "a bad clock has a next day" ) }
}

func TestAnImportThatWaitsIsNotTriedAtOnce( t *testing.T ) {
	later := time.Now().UTC().Add( 5 * time.Minute )
	one := &Import{ State: StateWaiting , RetryAt: &later }
	if one.IsDue() { t.Error( "due before its time" ) }
	one.RetryAt = nil
	if one.IsDue() == false { t.Error( "not due" ) }
}

func TestAnImportRoundTripsAsSerdeWritesIt( t *testing.T ) {
	roundTrip( t , `{"id":"a1","name":"Photos","remote":"gdrive","folder":"Photos","place":{"remote":"","path":"1/in","inside":"/in/","drive":{"device":"/dev/sdb2","label":"L","model":"M","connection":"usb","filesystem":"ext4","uuid":"u"}},"repo":"main","put":"/gdrive/Photos","excludes":["*.tmp"],"skip":["os"],"rename":true,"at":"03:00","zone":"America/New_York","paused":false,"state":"waiting","problem":"","retry_at":"2026-07-01T06:00:00.123456789Z","held":"","files":3,"bytes":18446744073709551615,"written":2,"skipped":[{"path":"/a","problem":"gone"}],"skipped_count":1,"renamed":0,"snapshot":"abc","unchanged":false,"created_at":"2026-07-01T06:00:00Z","started_at":"2026-07-01T06:00:00Z","ended_at":null,"last_success":null}` , &Import{} )
	defaults( t , `{"id":"","name":"","remote":"","folder":"","place":{"remote":"","path":"","inside":"","drive":{"device":"","label":"","model":"","connection":"","filesystem":"","uuid":""}},"repo":"","put":"","excludes":[],"skip":[],"rename":false,"at":null,"zone":"","paused":false,"state":"running","problem":"","retry_at":null,"held":"","files":0,"bytes":0,"written":0,"skipped":[],"skipped_count":0,"renamed":0,"snapshot":"","unchanged":false,"created_at":null,"started_at":null,"ended_at":null,"last_success":null}` , &Import{} )
}

func TestImportSizesAreTuplesByPath( t *testing.T ) {
	roundTrip( t , `{"a/doc":[1700000000,42],"b":[-5,0]}` , &ImportSizes{} )
	store := testStore( t )
	inWrite( t , store , func( tx *db.Tx ) error { return SaveImportSizes( tx , "i" , ImportSizes{ "x": ImportSize{ Date: 7 , Size: 9 } } ) } )
	store.Read( func( tx *db.Tx ) error {
		sizes , err := GetImportSizes( tx , "i" )
		if err != nil || sizes[ "x" ] != ( ImportSize{ Date: 7 , Size: 9 } ) { t.Errorf( "%v %v" , sizes , err ) }
		none , err := GetImportSizes( tx , "other" )
		if err != nil || none == nil || len( none ) != 0 { t.Errorf( "%v %v" , none , err ) }
		return nil
	})
}

func TestAnImportIsAddedAndRemoved( t *testing.T ) {
	store := testStore( t )
	var added *Import
	inWrite( t , store , func( tx *db.Tx ) ( err error ) {
		added , err = AddImport( tx , &Import{ Name: "a" , Repo: "main" , Remote: "gdrive" , State: StateDone , Files: 9 } )
		return
	})
	if added.ID == "" || added.State != StateRunning || added.Files != 0 || added.CreatedAt == nil || added.StartedAt == nil { t.Fatalf( "%+v" , added )  }
	store.Read( func( tx *db.Tx ) error {
		mustRefuse( t , CheckImportRepoFree( tx , "main" ) , 409 )
		mustRefuse( t , CheckImportRemoteFree( tx , "gdrive" ) , 409 )
		if CheckImportRepoFree( tx , "other" ) != nil || CheckImportRemoteFree( tx , "other" ) != nil { t.Error( "free was refused" ) }
		return nil
	})
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { return RemoveImport( tx , added.ID ) } ) , 409 )
	inWrite( t , store , func( tx *db.Tx ) error {
		if _ , err := ChangeImport( tx , added.ID , func( one *Import ) error { one.State = StateDone ; return nil } ); err != nil { return err }
		if err := SaveImportSizes( tx , added.ID , ImportSizes{ "x": ImportSize{} } ); err != nil { return err }
		return RemoveImport( tx , added.ID )
	})
	store.Read( func( tx *db.Tx ) error {
		mustRefuse( t , func() error { _ , err := GetImport( tx , added.ID ) ; return err }() , 404 )
		if sizes , _ := GetImportSizes( tx , added.ID ); len( sizes ) != 0 { t.Error( "its sizes stayed" ) }
		return nil
	})
}

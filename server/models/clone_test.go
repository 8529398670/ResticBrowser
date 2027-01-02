package models

import (
	testing "testing"
	time "time"

	db "resticbrowser/server/db"
	places "resticbrowser/server/places"
)

func TestAClonePerFolderAndOnlyWhenItIsStopped( t *testing.T ) {
	store := testStore( t )
	var first *RepoClone
	inWrite( t , store , func( tx *db.Tx ) ( err error ) {
		first , err = AddClone( tx , &RepoClone{ Repo: "main" , To: places.Place{ Remote: "nas" , Path: "backups/main" } , State: StateDone , SentFiles: 4 } )
		return
	})
	if first.ID == "" || first.State != StateRunning || first.SentFiles != 0 || first.CreatedAt == nil || first.StartedAt == nil { t.Fatalf( "%+v" , first ) }
	err := store.Write( func( tx *db.Tx ) error { _ , err := AddClone( tx , &RepoClone{ Repo: "other" , To: places.Place{ Remote: "nas" , Path: "backups/main" } } ) ; return err } )
	mustRefuse( t , err , 409 )
	if err == nil || err.Error() != "there is a clone in that folder already" { t.Errorf( "%v" , err ) }
	store.Read( func( tx *db.Tx ) error {
		mustRefuse( t , CheckCloneRemoteFree( tx , "nas" ) , 409 )
		if CheckCloneRemoteFree( tx , "far" ) != nil { t.Error( "far is not free" ) }
		return nil
	})
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { _ , err := RemoveClone( tx , first.ID ) ; return err } ) , 409 )
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { return ForgetCloneRepo( tx , "main" ) } ) , 409 )
	inWrite( t , store , func( tx *db.Tx ) error {
		_ , err := ChangeClone( tx , first.ID , func( one *RepoClone ) error { one.State = StateStopped ; return nil } )
		return err
	})
	inWrite( t , store , func( tx *db.Tx ) error { return ForgetCloneRepo( tx , "main" ) } )
	store.Read( func( tx *db.Tx ) error {
		all , err := ListClones( tx )
		if err != nil || len( all ) != 0 { t.Errorf( "%v %v" , all , err ) }
		_ , err = GetClone( tx , first.ID )
		mustRefuse( t , err , 404 )
		return nil
	})
}

func TestADailyCloneIsDueAfterItsTime( t *testing.T ) {
	started := time.Now().UTC().Add( -30 * time.Hour )
	one := &RepoClone{ At: text( "03:00" ) , Zone: "UTC" , State: StateDone , StartedAt: &started }
	if one.IsDue() == false { t.Error( "not due" ) }
	one.Paused = true
	if one.Next() != nil || one.IsDue() { t.Error( "a paused clone is due" ) }
	later := time.Now().UTC().Add( time.Hour )
	waiting := &RepoClone{ State: StateWaiting , RetryAt: &later }
	if waiting.IsDue() { t.Error( "one that waits is due" ) }
	waiting.Begin()
	if waiting.State != StateRunning || waiting.RetryAt != nil || waiting.IsDue() == false { t.Errorf( "%+v" , waiting ) }
	none := &RepoClone{ State: StateDone }
	if none.Next() != nil { t.Error( "a clone with no time has a next" ) }
}

func TestACloneRoundTripsAsSerdeWritesIt( t *testing.T ) {
	roundTrip( t , `{"id":"c","repo":"main","to":{"remote":"nas","path":"b","inside":"","drive":{"device":"","label":"","model":"","connection":"","filesystem":"","uuid":""}},"at":"03:00","zone":"UTC","paused":true,"state":"done","problem":"","retry_at":null,"is_whole":true,"checked":"ab","bytes":1,"sent_files":2,"sent_bytes":3,"created_at":"2026-07-01T06:00:00Z","started_at":"2026-07-01T06:00:00Z","ended_at":"2026-07-01T06:01:00Z","last_success":"2026-07-01T06:01:00Z"}` , &RepoClone{} )
	defaults( t , `{"id":"","repo":"","to":{"remote":"","path":"","inside":"","drive":{"device":"","label":"","model":"","connection":"","filesystem":"","uuid":""}},"at":null,"zone":"","paused":false,"state":"running","problem":"","retry_at":null,"is_whole":false,"checked":"","bytes":0,"sent_files":0,"sent_bytes":0,"created_at":null,"started_at":null,"ended_at":null,"last_success":null}` , &RepoClone{} )
}

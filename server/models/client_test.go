package models

import (
	strings "strings"
	testing "testing"
	time "time"

	db "resticbrowser/server/db"
	wire "resticbrowser/server/wire"
)

// linkClient links a computer as the install command does, over the older
// copy that replaces says, and answers it with its own token.
func linkClient( t *testing.T , store *db.Store , replaces string ) ( client *Client , token string ) {
	t.Helper()
	inWrite( t , store , func( tx *db.Tx ) error {
		install , _ , err := MakeClientInstall( tx , "" )
		if err != nil { return err }
		client , token , err = RegisterClient( tx , install , &wire.Register{ Hostname: "laptop.local" , System: "linux" , Replaces: replaces } )
		return err
	})
	return
}

func addClientTask( t *testing.T , store *db.Store , client *Client ) ( task *ClientTask ) {
	t.Helper()
	inWrite( t , store , func( tx *db.Tx ) ( err error ) {
		task , err = AddClientTask( tx , &ClientTask{ Client: client.ID , Name: "photos" , Repo: "one" } )
		return
	})
	return
}

func startClientRun( t *testing.T , store *db.Store , client *Client , task *ClientTask ) ( run *ClientRun , before *ClientRun ) {
	t.Helper()
	inWrite( t , store , func( tx *db.Tx ) ( err error ) {
		_ , run , before , err = StartClientRun( tx , client.ID , task.ID )
		return
	})
	return
}

func TestAnInstallTokenWorksOnce( t *testing.T ) {
	store := testStore( t )
	var token , own string
	var client *Client
	inWrite( t , store , func( tx *db.Tx ) ( err error ) { token , _ , err = MakeClientInstall( tx , "Desk" ) ; return } )
	store.Read( func( tx *db.Tx ) error { return CheckClientInstall( tx , token ) } )
	inWrite( t , store , func( tx *db.Tx ) ( err error ) { client , own , err = RegisterClient( tx , token , &wire.Register{} ) ; return } )
	if client.Name != "Desk" { t.Errorf( "name %q" , client.Name ) }
	store.Read( func( tx *db.Tx ) error {
		known , err := AuthenticateClient( tx , own )
		if err != nil || known.ID != client.ID { t.Errorf( "%v %v" , known , err ) }
		return nil
	})
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { _ , _ , err := RegisterClient( tx , token , &wire.Register{} ) ; return err } ) , 401 )
	// Neither kind of token is good for the other.
	store.Read( func( tx *db.Tx ) error {
		_ , err := AuthenticateClient( tx , token )
		mustRefuse( t , err , 401 )
		mustRefuse( t , CheckClientInstall( tx , own ) , 401 )
		return nil
	})
}

func TestAnOldInstallTokenDoesNotWork( t *testing.T ) {
	store := testStore( t )
	var token string
	inWrite( t , store , func( tx *db.Tx ) ( err error ) { token , _ , err = MakeClientInstall( tx , "" ) ; return } )
	id , _ , _ := strings.Cut( token , "." )
	inWrite( t , store , func( tx *db.Tx ) error {
		_ , err := updateRecord[ clientInstall ]( tx , db.BucketClientInstalls , []byte( id ) , func( install *clientInstall ) error {
			install.ExpiresAt = timePointer( time.Now().UTC().Add( -time.Minute ) )
			return nil
		})
		return err
	})
	store.Read( func( tx *db.Tx ) error { mustRefuse( t , CheckClientInstall( tx , token ) , 401 ) ; return nil } )
}

func TestInstallingAgainKeepsTheTasksAndEndsTheOldToken( t *testing.T ) {
	store := testStore( t )
	first , old := linkClient( t , store , "" )
	if first.Name != "laptop" { t.Errorf( "name %q" , first.Name ) }
	addClientTask( t , store , first )
	again , fresh := linkClient( t , store , old )
	if again.ID != first.ID { t.Errorf( "%s is not %s" , again.ID , first.ID ) }
	store.Read( func( tx *db.Tx ) error {
		tasks , err := ListClientTasksOf( tx , again.ID )
		if err != nil || len( tasks ) != 1 { t.Errorf( "%v %v" , tasks , err ) }
		_ , err = AuthenticateClient( tx , old )
		mustRefuse( t , err , 401 )
		if _ , err = AuthenticateClient( tx , fresh ); err != nil { t.Error( err ) }
		return nil
	})
}

func TestAnUnlinkedComputerHasNothingLeft( t *testing.T ) {
	store := testStore( t )
	client , token := linkClient( t , store , "" )
	task := addClientTask( t , store , client )
	run , _ := startClientRun( t , store , client , task )
	var open []*ClientRun
	inWrite( t , store , func( tx *db.Tx ) ( err error ) { open , err = RemoveClient( tx , client.ID ) ; return } )
	if len( open ) != 1 { t.Errorf( "%d open runs" , len( open ) ) }
	store.Read( func( tx *db.Tx ) error {
		_ , err := AuthenticateClient( tx , token )
		mustRefuse( t , err , 401 )
		_ , err = GetOpenClientRun( tx , client.ID , run.ID )
		mustRefuse( t , err , 410 )
		tasks , err := ListClientTasks( tx )
		if err != nil || len( tasks ) != 0 { t.Errorf( "%v %v" , tasks , err ) }
		return nil
	})
}

func TestAClientReachesOnlyItsOwnTasksAndRuns( t *testing.T ) {
	store := testStore( t )
	one , _ := linkClient( t , store , "" )
	two , _ := linkClient( t , store , "" )
	task := addClientTask( t , store , one )
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { _ , _ , _ , err := StartClientRun( tx , two.ID , task.ID ) ; return err } ) , 404 )
	run , _ := startClientRun( t , store , one , task )
	store.Read( func( tx *db.Tx ) error {
		_ , err := GetOpenClientRun( tx , two.ID , run.ID )
		mustRefuse( t , err , 410 )
		if _ , err = GetOpenClientRun( tx , one.ID , run.ID ); err != nil { t.Error( err ) }
		return nil
	})
}

func TestANewRunEndsTheOneBeforeAndOnlySoManyAreKept( t *testing.T ) {
	store := testStore( t )
	client , _ := linkClient( t , store , "" )
	task := addClientTask( t , store , client )
	first , before := startClientRun( t , store , client , task )
	if before != nil { t.Error( "a first run had one before it" ) }
	inWrite( t , store , func( tx *db.Tx ) error {
		return ChangeClientRun( tx , client.ID , first.ID , func( run *ClientRun ) { run.Locks = append( run.Locks , "ab" ) } )
	})
	_ , before = startClientRun( t , store , client , task )
	if before == nil || len( before.Locks ) != 1 || before.Locks[ 0 ] != "ab" { t.Fatalf( "%+v" , before ) }
	store.Read( func( tx *db.Tx ) error {
		_ , err := GetOpenClientRun( tx , client.ID , first.ID )
		mustRefuse( t , err , 410 )
		return nil
	})
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { return ChangeClientRun( tx , client.ID , first.ID , func( run *ClientRun ) {} ) } ) , 410 )
	for range clientRunsKept + 5 { startClientRun( t , store , client , task ) }
	store.Read( func( tx *db.Tx ) error {
		runs , err := ListClientRunsOf( tx , task.ID )
		if err != nil || len( runs ) != clientRunsKept { t.Errorf( "%d runs, %v" , len( runs ) , err ) }
		open , err := ListOpenClientRuns( tx )
		if err != nil || len( open ) != 1 { t.Errorf( "%d open, %v" , len( open ) , err ) }
		ended , err := getRecord[ ClientRun ]( tx , db.BucketClientRuns , []byte( first.ID ) )
		if err != nil || ended != nil && ended.Progress.State != wire.Failed { t.Errorf( "%v %v" , ended , err ) }
		return nil
	})
}

func TestOnlyARunWithASnapshotCountsAsABackup( t *testing.T ) {
	store := testStore( t )
	client , _ := linkClient( t , store , "" )
	task := addClientTask( t , store , client )
	for _ , each := range []struct{ state wire.State ; counts bool }{ { wire.Failed , false } , { wire.Cancelled , false } , { wire.Partial , true } } {
		run , _ := startClientRun( t , store , client , task )
		progress := wire.Progress{ State: each.state }
		inWrite( t , store , func( tx *db.Tx ) ( err error ) { _ , err = EndClientRun( tx , run.ID , progress ) ; return } )
		store.Read( func( tx *db.Tx ) error {
			now , err := GetClientTask( tx , client.ID , task.ID )
			if err != nil || ( now.LastSuccess != nil ) != each.counts { t.Errorf( "%s: %v %v" , each.state , now , err ) }
			return nil
		})
		mustRefuse( t , store.Write( func( tx *db.Tx ) error { _ , err := EndClientRun( tx , run.ID , progress ) ; return err } ) , 410 )
	}
}

func TestAPausedBackupStartsOnlyWhenAsked( t *testing.T ) {
	store := testStore( t )
	client , _ := linkClient( t , store , "" )
	task := addClientTask( t , store , client )
	inWrite( t , store , func( tx *db.Tx ) error {
		_ , err := ChangeClientTask( tx , client.ID , task.ID , func( task *ClientTask ) { task.Paused = true } )
		return err
	})
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { _ , _ , _ , err := StartClientRun( tx , client.ID , task.ID ) ; return err } ) , 409 )
	inWrite( t , store , func( tx *db.Tx ) error {
		_ , err := ChangeClientTask( tx , client.ID , task.ID , func( task *ClientTask ) { task.Wanted = true } )
		return err
	})
	startClientRun( t , store , client , task )
	store.Read( func( tx *db.Tx ) error {
		now , err := GetClientTask( tx , client.ID , task.ID )
		if err != nil || now.Wanted || now.LastStart == nil { t.Errorf( "%v %v" , now , err ) }
		last , err := ListLastClientRuns( tx )
		if err != nil || len( last ) != 1 { t.Errorf( "%v %v" , last , err ) }
		return nil
	})
}

func TestTheRecordsOfComputersRoundTripAsSerdeWritesThem( t *testing.T ) {
	about := `{"hostname":"laptop","system":"linux","via":"ssh","ssh_hosts":["a"],"ssh_problem":"","home":"/home/me","drives":[{"id":"d","name":"n","path":"/mnt","free_bytes":1,"total_bytes":2}],"tasks":[{"task":"t","next":null,"missing":false}]}`
	roundTrip( t , `{"id":"c1","name":"Laptop","secret_hash":"ab","created_at":"2026-07-01T06:00:00Z","last_seen":null,"ssh_host":"","about":` + about + `}` , &Client{} )
	defaults( t , `{"id":"","name":"","secret_hash":"","created_at":null,"last_seen":null,"ssh_host":"","about":{"hostname":"","system":"","via":"https","ssh_hosts":[],"ssh_problem":"","home":"","drives":[],"tasks":[]}}` , &Client{} )
	roundTrip( t , `{"id":"i","secret_hash":"h","name":"Desk","expires_at":"2026-07-01T06:00:00.25Z"}` , &clientInstall{} )
	roundTrip( t , `{"id":"t1","client":"c1","name":"photos","repo":"one","drive":"d","drive_name":"Disk","below":"x","path":"/mnt/x","excludes":["*.o"],"skip":["os"],"at":"02:30","paused":true,"wanted":false,"created_at":"2026-07-01T06:00:00Z","last_start":null,"last_success":"2026-07-01T06:00:00Z"}` , &ClientTask{} )
	defaults( t , `{"id":"","client":"","name":"","repo":"","drive":"","drive_name":"","below":"","path":"","excludes":[],"skip":[],"at":null,"paused":false,"wanted":false,"created_at":null,"last_start":null,"last_success":null}` , &ClientTask{} )
	roundTrip( t , `{"id":"r1","client":"c1","task":"t1","repo":"one","started_at":"2026-07-01T06:00:00Z","ended_at":"2026-07-01T07:00:00Z","progress":{"state":"partial","files_done":1,"files_total":2,"bytes_done":3,"bytes_total":4,"files_new":5,"files_changed":6,"bytes_added":7,"snapshot":"s","problem":"p"},"locks":["ab"],"fingerprint":"f"}` , &ClientRun{} )
	defaults( t , `{"id":"","client":"","task":"","repo":"","started_at":null,"ended_at":null,"progress":{"state":"running","files_done":0,"files_total":0,"bytes_done":0,"bytes_total":0,"files_new":0,"files_changed":0,"bytes_added":0,"snapshot":"","problem":""},"locks":[],"fingerprint":null}` , &ClientRun{} )
}

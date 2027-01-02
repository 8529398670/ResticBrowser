package models

import (
	strings "strings"
	testing "testing"
	time "time"

	db "resticbrowser/server/db"
	linkmsg "resticbrowser/server/linkmsg"
)

func otherServer( id string ) ( reach linkmsg.Reach ) {
	reach = linkmsg.Reach{ ID: id , Name: "Other" , Addresses: []string{ "192.168.1.5:32653" } }
	return
}

func TestALinkCodeWorksOnce( t *testing.T ) {
	store := testStore( t )
	var token string
	inWrite( t , store , func( tx *db.Tx ) ( err error ) { token , _ , err = MakeLinkCode( tx ) ; return } )
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { return UseLinkCode( tx , token + "x" ) } ) , 401 )
	inWrite( t , store , func( tx *db.Tx ) error { return UseLinkCode( tx , token ) } )
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { return UseLinkCode( tx , token ) } ) , 401 )
}

func TestAnOldLinkCodeDoesNotWork( t *testing.T ) {
	store := testStore( t )
	var token string
	inWrite( t , store , func( tx *db.Tx ) ( err error ) { token , _ , err = MakeLinkCode( tx ) ; return } )
	id , _ , _ := strings.Cut( token , "." )
	inWrite( t , store , func( tx *db.Tx ) error {
		_ , err := updateRecord[ linkCode ]( tx , db.BucketLinkCodes , []byte( id ) , func( code *linkCode ) error {
			code.ExpiresAt = timePointer( time.Now().UTC().Add( -time.Minute ) )
			return nil
		})
		return err
	})
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { return UseLinkCode( tx , token ) } ) , 401 )
}

func TestALinkedServerIsKnownByItsTokenUntilItIsUnlinked( t *testing.T ) {
	store := testStore( t )
	theirs , hash := MakeLinkToken( "server-one" )
	inWrite( t , store , func( tx *db.Tx ) ( err error ) { _ , err = AddLink( tx , otherServer( "server-one" ) , "ours.token" , hash ) ; return } )
	store.Read( func( tx *db.Tx ) error {
		link , err := AuthenticateLink( tx , theirs )
		if err != nil || link.ID != "server-one" { t.Errorf( "%v %v" , link , err ) }
		_ , err = AuthenticateLink( tx , "server-one.wrong" )
		mustRefuse( t , err , 401 )
		opened , err := OpenedLink( tx , "server-one" )
		if err != nil || opened.Token != "ours.token" { t.Errorf( "%v %v" , opened , err ) }
		kept , err := GetLink( tx , "server-one" )
		if err != nil || kept.Token == "ours.token" { t.Errorf( "the token is not sealed: %v %v" , kept , err ) }
		return nil
	})
	inWrite( t , store , func( tx *db.Tx ) ( err error ) { _ , err = RemoveLink( tx , "server-one" ) ; return } )
	store.Read( func( tx *db.Tx ) error {
		_ , err := AuthenticateLink( tx , theirs )
		mustRefuse( t , err , 401 )
		return nil
	})
}

func TestNobodyTakesThePlaceOfALinkedServer( t *testing.T ) {
	store := testStore( t )
	_ , hash := MakeLinkToken( "server-one" )
	inWrite( t , store , func( tx *db.Tx ) ( err error ) { _ , err = AddLink( tx , otherServer( "server-one" ) , "ours.token" , hash ) ; return } )
	err := store.Write( func( tx *db.Tx ) ( err error ) { _ , err = AddLink( tx , otherServer( "server-one" ) , "new.token" , hash ) ; return } )
	mustRefuse( t , err , 409 )
}

func TestAServerCannotChangeTheCertificateItWasLinkedWith( t *testing.T ) {
	store := testStore( t )
	_ , hash := MakeLinkToken( "server-one" )
	first := otherServer( "server-one" )
	first.Certificate = strings.Repeat( "a" , 64 )
	inWrite( t , store , func( tx *db.Tx ) ( err error ) { _ , err = AddLink( tx , first , "ours.token" , hash ) ; return } )
	second := first
	second.Certificate = strings.Repeat( "b" , 64 )
	inWrite( t , store , func( tx *db.Tx ) error { return LinkHeard( tx , "server-one" , second ) } )
	store.Read( func( tx *db.Tx ) error {
		link , err := GetLink( tx , "server-one" )
		if err != nil || link.Certificate != first.Certificate { t.Errorf( "%v %v" , link , err ) }
		return nil
	})
}

func TestARemovedRepoIsSharedWithNobody( t *testing.T ) {
	store := testStore( t )
	share := func( repo string ) Share { return Share{ Repo: repo } }
	inWrite( t , store , func( tx *db.Tx ) error {
		if _ , err := AddLink( tx , otherServer( "server-one" ) , "ours.token" , "" ); err != nil { return err }
		if err := SetLinkShares( tx , "server-one" , []Share{ share( "photos" ) , share( "music" ) } ); err != nil { return err }
		return ForgetLinkRepo( tx , "photos" )
	})
	store.Read( func( tx *db.Tx ) error {
		link , err := GetLink( tx , "server-one" )
		if err != nil || len( link.Shares ) != 1 || link.Shares[ 0 ] != share( "music" ) { t.Errorf( "%v %v" , link , err ) }
		return nil
	})
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { return SetLinkShares( tx , "nobody" , nil ) } ) , 404 )
}

func TestOnlySoundAddressesAreTakenFromAnotherServer( t *testing.T ) {
	said := otherServer( "server-one" )
	said.Addresses = []string{ "192.168.1.5:32653" , "evil.example/path" , "[::1]:80" , "10.0.0.1" }
	said.URL = "http://plain.example"
	said.Name = "a\nb"
	kept , err := CheckReach( said )
	if err != nil { t.Fatal( err ) }
	if len( kept.Addresses ) != 2 || kept.Addresses[ 0 ] != "192.168.1.5:32653" || kept.Addresses[ 1 ] != "[::1]:80" { t.Errorf( "addresses %v" , kept.Addresses ) }
	if kept.URL != "" || kept.Name != "ab" { t.Errorf( "%q %q" , kept.URL , kept.Name ) }
	bad := said
	bad.ID = "../up"
	_ , err = CheckReach( bad )
	mustRefuse( t , err , 400 )
	good := said
	good.URL = "https://host.example/"
	good.Certificate = strings.Repeat( "AB" , 32 )
	kept , err = CheckReach( good )
	if err != nil || kept.URL != "https://host.example" || kept.Certificate != strings.Repeat( "ab" , 32 ) { t.Errorf( "%+v %v" , kept , err ) }
	for _ , url := range []string{ "https://user@host.example" , "https:///x" , "ftp://host.example" , "" , "https://" + strings.Repeat( "a" , 300 ) + ".example" } {
		good.URL = url
		if kept , _ = CheckReach( good ); kept.URL != "" { t.Errorf( "%q was kept" , url ) }
	}
	empty := otherServer( "server-one" )
	empty.Name = " \t"
	if kept , _ = CheckReach( empty ); kept.Name != "Server" { t.Errorf( "name %q" , kept.Name ) }
}

func TestThisServerKeepsItsKeySealedAndTheFirstOneWins( t *testing.T ) {
	store := testStore( t )
	inWrite( t , store , func( tx *db.Tx ) error {
		own , err := GetLinkOwn( tx )
		if err != nil || own != nil { t.Errorf( "%v %v" , own , err ) }
		made , err := BecomeLinkOwn( tx , &LinkOwn{ ID: "me" , Name: "Mine" , Key: "the key" } )
		if err != nil || made.Key != "the key" { t.Errorf( "%v %v" , made , err ) }
		again , err := BecomeLinkOwn( tx , &LinkOwn{ ID: "other" , Key: "another" } )
		if err != nil || again.ID != "me" || again.Key != "the key" { t.Errorf( "%v %v" , again , err ) }
		if err = RenameLinkOwn( tx , " New\tname " ); err != nil { return err }
		own , err = GetLinkOwn( tx )
		if err != nil || own.Name != "Newname" || own.Key != "the key" { t.Errorf( "%v %v" , own , err ) }
		raw := &LinkOwn{}
		if err = tx.Get( db.BucketLinkSelf , []byte( "own" ) , raw ); err != nil || raw.Key == "the key" { t.Errorf( "not sealed: %v %v" , raw , err ) }
		return nil
	})
}

func TestAtMostSoManyServersAreLinked( t *testing.T ) {
	store := testStore( t )
	inWrite( t , store , func( tx *db.Tx ) error {
		for at := 0; at < MostLinks; at++ {
			if _ , err := AddLink( tx , otherServer( "server-" + strings.Repeat( "x" , 3 ) + string( rune( 'a' + at ) ) ) , "a.b" , "" ); err != nil { return err }
		}
		return nil
	})
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { _ , _ , err := MakeLinkCode( tx ) ; return err } ) , 409 )
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { return CheckNewLink( tx , "fresh-server" ) } ) , 409 )
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { _ , err := AddLink( tx , otherServer( "fresh-server" ) , "not a token" , "" ) ; return err } ) , 409 )
}

func TestTheRecordsOfLinksRoundTripAsSerdeWritesThem( t *testing.T ) {
	roundTrip( t , `{"id":"server-one","name":"Other","secret_hash":"ab","token":"c2Vh","addresses":["192.168.1.5:32653"],"typed":"","url":"https://x.example","certificate":"","created_at":"2026-07-01T06:00:00.5Z","last_seen":null,"shares":[{"repo":"photos","fingerprint":"f","can_add":true}]}` , &Link{} )
	defaults( t , `{"id":"","name":"","secret_hash":"","token":"","addresses":[],"typed":"","url":"","certificate":"","created_at":null,"last_seen":null,"shares":[]}` , &Link{} )
	roundTrip( t , `{"id":"i","secret_hash":"h","expires_at":"2026-07-01T06:00:00Z"}` , &linkCode{} )
	defaults( t , `{"id":"","secret_hash":"","expires_at":null}` , &linkCode{} )
	roundTrip( t , `{"id":"me","name":"","certificate":"Zm9v","key":"c2Vh"}` , &LinkOwn{} )
	roundTrip( t , `{"repo":"r","fingerprint":"","can_add":false}` , &Share{} )
}

package models

import (
	bytes "bytes"
	json "encoding/json"
	strings "strings"
	testing "testing"

	db "resticbrowser/server/db"
	encryption "resticbrowser/server/encryption"
)

func TestSettingsSavedBeforeThereWereStylesStillLoad( t *testing.T ) {
	old := `{"repos":[],"layout":"merged","view":"","paths":"","missing":""}`
	settings := ViewSettings{}
	if err := json.Unmarshal( []byte( old ) , &settings ); err != nil { t.Fatal( err ) }
	if settings.Style != "" || len( settings.Columns ) != 0 { t.Errorf( "%+v" , settings ) }
	for _ , each := range []struct{ style string ; fine bool }{ { "" , true } , { "tree" , true } , { "list" , true } , { "icons" , true } , { "tiles" , false } } {
		settings.Style = each.style
		if ( checkViewSettings( &settings ) == nil ) != each.fine { t.Errorf( "%q" , each.style ) }
	}
}

func TestOnlyKnownColumnsAreKept( t *testing.T ) {
	for _ , each := range []struct{ columns []string ; fine bool }{
		{ []string{} , true },
		{ []string{ "none" } , true },
		{ []string{ "size" , "created" } , true },
		{ viewColumns , true },
		{ []string{ "size" , "size" } , false },
		{ []string{ "none" , "size" } , false },
		{ []string{ "color" } , false },
	} {
		settings := ViewSettings{ Columns: each.columns }
		if ( checkViewSettings( &settings ) == nil ) != each.fine { t.Errorf( "%v" , each.columns ) }
	}
}

func TestViewSettingsAreCheckedWordByWord( t *testing.T ) {
	bad := []ViewSettings{ { Layout: "tall" } , { View: "oldest" } , { Paths: "some" } , { Missing: "shown" } , { Repos: make( []string , 201 ) } , { Repos: []string{ strings.Repeat( "n" , 65 ) } } }
	for _ , settings := range bad {
		err := checkViewSettings( &settings )
		mustRefuse( t , err , 400 )
	}
	good := ViewSettings{ Layout: "separate" , View: "point" , Paths: "full" , Missing: "hidden" , Repos: append( make( []string , 199 ) , strings.Repeat( "n" , 64 ) ) }
	if err := checkViewSettings( &good ); err != nil { t.Error( err ) }
	if err := checkViewSettings( &ViewSettings{ Layout: "tall" } ); err == nil || err.Error() != "layout must be one of separate, merged" { t.Errorf( "%v" , err ) }
}

func TestViewSettingsAreKeptPerAccount( t *testing.T ) {
	store := testStore( t )
	CreateUser( store , "Owner" , RoleAdmin )
	ann , _ := CreateUser( store , "Ann" , RoleUser )
	inWrite( t , store , func( tx *db.Tx ) error {
		none , err := GetViewSettings( tx , ann.ID )
		if err != nil || none.Repos == nil || len( none.Repos ) != 0 { t.Errorf( "%+v %v" , none , err ) }
		return SetViewSettings( tx , ann.ID , &ViewSettings{ Layout: "merged" , Columns: []string{ "size" } } )
	})
	store.Read( func( tx *db.Tx ) error {
		got , err := GetViewSettings( tx , ann.ID )
		if err != nil || got.Layout != "merged" || len( got.Columns ) != 1 { t.Errorf( "%+v %v" , got , err ) }
		return nil
	})
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { return SetViewSettings( tx , 999 , &ViewSettings{} ) } ) , 404 )
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { return SetViewSettings( tx , ann.ID , &ViewSettings{ Style: "tiles" } ) } ) , 400 )
}

// The settings are a part of an account's data: copied, exported, imported and
// removed when the account moved away.
func TestViewSettingsFollowTheAccount( t *testing.T ) {
	store := testStore( t )
	CreateUser( store , "Owner" , RoleAdmin )
	ann , _ := CreateUser( store , "Ann" , RoleUser )
	bob , _ := CreateUser( store , "Bob" , RoleUser )
	cid , _ := CreateUser( store , "Cid" , RoleUser )
	settings := &ViewSettings{ Repos: []string{ "a" } , Layout: "separate" , Columns: []string{ "none" } }
	inWrite( t , store , func( tx *db.Tx ) error { return SetViewSettings( tx , ann.ID , settings ) } )
	read := func( id uint64 ) ( got *ViewSettings ) {
		store.Read( func( tx *db.Tx ) ( err error ) {
			got , err = getRecord[ ViewSettings ]( tx , db.BucketViewSettings , encryption.Uint64ToBytes( id ) )
			return
		})
		return
	}
	partOf := func( report CopyReport ) ( part PartReport , found bool ) {
		for _ , each := range report.Parts {
			if each.Name == "view_settings" { return each , true }
		}
		return
	}

	// A dry run counts and keeps nothing.
	report , err := CopyUserData( store , bob.ID , ann.ID , 0 , CopyOptions{ DryRun: true } )
	if part , found := partOf( report ); err != nil || found == false || part.Copied != 1 || read( bob.ID ) != nil { t.Fatalf( "dry run: %+v %v" , report , err )  }
	report , err = CopyUserData( store , bob.ID , ann.ID , 0 , CopyOptions{} )
	if part , found := partOf( report ); err != nil || found == false || part.Copied != 1 { t.Fatalf( "copy: %+v %v" , report , err ) }
	if got := read( bob.ID ); got == nil || got.Layout != "separate" || len( got.Repos ) != 1 { t.Errorf( "the copy has %+v" , got ) }
	// An account with settings of its own keeps them.
	report , _ = CopyUserData( store , bob.ID , ann.ID , 0 , CopyOptions{} )
	if part , _ := partOf( report ); part.Copied != 0 || part.Skipped != 1 { t.Errorf( "again: %+v" , part ) }
	// An account with none has none to give.
	report , _ = CopyUserData( store , ann.ID , cid.ID , 0 , CopyOptions{} )
	if part , found := partOf( report ); found == false || part.Copied != 0 || part.Skipped != 0 { t.Errorf( "empty: %+v" , part ) }

	var bundle bytes.Buffer
	if err = ExportUserData( store , ann.ID , 0 , &bundle , func( manifest *TransferManifest ) {} ); err != nil { t.Fatal( err ) }
	imported , err := ImportUserData( store , cid.ID , 0 , bytes.NewReader( bundle.Bytes() ) , TransferImportOptions{} )
	if err != nil { t.Fatal( err ) }
	found := false
	for _ , part := range imported.Parts {
		if part.Name == "view_settings" { found = true ; if part.Imported != 1 { t.Errorf( "imported %+v" , part ) } }
	}
	if found == false { t.Errorf( "no part in %+v" , imported ) }
	if got := read( cid.ID ); got == nil || got.Layout != "separate" || got.Columns[ 0 ] != "none" { t.Errorf( "the import has %+v" , got ) }

	inWrite( t , store , func( tx *db.Tx ) error { return leftViewSettings( tx , ann ) } )
	if read( ann.ID ) != nil { t.Error( "the settings stayed with an account that moved away" ) }
}

func TestViewSettingsOfABundleAreReadLikeSerdeReadsThem( t *testing.T ) {
	for line , ok := range map[ string ]bool{
		`{"repos":[],"layout":"","view":"","paths":"","missing":""}`: true,
		`{"repos":[],"layout":"","view":"","paths":"","missing":"","style":"list","columns":["size"],"other":null}`: true,
		`{"layout":"","view":"","paths":"","missing":""}`: false,
		`{"repos":null,"layout":"","view":"","paths":"","missing":""}`: false,
		`{"repos":[],"layout":"","view":"","paths":"","missing":"","style":null}`: false,
		`{"repos":[],"layout":3,"view":"","paths":"","missing":""}`: false,
	} {
		if _ , got := readViewSettings( json.RawMessage( line ) ); got != ok { t.Errorf( "%s: %v" , line , got ) }
	}
}

func TestViewSettingsRoundTripAsSerdeWritesThem( t *testing.T ) {
	roundTrip( t , `{"repos":["a","b"],"layout":"merged","view":"point","paths":"backup","missing":"grey","style":"icons","columns":["size","repos"]}` , &ViewSettings{} )
	defaults( t , `{"repos":[],"layout":"","view":"","paths":"","missing":"","style":"","columns":[]}` , &ViewSettings{} )
}

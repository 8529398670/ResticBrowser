package models

import (
	json "encoding/json"
	filepath "path/filepath"
	strings "strings"
	testing "testing"

	bolt "go.etcd.io/bbolt"

	config "resticbrowser/server/config"
	db "resticbrowser/server/db"
	encryption "resticbrowser/server/encryption"
)

// The sealed fields of this app's records move to a new key with the rest: a
// saved repo's password, a saved remote's section, a linked server's token and
// this server's own link key.
func TestTheSealedFieldsOfTheResticRecordsSurviveARekey( t *testing.T ) {
	old_key , new_key := strings.Repeat( "ab" , 32 ) , strings.Repeat( "cd" , 32 )
	seal := func( purpose string , text string ) string {
		sealed , err := encryption.ChaChaEncryptString( encryption.SubKey( old_key , purpose ) , text )
		if err != nil { t.Fatal( err ) }
		return sealed
	}
	cases := []struct{ bucket , field , purpose string ; record any }{
		{ db.BucketResticRepos , "password" , resticRepoPurpose , &SavedRepo{ Name: "a" , Password: seal( resticRepoPurpose , "repo password" ) } },
		{ db.BucketRemotes , "section" , remotePurpose , &SavedRemote{ Name: "a" , Section: seal( remotePurpose , "repo password" ) } },
		{ db.BucketLinks , "token" , linkPurpose , &Link{ ID: "a" , Token: seal( linkPurpose , "repo password" ) , secretHash: "keep" } },
		{ db.BucketLinkSelf , "key" , linkPurpose , &LinkOwn{ ID: "a" , Key: seal( linkPurpose , "repo password" ) } },
	}
	for _ , each := range cases {
		plain , err := json.Marshal( each.record )
		if err != nil { t.Fatal( err ) }
		rewritten , err := RekeyRecord( old_key , new_key )( each.bucket , plain )
		if err != nil { t.Fatalf( "%s: %v" , each.bucket , err ) }
		fields := map[ string ]json.RawMessage{}
		if err = json.Unmarshal( rewritten , &fields ); err != nil { t.Fatal( err ) }
		var sealed string
		json.Unmarshal( fields[ each.field ] , &sealed )
		if opened , err := encryption.ChaChaDecryptBase64String( encryption.SubKey( new_key , each.purpose ) , sealed ); err != nil || opened != "repo password" { t.Errorf( "%s: %q %v" , each.bucket , opened , err ) }
		if _ , err = encryption.ChaChaDecryptBase64String( encryption.SubKey( old_key , each.purpose ) , sealed ); err == nil { t.Errorf( "%s: the old key still opens it" , each.bucket ) }
	}
	// What the rekey does not touch comes back as it went in.
	plain , _ := json.Marshal( &Link{ ID: "a" , Token: seal( linkPurpose , "t" ) , secretHash: "keep" } )
	rewritten , _ := RekeyRecord( old_key , new_key )( db.BucketLinks , plain )
	link := &Link{}
	if err := json.Unmarshal( rewritten , link ); err != nil || link.secretHash != "keep" || link.ID != "a" { t.Errorf( "%+v %v" , link , err ) }
}

// Opening a database sealed the old way also moves these fields to their own
// subkey, so the passwords of the repos can still be read.
func TestResealingMovesTheFieldsOfTheResticRecordsToTheirSubkeys( t *testing.T ) {
	cfg := &config.Config{ DatabasePath: filepath.Join( t.TempDir() , "app.db" ) , SecretKey: encryption.GenerateKeyHex() , EncryptAtRest: true }
	sealed := func( text string ) string {
		result , err := encryption.ChaChaEncryptString( cfg.SecretKey , text )
		if err != nil { t.Fatal( err ) }
		return result
	}
	handle , err := bolt.Open( cfg.DatabasePath , 0o600 , nil )
	if err != nil { t.Fatal( err ) }
	put := func( bucket string , key string , record any ) {
		err := handle.Update( func( tx *bolt.Tx ) ( tx_err error ) {
			target , tx_err := tx.CreateBucketIfNotExists( []byte( bucket ) )
			if tx_err != nil { return }
			raw , tx_err := json.Marshal( record )
			if tx_err != nil { return }
			stored , tx_err := encryption.ChaChaEncryptBytes( cfg.SecretKey , raw )
			if tx_err != nil { return }
			tx_err = target.Put( []byte( key ) , stored )
			return
		})
		if err != nil { t.Fatal( err ) }
	}
	put( db.BucketResticRepos , "photos" , &SavedRepo{ Name: "Photos" , Password: sealed( "repo secret" ) } )
	put( db.BucketRemotes , "gdrive" , &SavedRemote{ Name: "gdrive" , Section: sealed( "[gdrive]" ) } )
	put( db.BucketLinks , "other" , &Link{ ID: "other" , Token: sealed( "ours.token" ) } )
	put( db.BucketLinkSelf , "own" , &LinkOwn{ ID: "me" , Key: sealed( "link key" ) } )
	handle.Close()

	store , err := db.Open( cfg )
	if err != nil { t.Fatal( err ) }
	defer store.Close()
	inWrite( t , store , func( tx *db.Tx ) error {
		repos , err := ListResticRepos( tx )
		if err != nil || len( repos ) != 1 || repos[ 0 ].Password != "repo secret" { t.Errorf( "repos: %v %v" , repos , err ) }
		remotes , err := ListRemotes( tx )
		if err != nil || len( remotes ) != 1 || remotes[ 0 ].Section != "[gdrive]" { t.Errorf( "remotes: %v %v" , remotes , err ) }
		link , err := OpenedLink( tx , "other" )
		if err != nil || link.Token != "ours.token" { t.Errorf( "link: %v %v" , link , err ) }
		own , err := GetLinkOwn( tx )
		if err != nil || own == nil || own.Key != "link key" { t.Errorf( "own: %v %v" , own , err ) }
		return nil
	})
}

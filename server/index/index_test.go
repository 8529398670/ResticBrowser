package index

import (
	bytes "bytes"
	json "encoding/json"
	hex "encoding/hex"
	os "os"
	filepath "path/filepath"
	slices "slices"
	testing "testing"

	db "resticbrowser/server/db"
	encryption "resticbrowser/server/encryption"
)

func newKey() ( key string ) {
	key = encryption.GenerateKeyHex()
	return
}

func openIndex( t *testing.T , file string , key string ) ( index *Index ) {
	index , err := Open( file , key , true )
	if err != nil { t.Fatal( err ) }
	return
}

// putVersions writes a folder's children as single versions of the given kinds.
func putVersionsOf( t *testing.T , index *Index , paths []string , recorded []string ) {
	err := index.Store.Write( func( tx *db.Tx ) ( tx_err error ) {
		folders := map[ string ]map[ string ]Kind{}
		for _ , path := range paths {
			at , kind := path , KindFile
			for {
				parent , name , ok := Split( at )
				if ok == false { break }
				if folders[ parent ] == nil { folders[ parent ] = map[ string ]Kind{} }
				folders[ parent ][ name ] = kind
				at , kind = parent , KindFolder
			}
		}
		keys := []string{}
		for path := range folders { keys = append( keys , path ) }
		slices.Sort( keys )
		for _ , path := range keys {
			names := []string{}
			for name := range folders[ path ] { names = append( names , name ) }
			slices.Sort( names )
			var children []Child
			for _ , name := range names {
				version := Version{ Runs: RunsOne( 1 ) , Kind: folders[ path ][ name ] }
				children = append( children , Child{ Name: name , Versions: []Version{ version } } )
			}
			if tx_err = index.putFolder( tx , path , children ) ; tx_err != nil { return }
		}
		tx_err = tx.Put( db.BucketResticSnapshots , snapshotKey( 1 ) , Snapshot{ Number: 1 , Paths: recorded , Ready: true } )
		return
	})
	if err != nil { t.Fatal( err ) }
}

func TestTopsAreWhereTheFilesAre( t *testing.T ) {
	folder := t.TempDir()
	file , key := filepath.Join( folder , "own.db" ) , newKey()
	tops := func( recorded []string , files []string ) ( found []string ) {
		os.Remove( file )
		index := openIndex( t , file , key )
		putVersionsOf( t , index , files , recorded )
		index.Close()
		index = openIndex( t , file , key )
		defer index.Close()
		var snapshots []Snapshot
		err := index.Store.Read( func( tx *db.Tx ) ( tx_err error ) {
			snapshots , tx_err = index.Snapshots( tx )
			return
		})
		if err != nil || snapshots[ 0 ].Tops == nil { t.Fatalf( "tops are not there: %v" , err ) }
		found = snapshots[ 0 ].Tops
		return
	}
	same := func( got []string , want ...string ) {
		t.Helper()
		if want == nil { want = []string{} }
		if slices.Equal( got , want ) == false { t.Errorf( "got %q, want %q" , got , want ) }
	}
	same( tops( []string{ "/a/b/" } , []string{ "/a/b/x" } ) , "/a/b" )
	same( tops( []string{ "/" } , []string{ "/a/x" } ) , "/" )
	same( tops( []string{ "/m/a/b" } , []string{ "/a/b/x" } ) , "/a/b" )
	same( tops( []string{ "a/b" } , []string{ "/a/b/x" } ) , "/a/b" )
	same( tops( []string{ "/m/x.txt" } , []string{ "/x.txt" } ) , "/x.txt" )
	// A backup of ., also of a folder that has one of its own name in it.
	same( tops( []string{ "/m/a" } , []string{ "/x" , "/y/z" } ) , "/x" , "/y" )
	same( tops( []string{ "/m/a" } , []string{ "/a/x" , "/y" } ) , "/a" , "/y" )
	// One of two folders was left out: nothing above the other is a top.
	same( tops( []string{ "/m/a" , "/m/gone" } , []string{ "/m/a/x" } ) , "/m/a" )
	same( tops( []string{ "/m/a" } , nil ) )
}

func TestAnIndexOfAnotherVersionIsMadeAgain( t *testing.T ) {
	file , key := filepath.Join( t.TempDir() , "own.db" ) , newKey()
	index := openIndex( t , file , key )
	putVersionsOf( t , index , []string{ "/a/x" } , []string{ "/a" } )
	if err := index.Store.Write( func( tx *db.Tx ) error { return tx.Put( db.BucketResticFacts , []byte( "version" ) , uint32( 1 ) ) } ); err != nil { t.Fatal( err ) }
	index.Close()
	index = openIndex( t , file , key )
	var snapshots []Snapshot
	index.Store.Read( func( tx *db.Tx ) ( err error ) { snapshots , err = index.Snapshots( tx ); return } )
	if len( snapshots ) != 0 { t.Errorf( "the old index was kept: %v" , snapshots ) }
	index.Close()
	// The same version stays.
	index = openIndex( t , file , key )
	putVersionsOf( t , index , []string{ "/a/x" } , []string{ "/a" } )
	index.Close()
	index = openIndex( t , file , key )
	index.Store.Read( func( tx *db.Tx ) ( err error ) { snapshots , err = index.Snapshots( tx ); return } )
	if len( snapshots ) != 1 { t.Errorf( "the index was not kept: %v" , snapshots ) }
	index.Close()
}

func TestAnIndexOfAnotherKeyIsMadeAgain( t *testing.T ) {
	file := filepath.Join( t.TempDir() , "own.db" )
	index := openIndex( t , file , newKey() )
	putVersionsOf( t , index , []string{ "/a/x" } , []string{ "/a" } )
	index.Close()
	index = openIndex( t , file , newKey() )
	defer index.Close()
	var snapshots []Snapshot
	index.Store.Read( func( tx *db.Tx ) ( err error ) { snapshots , err = index.Snapshots( tx ); return } )
	if len( snapshots ) != 0 { t.Errorf( "the index of another key was kept: %v" , snapshots ) }
}

func TestAnIndexAnotherProcessHoldsIsAnError( t *testing.T ) {
	file , key := filepath.Join( t.TempDir() , "own.db" ) , newKey()
	first := openIndex( t , file , key )
	defer first.Close()
	putVersionsOf( t , first , []string{ "/a/x" } , []string{ "/a" } )
	if _ , err := Open( file , key , true ) ; err == nil { t.Error( "a held file opened" ) }
	if _ , err := os.Stat( file ) ; err != nil { t.Errorf( "the held file is gone: %v" , err ) }
	var snapshots []Snapshot
	first.Store.Read( func( tx *db.Tx ) ( err error ) { snapshots , err = first.Snapshots( tx ); return } )
	if len( snapshots ) != 1 { t.Error( "the held index lost its records" ) }
}

func TestAFileWithNoneOfItsOwnIsMadeAgain( t *testing.T ) {
	file := filepath.Join( t.TempDir() , "own.db" )
	if err := os.WriteFile( file , []byte( "this is not a database" ) , 0o600 ) ; err != nil { t.Fatal( err ) }
	index := openIndex( t , file , newKey() )
	index.Close()
}

func TestKeysAreKeyedHashes( t *testing.T ) {
	index := &Index{ path_key: "00ff" }
	// HMAC-SHA256 with the key's own text as the key, cut to 16 bytes.
	got := hex.EncodeToString( index.key( "/a/b" ) )
	if len( got ) != 32 { t.Fatalf( "got %s" , got )}
	other := &Index{ path_key: "00fe" }
	if got == hex.EncodeToString( other.key( "/a/b" ) ) || bytes.Equal( index.key( "/a/b" ) , index.key( "/a/c" ) ) { t.Error( "keys do not depend on key and path" ) }
	if part := index.partKey( "/a/b" , 258 ) ; len( part ) != 20 || hex.EncodeToString( part[ 16: ] ) != "00000102" { t.Errorf( "part key %x" , part ) }
	// Known answer: HMAC-SHA256( key = "00ff" , "/a/b" ).
	if got != "" && got != hmacHex( "00ff" , "/a/b" )[ :32 ] { t.Errorf( "got %s" , got ) }
}

func hmacHex( key string , message string ) ( result string ) {
	result = encryption.HMACSHA256Hex( key , message )
	return
}

func TestPathsSplitAndJoin( t *testing.T ) {
	cases := []struct{ path , folder , name string ; ok bool }{
		{ "/" , "" , "" , false } , { "/a" , "/" , "a" , true } , { "/a/b" , "/a" , "b" , true } , { "/a/" , "" , "" , false } , { "a" , "" , "" , false } ,
	}
	for _ , each := range cases {
		folder , name , ok := Split( each.path )
		if folder != each.folder || name != each.name || ok != each.ok { t.Errorf( "%q: %q %q %v" , each.path , folder , name , ok ) }
	}
	if Join( "/" , "a" ) != "/a" || Join( "/a" , "b" ) != "/a/b" { t.Error( "Join is wrong" ) }
}

func TestTheLatestOfEachBackupIsCurrent( t *testing.T ) {
	snapshots := []Snapshot{
		{ Number: 1 , Time: 10 , Host: "h" , Paths: []string{ "/b" , "/a" } , Ready: true } ,
		{ Number: 2 , Time: 20 , Host: "h" , Paths: []string{ "/a" , "/b" } , Ready: true } ,
		{ Number: 3 , Time: 30 , Host: "h" , Paths: []string{ "/c" } , Ready: true } ,
		{ Number: 4 , Time: 40 , Host: "g" , Paths: []string{ "/c" } , Ready: true } ,
		{ Number: 5 , Time: 50 , Host: "g" , Paths: []string{ "/c" } , Ready: false } ,
	}
	if got := Latest( snapshots , 1 << 62 ); slices.Equal( got , []uint32{ 4 , 2 , 3 } ) == false { t.Errorf( "got %v" , got ) }
	if got := Latest( snapshots , 25 ); slices.Equal( got , []uint32{ 2 } ) == false { t.Errorf( "got %v" , got ) }
}

func TestRecordsReadTheWayRustWritesThem( t *testing.T ) {
	raw := `{"number":3,"id":"abc","time":5,"host":"h","user":"u","tags":[],"paths":["/a"],"ready":true,"tops":null,"size":null}`
	var snapshot Snapshot
	if err := json.Unmarshal( []byte( raw ) , &snapshot ) ; err != nil || snapshot.Tops != nil || snapshot.Size != nil || snapshot.Number != 3 { t.Errorf( "read %+v, %v" , snapshot , err ) }
	written , _ := json.Marshal( snapshot )
	if string( written ) != `{"number":3,"id":"abc","time":5,"host":"h","user":"u","tags":[],"paths":["/a"],"tops":null,"size":null,"ready":true}` { t.Errorf( "wrote %s" , written ) }
	// A snapshot with no tops key reads as without them.
	snapshot = Snapshot{}
	if err := json.Unmarshal( []byte( `{"number":1,"id":"x","time":1,"host":"","user":"","tags":[],"paths":[],"ready":true}` ) , &snapshot ) ; err != nil || snapshot.Tops != nil { t.Errorf( "read %+v, %v" , snapshot , err ) }
	var child Child
	raw = `{"n":"a","v":[{"r":[[1,2]],"k":"f","s":5,"m":1000,"c":"00"}]}`
	if err := json.Unmarshal( []byte( raw ) , &child ) ; err != nil || child.Versions[ 0 ].Kind != KindFile || *child.Versions[ 0 ].Modified != 1000 { t.Errorf( "read %+v, %v" , child , err ) }
	if written , _ = json.Marshal( child ); string( written ) != raw { t.Errorf( "wrote %s" , written ) }
	moved , _ := json.Marshal( Moved{} )
	if string( moved ) != `{"to":null,"from":[]}` { t.Errorf( "wrote %s" , moved ) }
	duplicate , _ := json.Marshal( Duplicate{ Size: 1 , Count: 2 } )
	if string( duplicate ) != `{"size":1,"count":2,"paths":[]}` { t.Errorf( "wrote %s" , duplicate ) }
}

func TestAFolderOfManyChildrenIsInSeveralParts( t *testing.T ) {
	file , key := filepath.Join( t.TempDir() , "own.db" ) , newKey()
	index := openIndex( t , file , key )
	defer index.Close()
	make_children := func( count int ) ( children []Child ) {
		for at := 0; at < count; at++ {
			name := string( rune( 'a' + at / 100 ) ) + string( rune( 'a' + at % 100 % 26 ) ) + string( rune( '0' + at % 7 ) ) + hex.EncodeToString( []byte{ byte( at ) , byte( at >> 8 ) } )
			children = append( children , Child{ Name: name , Versions: []Version{ { Runs: RunsOne( 1 ) , Kind: KindFile } } } )
		}
		return
	}
	count_parts := func() ( parts int ) {
		index.Store.Read( func( tx *db.Tx ) ( err error ) { parts , err = countFrom( tx , db.BucketResticFolders , index.key( "/big" ) ); return } )
		return
	}
	put := func( count int ) {
		if err := index.Store.Write( func( tx *db.Tx ) error { return index.putFolder( tx , "/big" , make_children( count ) ) } ) ; err != nil { t.Fatal( err ) }
	}
	read := func() ( children []Child ) {
		index.Store.Read( func( tx *db.Tx ) ( err error ) { children , err = index.Folder( tx , "/big" ); return } )
		return
	}
	put( 4500 )
	if parts := count_parts(); parts != 3 { t.Errorf( "%d parts" , parts ) }
	if got := read(); len( got ) != 4500 || got[ 4499 ].Name != make_children( 4500 )[ 4499 ].Name { t.Errorf( "read %d" , len( got ) ) }
	put( 2001 )
	if parts := count_parts(); parts != 2 { t.Errorf( "%d parts after fewer" , parts ) }
	put( 0 )
	if parts := count_parts(); parts != 0 || len( read() ) != 0 { t.Errorf( "%d parts after none" , parts ) }
}

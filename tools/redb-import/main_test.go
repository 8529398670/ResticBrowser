package main

import (
	os "os"
	filepath "path/filepath"
	strings "strings"
	testing "testing"

	bolt "go.etcd.io/bbolt"
)

// version 0, sealing 2, one record of users under the key 1, and its sequence.
func sound() ( text string ) {
	text = strings.Join( []string{
		"#sequences 7573657273 7",
		"schema 7365616c696e67 32",
		"schema 76657273696f6e 30",
		"users 0000000000000001 c0ffee",
		"#end 4",
	} , "\n" ) + "\n"
	return
}

func TestEveryRecordAndSequenceIsCarriedOver( t *testing.T ) {
	path := filepath.Join( t.TempDir() , "control.db" )
	records , err := run( path , strings.NewReader( sound() ) )
	if err != nil || records != 3 { t.Fatalf( "%d records, %v" , records , err ) }
	handle , err := bolt.Open( path , 0o600 , nil )
	if err != nil { t.Fatal( err ) }
	defer handle.Close()
	handle.Update( func( tx *bolt.Tx ) error {
		users := tx.Bucket( []byte( "users" ) )
		if got := users.Get( []byte{ 0 , 0 , 0 , 0 , 0 , 0 , 0 , 1 } ); string( got ) != "\xc0\xff\xee" { t.Errorf( "got %x" , got ) }
		if next , _ := users.NextSequence(); next != 8 { t.Errorf( "the next id is %d" , next ) }
		return nil
	})
	if _ , err = run( path , strings.NewReader( sound() ) ); err == nil { t.Error( "a database was replaced" ) }
}

func TestADamagedExportMakesNothing( t *testing.T ) {
	for name , text := range map[ string ]string{
		"cut short":     strings.TrimSuffix( sound() , "#end 4\n" ),
		"a line less":   strings.Replace( sound() , "users 0000000000000001 c0ffee\n" , "" , 1 ),
		"goes on":       sound() + "users 02 00\n",
		"other schema":  strings.Replace( sound() , "76657273696f6e 30" , "76657273696f6e 31" , 1 ),
		"no database":   "#end 0\n",
		"not hex":       strings.Replace( sound() , "c0ffee" , "c0ffe" , 1 ),
	} {
		folder := t.TempDir()
		if _ , err := run( filepath.Join( folder , "x.db" ) , strings.NewReader( text ) ); err == nil { t.Errorf( "%s: no error" , name ) }
		if left , _ := os.ReadDir( folder ); len( left ) != 0 { t.Errorf( "%s: left %v" , name , left ) }
	}
}

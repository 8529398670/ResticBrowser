package disk

import (
	os "os"
	filepath "path/filepath"
	runtime "runtime"
	testing "testing"
)

func TestARealFolderHasSpaceAndFreeIsNeverMoreThanTotal( t *testing.T ) {
	free , total , err := Space( t.TempDir() )
	if err != nil { t.Fatal( err ) }
	if total == 0 { t.Error( "no total" ) }
	if free > total { t.Errorf( "free %d is more than total %d" , free , total ) }
}

func TestAPathThatDoesNotExistHasNoAnswer( t *testing.T ) {
	if _ , _ , err := Space( filepath.Join( t.TempDir() , "definitely" , "not" , "here" ) ); err == nil { t.Error( "a missing path had space" ) }
	if _ , known := IsReadOnly( filepath.Join( t.TempDir() , "nope" ) ); known && runtime.GOOS != "windows" { t.Error( "a missing path was known" ) }
}

func TestAWritableFolderIsNotReadOnly( t *testing.T ) {
	read_only , known := IsReadOnly( t.TempDir() )
	if runtime.GOOS == "windows" {
		if known { t.Error( "windows cannot say" ) }
		return
	}
	if known == false || read_only { t.Errorf( "known %v read only %v" , known , read_only ) }
}

func TestForgettingCachedPagesIsHarmless( t *testing.T ) {
	file , err := os.Create( filepath.Join( t.TempDir() , "f" ) )
	if err != nil { t.Fatal( err ) }
	defer file.Close()
	file.WriteString( "abc" )
	file.Sync()
	ForgetCached( file )
	if _ , err = file.Seek( 0 , 0 ); err != nil { t.Fatal( err ) }
	content := make( []byte , 3 )
	if _ , err = file.Read( content ); err != nil || string( content ) != "abc" { t.Errorf( "read back %q %v" , content , err ) }
}

package restic

import (
	os "os"
	filepath "path/filepath"
	atomic "sync/atomic"
	testing "testing"
)

func TestARepoIsCountedAgainOnlyWhenItChanged( t *testing.T ) {
	repo := t.TempDir()
	for _ , name := range []string{ "index" , "snapshots" , "data/00" } {
		if err := os.MkdirAll( filepath.Join( repo , name ) , 0o755 ); err != nil { t.Fatal( err ) }
	}
	if err := os.WriteFile( filepath.Join( repo , "data/00/pack" ) , make( []byte , 100 ) , 0o644 ); err != nil { t.Fatal( err ) }
	sizes , stop := &Sizes{} , &atomic.Bool{}
	repos := []string{ repo , filepath.Join( t.TempDir() , "gone" ) }
	if _ , counted := sizes.Of( repo ); counted { t.Error( "counted before" ) }
	if got := sizes.Refresh( repos , stop ); got != 1 { t.Errorf( "refreshed %d" , got ) }
	if bytes , counted := sizes.Of( repo ); counted == false || bytes != 100 { t.Errorf( "got %d" , bytes ) }
	if got := sizes.Refresh( repos , stop ); got != 0 { t.Errorf( "refreshed again %d" , got ) }
	// Some file systems keep a date for a second or two: the count of files tells as well.
	if err := os.WriteFile( filepath.Join( repo , "index/one" ) , make( []byte , 10 ) , 0o644 ); err != nil { t.Fatal( err ) }
	if got := sizes.Refresh( repos , stop ); got != 1 { t.Errorf( "refreshed after a change %d" , got ) }
	if bytes , _ := sizes.Of( repo ); bytes != 110 { t.Errorf( "got %d" , bytes ) }
	// What is gone is kept.
	if err := os.RemoveAll( repo ); err != nil { t.Fatal( err ) }
	if sizes.Refresh( repos , stop ) != 0 { t.Error( "a repo that is gone was counted" ) }
	if bytes , counted := sizes.Of( repo ); counted == false || bytes != 110 { t.Errorf( "forgot %d" , bytes ) }
}

func TestCountingStopsWhenItIsTold( t *testing.T ) {
	repo := t.TempDir()
	for _ , name := range []string{ "index" , "snapshots" } { os.Mkdir( filepath.Join( repo , name ) , 0o755 ) }
	stop := &atomic.Bool{}
	stop.Store( true )
	sizes := &Sizes{}
	if sizes.Refresh( []string{ repo } , stop ) != 0 { t.Error( "counted after a stop" ) }
	if _ , counted := sizes.Of( repo ); counted { t.Error( "a stopped count was kept" ) }
	stop.Store( false )
	if sizes.Refresh( []string{ repo } , nil ) != 1 { t.Error( "a nil stop did not count" ) }
}

func TestLinksAndOtherThingsAreNotCounted( t *testing.T ) {
	repo := t.TempDir()
	for _ , name := range []string{ "index" , "snapshots" } { os.Mkdir( filepath.Join( repo , name ) , 0o755 ) }
	os.WriteFile( filepath.Join( repo , "config" ) , make( []byte , 7 ) , 0o644 )
	os.Symlink( filepath.Join( repo , "config" ) , filepath.Join( repo , "link" ) )
	total , ok := sizeCount( repo , nil )
	if ok == false || total != 7 { t.Errorf( "got %d" , total ) }
}

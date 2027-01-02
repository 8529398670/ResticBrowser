package slots

import (
	fmt "fmt"
	os "os"
	filepath "path/filepath"
	testing "testing"

	config "resticbrowser/server/config"
	encryption "resticbrowser/server/encryption"
)

func makeRepo( t *testing.T , folder string , config_text string ) {
	t.Helper()
	for _ , name := range [ ]string{ "keys" , "snapshots" , "index" , "data" } {
		if err := os.MkdirAll( filepath.Join( folder , name ) , 0o755 ) ; err != nil { t.Fatal( err ) }
	}
	if err := os.WriteFile( filepath.Join( folder , "config" ) , []byte( config_text ) , 0o644 ) ; err != nil { t.Fatal( err ) }
}

func paths( root string ) ( found []string ) {
	found = []string{}
	for _ , repo := range Look( root ).Repos { found = append( found , repo.Path ) }
	return
}

func same( a []string , b []string ) ( equal bool ) {
	if len( a ) != len( b ) { return }
	for index := range a { if a[ index ] != b[ index ] { return } }
	equal = true
	return
}

func TestFindsTheReposOfEverySlot( t *testing.T ) {
	root := t.TempDir()
	makeRepo( t , filepath.Join( root , "1/RESTIC/School" ) , "a" )
	makeRepo( t , filepath.Join( root , "1/RESTIC/Notes" ) , "b" )
	makeRepo( t , filepath.Join( root , "10" ) , "c" )
	os.MkdirAll( filepath.Join( root , "3" ) , 0o755 )
	// Not a slot, too deep, inside another repo, and a system folder.
	makeRepo( t , filepath.Join( root , "11/x" ) , "d" )
	makeRepo( t , filepath.Join( root , "2/a/b/c/d/e" ) , "e" )
	makeRepo( t , filepath.Join( root , "10/data/x" ) , "f" )
	makeRepo( t , filepath.Join( root , "2/.Trashes/x" ) , "g" )
	if got := paths( root ) ; same( got , []string{ "1/RESTIC/Notes" , "1/RESTIC/School" , "10" } ) == false { t.Errorf( "repos %v" , got ) }
	numbers := []uint32{}
	for _ , slot := range Look( root ).Slots { numbers = append( numbers , slot.Number ) }
	if len( numbers ) != 3 || numbers[ 0 ] != 1 || numbers[ 1 ] != 2 || numbers[ 2 ] != 10 { t.Errorf( "slots %v" , numbers ) }
}

func TestAReposFolderAndFingerprintAreGiven( t *testing.T ) {
	root := t.TempDir()
	makeRepo( t , filepath.Join( root , "4/x" ) , "sealed" )
	found := Look( root ).Repos
	if len( found ) != 1 || found[ 0 ].Slot != 4 || found[ 0 ].Folder != filepath.Join( root , "4/x" ) { t.Fatalf( "got %+v" , found ) }
	if found[ 0 ].Fingerprint != encryption.Sha256Hex( "sealed" ) { t.Errorf( "fingerprint %q" , found[ 0 ].Fingerprint ) }
	if got , ok := Fingerprint( filepath.Join( root , "4/x" ) ) ; ok == false || got != found[ 0 ].Fingerprint { t.Errorf( "got %q" , got ) }
	if _ , ok := Fingerprint( filepath.Join( root , "4" ) ) ; ok { t.Error( "a folder with no config has a fingerprint" ) }
}

func TestAnEmptySlotCountsWhenANewDriveWasMountedToBeWrittenTo( t *testing.T ) {
	if hasDrive( true , true , true ) == false { t.Error( "a new writable drive was not counted" ) }
	if hasDrive( true , false , true ) || hasDrive( true , true , false ) { t.Error( "an empty slot was counted" ) }
	if hasDrive( false , false , true ) == false || hasDrive( false , false , false ) == false { t.Error( "a full slot was not counted" ) }
}

func TestLookNeverLeavesTheSlots( t *testing.T ) {
	folder := t.TempDir()
	root := filepath.Join( folder , "slots" )
	makeRepo( t , filepath.Join( folder , "outside/secret" ) , "a" )
	os.MkdirAll( filepath.Join( root , "1" ) , 0o755 )
	os.Symlink( filepath.Join( folder , "outside" ) , filepath.Join( root , "1/link" ) )
	os.Symlink( filepath.Join( folder , "outside" ) , filepath.Join( root , "2" ) )
	makeRepo( t , filepath.Join( root , "3/real" ) , "b" )
	os.Remove( filepath.Join( root , "3/real/config" ) )
	os.Symlink( filepath.Join( folder , "outside/secret/config" ) , filepath.Join( root , "3/real/config" ) )
	if got := paths( root ) ; len( got ) != 0 { t.Errorf( "found %v" , got ) }
	// A config that is a link has no fingerprint either.
	if _ , ok := Fingerprint( filepath.Join( root , "3/real" ) ) ; ok { t.Error( "a linked config has a fingerprint" ) }
}

func TestALargeConfigHasNoFingerprint( t *testing.T ) {
	folder := t.TempDir()
	os.WriteFile( filepath.Join( folder , "config" ) , make( []byte , configLimit + 1 ) , 0o644 )
	if _ , ok := Fingerprint( folder ) ; ok { t.Error( "a large file has a fingerprint" ) }
	os.WriteFile( filepath.Join( folder , "config" ) , make( []byte , configLimit ) , 0o644 )
	if _ , ok := Fingerprint( folder ) ; ok == false { t.Error( "a file at the limit has none" ) }
}

func TestTheSearchStopsAtTheMostFolders( t *testing.T ) {
	root := t.TempDir()
	for index := 0 ; index < mostFolders + 5 ; index++ {
		if err := os.MkdirAll( filepath.Join( root , "1" , fmt.Sprintf( "d%05d" , index ) ) , 0o755 ) ; err != nil { t.Fatal( err ) }
	}
	if Look( root ).Cut == false { t.Error( "a search of more folders than it opens was not cut" ) }
	small := t.TempDir()
	os.MkdirAll( filepath.Join( small , "1/a" ) , 0o755 )
	if Look( small ).Cut { t.Error( "a small slot was cut" ) }
}

func TestTheFolderIsAWholePath( t *testing.T ) {
	for _ , good := range [ ]string{ "" , "/mnt/slots" , "~/restic-slots" } {
		if ValidRoot( good ) == false { t.Errorf( "%q" , good ) }
	}
	for _ , bad := range [ ]string{ "slots" , "./slots" , "/" , "~/" , "/a:/b" , "/a\nb" , "~root/x" , "/a\tb" } {
		if ValidRoot( bad ) { t.Errorf( "%q" , bad ) }
	}
}

func TestTheRootIsWhereTheConfigSaysOutsideTheContainer( t *testing.T ) {
	cfg := &config.Config{}
	if _ , ok := Root( cfg ) ; ok { t.Error( "an empty setting has a root" ) }
	cfg.Docker.SlotsDir = "/mnt/slots"
	if root , ok := Root( cfg ) ; ok == false || root != "/mnt/slots" { t.Errorf( "got %q" , root ) }
	home , err := os.UserHomeDir()
	if err != nil { t.Skip( "no home folder" ) }
	cfg.Docker.SlotsDir = "~/restic-slots"
	if root , ok := Root( cfg ) ; ok == false || root != filepath.Join( home , "restic-slots" ) { t.Errorf( "got %q" , root ) }
}

func TestADriveMayBeWrittenToOutsideTheContainer( t *testing.T ) {
	if MayWrite( t.TempDir() ) == false { t.Error( "a drive of the user's own is read only" ) }
	if err := Writable( t.TempDir() ) ; err != nil { t.Errorf( "got %v" , err ) }
}

func TestMountsAreEmptyWhereTheSystemHasNoList( t *testing.T ) {
	if _ , err := os.Stat( "/proc/self/mountinfo" ) ; err == nil { t.Skip( "this system lists its mounts" ) }
	if got := Mounts( "/slots" ) ; got != "" { t.Errorf( "got %q" , got ) }
}

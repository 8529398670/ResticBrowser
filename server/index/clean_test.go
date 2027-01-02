package index

import (
	os "os"
	exec "os/exec"
	filepath "path/filepath"
	testing "testing"
)

func TestASnapshotThatAnotherMakesNeedlessIsALeftover( t *testing.T ) {
	if _ , err := exec.LookPath( "restic" ) ; err != nil { t.Skip( "restic is not installed" ) }
	base , err := filepath.EvalSymlinks( t.TempDir() )
	if err != nil { t.Fatal( err ) }
	repo_folder , pass , data := filepath.Join( base , "repo" ) , filepath.Join( base , "pass" ) , filepath.Join( base , "data" )
	os.WriteFile( pass , []byte( "test-only\n" ) , 0o600 )
	os.MkdirAll( filepath.Join( data , "sub" ) , 0o700 )
	write := func( name string , text string ) {
		if err := os.WriteFile( filepath.Join( data , name ) , []byte( text ) , 0o600 ) ; err != nil { t.Fatal( err ) }
	}
	write( "x.txt" , "x" )
	write( "sub/y.txt" , "y" )
	resticIn( t , pass , repo_folder , "init" )
	back := func() {
		command := exec.Command( "restic" , "--repo" , repo_folder , "--password-file" , pass , "--no-cache" , "backup" , "--host" , "testhost" , "--time" , "2025-01-01 10:00:00" , data )
		if out , err := command.CombinedOutput() ; err != nil { t.Fatalf( "%v: %s" , err , out ) }
	}
	back()
	write( "sub/z.txt" , "zzz" )
	back()

	index := emptyIndex( t , base , "own" )
	if _ , err = refresh( t , index , repo_folder , pass , false ) ; err != nil { t.Fatal( err ) }
	snapshots := snapshotsOf( t , index )
	if len( snapshots ) != 2 { t.Fatalf( "%d snapshots" , len( snapshots ) ) }
	there := map[ string ]bool{}
	for _ , snapshot := range snapshots { there[ snapshot.ID ] = true }

	found , err := Leftovers( index , there )
	if err != nil || len( found ) != 1 { t.Fatalf( "%+v, %v" , found , err ) }
	more , fewer := found[ 0 ].Keep , found[ 0 ].Snapshot
	expect( t , "missing" , found[ 0 ].Missing , 1 )
	if len( walkOf( t , index , more.Number ) ) != len( walkOf( t , index , fewer.Number ) ) + 1 { t.Error( "the kept snapshot does not have one more" ) }
	// Only what is there counts.
	delete( there , more.ID )
	if found , err = Leftovers( index , there ) ; err != nil || len( found ) != 0 { t.Errorf( "%+v, %v" , found , err )}
	there[ more.ID ] = true

	only , err := OnlyIn( index , there , more.ID )
	if err != nil { t.Fatal( err ) }
	expect( t , "only files" , only.Files , 1 )
	expect( t , "only bytes" , only.Bytes , 3 )
	expectList( t , "only some" , only.Some , data + "/sub/z.txt" )
	only , err = OnlyIn( index , there , fewer.ID )
	if err != nil || only.Files != 0 || only.Bytes != 0 || len( only.Some ) != 0 || only.Some == nil { t.Errorf( "%+v, %v" , only , err ) }
	if _ , err = OnlyIn( index , there , "nothing" ) ; err == nil { t.Error( "an unknown snapshot was found" ) }
}

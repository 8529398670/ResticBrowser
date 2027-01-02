package index

import (
	json "encoding/json"
	slices "slices"
	testing "testing"
)

func TestNeighboursJoin( t *testing.T ) {
	runs := RunsOne( 3 )
	runs.Add( RunsOne( 1 ) )
	if slices.Equal( runs.pairs , [][ 2 ]uint32{ { 1 , 1 } , { 3 , 3 } } ) == false { t.Errorf( "got %v" , runs.pairs ) }
	runs.Add( RunsOne( 2 ) )
	runs.Add( RunsOne( 2 ) )
	if slices.Equal( runs.pairs , [][ 2 ]uint32{ { 1 , 3 } } ) == false { t.Errorf( "got %v" , runs.pairs ) }
	runs.Keep( func( number uint32 ) bool { return number != 2 } )
	if got := slices.Collect( runs.All() ); slices.Equal( got , []uint32{ 1 , 3 } ) == false { t.Errorf( "got %v" , got ) }
}

func TestRunsAreStoredAsPairs( t *testing.T ) {
	runs := RunsOne( 1 )
	runs.Add( RunsOne( 2 ) )
	runs.Add( RunsOne( 5 ) )
	raw , err := json.Marshal( runs )
	if err != nil || string( raw ) != "[[1,2],[5,5]]" { t.Errorf( "wrote %s, %v" , raw , err ) }
	var back Runs
	if err = json.Unmarshal( raw , &back ) ; err != nil || back.Equal( runs ) == false { t.Errorf( "read %v, %v" , back , err ) }
	if raw , _ = json.Marshal( Runs{} ); string( raw ) != "[]" { t.Errorf( "empty is %s" , raw ) }
	if runs.Has( 3 ) || runs.Has( 2 ) == false || runs.Has( 5 ) == false || runs.Has( 6 ) { t.Error( "Has is wrong" ) }
}

func TestTheLargestNumberEnds( t *testing.T ) {
	runs := RunsOne( 4294967295 )
	runs.Add( RunsOne( 4294967294 ) )
	if got := slices.Collect( runs.All() ); slices.Equal( got , []uint32{ 4294967294 , 4294967295 } ) == false { t.Errorf( "got %v" , got ) }
	runs.Keep( func( number uint32 ) bool { return true } )
	if runs.Has( 4294967295 ) == false { t.Error( "lost the largest" ) }
}

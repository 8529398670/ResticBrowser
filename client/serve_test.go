package main

import (
	time "time"
	testing "testing"

	wire "resticbrowser/server/wire"
)

func TestAWrongClockDoesNotMakeADoneBackupDueAgain( t *testing.T ) {
	now := time.Now().Unix()
	// This clock is ten minutes ahead. The backup of a minute ago has a server
	// time from before it was due.
	dueAt := time.Unix( now - 60 , 0 ).UTC().Format( "15:04" )
	task := wire.Task{ At: &dueAt , LastStart: seconds( now - 640 ) , LastSuccess: seconds( now - 630 ) , MadeAt: now - 10 * 24 * 60 * 60 }
	if next , ok := Next( &task , now , time.UTC ); ok == false || next > now { t.Errorf( "got %d %v at %d" , next , ok , now ) }
	moved := byOwnClock( task , 600 )
	if next , ok := Next( &moved , now , time.UTC ); ok == false || next <= now { t.Errorf( "got %d %v at %d" , next , ok , now ) }
	if *task.LastStart != now - 640 { t.Error( "the task that was given changed" ) }
}

func TestTheWantedTaskGoesFirstAndOneThatRestsWaits( t *testing.T ) {
	now := time.Now().Unix()
	dueAt := time.Unix( now - 60 , 0 ).UTC().Format( "15:04" )
	state := workState{ tasks: []wire.Task{
		{ ID: "daily" , At: &dueAt , MadeAt: now - 10 * 86400 } ,
		{ ID: "asked" , Wanted: true } ,
	} , drives: []wire.Drive{} }
	// Neither has a drive, and a task by its path needs one of its own.
	state.tasks[ 0 ].Path , state.tasks[ 1 ].Path = t.TempDir() , t.TempDir()
	state.drives = []wire.Drive{ { ID: "" , Path: "/" , TotalBytes: 1 } }
	held , rested := map[ string ]time.Time{} , map[ string ]time.Time{}
	if task , _ , found := due( &state , held , rested ); found == false || task.ID != "asked" { t.Errorf( "got %v %v" , task.ID , found ) }
	rested[ "asked" ] = time.Now().Add( time.Minute )
	if task , _ , found := due( &state , held , rested ); found == false || task.ID != "asked" { t.Errorf( "one asked for does not rest: %v %v" , task.ID , found ) }
	held[ "asked" ] = time.Now().Add( time.Minute )
	if task , _ , found := due( &state , held , rested ); found == false || task.ID != "daily" { t.Errorf( "got %v %v" , task.ID , found ) }
	rested[ "daily" ] = time.Now().Add( time.Minute )
	if _ , _ , found := due( &state , held , rested ); found { t.Error( "a task that rests was due" ) }
}

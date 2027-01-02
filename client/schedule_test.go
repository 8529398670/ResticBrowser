package main

import (
	testing "testing"
	time "time"
	_ "time/tzdata"

	wire "resticbrowser/server/wire"
)

const (
	day int64 = 24 * 60 * 60
	// midnight is 2026-03-02T00:00:00Z.
	midnight int64 = 1_772_409_600
	at3      int64 = midnight + 3 * 3600
)

func at( text string ) ( pointer *string ) {
	pointer = &text
	return
}

func seconds( value int64 ) ( pointer *int64 ) {
	pointer = &value
	return
}

func daily() ( task wire.Task ) {
	task = wire.Task{ At: at( "03:00" ) , MadeAt: midnight - 10 * day }
	return
}

func nextUTC( task wire.Task , now int64 ) ( next int64 , ok bool ) {
	next , ok = Next( &task , now , time.UTC )
	return
}

func expectNext( t *testing.T , task wire.Task , now int64 , want int64 ) {
	t.Helper()
	if next , ok := nextUTC( task , now ); ok == false || next != want { t.Errorf( "at %d: got %d %v, want %d" , now , next , ok , want ) }
}

func TestADailyBackupWaitsForItsTime( t *testing.T ) {
	task := daily()
	task.LastStart , task.LastSuccess = seconds( at3 - day ) , seconds( at3 - day + 60 )
	expectNext( t , task , at3 - 1 , at3 )
	expectNext( t , task , at3 , at3 )
	done := daily()
	done.LastStart , done.LastSuccess = seconds( at3 ) , seconds( at3 + 60 )
	expectNext( t , done , at3 + 61 , at3 + day )
}

func TestAMissedOneIsDueAtOnceAndRunsOnlyOnce( t *testing.T ) {
	task := daily()
	task.LastStart , task.LastSuccess = seconds( at3 - 5 * day ) , seconds( at3 - 5 * day + 60 )
	expectNext( t , task , at3 + 5000 , at3 )
	caughtUp := daily()
	caughtUp.LastStart , caughtUp.LastSuccess = seconds( at3 + 5000 ) , seconds( at3 + 5060 )
	expectNext( t , caughtUp , at3 + 5061 , at3 + day )
}

func TestOneThatWentWrongIsTriedAgainInAnHour( t *testing.T ) {
	task := daily()
	task.LastStart , task.LastSuccess = seconds( at3 + 10 ) , seconds( at3 - day )
	expectNext( t , task , at3 + 20 , at3 + 10 + againAfter )
}

func TestANewOneDoesNotRunForTheTimeBeforeItWasMade( t *testing.T ) {
	task := daily()
	task.MadeAt = at3 + 100
	expectNext( t , task , at3 + 200 , at3 + day )
}

func TestOneWithoutATimeRunsOnlyWhenAsked( t *testing.T ) {
	if _ , ok := nextUTC( wire.Task{} , at3 ); ok { t.Error( "one without a time was scheduled" ) }
	expectNext( t , wire.Task{ Wanted: true } , at3 , at3 )
}

func TestANightWithoutThatHourStillHasItsBackup( t *testing.T ) {
	// In New York 2026-03-08 has no 02:30.
	zone , err := time.LoadLocation( "America/New_York" )
	if err != nil { t.Fatal( err ) }
	task := wire.Task{ At: at( "02:30" ) }
	noon := time.Date( 2026 , 3 , 8 , 16 , 0 , 0 , 0 , time.UTC ).Unix()
	due , ok := Next( &task , noon , zone )
	if ok == false || due >= noon || due <= noon - 12 * 3600 { t.Errorf( "due %d at %d" , due , noon ) }
}

func TestAnHourThatComesTwiceIsTakenOnce( t *testing.T ) {
	// In New York 2026-11-01 has 01:30 twice. The first is 05:30 UTC.
	zone , _ := time.LoadLocation( "America/New_York" )
	task := wire.Task{ At: at( "01:30" ) , LastSuccess: seconds( 0 ) }
	first := time.Date( 2026 , 11 , 1 , 5 , 30 , 0 , 0 , time.UTC ).Unix()
	due , ok := Next( &task , first + 3600 , zone )
	if ok == false || due != first { t.Errorf( "due %d, want %d" , due , first ) }
}

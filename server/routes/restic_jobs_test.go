package routes

import (
	testing "testing"

	index "resticbrowser/server/index"
	restic "resticbrowser/server/restic"
)

func TestResticJobsBackupThatRanTwiceIsOne( t *testing.T ) {
	t.Parallel()
	snapshot := func( time int64 , size *uint64 ) index.Snapshot {
		return index.Snapshot{ Time: time , Size: size , Host: "a" , Paths: []string{ "/x" } }
	}
	five , seven := uint64( 5 ) , uint64( 7 )
	all := []index.Snapshot{ snapshot( 1000 , &five ) , snapshot( 1900 , &seven ) , snapshot( 2000 , nil ) }
	if backups , held := resticHeld( all ); backups != 2 || held != 7 { t.Errorf( "%d %d" , backups , held ) }
	// Another host or other folders are another backup, and so is the second before.
	other := snapshot( 1000 , &five )
	other.Host = "b"
	more := snapshot( 1000 , &five )
	more.Paths = []string{ "/x" , "/y" }
	if backups , held := resticHeld( append( all , other , more , snapshot( -1 , &five ) ) ); backups != 5 || held != 7 + 5 + 5 + 5 { t.Errorf( "%d %d" , backups , held ) }
}

func TestResticJobsWentSilentIsNotRunning( t *testing.T ) {
	t.Parallel()
	job := func() restic.Job {
		return restic.Job{ Status: "running" , Updated: 100.0 , Steps: []restic.JobStep{ { Status: "running" } } }
	}
	live := resticJobShown( job() , 110.0 )
	if live.Status != "running" || live.Steps[ 0 ].Status != "running" { t.Errorf( "%s %s" , live.Status , live.Steps[ 0 ].Status ) }
	silent := resticJobShown( job() , 200.0 )
	if silent.Status != "silent" || silent.Steps[ 0 ].Status != "interrupted" { t.Errorf( "%s %s" , silent.Status , silent.Steps[ 0 ].Status ) }
}

func TestResticJobsStepsShowWhatTheyHave( t *testing.T ) {
	t.Parallel()
	percent , nan , errors := 140.0 , 0.0 , uint64( 3 )
	nan = nan / nan
	packed := uint64( 40 )
	step := restic.JobStep{
		ID: "a" , Status: "done" , Percent: &percent , Part: &[ 2 ]uint64{ 2 , 5 } , Count: &restic.JobCount{ Done: 1 , Total: 9 , Of: "files" },
		Bytes: &[ 2 ]uint64{ 10 , 20 } , Errors: &errors,
		Summary: &restic.JobSummary{ TotalFilesProcessed: 8 , TotalBytesProcessed: 100 , DataAdded: 70 , DataAddedPacked: &packed },
	}
	shown := resticJobShownStep( step , true )
	if shown.Percent == nil || *shown.Percent != 100.0 || *shown.Part != 2 || *shown.Parts != 5 || shown.CountOf != "files" || *shown.CountDone != 1 || *shown.CountTotal != 9 { t.Errorf( "%#v" , shown ) }
	if *shown.BytesDone != 10 || *shown.BytesTotal != 20 || shown.Errors != 3 || *shown.Files != 8 || *shown.BytesRead != 100 || *shown.BytesAdded != 40 { t.Errorf( "%#v" , shown ) }
	if shown.BytesSaved == nil || *shown.BytesSaved != 60 { t.Errorf( "saved %v" , shown.BytesSaved ) }
	// With unchanged files the sums are not of the same files; an unknown packed size saves nothing.
	step.Summary.FilesUnmodified = 1
	if saved := resticJobShownStep( step , true ).BytesSaved; saved != nil { t.Errorf( "saved %v" , *saved ) }
	step.Summary.FilesUnmodified , step.Summary.DataAddedPacked = 0 , nil
	if saved := resticJobShownStep( step , true ); saved.BytesSaved != nil || *saved.BytesAdded != 70 { t.Errorf( "%v %v" , saved.BytesSaved , *saved.BytesAdded ) }
	step.Percent = &nan
	if resticJobShownStep( step , true ).Percent != nil { t.Error( "a percent that is no number was shown" ) }
	none := resticJobShownStep( restic.JobStep{ Status: "pending" } , true )
	if none.CountDone != nil || none.CountOf != "" || none.Errors != 0 || none.Files != nil || none.BytesSaved != nil { t.Errorf( "%#v" , none ) }
}

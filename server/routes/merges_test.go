package routes

import (
	testing "testing"

	models "resticbrowser/server/models"
	refusals "resticbrowser/server/refusal"
	restic "resticbrowser/server/restic"
)

func TestMergesAskedRefusesTwiceTheSameRepoAndVolumesInsideEachOther( t *testing.T ) {
	t.Parallel()
	_ , err := askedMerge( models.LayoutClean , []mergeRepoRequest{ { Repo: "a" } , { Repo: "a" , Volume: "b" } } , nil )
	refusal , ok := err.( *refusals.Refusal )
	if ok == false || refusal.Field != "volume" || refusal.Message != "a is in this merge already" { t.Fatalf( "%v" , err ) }
	_ , err = askedMerge( models.LayoutClean , []mergeRepoRequest{ { Repo: "a" , Volume: "x" } , { Repo: "b" , Volume: "x/y" } } , nil )
	refusal , ok = err.( *refusals.Refusal )
	if ok == false || refusal.Message != "the volumes x and x/y are the same or one is inside the other" { t.Fatalf( "%v" , err ) }
	// A blended tree has no volumes.
	all , err := askedMerge( models.LayoutBlended , []mergeRepoRequest{ { Repo: "a" , Volume: "x" } , { Repo: "b" , Volume: "x" } } , nil )
	if err != nil || len( all ) != 2 || all[ 0 ].volume != "" { t.Fatalf( "%v %v" , all , err ) }
	// The parts a merge has already count too.
	_ , err = askedMerge( models.LayoutClean , []mergeRepoRequest{ { Repo: "c" , Volume: "b" } } , []models.MergePart{ { Repo: "b" , Volume: "b" } } )
	if err == nil { t.Fatal( "the volume b is taken" ) }
}

func TestMergesAskedTakesTheRepoNameForAnEmptyVolume( t *testing.T ) {
	t.Parallel()
	all , err := askedMerge( models.LayoutFull , []mergeRepoRequest{ { Repo: "photos" , Volume: "  " } } , nil )
	if err != nil || len( all ) != 1 || all[ 0 ].volume != "photos" { t.Fatalf( "%v %v" , all , err ) }
	_ , err = askedMerge( models.LayoutClean , nil , nil )
	if refusal , ok := err.( *refusals.Refusal ); ok == false || refusal.Field != "repos" || refusal.Message != "pick 1 to 50 repos" { t.Fatalf( "%v" , err ) }
}

func TestMergesProgressCountsWhatWasReadSinceTheRecordWasSaved( t *testing.T ) {
	t.Parallel()
	one := &models.MergeCopied{ Bytes: 100 , Read: 30 }
	if got := mergeProgress( one , false , true , restic.MergeCopying , 50 ) ; got != 80 { t.Errorf( "%d" , got ) }
	if got := mergeProgress( one , false , true , restic.MergeCopying , 500 ) ; got != 100 { t.Errorf( "%d" , got ) }
	if got := mergeProgress( one , true , true , restic.MergeChecking , 20 ) ; got != 50 { t.Errorf( "%d" , got ) }
	one.Made , one.Checked = "abc" , true
	if got := mergeProgress( one , true , false , restic.MergeReading , 0 ) ; got != 200 { t.Errorf( "%d" , got ) }
}

func TestMergesSavedBytesNeverGoBelowZero( t *testing.T ) {
	t.Parallel()
	if got := satSub( 3 , 5 ) ; got != 0 { t.Errorf( "%d" , got ) }
}

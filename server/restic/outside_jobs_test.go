package restic

import (
	json "encoding/json"
	fmt "fmt"
	math "math"
	os "os"
	filepath "path/filepath"
	reflect "reflect"
	strings "strings"
	testing "testing"

	config "resticbrowser/server/config"
)

func TestJobsComeInTheOrderTheyRun( t *testing.T ) {
	root := t.TempDir()
	for _ , name := range []string{ "defs" , "state" } {
		if err := os.Mkdir( filepath.Join( root , name ) , 0o755 ); err != nil { t.Fatal( err ) }
	}
	put := func( name string , status string , updated float64 , needs ...string ) {
		list := []any{}
		for _ , job := range needs { list = append( list , map[string]any{ "job": job , "say": "Waiting" } ) }
		list = append( list , map[string]any{ "path": "/mnt/x" , "say": "Drive" } )
		defined := map[string]any{ "title": name , "steps": []any{ map[string]any{ "id": "a" , "needs": list , "cmd": []any{ "restic" , "--password-file" , "/secret/key" } } } }
		state := map[string]any{
			"name": name , "title": name , "status": status , "updated": updated , "message": "Fatal: no\nresolving password failed: /secret/key",
			"steps": []any{ map[string]any{ "id": "a" , "title": "A" , "status": "running" , "count": []any{ 1 , 2 , "files" } , "bytes": []any{ 3 , 4 } , "part": []any{ 1 , 5 } , "percent": 12.5 , "last_line": "x" } },
		}
		for folder , value := range map[string]any{ "defs": defined , "state": state } {
			text , _ := json.Marshal( value )
			if err := os.WriteFile( filepath.Join( root , folder , name + ".json" ) , text , 0o644 ); err != nil { t.Fatal( err ) }
		}
	}
	put( "old" , "done" , 10.0 )
	put( "new" , "done" , 20.0 )
	put( "a-last" , "waiting" , 50.0 , "b-next" )
	put( "b-next" , "waiting" , 50.0 , "now" )
	put( "broken" , "failed" , 5.0 )
	put( "now" , "running" , 50.0 )
	os.WriteFile( filepath.Join( root , "state/half.json" ) , []byte( "{" ) , 0o644 )
	os.WriteFile( filepath.Join( root , "state/now.log" ) , nil , 0o644 )
	jobs := OutsideJobs( root )
	names := []string{}
	for _ , job := range jobs { names = append( names , job.Name ) }
	if !reflect.DeepEqual( names , []string{ "now" , "broken" , "b-next" , "a-last" , "new" , "old" } ) { t.Fatalf( "names %v" , names ) }
	if jobs[ 0 ].Message == nil || *jobs[ 0 ].Message != "Fatal: no" { t.Errorf( "message %v" , jobs[ 0 ].Message ) }
	if strings.Contains( fmt.Sprintf( "%+v" , jobs ) , "secret" ) { t.Error( "a password file is named" ) }
	step := jobs[ 0 ].Steps[ 0 ]
	if *step.Count != ( JobCount{ 1 , 2 , "files" } ) || *step.Bytes != [2]uint64{ 3 , 4 } || *step.Part != [2]uint64{ 1 , 5 } || *step.Percent != 12.5 { t.Errorf( "step %+v" , step )  }
	if jobs[ 0 ].IsLive( 60.0 ) == false || jobs[ 0 ].IsLive( 90.0 ) || jobs[ 5 ].IsLive( 1e9 ) == false { t.Error( "live" ) }
}

func TestJobsThatWaitForEachOtherHaveAnEnd( t *testing.T ) {
	needs := map[string][]string{ "a": { "b" } , "b": { "a" } }
	if place := outsideQueuePlace( needs , "a" , nil ); place != 2 { t.Errorf( "place %d" , place ) }
}

func TestAFileThatDoesNotFitItsKindIsLeftOut( t *testing.T ) {
	root := t.TempDir()
	os.Mkdir( filepath.Join( root , "state" ) , 0o755 )
	write := func( name string , text string ) { os.WriteFile( filepath.Join( root , "state" , name ) , []byte( text ) , 0o644 ) }
	write( "good.json" , `{"status":"done","updated":3,"message":null,"steps":[{"errors":4,"summary":{"data_added":7,"data_added_packed":null},"warning":"w","finish":1.5}]}` )
	write( "empty.json" , `{}` )
	// Whole numbers are whole, and a text is a text.
	write( "float.json" , `{"steps":[{"errors":1.0}]}` )
	write( "negative.json" , `{"steps":[{"errors":-1}]}` )
	write( "exponent.json" , `{"steps":[{"errors":1e2}]}` )
	write( "text.json" , `{"title":5}` )
	write( "null.json" , `{"title":null}` )
	write( "nullsteps.json" , `{"steps":null}` )
	write( "twice.json" , `{"title":"a","title":"b"}` )
	write( "pair.json" , `{"steps":[{"part":[1,2,3]}]}` )
	write( "triple.json" , `{"steps":[{"count":[1,2]}]}` )
	write( "array.json" , `[1]` )
	write( "other.txt" , `{}` )
	write( ".json" , `{}` )
	write( "big.json" , `{"title":"` + strings.Repeat( "x" , outsideLimit ) + `"}` )
	os.Mkdir( filepath.Join( root , "state" , "folder.json" ) , 0o755 )
	os.Symlink( filepath.Join( root , "state" , "good.json" ) , filepath.Join( root , "state" , "link.json" ) )
	os.Symlink( filepath.Join( root , "state" , "folder.json" ) , filepath.Join( root , "state" , "linkfolder.json" ) )
	names := []string{}
	jobs := OutsideJobs( root )
	for _ , job := range jobs { names = append( names , job.Name ) }
	if !reflect.DeepEqual( names , []string{ "empty" , "good" , "link" } ) { t.Fatalf( "names %v" , names ) }
	var good Job
	for _ , job := range jobs { if job.Name == "good" { good = job } }
	step := good.Steps[ 0 ]
	if good.Message != nil || good.Updated != 3 || *step.Errors != 4 || step.Summary.DataAdded != 7 || step.Summary.DataAddedPacked != nil || *step.Warning != "w" || *step.Finish != 1.5 { t.Errorf( "got %+v %+v" , good , step ) }
	if jobs[ 0 ].Steps == nil || len( jobs[ 0 ].Steps ) != 0 { t.Error( "steps are not an empty list" ) }
	if OutsideJobs( filepath.Join( root , "gone" ) ) == nil { t.Error( "no jobs is null" ) }
}

func TestTheJobsFolderIsWhereTheConfigSaysIfThisIsNotTheContainer( t *testing.T ) {
	cfg := &config.Config{}
	if _ , ok := OutsideJobsRoot( cfg ); ok { t.Error( "a folder with nothing set" ) }
	cfg.Docker.ResticJobsDir = "/srv/jobs"
	if root , ok := OutsideJobsRoot( cfg ); ( config.InContainer() && root != "/run/restic-jobs" ) || ( config.InContainer() == false && ( ok == false || root != "/srv/jobs" ) ) { t.Errorf( "got %q" , root )  }
	t.Setenv( "HOME" , "/home/ann" )
	cfg.Docker.ResticJobsDir = "~/jobs"
	if root , ok := OutsideJobsRoot( cfg ); config.InContainer() == false && ( ok == false || root != "/home/ann/jobs" ) { t.Errorf( "got %q" , root ) }
}

func TestNumbersAreOrderedAsRustDoes( t *testing.T ) {
	negative_zero := math.Copysign( 0 , -1 )
	for _ , each := range []struct{ a float64; b float64; want int }{ { 1 , 2 , -1 } , { 2 , 1 , 1 } , { -5 , 3 , -1 } , { -5 , -7 , 1 } , { 3 , 3 , 0 } , { negative_zero , 0 , -1 } , { 0 , negative_zero , 1 } , { 0 , 0 , 0 } } {
		if got := outsideTotalCompare( each.a , each.b ); got != each.want { t.Errorf( "%v %v: %d" , each.a , each.b , got ) }
	}
}

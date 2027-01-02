package restic

import (
	errors "errors"
	io "io"
	os "os"
	exec "os/exec"
	filepath "path/filepath"
	strings "strings"
	sync "sync"
	atomic "sync/atomic"
	testing "testing"
	time "time"

	refusal "resticbrowser/server/refusal"
	repo "resticbrowser/server/repo"
)

// runnerFake writes a script that stands in for restic and is the body of a
// shell script. The folder has the script, and is where it writes its notes.
func runnerFake( t *testing.T , body string ) ( runner *Runner , folder string ) {
	t.Helper()
	folder = t.TempDir()
	script := filepath.Join( folder , "restic" )
	text := "#!/bin/sh\nNOTES=" + folder + "\nprintf '%s\\n' \"$@\" > \"$NOTES/args\"\nenv > \"$NOTES/env\"\n" + body + "\n"
	if err := os.WriteFile( script , []byte( text ) , 0o700 ); err != nil { t.Fatal( err ) }
	runner = NewRunner( script , filepath.Join( folder , "cache" ) , 2 )
	return
}

func runnerNotes( t *testing.T , folder string , name string ) ( text string ) {
	t.Helper()
	raw , err := os.ReadFile( filepath.Join( folder , name ) )
	if err != nil { t.Fatal( err ) }
	text = string( raw )
	return
}

func runnerWanted( folder string ) ( wanted *Wanted ) {
	wanted = &Wanted{ Repo: repo.InFolder( filepath.Join( folder , "repo" ) ) , Password: repo.Password{ Text: "secret word" } , Snapshot: "abcd" , Path: "/some/file" }
	return
}

func TestRunnerLossy( t *testing.T ) {
	cases := map[string]string{
		"ok": "ok" , "a\xffb": "a\uFFFDb" , "\xe2\x82": "\uFFFD" , "\xe2\x82x": "\uFFFDx" ,
		"\xf0\x9f\x98": "\uFFFD" , "\xed\xa0\x80": "\uFFFD\uFFFD\uFFFD" , "\xc0\xaf": "\uFFFD\uFFFD" ,
		"\xe2\x82\xac": "\u20ac" , "\xf4\x90\x80\x80": "\uFFFD\uFFFD\uFFFD\uFFFD" ,
	}
	for raw , want := range cases {
		if got := runnerLossy( []byte( raw ) ); got != want { t.Errorf( "%q: got %q want %q" , raw , got , want ) }
	}
}

func TestRunnerDumpPasswordAndEnvironment( t *testing.T ) {
	runner , folder := runnerFake( t , "cat > \"$NOTES/input\"\nprintf 'hello'" )
	dump , err := runner.Dump( runnerWanted( folder ) )
	if err != nil { t.Fatal( err ) }
	got , err := io.ReadAll( dump )
	if err != nil || string( got ) != "hello" { t.Fatalf( "%q %v" , got , err ) }
	dump.Close()
	if input := runnerNotes( t , folder , "input" ); input != "secret word\n" { t.Errorf( "input %q" , input ) }
	arguments := runnerNotes( t , folder , "args" )
	if strings.Contains( arguments , "secret" ) { t.Errorf( "password in arguments: %s" , arguments ) }
	want := []string{ "--quiet" , "--no-lock" , "--cache-dir" , runner.cache , "--repo" , filepath.Join( folder , "repo" ) , "dump" , "--" , "abcd" , "/some/file" }
	if got := strings.Split( strings.TrimSpace( arguments ) , "\n" ); strings.Join( got , "|" ) != strings.Join( want , "|" ) { t.Errorf( "arguments %q want %q" , got , want ) }
	for _ , line := range strings.Split( runnerNotes( t , folder , "env" ) , "\n" ) {
		if line == "" || strings.HasPrefix( line , "PATH=" ) || strings.HasPrefix( line , "PWD=" ) || strings.HasPrefix( line , "SHLVL=" ) || strings.HasPrefix( line , "_=" ) || strings.HasPrefix( line , "OLDPWD=" ) { continue }
		t.Errorf( "unexpected variable %q" , line )
	}
}

func TestRunnerDumpPasswordFile( t *testing.T ) {
	runner , folder := runnerFake( t , "cat > \"$NOTES/input\"\nprintf 'x'" )
	wanted := runnerWanted( folder )
	wanted.Password = repo.Password{ File: "/a/password" }
	dump , err := runner.Dump( wanted )
	if err != nil { t.Fatal( err ) }
	io.ReadAll( dump )
	dump.Close()
	if input := runnerNotes( t , folder , "input" ); input != "" { t.Errorf( "typed %q" , input ) }
	if arguments := runnerNotes( t , folder , "args" ); strings.Contains( arguments , "--password-file\n/a/password\ndump" ) == false { t.Errorf( "arguments %q" , arguments ) }
}

func TestRunnerDumpArchive( t *testing.T ) {
	runner , folder := runnerFake( t , "printf 'x'" )
	wanted := runnerWanted( folder )
	wanted.Archive = ArchiveZip
	dump , err := runner.Dump( wanted )
	if err != nil { t.Fatal( err ) }
	io.ReadAll( dump )
	dump.Close()
	if arguments := runnerNotes( t , folder , "args" ); strings.Contains( arguments , "dump\n--archive\nzip\n--\nabcd:/some/file\n/\n" ) == false { t.Errorf( "arguments %q" , arguments ) }
}

func TestRunnerDumpFailureIsNotAnEnd( t *testing.T ) {
	runner , folder := runnerFake( t , "printf 'part'\necho 'boom' >&2\nexit 3" )
	dump , err := runner.Dump( runnerWanted( folder ) )
	if err != nil { t.Fatal( err ) }
	got , err := io.ReadAll( dump )
	if string( got ) != "part" { t.Errorf( "got %q" , got ) }
	if err == nil || err.Error() != "restic dump failed (exit status: 3): boom" { t.Fatalf( "err %v" , err ) }
	// Every read after it says the same.
	if _ , again := dump.Read( make( []byte , 8 ) ); again == nil || again == io.EOF { t.Errorf( "again %v" , again ) }
	dump.Close()
}

func TestRunnerDumpCloseKillsAndFreesTheSeat( t *testing.T ) {
	runner , folder := runnerFake( t , "exec sleep 30" )
	runner.most = 1
	dump , err := runner.Dump( runnerWanted( folder ) )
	if err != nil { t.Fatal( err ) }
	started := time.Now()
	dump.Close()
	if time.Since( started ) > 5 * time.Second { t.Errorf( "close took %v" , time.Since( started ) ) }
	if dump.command.ProcessState == nil { t.Error( "child was not waited for" ) }
	// The seat is free again.
	other , err := runner.Dump( runnerWanted( folder ) )
	if err != nil { t.Fatal( err ) }
	other.Close()
	dump.Close()
	runner.seats.mu.Lock()
	count := runner.seats.count
	runner.seats.mu.Unlock()
	if count != 0 { t.Errorf( "seats %d" , count ) }
}

func TestRunnerSeatsAreLimited( t *testing.T ) {
	runner , folder := runnerFake( t , "exec sleep 30" )
	runner.most = 1
	old := runnerPatience
	runnerPatience = 300 * time.Millisecond
	defer func() { runnerPatience = old }()
	first , err := runner.Dump( runnerWanted( folder ) )
	if err != nil { t.Fatal( err ) }
	started := time.Now()
	_ , err = runner.Dump( runnerWanted( folder ) )
	var refused *refusal.Refusal
	if errors.As( err , &refused ) == false || refused.Status != 429 { t.Fatalf( "err %v" , err ) }
	if time.Since( started ) < 250 * time.Millisecond { t.Errorf( "did not wait: %v" , time.Since( started ) ) }
	// A place that is freed while waiting is taken.
	runnerPatience = 10 * time.Second
	var waiting sync.WaitGroup
	var second *Dump
	var second_err error
	waiting.Add( 1 )
	go func() {
		defer waiting.Done()
		second , second_err = runner.Dump( runnerWanted( folder ) )
	}()
	time.Sleep( 100 * time.Millisecond )
	first.Close()
	waiting.Wait()
	if second_err != nil { t.Fatal( second_err ) }
	second.Close()
}

func TestRunnerWaitIdle( t *testing.T ) {
	runner , folder := runnerFake( t , "exec sleep 30" )
	dump , err := runner.Dump( runnerWanted( folder ) )
	if err != nil { t.Fatal( err ) }
	var stop atomic.Bool
	ended := make( chan struct{} )
	go func() {
		runner.WaitIdle( &stop )
		close( ended )
	}()
	select {
	case <-ended:
		t.Fatal( "did not wait" )
	case <-time.After( 200 * time.Millisecond ):
	}
	dump.Close()
	select {
	case <-ended:
	case <-time.After( 3 * time.Second ):
		t.Fatal( "still waiting after the end" )
	}
	// Or told to stop.
	other , err := runner.Dump( runnerWanted( folder ) )
	if err != nil { t.Fatal( err ) }
	defer other.Close()
	ended = make( chan struct{} )
	go func() {
		runner.WaitIdle( &stop )
		close( ended )
	}()
	stop.Store( true )
	select {
	case <-ended:
	case <-time.After( 3 * time.Second ):
		t.Fatal( "stop was not seen" )
	}
}

func TestRunnerStartFailure( t *testing.T ) {
	runner := NewRunner( "/there/is/no/restic" , t.TempDir() , 1 )
	_ , err := runner.Dump( runnerWanted( t.TempDir() ) )
	if err == nil || strings.HasPrefix( err.Error() , "starting /there/is/no/restic: is restic installed?: " ) == false { t.Fatalf( "err %v" , err )}
	runner.seats.mu.Lock()
	count := runner.seats.count
	runner.seats.mu.Unlock()
	if count != 0 { t.Errorf( "seats %d" , count ) }
}

func TestRunnerInit( t *testing.T ) {
	runner , folder := runnerFake( t , "cat > \"$NOTES/input\"" )
	if err := runner.Init( repo.InFolder( filepath.Join( folder , "new" ) ) , "pw" ); err != nil { t.Fatal( err ) }
	if input := runnerNotes( t , folder , "input" ); input != "pw\n" { t.Errorf( "input %q" , input ) }
	if arguments := runnerNotes( t , folder , "args" ); arguments != "--quiet\n--no-cache\n--repo\n" + filepath.Join( folder , "new" ) + "\ninit\n" { t.Errorf( "arguments %q" , arguments ) }
	failing , _ := runnerFake( t , "echo ' it is there ' >&2\nexit 1" )
	err := failing.Init( repo.InFolder( filepath.Join( folder , "new" ) ) , "pw" )
	if err == nil || err.Error() != "restic init failed (exit status: 1): it is there" { t.Errorf( "err %v" , err ) }
}

func TestRunnerCheck( t *testing.T ) {
	runner , folder := runnerFake( t , "cat > /dev/null" )
	var stop atomic.Bool
	if err := runner.Check( repo.InFolder( filepath.Join( folder , "repo" ) ) , repo.Password{ Text: "pw" } , &stop ); err != nil { t.Fatal( err ) }
	want := "--quiet\n--no-lock\n--repo\n" + filepath.Join( folder , "repo" ) + "\n--cache-dir\n" + runner.cache + "\ncheck\n"
	if arguments := runnerNotes( t , folder , "args" ); arguments != want { t.Errorf( "arguments %q want %q" , arguments , want ) }
	failing , _ := runnerFake( t , "echo 'pack 1 is missing' >&2\nexit 1" )
	err := failing.Check( repo.InFolder( folder ) , repo.Password{ File: "/p" } , nil )
	if err == nil || err.Error() != "restic check found something wrong (exit status: 1): pack 1 is missing" { t.Errorf( "err %v" , err ) }
}

func TestRunnerCheckStops( t *testing.T ) {
	runner , folder := runnerFake( t , "exec sleep 30" )
	var stop atomic.Bool
	go func() {
		time.Sleep( 300 * time.Millisecond )
		stop.Store( true )
	}()
	started := time.Now()
	err := runner.Check( repo.InFolder( filepath.Join( folder , "repo" ) ) , repo.Password{ Text: "pw" } , &stop )
	if err == nil || err.Error() != "restic check was stopped" { t.Fatalf( "err %v" , err ) }
	if time.Since( started ) > 5 * time.Second { t.Errorf( "took %v" , time.Since( started ) ) }
}

func TestRunnerComplaintIsCut( t *testing.T ) {
	runner , folder := runnerFake( t , "head -c 100000 /dev/zero | tr '\\0' 'x' >&2\nexit 1" )
	err := runner.Check( repo.InFolder( folder ) , repo.Password{ File: "/p" } , nil )
	if err == nil { t.Fatal( "no error" ) }
	_ , text , _ := strings.Cut( err.Error() , "): " )
	if len( text ) != runnerComplaint { t.Errorf( "kept %d" , len( text ) ) }
}

func TestRunnerForget( t *testing.T ) {
	id := strings.Repeat( "ab" , 32 )
	runner , folder := runnerFake( t , "exit 0" )
	files := repo.InFolder( filepath.Join( folder , "repo" ) )
	if err := runner.Forget( files , repo.Password{ Text: "pw" } , "abcd" ); err == nil || err.Error() != "not the whole id of a snapshot" { t.Errorf( "err %v" , err ) }
	if err := runner.Forget( files , repo.Password{ Text: "pw" } , id ); err != nil { t.Fatal( err ) }
	want := "--cache-dir\n" + runner.cache + "\n--repo\n" + filepath.Join( folder , "repo" ) + "\n--quiet\nforget\n--\n" + id + "\n"
	if arguments := runnerNotes( t , folder , "args" ); arguments != want { t.Errorf( "arguments %q want %q" , arguments , want ) }
	locked , _ := runnerFake( t , "exit 11" )
	err := locked.Forget( files , repo.Password{ Text: "pw" } , id )
	var refused *refusal.Refusal
	if errors.As( err , &refused ) == false || refused.Status != 409 { t.Errorf( "err %v" , err ) }
	failing , _ := runnerFake( t , "echo no >&2\nexit 2" )
	err = failing.Forget( files , repo.Password{ Text: "pw" } , id )
	if err == nil || err.Error() != "restic forget failed (exit status: 2): no" { t.Errorf( "err %v" , err ) }
}

func TestRunnerFirstLost( t *testing.T ) {
	totals := `{"message_type":"statistics","removed":{"files":0,"dirs":0,"others":0},"changed_files":0}`
	cases := []struct{ name , body , lost string ; is_lost bool ; failure string }{
		{ "nothing" , "echo '" + totals + "'" , "" , false , "" },
		{ "added only" , "echo '{\"message_type\":\"change\",\"path\":\"/a\",\"modifier\":\"+\"}'\necho '" + totals + "'" , "" , false , "" },
		{ "removed file" , "echo '{\"message_type\":\"change\",\"path\":\"/a\",\"modifier\":\"+\"}'\necho '{\"message_type\":\"change\",\"path\":\"/b\",\"modifier\":\"-\"}'\necho '" + totals + "'" , "/b" , true , "" },
		{ "removed in totals" , "echo '{\"message_type\":\"statistics\",\"removed\":{\"files\":1,\"dirs\":0,\"others\":0},\"changed_files\":0}'" , "" , true , "" },
		{ "no totals" , "echo '{\"message_type\":\"statistics\"}'" , "" , false , "restic diff gave no totals" },
		{ "not json" , "echo nope" , "" , false , "restic diff said something else: not JSON" },
		{ "no statistics" , "echo '{\"message_type\":\"verbose_status\"}'" , "" , false , "restic diff failed (exit status: 0): " },
		{ "failed" , "echo '" + totals + "'\necho oh >&2\nexit 1" , "" , false , "restic diff failed (exit status: 1): oh" },
	}
	for _ , one := range cases {
		runner , folder := runnerFake( t , "cat > /dev/null\n" + one.body )
		lost , is_lost , err := runner.FirstLost( repo.InFolder( filepath.Join( folder , "repo" ) ) , repo.Password{ Text: "pw" } , "one" , "other" )
		if one.failure == "" && err != nil { t.Errorf( "%s: %v" , one.name , err ) ; continue }
		if one.failure != "" && ( err == nil || strings.HasPrefix( err.Error() , one.failure ) == false ) { t.Errorf( "%s: err %v want %s" , one.name , err , one.failure ) ; continue }
		if lost != one.lost || is_lost != one.is_lost { t.Errorf( "%s: got %q %v" , one.name , lost , is_lost ) }
	}
	runner , folder := runnerFake( t , "cat > /dev/null\nexit 0" )
	runner.FirstLost( repo.InFolder( filepath.Join( folder , "repo" ) ) , repo.Password{ Text: "pw" } , "one" , "other" )
	want := "--cache-dir\n" + runner.cache + "\n--repo\n" + filepath.Join( folder , "repo" ) + "\n--no-lock\n--json\ndiff\n--\none\nother\n"
	if arguments := runnerNotes( t , folder , "args" ); arguments != want { t.Errorf( "arguments %q want %q" , arguments , want ) }
}

// runnerSamples is the folder scripts/make_test_repos.sh fills.
func runnerSamples( t *testing.T ) ( folder string ) {
	t.Helper()
	folder = filepath.Join( ".." , ".." , ".run" , "test-repos" )
	if _ , err := os.Stat( filepath.Join( folder , "test.pass" ) ); err != nil { t.Skip( "scripts/make_test_repos.sh was not run" ) }
	return
}

// The real restic, on copies of the sample repos that scripts/make_test_repos.sh makes.
func runnerReal( t *testing.T ) ( runner *Runner , files *repo.Files , password repo.Password ) {
	t.Helper()
	binary , err := exec.LookPath( "restic" )
	if err != nil { t.Skip( "restic is not installed" ) }
	samples := runnerSamples( t )
	folder := t.TempDir()
	if out , err := exec.Command( "cp" , "-R" , filepath.Join( samples , "alpha" ) , filepath.Join( folder , "alpha" ) ).CombinedOutput(); err != nil { t.Fatalf( "%v: %s" , err , out ) }
	runner = NewRunner( binary , filepath.Join( folder , "cache" ) , 2 )
	files = repo.InFolder( filepath.Join( folder , "alpha" ) )
	password = repo.Password{ File: filepath.Join( samples , "test.pass" ) }
	return
}

func TestRunnerRealRestic( t *testing.T ) {
	runner , files , password := runnerReal( t )
	var stop atomic.Bool
	if err := runner.Check( files , password , &stop ); err != nil { t.Fatal( err ) }
	// The wrong password is an error, with what restic said.
	if err := runner.Check( files , repo.Password{ Text: "wrong" } , &stop ); err == nil || strings.Contains( err.Error() , "restic check found something wrong" ) == false { t.Errorf( "err %v" , err ) }
	// A folder of a snapshot, as a tar.
	opened , err := repo.Open( files , password )
	if err != nil { t.Fatal( err ) }
	found , err := opened.Snapshots()
	opened.Close()
	if err != nil || len( found ) < 2 { t.Fatalf( "%v %d" , err , len( found ) ) }
	dump , err := runner.Dump( &Wanted{ Repo: files , Password: password , Snapshot: found[ 0 ].ID , Path: found[ 0 ].Paths[ 0 ] , Archive: ArchiveTar } )
	if err != nil { t.Fatal( err ) }
	got , err := io.ReadAll( dump )
	dump.Close()
	if err != nil || len( got ) < 1024 { t.Fatalf( "%d bytes, %v" , len( got ) , err ) }
	// A dump of what is not there is an error, not a short file.
	dump , err = runner.Dump( &Wanted{ Repo: files , Password: password , Snapshot: found[ 0 ].ID , Path: "/there/is/nothing" } )
	if err != nil { t.Fatal( err ) }
	_ , err = io.ReadAll( dump )
	dump.Close()
	if err == nil || strings.HasPrefix( err.Error() , "restic dump failed (exit status: " ) == false { t.Errorf( "err %v" , err ) }
	// One snapshot against another.
	if _ , _ , err = runner.FirstLost( files , password , found[ 0 ].ID , found[ 1 ].ID ); err != nil { t.Errorf( "diff %v" , err ) }
	// Forget the last one with the id that is whole.
	last := found[ len( found ) - 1 ].ID
	if err = runner.Forget( files , password , last ); err != nil { t.Fatal( err ) }
	opened , err = repo.Open( files , password )
	if err != nil { t.Fatal( err ) }
	after , err := opened.Snapshots()
	opened.Close()
	if err != nil || len( after ) != len( found ) - 1 { t.Errorf( "%d of %d, %v" , len( after ) , len( found ) , err ) }
}

func TestRunnerRealInit( t *testing.T ) {
	runner , _ , _ := runnerReal( t )
	folder := filepath.Join( t.TempDir() , "new" )
	files := repo.InFolder( folder )
	if err := runner.Init( files , "a new password" ); err != nil { t.Fatal( err ) }
	var stop atomic.Bool
	if err := runner.Check( files , repo.Password{ Text: "a new password" } , &stop ); err != nil { t.Fatal( err ) }
	if err := runner.Init( files , "again" ); err == nil || strings.HasPrefix( err.Error() , "restic init failed (exit status: " ) == false { t.Errorf( "err %v" , err ) }
}

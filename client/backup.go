package main

import (
	bytes "bytes"
	json "encoding/json"
	fmt "fmt"
	os "os"
	exec "os/exec"
	runtime "runtime"
	strconv "strconv"
	strings "strings"
	sync "sync"
	time "time"

	wire "resticbrowser/server/wire"
)

const (
	reportEvery = 3 * time.Second
	// tellFor is how long a run is told to the server: it gives a run up after
	// half an hour without a word.
	tellFor = 30 * time.Minute
)

// heard is what the output of restic has said so far.
type heard struct {
	progress   wire.Progress
	errors     uint64
	firstError string
	// complaint is the last thing it said that was no JSON, or that it ended with.
	complaint string
}

// firstChars is the text cut to that many characters.
func firstChars( text string , count int ) ( cut string ) {
	cut = text
	if len( text ) <= count { return }
	runes := []rune( text )
	if len( runes ) > count { cut = string( runes[ : count ] ) }
	return
}

// number is a field that is a whole number, and 0 when it is not.
func number( said map[ string ]any , name string ) ( value uint64 ) {
	value , _ = whole( said[ name ] )
	return
}

func whole( field any ) ( value uint64 , ok bool ) {
	text , is := field.( json.Number )
	if is == false { return }
	value , err := strconv.ParseUint( text.String() , 10 , 64 )
	ok = err == nil
	return
}

func textOf( field any ) ( text string , ok bool ) {
	text , ok = field.( string )
	return
}

// Line takes in a line restic said.
func ( said *heard ) Line( line string ) {
	var parsed any
	if json.Valid( []byte( line ) ) {
		decoder := json.NewDecoder( strings.NewReader( line ) )
		decoder.UseNumber()
		decoder.Decode( &parsed )
	} else {
		if strings.TrimSpace( line ) != "" { said.complaint = firstChars( strings.TrimSpace( line ) , 500 ) }
		return
	}
	fields , _ := parsed.( map[ string ]any )
	progress := &said.progress
	kind , _ := textOf( fields[ "message_type" ] )
	switch kind {
	case "status":
		progress.FilesDone = number( fields , "files_done" )
		progress.FilesTotal = number( fields , "total_files" )
		progress.BytesDone = number( fields , "bytes_done" )
		progress.BytesTotal = number( fields , "total_bytes" )
	case "summary":
		progress.FilesNew = number( fields , "files_new" )
		progress.FilesChanged = number( fields , "files_changed" )
		if packed , ok := whole( fields[ "data_added_packed" ] ); ok {
			progress.BytesAdded = packed
		} else {
			progress.BytesAdded = number( fields , "data_added" )
		}
		progress.FilesTotal = number( fields , "total_files_processed" )
		progress.FilesDone = progress.FilesTotal
		progress.BytesTotal = number( fields , "total_bytes_processed" )
		progress.BytesDone = progress.BytesTotal
		progress.Snapshot , _ = textOf( fields[ "snapshot_id" ] )
	case "error":
		said.errors++
		if said.firstError == "" {
			message := "a file could not be read"
			inside , _ := fields[ "error" ].( map[ string ]any )
			if words , ok := textOf( inside[ "message" ] ); ok {
				message = words
			} else if words , ok := textOf( fields[ "error" ] ); ok {
				message = words
			}
			said.firstError = firstChars( message , 300 )
		}
	case "exit_error":
		words , _ := textOf( fields[ "message" ] )
		said.complaint = firstChars( words , 500 )
	}
}

// Ended is what to say in the end, from the code restic ended with. The code
// is -1 when there was none, as when a signal ended it.
func ( said *heard ) Ended( code int ) ( progress wire.Progress ) {
	is_denied := runtime.GOOS == "darwin" && strings.Contains( said.firstError , "operation not permitted" )
	hint := ""
	if is_denied { hint = " " + privacy }
	unread := fmt.Sprintf( "%d files or folders could not be read, the first: %s.%s" , said.errors , said.firstError , hint )
	progress = said.progress
	switch {
	case code == 0:
		progress.State , progress.Problem = wire.Done , ""
	case code == 3:
		progress.State , progress.Problem = wire.Partial , unread
	case said.complaint != "":
		progress.State , progress.Problem = wire.Failed , said.complaint
	case said.errors > 0:
		progress.State , progress.Problem = wire.Failed , unread
	case code < 0:
		progress.State , progress.Problem = wire.Failed , "restic ended with a signal"
	default:
		progress.State , progress.Problem = wire.Failed , fmt.Sprintf( "restic ended with code %d" , code )
	}
	return
}

// listener gives the lines restic writes, as they come.
type listener struct {
	lock    *sync.Mutex
	said    *heard
	partial bytes.Buffer
}

func ( listen *listener ) Write( raw []byte ) ( written int , err error ) {
	written = len( raw )
	for len( raw ) > 0 {
		end := bytes.IndexByte( raw , '\n' )
		if end < 0 {
			listen.partial.Write( raw )
			return
		}
		listen.partial.Write( raw[ : end + 1 ] )
		raw = raw[ end + 1 : ]
		listen.flush()
	}
	return
}

// flush takes in what is left, which has no end of line.
func ( listen *listener ) flush() {
	if listen.partial.Len() == 0 { return }
	line := strings.ToValidUTF8( listen.partial.String() , "\uFFFD" )
	listen.partial.Reset()
	listen.lock.Lock()
	listen.said.Line( line )
	listen.lock.Unlock()
}

// stop ends a program that was started, and waits for it.
func stop( command *exec.Cmd ) {
	if command != nil && command.Process != nil {
		command.Process.Kill()
		command.Wait()
	}
}

// Backup backs one folder up. An error means the server never let it begin.
// isCancelled is asked all along, with the run's id.
func Backup( link *Link , place *Place , task *wire.Task , folder string , isCancelled func( string ) bool ) ( progress wire.Progress , err error ) {
	var started wire.Started
	if err = link.Ask( "/api/client/runs" , &wire.Start{ Task: task.ID } , &started ); err != nil { return }
	progress , failure := backUp( link , place , task , folder , &started , isCancelled )
	if failure != nil { progress = wire.Progress{ State: wire.Failed , Problem: failure.Error() } }
	tell( link , started.Run , &progress )
	return
}

// tell says how it ended until the server has heard it.
func tell( link *Link , run string , progress *wire.Progress ) {
	since , wait := time.Now() , time.Second
	for time.Since( since ) < tellFor {
		_ , err := link.Post( "/api/client/runs/" + pathPart( run ) + "/progress" , progress )
		if err == nil { return }
		if status := statusOf( err ); status != 0 && status < 500 && status != 429 { return }
		time.Sleep( wait )
		wait = min( wait * 2 , time.Minute )
	}
}

// restic's own settings must not change what this one does.
var unwanted = []string{ "RESTIC_REPOSITORY" , "RESTIC_REPOSITORY_FILE" , "RESTIC_PASSWORD" , "RESTIC_PASSWORD_FILE" , "RESTIC_PASSWORD_COMMAND" , "RESTIC_KEY_HINT" , "RESTIC_FEATURES" , "HTTP_PROXY" , "http_proxy" }

func isUnwanted( pair string ) ( unwantedOne bool ) {
	name , _ , _ := strings.Cut( pair , "=" )
	for _ , each := range unwanted {
		if name == each || ( runtime.GOOS == "windows" && strings.EqualFold( name , each ) ) { return true }
	}
	return
}

func backUp( link *Link , place *Place , task *wire.Task , folder string , started *wire.Started , isCancelled func( string ) bool ) ( progress wire.Progress , err error ) {
	proxy , err := StartProxy( link , started.Run )
	if err != nil { return }
	defer proxy.Close()
	arguments := []string{ "--json" , "--repo" , fmt.Sprintf( "rest:http://127.0.0.1:%d/" , proxy.Port ) , "--cache-dir" , place.Cache() ,
		"backup" , "--skip-if-unchanged" , "--host" , started.Host ,
		// Its last snapshot is found by the task's tag, wherever the drive was.
		"--group-by" , "host,tags" , "--tag" , strings.Join( started.Tags , "," ) }
	for _ , name := range junk { arguments = append( arguments , "--iexclude=" + name ) }
	for _ , pattern := range task.Excludes { arguments = append( arguments , "--exclude=" + pattern ) }
	arguments = append( arguments , "--" , folder )
	command := Quiet( place.Restic() , arguments... )
	environment := []string{}
	for _ , pair := range os.Environ() {
		if isUnwanted( pair ) == false { environment = append( environment , pair ) }
	}
	command.Env = append( append( environment , proxy.Environment()... ) , "RESTIC_PROGRESS_FPS=0.5" )
	input , err := command.StdinPipe()
	if err != nil { return }
	lock := &sync.Mutex{}
	said := &heard{}
	output , errors := &listener{ lock: lock , said: said } , &listener{ lock: lock , said: said }
	command.Stdout , command.Stderr = output , errors
	if err = command.Start(); err != nil {
		err = fmt.Errorf( "restic did not start: %w" , err )
		return
	}
	// Not in its arguments or its environment, where others can look.
	fmt.Fprintf( input , "%s\n" , started.Password )
	input.Close()
	waited := make( chan struct{} )
	go func() {
		command.Wait()
		close( waited )
	}()
	// Ends restic when what runs it goes away.
	defer func() {
		command.Process.Kill()
		<-waited
	}()
	awake := stayAwake( command.Process.Pid )
	defer stop( awake )

	snapshot := func() ( now wire.Progress ) {
		lock.Lock()
		defer lock.Unlock()
		now = said.progress
		return
	}
	told , address := time.Now() , "/api/client/runs/" + pathPart( started.Run ) + "/progress"
	ticker := time.NewTicker( 200 * time.Millisecond )
	defer ticker.Stop()
waiting:
	for {
		select {
		case <-waited:
			break waiting
		case <-ticker.C:
		}
		if isCancelled( started.Run ) {
			progress = snapshot()
			progress.State = wire.Cancelled
			return
		}
		if reason := proxy.Over(); reason != "" {
			progress = snapshot()
			progress.State , progress.Problem = wire.Failed , reason
			return
		}
		if time.Since( told ) > reportEvery {
			link.Post( address , snapshot() )
			told = time.Now()
		}
	}
	output.flush()
	errors.flush()
	code := command.ProcessState.ExitCode()
	lock.Lock()
	progress = said.Ended( code )
	lock.Unlock()
	// What the server said is a better reason than what restic made of it.
	if reason := proxy.Over(); reason != "" && progress.State == wire.Failed { progress.Problem = reason }
	return
}

// stayAwake keeps a Mac that nobody touches from sleeping in the middle of it.
func stayAwake( restic int ) ( command *exec.Cmd ) {
	if runtime.GOOS != "darwin" { return }
	made := Quiet( "/usr/bin/caffeinate" , "-i" , "-w" , strconv.Itoa( restic ) )
	if made.Start() != nil { return }
	command = made
	return
}

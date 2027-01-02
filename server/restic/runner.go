package restic

// Runs `restic dump` for downloads and previews, `restic init` for a new repo,
// `restic check` for a merged one, and `restic diff` and `restic forget` to
// take a snapshot off the list.
//
// restic gets an empty environment but PATH (and what its repo needs), and the
// password is never in its arguments: a file, or its input.

import (
	bufio "bufio"
	json "encoding/json"
	errors "errors"
	fmt "fmt"
	io "io"
	log "log"
	os "os"
	exec "os/exec"
	strings "strings"
	strconv "strconv"
	sync "sync"
	atomic "sync/atomic"
	time "time"
	utf8 "unicode/utf8"

	names "resticbrowser/server/names"
	refusal "resticbrowser/server/refusal"
	repo "resticbrowser/server/repo"
	repostore "resticbrowser/server/repostore"
)

const (
	// runnerComplaint is how much of what restic complains about is kept.
	runnerComplaint = 4096
	// runnerLocked is what restic ends with when somebody else has locked the repo.
	runnerLocked = 11
)

// runnerPatience is how long a download waits for one of the others to end.
// It is a variable only so a test need not wait that long.
var runnerPatience = 20 * time.Second

// Archive is how a folder is taken out of a repo.
type Archive string

const (
	ArchiveZip Archive = "zip"
	ArchiveTar Archive = "tar"
)

// Extension is the file name's end.
func ( archive Archive ) Extension() ( extension string ) {
	extension = string( archive )
	return
}

// Wanted is what to take out of a repo.
type Wanted struct {
	Repo     *repo.Files
	Password repo.Password
	Snapshot string
	Path     string
	// Archive is set for a folder.
	Archive Archive
}

// Runner runs restic.
type Runner struct {
	binary string
	cache  string
	most   int
	seats  runnerSeats
}

// NewRunner is a runner of the restic program at binary. cache is the folder
// restic keeps what it reads in, and most is how many downloads run at once.
func NewRunner( binary string , cache string , most int ) ( runner *Runner ) {
	runner = &Runner{ binary: binary , cache: cache , most: most }
	runner.seats.changed = make( chan struct{} )
	return
}

// runnerSeats counts the restic programs that run for downloads.
type runnerSeats struct {
	mu    sync.Mutex
	count int
	// changed is closed, and made again, each time one ends.
	changed chan struct{}
}

// runnerSeat is one of the places for a running restic, given back by release.
type runnerSeat struct {
	seats *runnerSeats
	once  sync.Once
}

func ( seat *runnerSeat ) release() {
	seat.once.Do( func() {
		seat.seats.mu.Lock()
		seat.seats.count--
		close( seat.seats.changed )
		seat.seats.changed = make( chan struct{} )
		seat.seats.mu.Unlock()
	})
}

// sit waits for a place, for a while.
func ( runner *Runner ) sit() ( seat *runnerSeat , err error ) {
	started := time.Now()
	runner.seats.mu.Lock()
	for runner.seats.count >= runner.most {
		left := runnerPatience - time.Since( started )
		if left <= 0 {
			runner.seats.mu.Unlock()
			err = &refusal.Refusal{ Status: 429 , Code: "rate_limited" , Message: "too many downloads are running: try again in a moment" , RetryAfter: 5 }
			return
		}
		changed := runner.seats.changed
		runner.seats.mu.Unlock()
		timer := time.NewTimer( left )
		select {
		case <-changed:
		case <-timer.C:
		}
		timer.Stop()
		runner.seats.mu.Lock()
	}
	runner.seats.count++
	runner.seats.mu.Unlock()
	seat = &runnerSeat{ seats: &runner.seats }
	return
}

// WaitIdle waits until no download runs, or it is told to stop.
func ( runner *Runner ) WaitIdle( stop *atomic.Bool ) {
	runner.seats.mu.Lock()
	for runner.seats.count > 0 && ( stop == nil || stop.Load() == false ) {
		changed := runner.seats.changed
		runner.seats.mu.Unlock()
		timer := time.NewTimer( time.Second )
		select {
		case <-changed:
		case <-timer.C:
		}
		timer.Stop()
		runner.seats.mu.Lock()
	}
	runner.seats.mu.Unlock()
}

// runnerSetEnv sets a variable of the environment a command gets.
func runnerSetEnv( command *exec.Cmd , name string , value string ) {
	kept := make( []string , 0 , len( command.Env ) + 1 )
	for _ , each := range command.Env {
		if strings.HasPrefix( each , name + "=" ) == false { kept = append( kept , each ) }
	}
	command.Env = append( kept , name + "=" + value )
}

// runnerCommand is restic with the arguments before the repo's own: nothing in
// its environment yet.
func ( runner *Runner ) command( arguments ...string ) ( command *exec.Cmd ) {
	command = exec.Command( runner.binary , arguments... )
	command.Env = []string{}
	return
}

// runnerPath gives restic the PATH, which is only for finding restic itself.
func runnerPath( command *exec.Cmd ) {
	if path , has := os.LookupEnv( "PATH" ); has { runnerSetEnv( command , "PATH" , path ) }
}

// runnerLossy is bytes as text, each piece that is not UTF-8 as one U+FFFD.
func runnerLossy( raw []byte ) ( text string ) {
	if utf8.Valid( raw ) { return string( raw ) }
	var out strings.Builder
	for at := 0; at < len( raw ); {
		first := raw[ at ]
		if first < 0x80 {
			out.WriteByte( first )
			at++
			continue
		}
		low , high , more := byte( 0x80 ) , byte( 0xBF ) , 0
		switch {
		case first >= 0xC2 && first <= 0xDF:
			more = 1
		case first == 0xE0:
			low , more = 0xA0 , 2
		case ( first >= 0xE1 && first <= 0xEC ) || first == 0xEE || first == 0xEF:
			more = 2
		case first == 0xED:
			high , more = 0x9F , 2
		case first == 0xF0:
			low , more = 0x90 , 3
		case first >= 0xF1 && first <= 0xF3:
			more = 3
		case first == 0xF4:
			high , more = 0x8F , 3
		default:
			out.WriteString( "\uFFFD" )
			at++
			continue
		}
		end , whole := at + 1 , true
		for count := 0; count < more; count++ {
			if end >= len( raw ) || raw[ end ] < low || raw[ end ] > high {
				whole = false
				break
			}
			end++
			low , high = 0x80 , 0xBF
		}
		if whole { out.Write( raw[ at:end ] ) } else { out.WriteString( "\uFFFD" ) }
		at = end
	}
	text = out.String()
	return
}

// runnerProcess is a restic that runs, with the ends of its pipes that this side has.
type runnerProcess struct {
	command *exec.Cmd
	// output and errors are nil where restic's output goes nowhere, or is not piped.
	output *os.File
	errors *os.File
}

// runnerStart starts restic. Its input is the password when it is typed, and
// then it ends; with no input it is the null device, unless piped is set, and
// then nothing is typed and it ends all the same.
func ( runner *Runner ) start( command *exec.Cmd , typed *string , piped bool , out bool , errs bool ) ( process *runnerProcess , err error ) {
	process = &runnerProcess{ command: command }
	var input_read , input_write , output_write , errors_write *os.File
	closeAll := func() {
		for _ , one := range []*os.File{ input_read , input_write , output_write , errors_write , process.output , process.errors } {
			if one != nil { one.Close() }
		}
	}
	if typed != nil || piped {
		if input_read , input_write , err = os.Pipe(); err != nil { return nil , err }
		command.Stdin = input_read
	}
	if out {
		if process.output , output_write , err = os.Pipe(); err != nil { closeAll() ; return nil , err }
		command.Stdout = output_write
	}
	if errs {
		if process.errors , errors_write , err = os.Pipe(); err != nil { closeAll() ; return nil , err }
		command.Stderr = errors_write
	}
	if err = command.Start(); err != nil {
		closeAll()
		err = fmt.Errorf( "starting %s: is restic installed?: %w" , runner.binary , err )
		return nil , err
	}
	// The child has its own ends now.
	for _ , one := range []*os.File{ input_read , output_write , errors_write } {
		if one != nil { one.Close() }
	}
	if input_write != nil {
		// If restic is already gone, what it said is the better answer.
		if typed != nil { input_write.WriteString( *typed + "\n" ) }
		input_write.Close()
	}
	return
}

// runnerComplaining reads what restic complains about, so it never waits for
// room to say it. The rest is read and dropped.
func runnerComplaining( errs *os.File ) ( complaint <-chan string ) {
	told := make( chan string , 1 )
	go func() {
		defer errs.Close()
		text , _ := io.ReadAll( io.LimitReader( errs , runnerComplaint ) )
		io.Copy( io.Discard , errs )
		told <- strings.TrimSpace( runnerLossy( text ) )
	}()
	complaint = told
	return
}

// runnerTyped is the password to type, if it is not in a file.
func runnerTyped( password repo.Password ) ( typed *string ) {
	if password.File == "" { typed = &password.Text }
	return
}

// Dump starts restic and answers a reader of the bytes. Close it: that ends restic.
func ( runner *Runner ) Dump( wanted *Wanted ) ( dump *Dump , err error ) {
	seat , err := runner.sit()
	if err != nil { return }
	defer func() {
		if err != nil { seat.release() }
	}()
	command := runner.command( "--quiet" , "--no-lock" , "--cache-dir" , runner.cache )
	if err = wanted.Repo.TellRestic( command ); err != nil { return }
	if wanted.Password.File != "" { command.Args = append( command.Args , "--password-file" , wanted.Password.File ) }
	command.Args = append( command.Args , "dump" )
	runnerPath( command )
	if wanted.Archive != "" {
		// snapshot:folder makes the archive hold the folder's own files, and
		// not every folder above it.
		command.Args = append( command.Args , "--archive" , wanted.Archive.Extension() , "--" , wanted.Snapshot + ":" + names.ToOS( wanted.Path ) , "/" )
	} else {
		command.Args = append( command.Args , "--" , wanted.Snapshot , names.ToOS( wanted.Path ) )
	}
	// With no other source for it, restic reads the password from its input:
	// not in the arguments, the environment or a file, where others can look.
	process , err := runner.start( command , runnerTyped( wanted.Password ) , false , true , true )
	if err != nil { return }
	dump = &Dump{ command: command , output: process.output , complaint: runnerComplaining( process.errors ) , seat: seat }
	return
}

// Init makes a new, empty repo in a folder that is not there yet.
func ( runner *Runner ) Init( folder *repo.Files , password string ) ( err error ) {
	command := runner.command( "--quiet" , "--no-cache" )
	if err = folder.TellRestic( command ); err != nil { return }
	command.Args = append( command.Args , "init" )
	runnerPath( command )
	process , err := runner.start( command , &password , true , false , true )
	if err != nil { return }
	text , _ := io.ReadAll( process.errors )
	process.errors.Close()
	command.Wait()
	if command.ProcessState.Success() == false {
		err = fmt.Errorf( "restic init failed (%s): %s" , runnerStatus( command.ProcessState ) , strings.TrimSpace( runnerLossy( text ) ) )
	}
	return
}

// Check has restic look for anything wrong with how a repo fits together. It
// does not read the contents of files.
func ( runner *Runner ) Check( folder *repo.Files , password repo.Password , stop *atomic.Bool ) ( err error ) {
	command := runner.command( "--quiet" , "--no-lock" )
	if err = folder.TellRestic( command ); err != nil { return }
	command.Args = append( command.Args , "--cache-dir" , runner.cache )
	if password.File != "" { command.Args = append( command.Args , "--password-file" , password.File ) }
	command.Args = append( command.Args , "check" )
	runnerPath( command )
	process , err := runner.start( command , runnerTyped( password ) , true , false , true )
	if err != nil { return }
	complaint := runnerComplaining( process.errors )
	ended := make( chan struct{} )
	go func() {
		command.Wait()
		close( ended )
	}()
	for waiting := true; waiting; {
		timer := time.NewTimer( 200 * time.Millisecond )
		select {
		case <-ended:
			waiting = false
		case <-timer.C:
			if stop != nil && stop.Load() {
				command.Process.Kill()
				<-ended
				timer.Stop()
				err = errors.New( "restic check was stopped" )
				return
			}
		}
		timer.Stop()
	}
	text := <-complaint
	if command.ProcessState.Success() == false { err = fmt.Errorf( "restic check found something wrong (%s): %s" , runnerStatus( command.ProcessState ) , text ) }
	return
}

// startReading starts a restic that reads folder or changes its list of snapshots.
func ( runner *Runner ) startReading( folder *repo.Files , password repo.Password , arguments ...string ) ( process *runnerProcess , err error ) {
	command := runner.command( "--cache-dir" , runner.cache )
	if err = folder.TellRestic( command ); err != nil { return }
	if password.File != "" { command.Args = append( command.Args , "--password-file" , password.File ) }
	command.Args = append( command.Args , arguments... )
	runnerPath( command )
	process , err = runner.start( command , runnerTyped( password ) , true , true , true )
	return
}

// runnerStop ends a restic and waits for it.
func runnerStop( process *runnerProcess ) {
	process.command.Process.Kill()
	process.command.Wait()
	process.output.Close()
}

// runnerNumber is a JSON number that is a whole number of 0 or more, as serde's as_u64 has it.
func runnerNumber( value any ) ( number uint64 , ok bool ) {
	text , is_number := value.( json.Number )
	if is_number == false || text == "" { return }
	for _ , char := range string( text ) {
		if char < '0' || char > '9' { return }
	}
	parsed , err := strconv.ParseUint( string( text ) , 10 , 64 )
	number , ok = parsed , err == nil
	return
}

// FirstLost asks restic for the first thing snapshot one has that other does
// not, or has in another version. is_lost is false when there is nothing.
func ( runner *Runner ) FirstLost( folder *repo.Files , password repo.Password , one string , other string ) ( lost string , is_lost bool , err error ) {
	process , err := runner.startReading( folder , password , "--no-lock" , "--json" , "diff" , "--" , one , other )
	if err != nil { return }
	complaint := runnerComplaining( process.errors )
	is_whole := false
	failed := func( problem error ) {
		// restic is not left running, nor unwaited for.
		lost , is_lost , err = "" , false , problem
		runnerStop( process )
		<-complaint
	}
	reader := bufio.NewReader( process.output )
	for {
		line , read_err := reader.ReadString( '\n' )
		if read_err != nil && ( read_err != io.EOF || line == "" ) {
			if read_err != io.EOF { failed( read_err ) ; return }
			break
		}
		line = strings.TrimSuffix( strings.TrimSuffix( line , "\n" ) , "\r" )
		if utf8.ValidString( line ) == false {
			failed( errors.New( "stream did not contain valid UTF-8" ) )
			return
		}
		said , parse_err := runnerLine( line )
		if parse_err != nil {
			failed( fmt.Errorf( "restic diff said something else: %w" , parse_err ) )
			return
		}
		switch said[ "message_type" ] {
		case "statistics":
			removed , _ := said[ "removed" ].( map[string]any )
			var gone uint64
			all := true
			for _ , kind := range []string{ "files" , "dirs" , "others" } {
				count , ok := runnerNumber( removed[ kind ] )
				all = all && ok
				gone += count
			}
			changed , has_changed := runnerNumber( said[ "changed_files" ] )
			if all == false || has_changed == false {
				failed( errors.New( "restic diff gave no totals" ) )
				return
			}
			if ( gone != 0 || changed != 0 ) && is_lost == false { lost , is_lost = "" , true }
			is_whole = true
		case "change":
			if said[ "modifier" ] != "+" && is_lost == false {
				path , _ := said[ "path" ].( string )
				lost , is_lost = path , true
			}
		}
		if read_err == io.EOF { break }
	}
	command := process.command
	command.Wait()
	process.output.Close()
	text := <-complaint
	if command.ProcessState.Success() == false || is_whole == false {
		lost , is_lost = "" , false
		err = fmt.Errorf( "restic diff failed (%s): %s" , runnerStatus( command.ProcessState ) , text )
	}
	return
}

// runnerLine reads one line of restic's JSON. What is not an object has no members.
func runnerLine( line string ) ( said map[string]any , err error ) {
	if json.Valid( []byte( line ) ) == false {
		err = errors.New( "not JSON" )
		return
	}
	decoder := json.NewDecoder( strings.NewReader( line ) )
	decoder.UseNumber()
	var value any
	if err = decoder.Decode( &value ); err != nil { return }
	said , _ = value.( map[string]any )
	if said == nil { said = map[string]any{} }
	return
}

// Forget takes one snapshot, by its whole id, off a repo's list. Its files stay
// in the repo. restic locks the repo for it, and nothing breaks another's lock.
func ( runner *Runner ) Forget( folder *repo.Files , password repo.Password , id string ) ( err error ) {
	if repostore.IsID( id ) == false {
		err = errors.New( "not the whole id of a snapshot" )
		return
	}
	process , err := runner.startReading( folder , password , "--quiet" , "forget" , "--" , id )
	if err != nil { return }
	complaint := runnerComplaining( process.errors )
	io.Copy( io.Discard , process.output )
	process.output.Close()
	command := process.command
	command.Wait()
	text := <-complaint
	if command.ProcessState.ExitCode() == runnerLocked {
		err = refusal.Conflict( "something else is using this repo now, so nothing was removed: try again when it is done" )
		return
	}
	if command.ProcessState.Success() == false { err = fmt.Errorf( "restic forget failed (%s): %s" , runnerStatus( command.ProcessState ) , text ) }
	return
}

// Dump is restic's output, as it comes. Close it, which ends restic.
type Dump struct {
	command   *exec.Cmd
	output    *os.File
	complaint <-chan string
	seat      *runnerSeat

	waitOnce   sync.Once
	finishOnce sync.Once
	closeOnce  sync.Once
	ended      atomic.Bool
	// result is how the dump ended, for every read after it.
	result error
}

func ( dump *Dump ) wait() {
	dump.waitOnce.Do( func() { dump.command.Wait() } )
}

// finish: the end of the output is only the end of the file if restic says so.
func ( dump *Dump ) finish() ( err error ) {
	dump.finishOnce.Do( func() {
		dump.wait()
		dump.ended.Store( true )
		complaint := <-dump.complaint
		status := dump.command.ProcessState
		if status.Success() { return }
		log.Printf( "[restic] dump failed (%s): %s" , runnerStatus( status ) , complaint )
		dump.result = fmt.Errorf( "restic dump failed (%s): %s" , runnerStatus( status ) , complaint )
	})
	err = dump.result
	return
}

// Read gives restic's output. It ends with io.EOF only when restic ended well.
func ( dump *Dump ) Read( into []byte ) ( count int , err error ) {
	count , err = dump.output.Read( into )
	if err == io.EOF && count == 0 && len( into ) > 0 {
		if finished := dump.finish(); finished != nil { err = finished }
	}
	return
}

// Close ends restic, if it did not end, and waits for it.
func ( dump *Dump ) Close() ( err error ) {
	dump.closeOnce.Do( func() {
		if dump.ended.Load() == false { dump.command.Process.Kill() }
		dump.wait()
		dump.output.Close()
		dump.seat.release()
	})
	return
}

package main

import (
	json "encoding/json"
	errors "errors"
	fmt "fmt"
	os "os"
	sort "sort"
	sync "sync"
	time "time"

	wire "resticbrowser/server/wire"
)

const (
	// lookEvery is how soon a due backup, or a drive that is there again, is noticed.
	lookEvery = 5 * time.Second
	// tunnelAgain is how soon a host that did not work is tried again.
	tunnelAgain = 5 * time.Minute
	// tunnelFails are the polls that may fail through a tunnel before HTTPS is tried.
	tunnelFails = 2
	// hold is how long a task waits after it ran or could not start.
	hold          = time.Minute
	updateAgain   = time.Hour
	longestWait   = time.Minute
	unlinkedWait  = 10 * time.Minute
	lockWait      = 10 * time.Second
)

// Status is what `restic-client status` shows.
type Status struct {
	At  int64    `json:"at"`
	Via wire.Via `json:"via"`
	// Problem is why the server was not reached.
	Problem    string          `json:"problem"`
	SshProblem string          `json:"ssh_problem"`
	Running    string          `json:"running"`
	Tasks      []wire.Task     `json:"tasks"`
	Standing   []wire.Standing `json:"standing"`
}

// MarshalJSON writes every list as a list, never null.
func ( status Status ) MarshalJSON() ( raw []byte , err error ) {
	type plain Status
	if status.Tasks == nil { status.Tasks = []wire.Task{} }
	if status.Standing == nil { status.Standing = []wire.Standing{} }
	raw , err = json.Marshal( plain( status ) )
	return
}

// workState is what the asking and the working share.
type workState struct {
	tasks  []wire.Task
	drives []wire.Drive
	// polls are the ones begun. The answer to one from before a backup ended
	// does not know of that backup.
	polls       uint64
	trustedFrom uint64
	cancel      []string
	program     string
	restic      string
	running     string
	isUnlinked  bool
}

type shared struct {
	place *Place
	link  *Link

	lock    sync.Mutex
	state   workState
	changed chan struct{}
}

// notify has the worker look again.
func ( both *shared ) notify() {
	select {
	case both.changed <- struct{}{}:
	default:
	}
}

// Serve asks the server for work in one goroutine, and does it in the
// calling one, a backup at a time.
func Serve( place Place ) ( err error ) {
	settings , err := place.Settings()
	if err != nil { return }
	// The copy an update replaces needs a moment to go.
	started := time.Now()
	var held *os.File
	for held == nil {
		if held , err = place.Lock(); err != nil { return }
		if held != nil { break }
		if time.Since( started ) > lockWait { return errors.New( "restic-client is running already" ) }
		time.Sleep( 200 * time.Millisecond )
	}
	defer held.Close()
	place.Log( "started" )
	both := &shared{ place: &place , link: NewLink( &settings ) , changed: make( chan struct{} , 1 ) }
	go ask( both , settings )
	err = work( both )
	return
}

// standingOf is how each task stands, by the clock of this computer.
func standingOf( tasks []wire.Task , drives []wire.Drive , now int64 ) ( all []wire.Standing ) {
	all = []wire.Standing{}
	for at := range tasks {
		task := &tasks[ at ]
		standing := wire.Standing{ Task: task.ID }
		if next , ok := Next( task , now , time.Local ); ok {
			standing.Next = &next
			_ , found := FindFolder( task , drives )
			standing.Missing = next <= now && found != nil
		}
		all = append( all , standing )
	}
	return
}

func ask( both *shared , settings Settings ) {
	known := &Drives{}
	seen , wait := uint64( 0 ) , time.Second
	sshProblem := ""
	var triedHost string
	var triedAt time.Time
	hasTried := false
	failed := 0
	answering := map[ string ]bool{}
	var answeringLock sync.Mutex
	hostname := Hostname()
	for {
		is_due := hasTried == false || triedHost != settings.SshHost || time.Since( triedAt ) > tunnelAgain
		wasSsh := both.link.Via() == wire.Ssh
		// One that just broke is made again at once.
		if is_due || ( sshProblem == "" && wasSsh == false && settings.SshHost != "" ) {
			triedHost , triedAt , hasTried = settings.SshHost , time.Now() , true
			problem := KeepTunnel( both.link , both.place , settings.SshHost , settings.Port )
			if problem != sshProblem && problem != "" { both.place.Log( problem ) }
			sshProblem = problem
		}
		drives := known.List()
		both.lock.Lock()
		both.state.drives = append( []wire.Drive{} , drives... )
		both.state.polls++
		tasks := append( []wire.Task{} , both.state.tasks... )
		number := both.state.polls
		both.lock.Unlock()
		both.notify()
		now := time.Now().Unix()
		about := wire.About{
			Hostname: hostname ,
			System: system() ,
			Via: both.link.Via() ,
			SshHosts: Hosts( both.place.Home ) ,
			SshProblem: sshProblem ,
			Home: both.place.Home ,
			Tasks: standingOf( tasks , drives , now ) ,
			Drives: drives ,
		}
		var orders wire.Orders
		fault := both.link.Ask( "/api/client/poll" , &wire.Poll{ Seen: seen , About: about } , &orders )
		status := Status{ At: now , Via: about.Via , SshProblem: sshProblem , Tasks: tasks , Standing: about.Tasks }
		if fault != nil {
			status.Problem = fault.Error()
		} else {
			status.Tasks = orders.Tasks
		}
		both.lock.Lock()
		status.Running = both.state.running
		both.lock.Unlock()
		if text , err := pretty( &status ); err == nil { both.place.Write( both.place.Status() , text ) }
		if fault != nil {
			isUnlinked := statusOf( fault ) == 401
			failed++
			// ssh can be fine and what it leads to gone, as when the server's
			// port changed. The new one only comes with an answer.
			if about.Via == wire.Ssh && isUnlinked == false && failed >= tunnelFails {
				sshProblem = fmt.Sprintf( "ssh %s works, but the server does not answer through it" , settings.SshHost )
				both.place.Log( sshProblem )
				both.link.CloseTunnel()
				triedHost , triedAt , hasTried = settings.SshHost , time.Now() , true
				failed = 0
			}
			both.lock.Lock()
			if isUnlinked && both.state.isUnlinked == false { both.place.Log( "the server does not know this computer any more" ) }
			both.state.isUnlinked = isUnlinked
			if isUnlinked { both.state.tasks = nil }
			both.lock.Unlock()
			both.notify()
			if isUnlinked {
				time.Sleep( unlinkedWait )
			} else {
				time.Sleep( wait )
			}
			wait = min( wait * 2 , longestWait )
			continue
		}
		wait = time.Second
		failed = 0
		seen = orders.Seen
		// By this computer's clock, which may be another one.
		ahead := time.Now().Unix() - orders.Now
		if orders.SshHost != settings.SshHost || orders.Port != settings.Port {
			settings.SshHost = orders.SshHost
			settings.Port = orders.Port
			hasTried = false
			if err := both.place.Save( &settings ); err != nil { both.place.Log( err.Error() ) }
		}
		for _ , look := range orders.Looks {
			answeringLock.Lock()
			already := answering[ look.ID ]
			answering[ look.ID ] = true
			answeringLock.Unlock()
			if already { continue }
			go func() {
				both.link.Post( "/api/client/looks/" + pathPart( look.ID ) , Look( look.Path ) )
				answeringLock.Lock()
				delete( answering , look.ID )
				answeringLock.Unlock()
			}()
		}
		both.lock.Lock()
		both.state.isUnlinked = false
		both.state.cancel = orders.Cancel
		both.state.program = orders.Program
		both.state.restic = orders.Restic
		if number >= both.state.trustedFrom {
			both.state.tasks = make( []wire.Task , 0 , len( orders.Tasks ) )
			for _ , task := range orders.Tasks { both.state.tasks = append( both.state.tasks , byOwnClock( task , ahead ) ) }
		} else {
			// Has the server answer the next one at once.
			seen = 0
		}
		both.lock.Unlock()
		both.notify()
	}
}

// byOwnClock moves the times of a task, which are the server's, to this
// computer's clock.
func byOwnClock( task wire.Task , ahead int64 ) ( moved wire.Task ) {
	moved = task
	moved.MadeAt = task.MadeAt + ahead
	if task.LastStart != nil {
		start := *task.LastStart + ahead
		moved.LastStart = &start
	}
	if task.LastSuccess != nil {
		success := *task.LastSuccess + ahead
		moved.LastSuccess = &success
	}
	return
}

// due is the task to run now, and where its folder is.
func due( state *workState , held map[ string ]time.Time , rested map[ string ]time.Time ) ( task wire.Task , folder string , found bool ) {
	now := time.Now().Unix()
	isIn := func( marks map[ string ]time.Time , one *wire.Task ) bool {
		until , ok := marks[ one.ID ]
		return ok && until.After( time.Now() )
	}
	type ready struct {
		at   int64
		task *wire.Task
	}
	all := []ready{}
	for at := range state.tasks {
		one := &state.tasks[ at ]
		// One somebody asks for does not have to rest.
		if isIn( held , one ) || ( one.Wanted == false && isIn( rested , one ) ) { continue }
		if next , ok := Next( one , now , time.Local ); ok && next <= now { all = append( all , ready{ next , one } ) }
	}
	sort.SliceStable( all , func( a int , b int ) bool {
		if all[ a ].task.Wanted != all[ b ].task.Wanted { return all[ a ].task.Wanted }
		return all[ a ].at < all[ b ].at
	} )
	for _ , each := range all {
		if where , err := FindFolder( each.task , state.drives ); err == nil { return *each.task , where , true }
	}
	return
}

// debugState is the name a state has in the log.
func debugState( state wire.State ) ( name string ) {
	name = state.String()
	if name != "" { name = string( name[ 0 ] - 'a' + 'A' ) + name[ 1 : ] }
	return
}

func work( both *shared ) ( err error ) {
	executable , err := os.Executable()
	if err != nil { return }
	own := HashOf( executable )
	isInstalled := sameFile( executable , both.place.Program() )
	held , rested := map[ string ]time.Time{} , map[ string ]time.Time{}
	updateFrom := time.Now()
	for {
		select {
		case <-both.changed:
		case <-time.After( lookEvery ):
		}
		both.lock.Lock()
		program , restic := both.state.program , both.state.restic
		task , _ , found := due( &both.state , held , rested )
		both.lock.Unlock()
		if isInstalled && updateFrom.After( time.Now() ) == false {
			changed , updateErr := UpdateProgram( both.link , both.place , own , program )
			switch {
			case updateErr != nil:
				both.place.Log( "no update: " + updateErr.Error() )
				updateFrom = time.Now().Add( updateAgain )
			case changed:
				// Not left running: the next copy makes its own.
				both.link.CloseTunnel()
				return Again( both.place )
			}
		}
		if found == false { continue }
		// What is mounted can have changed since the last look, so it is looked at
		// again, with nothing remembered.
		folder , missing := FindFolder( &task , ( &Drives{} ).List() )
		if missing != nil { continue }
		if restoreErr := UpdateRestic( both.link , both.place , restic ); restoreErr != nil {
			both.place.Log( "no restic: " + restoreErr.Error() )
			held[ task.ID ] = time.Now().Add( hold )
			continue
		}
		both.place.Log( fmt.Sprintf( "backing up %s (%s)" , task.Name , folder ) )
		both.lock.Lock()
		both.state.running = task.Name
		both.lock.Unlock()
		isCancelled := func( run string ) bool {
			both.lock.Lock()
			defer both.lock.Unlock()
			if both.state.isUnlinked { return true }
			for _ , known := range both.state.cancel {
				if known == run { return true }
			}
			return false
		}
		done , backupErr := Backup( both.link , both.place , &task , folder , isCancelled )
		if backupErr == nil {
			both.place.Log( fmt.Sprintf( "%s: %s %s" , task.Name , debugState( done.State ) , done.Problem ) )
			rested[ task.ID ] = time.Now().Add( hold )
		} else {
			both.place.Log( fmt.Sprintf( "%s did not start: %s" , task.Name , backupErr ) )
			held[ task.ID ] = time.Now().Add( hold )
		}
		both.lock.Lock()
		both.state.running = ""
		// Until the server says how things stand now.
		both.state.tasks = nil
		both.state.trustedFrom = both.state.polls + 1
		both.lock.Unlock()
	}
}

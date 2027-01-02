package models

import (
	json "encoding/json"
	sort "sort"
	strings "strings"
	time "time"
	unicode "unicode"

	db "resticbrowser/server/db"
	refusal "resticbrowser/server/refusal"
	wire "resticbrowser/server/wire"
)

// Linked computers: the clients, the install tokens they are linked with, the
// folders they back up and how each backup went. All of it is in control.db.

const (
	clientInstallMinutes = 15
	// clientRunsKept is how many runs are kept of each task.
	clientRunsKept = 50
	// MostClients is how many computers can be linked.
	MostClients = 50
	// MostClientTasks is how many backups a computer can have.
	MostClientTasks = 50
)

// Client is a linked computer.
type Client struct {
	ID   string
	Name string
	// secretHash is of the token it calls the server with.
	secretHash string
	CreatedAt  *time.Time
	LastSeen   *time.Time
	// SshHost is the host to go through, from its ssh config. Empty for HTTPS.
	SshHost string
	// About is what it said of itself last.
	About wire.About
}

// clientJSON is how a Client is stored, secret_hash included.
type clientJSON struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	SecretHash string     `json:"secret_hash"`
	CreatedAt  *time.Time `json:"created_at"`
	LastSeen   *time.Time `json:"last_seen"`
	SshHost    string     `json:"ssh_host"`
	About      wire.About `json:"about"`
}

func ( client Client ) MarshalJSON() ( raw []byte , err error ) {
	raw , err = json.Marshal( clientJSON{
		ID: client.ID , Name: client.Name , SecretHash: client.secretHash , CreatedAt: client.CreatedAt ,
		LastSeen: client.LastSeen , SshHost: client.SshHost , About: client.About,
	})
	return
}

func ( client *Client ) UnmarshalJSON( raw []byte ) ( err error ) {
	var read clientJSON
	if err = json.Unmarshal( raw , &read ); err != nil { return }
	*client = Client{
		ID: read.ID , Name: read.Name , secretHash: read.SecretHash , CreatedAt: read.CreatedAt ,
		LastSeen: read.LastSeen , SshHost: read.SshHost , About: read.About,
	}
	return
}

// clientInstall lets one computer register, once and soon.
type clientInstall struct {
	ID         string     `json:"id"`
	SecretHash string     `json:"secret_hash"`
	Name       string     `json:"name"`
	ExpiresAt  *time.Time `json:"expires_at"`
}

// ClientTask is a folder of a computer and the repo it is backed up to.
type ClientTask struct {
	ID          string   `json:"id"`
	Client      string   `json:"client"`
	Name        string   `json:"name"`
	Repo        string   `json:"repo"`
	Drive       string   `json:"drive"`
	DriveName   string   `json:"drive_name"`
	Below       string   `json:"below"`
	Path        string   `json:"path"`
	Excludes    []string `json:"excludes"`
	// Skip is the groups of the usual junk it leaves out (restic/junk.rs).
	Skip []string `json:"skip"`
	// At is HH:MM by the computer's own clock. Nil runs only when asked.
	At     *string `json:"at"`
	Paused bool    `json:"paused"`
	// Wanted says someone asked for a run that has not started yet.
	Wanted      bool       `json:"wanted"`
	CreatedAt   *time.Time `json:"created_at"`
	LastStart   *time.Time `json:"last_start"`
	LastSuccess *time.Time `json:"last_success"`
}

// MarshalJSON writes the lists as lists, never null.
func ( task ClientTask ) MarshalJSON() ( raw []byte , err error ) {
	type plain ClientTask
	task.Excludes = nonNil( task.Excludes )
	task.Skip = nonNil( task.Skip )
	raw , err = json.Marshal( plain( task ) )
	return
}

// ClientRun is one backup of a task.
type ClientRun struct {
	ID        string        `json:"id"`
	Client    string        `json:"client"`
	Task      string        `json:"task"`
	Repo      string        `json:"repo"`
	StartedAt *time.Time    `json:"started_at"`
	EndedAt   *time.Time    `json:"ended_at"`
	Progress  wire.Progress `json:"progress"`
	// Locks are the lock files it made and has not removed.
	Locks []string `json:"locks"`
	// Fingerprint says which repo it writes to: another can get the same name.
	Fingerprint *string `json:"fingerprint"`
}

// MarshalJSON writes the locks as a list, never null.
func ( run ClientRun ) MarshalJSON() ( raw []byte , err error ) {
	type plain ClientRun
	run.Locks = nonNil( run.Locks )
	raw , err = json.Marshal( plain( run ) )
	return
}

func noClient() ( err error ) {
	err = notAuthenticated( "this computer is not linked" )
	return
}

func noClientTask() ( err error ) {
	err = refusal.NotFound( "no such backup" )
	return
}

// runIsOver is a 410: the run ended, or is not this computer's.
func runIsOver() ( err error ) {
	err = &refusal.Refusal{ Status: 410 , Message: "this backup run is over" }
	return
}

// ---------------------------------------------------------------------------
// Linking

// MakeClientInstall is the credential for the install command, and when it ends.
func MakeClientInstall( tx *db.Tx , name string ) ( token string , expires_at time.Time , err error ) {
	if err = deleteRecordsWhere( tx , db.BucketClientInstalls , func( install *clientInstall ) bool { return isPastOrNone( install.ExpiresAt ) } ); err != nil { return }
	all , err := listRecords[ Client ]( tx , db.BucketClients )
	if err != nil { return }
	if len( all ) >= MostClients {
		err = refusal.Conflict( "at most %d computers can be linked" , MostClients )
		return
	}
	id , secret := randomToken( 9 ) , randomToken( 32 )
	expires_at = nowUTC().Add( clientInstallMinutes * time.Minute )
	install := &clientInstall{ ID: id , SecretHash: hashToken( secret ) , Name: name , ExpiresAt: &expires_at }
	if err = tx.Put( db.BucketClientInstalls , []byte( id ) , install ); err != nil { return }
	token = joinToken( id , secret )
	return
}

func findClientInstall( tx *db.Tx , token string ) ( install *clientInstall , err error ) {
	refused := func() error { return &refusal.Refusal{ Status: 401 , Code: "not_authenticated" , Message: "this install command was used already or is too old: make a new one" } }
	id , secret , ok := parseToken( token )
	if ok == false {
		err = refused()
		return
	}
	found , err := getRecord[ clientInstall ]( tx , db.BucketClientInstalls , []byte( id ) )
	if err != nil { return }
	if found == nil || tokenMatches( secret , found.SecretHash ) == false || found.ExpiresAt == nil || isPast( *found.ExpiresAt ) {
		err = refused()
		return
	}
	install = found
	return
}

// CheckClientInstall says whether an install token could still be used. The
// program is downloaded with it before it registers.
func CheckClientInstall( tx *db.Tx , token string ) ( err error ) {
	_ , err = findClientInstall( tx , token )
	return
}

// cleanClientText drops control characters and cuts to most characters.
func cleanClientText( text string , most int ) ( cleaned string ) {
	kept := make( []rune , 0 , len( text ) )
	for _ , char := range text {
		if unicode.IsControl( char ) { continue }
		if len( kept ) == most { break }
		kept = append( kept , char )
	}
	cleaned = string( kept )
	return
}

// RegisterClient uses an install token up and answers the client with its own
// token. An install over an older copy keeps that computer's tasks.
func RegisterClient( tx *db.Tx , token string , register *wire.Register ) ( client *Client , own_token string , err error ) {
	install , err := findClientInstall( tx , token )
	if err != nil { return }
	if err = tx.Delete( db.BucketClientInstalls , []byte( install.ID ) ); err != nil { return }
	secret := randomToken( 32 )
	made , auth_err := AuthenticateClient( tx , register.Replaces )
	if auth_err != nil {
		made = &Client{ ID: randomToken( 9 ) , CreatedAt: timePointer( nowUTC() ) }
	}
	made.secretHash = hashToken( secret )
	if install.Name != "" {
		made.Name = install.Name
	} else if made.Name == "" {
		hostname := register.Hostname
		for strings.HasSuffix( hostname , ".local" ) { hostname = strings.TrimSuffix( hostname , ".local" ) }
		if hostname == "" {
			made.Name = "Computer"
		} else {
			made.Name = cleanClientText( hostname , 60 )
		}
	}
	made.About.Hostname = cleanClientText( register.Hostname , 100 )
	made.About.System = cleanClientText( register.System , 40 )
	if err = tx.Put( db.BucketClients , []byte( made.ID ) , made ); err != nil { return }
	client , own_token = made , joinToken( made.ID , secret )
	return
}

// AuthenticateClient is the client a token belongs to.
func AuthenticateClient( tx *db.Tx , token string ) ( client *Client , err error ) {
	id , secret , ok := parseToken( token )
	if ok == false {
		err = noClient()
		return
	}
	found , err := getRecord[ Client ]( tx , db.BucketClients , []byte( id ) )
	if err != nil { return }
	if found == nil || tokenMatches( secret , found.secretHash ) == false {
		err = noClient()
		return
	}
	client = found
	return
}

// ListClients is every client, in the order they were linked.
func ListClients( tx *db.Tx ) ( all []*Client , err error ) {
	all , err = listRecords[ Client ]( tx , db.BucketClients )
	if err != nil { return }
	sortOldestFirst( all , func( one *Client ) ( *time.Time , string ) { return one.CreatedAt , one.ID } )
	return
}

func GetClient( tx *db.Tx , id string ) ( client *Client , err error ) {
	client , err = getRecord[ Client ]( tx , db.BucketClients , []byte( id ) )
	if err == nil && client == nil { err = refusal.NotFound( "no such computer" ) }
	return
}

// ChangeClient changes one client and answers how it is now.
func ChangeClient( tx *db.Tx , id string , change func( client *Client ) ) ( client *Client , err error ) {
	client , err = updateRecord[ Client ]( tx , db.BucketClients , []byte( id ) , func( client *Client ) error {
		change( client )
		return nil
	})
	if err == nil && client == nil { err = refusal.NotFound( "no such computer" ) }
	return
}

// RemoveClient unlinks a computer. Its backups stay in their repos. It answers
// the runs that had not ended.
func RemoveClient( tx *db.Tx , id string ) ( open []*ClientRun , err error ) {
	if _ , err = GetClient( tx , id ); err != nil { return }
	runs , err := ListOpenClientRuns( tx )
	if err != nil { return }
	open = []*ClientRun{}
	for _ , run := range runs {
		if run.Client == id { open = append( open , run ) }
	}
	if err = tx.Delete( db.BucketClients , []byte( id ) ); err != nil { return }
	if err = deleteRecordsWhere( tx , db.BucketClientTasks , func( task *ClientTask ) bool { return task.Client == id } ); err != nil { return }
	err = deleteRecordsWhere( tx , db.BucketClientRuns , func( run *ClientRun ) bool { return run.Client == id } )
	return
}

// ---------------------------------------------------------------------------
// Tasks

// ListClientTasks is every task, in the order they were added.
func ListClientTasks( tx *db.Tx ) ( all []*ClientTask , err error ) {
	all , err = listRecords[ ClientTask ]( tx , db.BucketClientTasks )
	if err != nil { return }
	sortOldestFirst( all , func( one *ClientTask ) ( *time.Time , string ) { return one.CreatedAt , one.ID } )
	return
}

func ListClientTasksOf( tx *db.Tx , client string ) ( tasks []*ClientTask , err error ) {
	all , err := ListClientTasks( tx )
	if err != nil { return }
	tasks = []*ClientTask{}
	for _ , task := range all {
		if task.Client == client { tasks = append( tasks , task ) }
	}
	return
}

// GetClientTask is a task, if it is this client's.
func GetClientTask( tx *db.Tx , client string , id string ) ( task *ClientTask , err error ) {
	found , err := getRecord[ ClientTask ]( tx , db.BucketClientTasks , []byte( id ) )
	if err != nil { return }
	if found == nil || found.Client != client {
		err = noClientTask()
		return
	}
	task = found
	return
}

func AddClientTask( tx *db.Tx , task *ClientTask ) ( added *ClientTask , err error ) {
	if _ , err = GetClient( tx , task.Client ); err != nil { return }
	own , err := ListClientTasksOf( tx , task.Client )
	if err != nil { return }
	if len( own ) >= MostClientTasks {
		err = refusal.Conflict( "a computer can have at most %d backups" , MostClientTasks )
		return
	}
	made := *task
	made.ID = randomToken( 9 )
	made.CreatedAt = timePointer( nowUTC() )
	if err = tx.Put( db.BucketClientTasks , []byte( made.ID ) , &made ); err != nil { return }
	added = &made
	return
}

func ChangeClientTask( tx *db.Tx , client string , id string , change func( task *ClientTask ) ) ( task *ClientTask , err error ) {
	found , err := GetClientTask( tx , client , id )
	if err != nil { return }
	change( found )
	if err = tx.Put( db.BucketClientTasks , []byte( id ) , found ); err != nil { return }
	task = found
	return
}

// RemoveClientTask removes a task and its history. It answers its run, if one had not ended.
func RemoveClientTask( tx *db.Tx , client string , id string ) ( open *ClientRun , err error ) {
	if _ , err = GetClientTask( tx , client , id ); err != nil { return }
	runs , err := ListOpenClientRuns( tx )
	if err != nil { return }
	for _ , run := range runs {
		if run.Task == id {
			open = run
			break
		}
	}
	if err = tx.Delete( db.BucketClientTasks , []byte( id ) ); err != nil { return }
	err = deleteRecordsWhere( tx , db.BucketClientRuns , func( run *ClientRun ) bool { return run.Task == id } )
	return
}

// ---------------------------------------------------------------------------
// Runs

// StartClientRun starts a run. An earlier one of the same task that never said
// it ended is over by now, and answered so its locks can go.
func StartClientRun( tx *db.Tx , client string , id string ) ( task *ClientTask , run *ClientRun , before *ClientRun , err error ) {
	known , err := GetClientTask( tx , client , id )
	if err != nil { return }
	if known.Paused && known.Wanted == false {
		err = refusal.Conflict( "this backup is paused" )
		return
	}
	open , err := ListOpenClientRuns( tx )
	if err != nil { return }
	for _ , one := range open {
		if one.Task == id {
			before = one
			break
		}
	}
	if before != nil {
		progress := before.Progress
		progress.State = wire.Failed
		progress.Problem = "the computer stopped before it was done"
		if _ , err = EndClientRun( tx , before.ID , progress ); err != nil { return }
	}
	now := nowUTC()
	changed , err := ChangeClientTask( tx , client , id , func( task *ClientTask ) {
		task.LastStart = &now
		task.Wanted = false
	})
	if err != nil { return }
	made := &ClientRun{ ID: randomToken( 16 ) , Client: client , Task: id , Repo: changed.Repo , StartedAt: &now }
	if err = tx.Put( db.BucketClientRuns , []byte( made.ID ) , made ); err != nil { return }
	old , err := ListClientRunsOf( tx , id )
	if err != nil { return }
	if len( old ) > clientRunsKept {
		for _ , stale := range old[ clientRunsKept: ] {
			if err = tx.Delete( db.BucketClientRuns , []byte( stale.ID ) ); err != nil { return }
		}
	}
	task , run = changed , made
	return
}

// GetOpenClientRun is a run that has not ended, if it is this client's.
func GetOpenClientRun( tx *db.Tx , client string , id string ) ( run *ClientRun , err error ) {
	found , err := getRecord[ ClientRun ]( tx , db.BucketClientRuns , []byte( id ) )
	if err != nil { return }
	if found == nil || found.Client != client || found.EndedAt != nil {
		err = runIsOver()
		return
	}
	run = found
	return
}

func ListOpenClientRuns( tx *db.Tx ) ( open []*ClientRun , err error ) {
	all , err := listRecords[ ClientRun ]( tx , db.BucketClientRuns )
	if err != nil { return }
	open = []*ClientRun{}
	for _ , run := range all {
		if run.EndedAt == nil { open = append( open , run ) }
	}
	return
}

// ListClientRunsOf is the runs of a task, newest first.
func ListClientRunsOf( tx *db.Tx , task string ) ( runs []*ClientRun , err error ) {
	all , err := listRecords[ ClientRun ]( tx , db.BucketClientRuns )
	if err != nil { return }
	runs = []*ClientRun{}
	for _ , run := range all {
		if run.Task == task { runs = append( runs , run ) }
	}
	sortNewestFirst( runs , func( one *ClientRun ) ( *time.Time , string ) { return one.StartedAt , one.ID } )
	return
}

// ListLastClientRuns is the newest run of every task.
func ListLastClientRuns( tx *db.Tx ) ( last []*ClientRun , err error ) {
	all , err := listRecords[ ClientRun ]( tx , db.BucketClientRuns )
	if err != nil { return }
	sort.SliceStable( all , func( i int , j int ) bool {
		if all[ i ].Task != all[ j ].Task { return all[ i ].Task < all[ j ].Task }
		return compareTimes( all[ j ].StartedAt , all[ i ].StartedAt ) < 0
	})
	last = []*ClientRun{}
	for _ , run := range all {
		if len( last ) > 0 && last[ len( last ) - 1 ].Task == run.Task { continue }
		last = append( last , run )
	}
	return
}

// ChangeClientRun changes a run that has not ended.
func ChangeClientRun( tx *db.Tx , client string , id string , change func( run *ClientRun ) ) ( err error ) {
	run , err := GetOpenClientRun( tx , client , id )
	if err != nil { return }
	change( run )
	err = tx.Put( db.BucketClientRuns , []byte( id ) , run )
	return
}

// EndClientRun writes down how a run ended. It answers the run as it was, with
// the locks it left.
func EndClientRun( tx *db.Tx , id string , progress wire.Progress ) ( run *ClientRun , err error ) {
	found , err := getRecord[ ClientRun ]( tx , db.BucketClientRuns , []byte( id ) )
	if err != nil { return }
	if found == nil || found.EndedAt != nil {
		err = runIsOver()
		return
	}
	now := nowUTC()
	has_snapshot := progress.State == wire.Done || progress.State == wire.Partial
	ended := *found
	ended.EndedAt , ended.Locks , ended.Progress = &now , []string{} , progress
	if err = tx.Put( db.BucketClientRuns , []byte( id ) , &ended ); err != nil { return }
	if has_snapshot {
		_ , err = updateRecord[ ClientTask ]( tx , db.BucketClientTasks , []byte( found.Task ) , func( task *ClientTask ) error {
			task.LastSuccess = &now
			return nil
		})
		if err != nil { return }
	}
	run = found
	return
}

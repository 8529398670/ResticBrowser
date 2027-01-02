package routes

import (
	os "os"
	filepath "path/filepath"
	slices "slices"
	strings "strings"
	time "time"

	fiber "github.com/gofiber/fiber/v3"

	apidoc "resticbrowser/server/apidoc"
	db "resticbrowser/server/db"
	logs "resticbrowser/server/logs"
	models "resticbrowser/server/models"
	refusals "resticbrowser/server/refusal"
	restic "resticbrowser/server/restic"
	wire "resticbrowser/server/wire"
)

// The Clients screen: linking computers, and what each of them backs up, where
// to and when.

type clientDrive struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	FreeBytes  uint64 `json:"free_bytes"`
	TotalBytes uint64 `json:"total_bytes"`
}

type clientRunRow struct {
	ID           string     `json:"id"`
	StartedAt    *time.Time `json:"started_at"`
	EndedAt      *time.Time `json:"ended_at"`
	State        string     `json:"state" jsonschema_description:"running, done, partial, failed or cancelled. A partial one has a snapshot, but some files could not be read."`
	FilesDone    uint64     `json:"files_done"`
	FilesTotal   uint64     `json:"files_total"`
	BytesDone    uint64     `json:"bytes_done"`
	BytesTotal   uint64     `json:"bytes_total"`
	FilesNew     uint64     `json:"files_new"`
	FilesChanged uint64     `json:"files_changed"`
	BytesAdded   uint64     `json:"bytes_added" jsonschema_description:"What the repo grew by."`
	Snapshot     string     `json:"snapshot" jsonschema_description:"Empty when nothing had changed since the last one."`
	Problem      string     `json:"problem"`
}

type clientTaskRow struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Repo        string         `json:"repo"`
	Path        string         `json:"path"`
	DriveName   string         `json:"drive_name"`
	Excludes    []string       `json:"excludes"`
	Skip        []string       `json:"skip" jsonschema_description:"The groups of junk it leaves out."`
	At          *string        `json:"at" jsonschema_description:"HH:MM by the computer's own clock. Null runs only when asked."`
	Paused      bool           `json:"paused"`
	Wanted      bool           `json:"wanted" jsonschema_description:"A run was asked for and has not started yet."`
	Missing     bool           `json:"missing" jsonschema_description:"It is due, and its drive or folder is not there."`
	Next        *time.Time     `json:"next"`
	LastSuccess *time.Time     `json:"last_success"`
	LastRun     *clientRunRow  `json:"last_run"`
}

type clientRow struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	Hostname   string          `json:"hostname"`
	System     string          `json:"system"`
	Online     bool            `json:"online"`
	LastSeen   *time.Time      `json:"last_seen"`
	Via        string          `json:"via" jsonschema_description:"ssh or https."`
	SshHost    string          `json:"ssh_host" jsonschema_description:"The chosen host of its ssh config. Empty for HTTPS."`
	SshHosts   []string        `json:"ssh_hosts"`
	SshProblem string          `json:"ssh_problem" jsonschema_description:"Why the chosen host does not work."`
	Home       string          `json:"home"`
	Drives     []clientDrive   `json:"drives"`
	Tasks      []clientTaskRow `json:"tasks"`
}

type listClientsReply struct {
	Clients []clientRow `json:"clients"`
	Systems []string    `json:"systems" jsonschema_description:"The systems this server has a client for."`
}

// clientsControl is the database of the linked computers. Who may not see the
// repos has no business with what is copied to them.
func ( handlers *Handlers ) clientsControl( c fiber.Ctx ) ( store *db.Store , err error ) {
	if _ , err = handlers.library( c ); err != nil { return }
	store = handlers.control()
	return
}

// unixTime is a time given in seconds since 1970.
func unixTime( seconds int64 ) ( at *time.Time ) {
	made := time.Unix( seconds , 0 ).UTC()
	at = &made
	return
}

func ( handlers *Handlers ) clientRunRow( run *models.ClientRun ) ( row clientRunRow ) {
	progress := run.Progress
	if run.EndedAt == nil {
		if live := handlers.Clients.Progress( run.ID ); live != nil { progress = *live }
	}
	row = clientRunRow{
		ID: run.ID , StartedAt: run.StartedAt , EndedAt: run.EndedAt , State: progress.State.String(),
		FilesDone: progress.FilesDone , FilesTotal: progress.FilesTotal , BytesDone: progress.BytesDone , BytesTotal: progress.BytesTotal,
		FilesNew: progress.FilesNew , FilesChanged: progress.FilesChanged , BytesAdded: progress.BytesAdded,
		Snapshot: progress.Snapshot , Problem: progress.Problem,
	}
	return
}

// listOf is a list that is never null.
func listOf( all []string ) ( list []string ) {
	list = append( []string{} , all... )
	return
}

// listClients is the linked computers, and what each backs up.
//
// @route("GET /api/owner/clients", summary="The linked computers",
//     tag="Backups", role=OWNER,
//     description="The linked computers, and what each backs up.",
// )
func ( handlers *Handlers ) listClients( c fiber.Ctx , in *apidoc.None ) ( reply *listClientsReply , err error ) {
	store , err := handlers.clientsControl( c )
	if err != nil { return }
	var all []*models.Client
	var tasks []*models.ClientTask
	var runs []*models.ClientRun
	err = store.Read( func( tx *db.Tx ) ( err error ) {
		if all , err = models.ListClients( tx ); err != nil { return }
		if tasks , err = models.ListClientTasks( tx ); err != nil { return }
		runs , err = models.ListLastClientRuns( tx )
		return
	})
	if err != nil { return }
	folder := handlers.cfg().ClientsDir
	reply = &listClientsReply{ Clients: []clientRow{} , Systems: []string{} }
	for _ , client := range all {
		online := handlers.Clients.IsOnline( client.ID )
		about := client.About
		if heard := handlers.Clients.About( client.ID ); heard != nil { about = *heard }
		own := []clientTaskRow{}
		for _ , task := range tasks {
			if task.Client != client.ID { continue }
			var last *models.ClientRun
			for at , run := range runs {
				if run.Task != task.ID { continue }
				last = run
				// swap_remove
				runs[ at ] = runs[ len( runs ) - 1 ]
				runs = runs[ : len( runs ) - 1 ]
				break
			}
			var standing *wire.Standing
			for at := range about.Tasks {
				if about.Tasks[ at ].Task == task.ID {
					standing = &about.Tasks[ at ]
					break
				}
			}
			row := clientTaskRow{
				ID: task.ID , Name: task.Name , Repo: task.Repo , Path: task.Path , DriveName: task.DriveName,
				Excludes: listOf( task.Excludes ) , Skip: listOf( task.Skip ) , At: task.At , Paused: task.Paused,
				Wanted: task.Wanted , LastSuccess: task.LastSuccess,
			}
			if standing != nil {
				row.Missing = online && standing.Missing
				if standing.Next != nil && task.Paused == false { row.Next = unixTime( *standing.Next ) }
			}
			if last != nil {
				made := handlers.clientRunRow( last )
				row.LastRun = &made
			}
			own = append( own , row )
		}
		via := "https"
		if about.Via == wire.Ssh { via = "ssh" }
		drives := []clientDrive{}
		for _ , drive := range about.Drives {
			drives = append( drives , clientDrive{ Name: drive.Name , Path: drive.Path , FreeBytes: drive.FreeBytes , TotalBytes: drive.TotalBytes } )
		}
		reply.Clients = append( reply.Clients , clientRow{
			ID: client.ID , Name: client.Name , Hostname: about.Hostname , System: about.System , Online: online,
			LastSeen: client.LastSeen , Via: via , SshHost: client.SshHost , SshHosts: listOf( about.SshHosts ),
			SshProblem: about.SshProblem , Home: about.Home , Drives: drives , Tasks: own,
		})
	}
	for _ , system := range wire.Systems {
		if facts , stat_err := os.Stat( filepath.Join( folder , wire.ProgramFile( system ) ) ); stat_err == nil && facts.Mode().IsRegular() {
			reply.Systems = append( reply.Systems , system )
		}
	}
	return
}

type installClientRequest struct {
	Name string `json:"name,omitempty" jsonschema:"maxLength=60,default=" jsonschema_description:"What to call the computer. Empty takes the name it has itself." error:"name must be at most 60 characters"`
}

type installClientReply struct {
	Token     string    `json:"token" jsonschema_description:"For the install command. It works once."`
	ExpiresAt time.Time `json:"expires_at"`
}

// installClient makes the token of an install command.
//
// @route("POST /api/owner/clients/install", summary="Link a new computer",
//     tag="Backups", role=OWNER, status=201, errors=(409,),
//     description="Make the token of an install command. It links one computer, within 15 minutes.",
// )
func ( handlers *Handlers ) installClient( c fiber.Ctx , in *installClientRequest ) ( reply *installClientReply , err error ) {
	store , err := handlers.clientsControl( c )
	if err != nil { return }
	name := strings.TrimSpace( in.Name )
	var token string
	var expires_at time.Time
	err = store.Write( func( tx *db.Tx ) ( err error ) {
		token , expires_at , err = models.MakeClientInstall( tx , name )
		return
	})
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "install command made" , fiber.Map{ "name": name } )
	reply = &installClientReply{ Token: token , ExpiresAt: expires_at }
	return
}

// clientChanged has the computer look at what changed, and the pages too.
func ( handlers *Handlers ) clientChanged( client string ) ( reply *okReply ) {
	handlers.Clients.Wake( client )
	handlers.clientsChanged()
	reply = &okReply{ Ok: true }
	return
}

type clientIDPath struct {
	ID string `json:"id" path:"id"`
}

type changeClientRequest struct {
	ID      string  `json:"id" path:"id"`
	Name    *string `json:"name,omitempty" jsonschema:"minLength=1,maxLength=60" jsonschema_description:"Left out stays as it is." error:"name must be 1 to 60 characters"`
	SshHost *string `json:"ssh_host,omitempty" jsonschema:"maxLength=255" jsonschema_description:"A host of its ssh config to reach this server through, or empty for HTTPS. Left out stays as it is." error:"that is not a host in its ssh config"`
}

// changeClient renames a computer, or chooses how it reaches this server.
//
// @route("POST /api/owner/clients/{id}", summary="Change a linked computer",
//     tag="Backups", role=OWNER, errors=(404,),
//     description="Rename a computer, or choose how it reaches this server.",
// )
func ( handlers *Handlers ) changeClient( c fiber.Ctx , in *changeClientRequest ) ( reply *okReply , err error ) {
	store , err := handlers.clientsControl( c )
	if err != nil { return }
	var known *models.Client
	err = store.Read( func( tx *db.Tx ) ( err error ) {
		known , err = models.GetClient( tx , in.ID )
		return
	})
	if err != nil { return }
	hosts := known.About.SshHosts
	if heard := handlers.Clients.About( in.ID ); heard != nil { hosts = heard.SshHosts }
	if in.SshHost != nil && *in.SshHost != "" && slices.Contains( hosts , *in.SshHost ) == false {
		err = refusals.InvalidField( "ssh_host" , "that is not a host in its ssh config" )
		return
	}
	var client *models.Client
	err = store.Write( func( tx *db.Tx ) ( err error ) {
		client , err = models.ChangeClient( tx , in.ID , func( client *models.Client ) {
			if in.Name != nil { client.Name = strings.TrimSpace( *in.Name ) }
			if in.SshHost != nil { client.SshHost = *in.SshHost }
		})
		return
	})
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "computer changed" , fiber.Map{ "computer": client.Name , "ssh_host": client.SshHost } )
	reply = handlers.clientChanged( in.ID )
	return
}

// unlinkClient unlinks a computer.
//
// @route("POST /api/owner/clients/{id}/delete", summary="Unlink a computer",
//     tag="Backups", role=OWNER, errors=(404,),
//     description="Unlink a computer. It can no longer reach this server. What it backed up stays.",
// )
func ( handlers *Handlers ) unlinkClient( c fiber.Ctx , in *clientIDPath ) ( reply *okReply , err error ) {
	store , err := handlers.clientsControl( c )
	if err != nil { return }
	var client *models.Client
	err = store.Read( func( tx *db.Tx ) ( err error ) {
		client , err = models.GetClient( tx , in.ID )
		return
	})
	if err != nil { return }
	if err = handlers.removeClient( in.ID ); err != nil { return }
	handlers.audit( c , logs.KindAdmin , "computer unlinked" , fiber.Map{ "computer": client.Name } )
	reply = &okReply{ Ok: true }
	return
}

type listClientFoldersRequest struct {
	ID   string `json:"id" path:"id"`
	Path string `json:"path" query:"path" jsonschema:"maxLength=4000" error:"path is too long"`
}

type listClientFoldersReply struct {
	Folders []string `json:"folders"`
	Cut     bool     `json:"cut" jsonschema_description:"There are more than these."`
	Problem string   `json:"problem" jsonschema_description:"Why the computer could not open the folder."`
}

// listClientFolders looks in a folder of a linked computer.
//
// @route("GET /api/owner/clients/{id}/folders", summary="Look in a computer's folder",
//     tag="Backups", role=OWNER, errors=(404,503),
//     description="The folders in a folder of a linked computer, asked of it now.",
// )
func ( handlers *Handlers ) listClientFolders( c fiber.Ctx , in *listClientFoldersRequest ) ( reply *listClientFoldersReply , err error ) {
	store , err := handlers.clientsControl( c )
	if err != nil { return }
	err = store.Read( func( tx *db.Tx ) ( err error ) {
		_ , err = models.GetClient( tx , in.ID )
		return
	})
	if err != nil { return }
	listing , err := handlers.Clients.Look( in.ID , in.Path )
	if err != nil { return }
	reply = &listClientFoldersReply{ Folders: listOf( listing.Folders ) , Cut: listing.Cut , Problem: listing.Problem }
	return
}

// Backups

// checkRepo is for a repo a computer is to back up to.
func ( handlers *Handlers ) checkRepo( c fiber.Ctx , name string ) ( err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	own , err := library.Get( name )
	if err != nil { return }
	if own.AcceptsBackups() == false {
		refusal := refusals.Conflict( "%s does not accept backups" , name ).( *refusals.Refusal )
		refusal.Field = "repo"
		err = refusal
	}
	return
}

type addClientTaskRequest struct {
	ID       string    `json:"id" path:"id"`
	Name     string    `json:"name" jsonschema:"minLength=1,maxLength=60" error:"name must be 1 to 60 characters"`
	Path     string    `json:"path" jsonschema:"minLength=1,maxLength=4000" jsonschema_description:"The whole path of the folder on that computer." error:"pick a folder"`
	Repo     string    `json:"repo" jsonschema_description:"A repo that accepts backups. By default a computer has one of its own; computers that share one store what they have in common once, and each can read all of it."`
	At       *string   `json:"at,omitempty" jsonschema_description:"HH:MM by the computer's own clock, for a daily backup. Left out runs only when asked."`
	Excludes []string  `json:"excludes,omitempty" jsonschema:"default=[]" jsonschema_description:"Patterns of files to leave out, as restic's --exclude takes them."`
	Skip     *[]string `json:"skip,omitempty" jsonschema_description:"Groups of the usual junk to leave out, from GET /api/owner/junk. Left out, it is the usual ones."`
}

type addClientTaskReply struct {
	Task string `json:"task"`
}

// addClientTask backs up a folder of a linked computer.
//
// @route("POST /api/owner/clients/{id}/tasks", summary="Add a backup",
//     tag="Backups", role=OWNER, status=201, errors=(404,409),
//     description="Back up a folder of a linked computer. The files on the computer are only read.",
// )
func ( handlers *Handlers ) addClientTask( c fiber.Ctx , in *addClientTaskRequest ) ( reply *addClientTaskReply , err error ) {
	store , err := handlers.clientsControl( c )
	if err != nil { return }
	if in.At != nil {
		if err = checkTime( *in.At ); err != nil { return }
	}
	if err = checkExcludes( in.Excludes ); err != nil { return }
	if in.Skip != nil {
		if err = restic.Check( *in.Skip ); err != nil { return }
	}
	if err = handlers.checkRepo( c , in.Repo ); err != nil { return }
	var known *models.Client
	err = store.Read( func( tx *db.Tx ) ( err error ) {
		known , err = models.GetClient( tx , in.ID )
		return
	})
	if err != nil { return }
	drives := known.About.Drives
	if heard := handlers.Clients.About( in.ID ); heard != nil { drives = heard.Drives }
	drive , below , is_found := wire.Place( drives , in.Path )
	if is_found == false {
		err = refusals.InvalidField( "path" , "that folder is on no drive of this computer" )
		return
	}
	skip := restic.Usual()
	if in.Skip != nil { skip = *in.Skip }
	task := &models.ClientTask{
		Client: in.ID , Name: strings.TrimSpace( in.Name ) , Repo: in.Repo , Drive: drive.ID , DriveName: drive.Name,
		Below: below , Path: in.Path , Excludes: in.Excludes , Skip: skip , At: in.At,
	}
	var added *models.ClientTask
	err = store.Write( func( tx *db.Tx ) ( err error ) {
		added , err = models.AddClientTask( tx , task )
		return
	})
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "backup added" , fiber.Map{ "computer": known.Name , "backup": added.Name , "repo": added.Repo } )
	handlers.clientChanged( in.ID )
	reply = &addClientTaskReply{ Task: added.ID }
	return
}

type changeClientTaskRequest struct {
	ID       string     `json:"id" path:"id"`
	Task     string     `json:"task" path:"task"`
	Name     *string    `json:"name,omitempty" jsonschema:"minLength=1,maxLength=60" error:"name must be 1 to 60 characters"`
	Repo     *string    `json:"repo,omitempty"`
	At       *string    `json:"at,omitempty" jsonschema_description:"HH:MM, or empty for one that runs only when asked."`
	Paused   *bool      `json:"paused,omitempty"`
	Excludes *[]string  `json:"excludes,omitempty"`
	Skip     *[]string  `json:"skip,omitempty" jsonschema_description:"Groups of the usual junk to leave out from its next run on."`
}

// changeClientTask changes a backup.
//
// @route("POST /api/owner/clients/{id}/tasks/{task}", summary="Change a backup",
//     tag="Backups", role=OWNER, errors=(404,409),
//     description="Change a backup. What is left out stays as it is.",
// )
func ( handlers *Handlers ) changeClientTask( c fiber.Ctx , in *changeClientTaskRequest ) ( reply *okReply , err error ) {
	store , err := handlers.clientsControl( c )
	if err != nil { return }
	if in.At != nil && *in.At != "" {
		if err = checkTime( *in.At ); err != nil { return }
	}
	if in.Excludes != nil {
		if err = checkExcludes( *in.Excludes ); err != nil { return }
	}
	if in.Skip != nil {
		if err = restic.Check( *in.Skip ); err != nil { return }
	}
	if in.Repo != nil {
		if err = handlers.checkRepo( c , *in.Repo ); err != nil { return }
	}
	var task *models.ClientTask
	err = store.Write( func( tx *db.Tx ) ( err error ) {
		task , err = models.ChangeClientTask( tx , in.ID , in.Task , func( task *models.ClientTask ) {
			if in.Name != nil { task.Name = strings.TrimSpace( *in.Name ) }
			if in.Repo != nil { task.Repo = *in.Repo }
			if in.At != nil {
				task.At = nil
				if *in.At != "" {
					at := *in.At
					task.At = &at
				}
			}
			if in.Paused != nil { task.Paused = *in.Paused }
			if in.Excludes != nil { task.Excludes = append( []string{} , *in.Excludes... ) }
			if in.Skip != nil { task.Skip = append( []string{} , *in.Skip... ) }
		})
		return
	})
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "backup changed" , fiber.Map{ "backup": task.Name , "repo": task.Repo , "paused": task.Paused } )
	reply = handlers.clientChanged( in.ID )
	return
}

type clientTaskPath struct {
	ID   string `json:"id" path:"id"`
	Task string `json:"task" path:"task"`
}

// runningRun is the run of a task that has not ended.
func ( handlers *Handlers ) runningRun( c fiber.Ctx , in *clientTaskPath ) ( found *models.ClientRun , err error ) {
	store , err := handlers.clientsControl( c )
	if err != nil { return }
	err = store.Read( func( tx *db.Tx ) ( err error ) {
		if _ , err = models.GetClientTask( tx , in.ID , in.Task ); err != nil { return }
		open , err := models.ListOpenClientRuns( tx )
		if err != nil { return }
		for _ , run := range open {
			if run.Task == in.Task {
				found = run
				return
			}
		}
		return
	})
	return
}

// runClientTask runs a backup now.
//
// @route("POST /api/owner/clients/{id}/tasks/{task}/run", summary="Run a backup now",
//     tag="Backups", role=OWNER, status=202, errors=(404,409),
//     description="Run a backup now, or as soon as its computer is connected.",
// )
func ( handlers *Handlers ) runClientTask( c fiber.Ctx , in *clientTaskPath ) ( reply *okReply , err error ) {
	running , err := handlers.runningRun( c , in )
	if err != nil { return }
	if running != nil {
		err = refusals.Conflict( "this backup is running" )
		return
	}
	store , err := handlers.clientsControl( c )
	if err != nil { return }
	var task *models.ClientTask
	err = store.Write( func( tx *db.Tx ) ( err error ) {
		task , err = models.ChangeClientTask( tx , in.ID , in.Task , func( task *models.ClientTask ) { task.Wanted = true } )
		return
	})
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "backup asked for" , fiber.Map{ "backup": task.Name } )
	reply = handlers.clientChanged( in.ID )
	return
}

// cancelClientTask stops a backup that is running, or that waits for its computer.
//
// @route("POST /api/owner/clients/{id}/tasks/{task}/cancel", summary="Stop a backup",
//     tag="Backups", role=OWNER, status=202, errors=(404,),
//     description="Stop a backup that is running, or that waits for its computer. What was sent stays, so the next "
//         "run goes on from there.",
// )
func ( handlers *Handlers ) cancelClientTask( c fiber.Ctx , in *clientTaskPath ) ( reply *okReply , err error ) {
	running , err := handlers.runningRun( c , in )
	if err != nil { return }
	if running != nil { handlers.Clients.Cancel( in.ID , running.ID ) }
	store , err := handlers.clientsControl( c )
	if err != nil { return }
	var task *models.ClientTask
	err = store.Write( func( tx *db.Tx ) ( err error ) {
		task , err = models.ChangeClientTask( tx , in.ID , in.Task , func( task *models.ClientTask ) { task.Wanted = false } )
		return
	})
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "backup stopped" , fiber.Map{ "backup": task.Name } )
	reply = handlers.clientChanged( in.ID )
	return
}

// removeClientTask removes a backup and its history.
//
// @route("POST /api/owner/clients/{id}/tasks/{task}/delete", summary="Remove a backup",
//     tag="Backups", role=OWNER, errors=(404,),
//     description="Remove a backup and its history. Its snapshots stay in the repo.",
// )
func ( handlers *Handlers ) removeClientTask( c fiber.Ctx , in *clientTaskPath ) ( reply *okReply , err error ) {
	store , err := handlers.clientsControl( c )
	if err != nil { return }
	var task *models.ClientTask
	err = store.Read( func( tx *db.Tx ) ( err error ) {
		task , err = models.GetClientTask( tx , in.ID , in.Task )
		return
	})
	if err != nil { return }
	var run *models.ClientRun
	err = store.Write( func( tx *db.Tx ) ( err error ) {
		run , err = models.RemoveClientTask( tx , in.ID , in.Task )
		return
	})
	if err != nil { return }
	if run != nil { handlers.Runs.Clear( run ) }
	handlers.audit( c , logs.KindAdmin , "backup removed" , fiber.Map{ "backup": task.Name } )
	reply = handlers.clientChanged( in.ID )
	return
}

type listClientRunsReply struct {
	Runs []clientRunRow `json:"runs"`
}

// listClientRuns is how a backup went, the newest run first.
//
// @route("GET /api/owner/clients/{id}/tasks/{task}/runs", summary="The runs of a backup",
//     tag="Backups", role=OWNER, errors=(404,),
//     description="How a backup went, the newest run first. The last 50 are kept.",
// )
func ( handlers *Handlers ) listClientRuns( c fiber.Ctx , in *clientTaskPath ) ( reply *listClientRunsReply , err error ) {
	store , err := handlers.clientsControl( c )
	if err != nil { return }
	var runs []*models.ClientRun
	err = store.Read( func( tx *db.Tx ) ( err error ) {
		if _ , err = models.GetClientTask( tx , in.ID , in.Task ); err != nil { return }
		runs , err = models.ListClientRunsOf( tx , in.Task )
		return
	})
	if err != nil { return }
	reply = &listClientRunsReply{ Runs: []clientRunRow{} }
	for _ , run := range runs { reply.Runs = append( reply.Runs , handlers.clientRunRow( run ) ) }
	return
}

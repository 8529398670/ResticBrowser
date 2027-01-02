package routes

import (
	_ "embed"
	errors "errors"
	io "io"
	log "log"
	os "os"
	filepath "path/filepath"
	reflect "reflect"
	slices "slices"
	time "time"

	fiber "github.com/gofiber/fiber/v3"

	apidoc "resticbrowser/server/apidoc"
	config "resticbrowser/server/config"
	db "resticbrowser/server/db"
	models "resticbrowser/server/models"
	refusals "resticbrowser/server/refusal"
	repo "resticbrowser/server/repo"
	repostore "resticbrowser/server/repostore"
	restic "resticbrowser/server/restic"
	wire "resticbrowser/server/wire"
)

// What linked computers call: installing, asking for work, and a backup. A
// client reaches its own backups and nothing else. It can add to a repo while a
// run is on, and never changes or removes what is there.

// mostListed is where lists of drives, hosts and folders are cut.
const mostListed = 2000

var (
	//go:embed client_install.sh
	installSh string
	//go:embed client_install.ps1
	installPs1 string
)

// Installing

// clientInstallSh is the script for the terminal of a Mac or a Linux computer.
//
// @route("GET /api/client/install.sh", summary="The install script for macOS and Linux",
//     tag="Linked computers", access=PUBLIC, reply_type="text/plain",
//     description="The script for the terminal of a Mac or a Linux computer. It holds nothing secret.",
// )
func ( handlers *Handlers ) clientInstallSh( c fiber.Ctx , in *apidoc.None ) ( err error ) {
	err = sendScript( c , installSh )
	return
}

// clientInstallPs1 is the script for PowerShell on Windows.
//
// @route("GET /api/client/install.ps1", summary="The install script for Windows",
//     tag="Linked computers", access=PUBLIC, reply_type="text/plain",
//     description="The script for PowerShell on Windows. It holds nothing secret.",
// )
func ( handlers *Handlers ) clientInstallPs1( c fiber.Ctx , in *apidoc.None ) ( err error ) {
	err = sendScript( c , installPs1 )
	return
}

func sendScript( c fiber.Ctx , text string ) ( err error ) {
	c.Set( fiber.HeaderContentType , fiber.MIMETextPlainCharsetUTF8 )
	c.Set( fiber.HeaderCacheControl , "no-store" )
	err = c.SendString( text )
	return
}

type programIn struct {
	System string `json:"system" path:"system" jsonschema_description:"The computer's system: macos-arm64, macos-intel, windows, linux or linux-arm64."`
	What   string `json:"what,omitempty" query:"what" jsonschema:"enum=client,enum=restic,default=client" jsonschema_description:"client is this app's own program, restic the official restic, compressed with gzip."`
}

func ( handlers *Handlers ) programFile( system string , is_restic bool ) ( file string ) {
	name := wire.ProgramFile( system )
	if is_restic { name = wire.ResticFile( system ) }
	file = filepath.Join( handlers.cfg().ClientsDir , name )
	return
}

// downloadProgram sends the program for a computer.
//
// @route("GET /api/client/programs/{system}", summary="Download the client",
//     tag="Linked computers", access=PUBLIC, reply_type="application/octet-stream", errors=(401,404),
//     description="The program for a computer. It takes the token of an install command, which stays "
//         "good, or of a linked computer, in X-Restic-Client.",
// )
func ( handlers *Handlers ) downloadProgram( c fiber.Ctx , in *programIn ) ( err error ) {
	token := c.Get( wire.TokenHeader )
	err = handlers.control().Read( func( tx *db.Tx ) ( err error ) {
		if _ , err = models.AuthenticateClient( tx , token ); err != nil { err = models.CheckClientInstall( tx , token ) }
		return
	})
	if err != nil { return }
	missing := refusals.NotFound( "this server has no client for that system" )
	if slices.Contains( wire.Systems[ : ] , in.System ) == false { return missing }
	file , open_err := os.Open( handlers.programFile( in.System , in.What == "restic" ) )
	if open_err != nil { return missing }
	facts , err := file.Stat()
	if err != nil {
		file.Close()
		return
	}
	sendOpaque( c , file , uint64( facts.Size() ) , nil )
	return
}

// registerClient links a computer.
//
// @route("POST /api/client/register", summary="Link a computer",
//     tag="Linked computers", access=PUBLIC, raw_body=wire.Register, reply_type="application/json", errors=(400,401),
//     description="Use up the token of an install command, sent in X-Restic-Client, and get this computer's own.",
// )
func ( handlers *Handlers ) registerClient( c fiber.Ctx , in *apidoc.None ) ( err error ) {
	var sent wire.Register
	if err = linkedMessage( c , &sent ); err != nil { return }
	var client *models.Client
	var token string
	err = handlers.control().Write( func( tx *db.Tx ) ( err error ) {
		client , token , err = models.RegisterClient( tx , c.Get( wire.TokenHeader ) , &sent )
		return
	})
	if err != nil { return }
	handlers.systemNote( "linked the computer " + client.Name + " (" + client.ID + ")" )
	handlers.clientsChanged()
	err = linkedAnswer( c , &wire.Registered{ Token: token , Name: client.Name } )
	return
}

// leaveClient unlinks the computer that calls.
//
// @route("POST /api/client/leave", summary="Unlink this computer",
//     tag="Linked computers", access=CLIENT,
//     description="Unlink this computer, as its uninstall does. Its backups stay.",
// )
func ( handlers *Handlers ) leaveClient( c fiber.Ctx , in *apidoc.None ) ( err error ) {
	client := clientFrom( c )
	if err = handlers.removeClient( client.ID ); err != nil { return }
	handlers.systemNote( "the computer " + client.Name + " (" + client.ID + ") unlinked itself" )
	err = c.SendStatus( fiber.StatusOK )
	return
}

// removeClient unlinks a computer and cleans up after its runs.
func ( handlers *Handlers ) removeClient( id string ) ( err error ) {
	var open []*models.ClientRun
	err = handlers.control().Write( func( tx *db.Tx ) ( err error ) {
		open , err = models.RemoveClient( tx , id )
		return
	})
	if err != nil { return }
	for _ , run := range open { handlers.Runs.Clear( run ) }
	handlers.Clients.Forget( id )
	handlers.clientsChanged()
	return
}

// Asking for work

// trimmedAbout is what is worth keeping of what a client said of itself.
func trimmedAbout( about wire.About ) ( kept wire.About ) {
	kept = about
	kept.SshHosts = kept.SshHosts[ :min( len( kept.SshHosts ) , mostListed ) ]
	kept.Drives = kept.Drives[ :min( len( kept.Drives ) , 200 ) ]
	kept.Tasks = kept.Tasks[ :min( len( kept.Tasks ) , models.MostClientTasks ) ]
	kept.SshProblem = firstRunes( kept.SshProblem , 500 )
	return
}

func firstRunes( text string , most int ) ( cut string ) {
	cut = text
	if runes := []rune( text ); len( runes ) > most { cut = string( runes[ :most ] ) }
	return
}

// lastingAbout is the same, without what changes all the time.
func lastingAbout( about wire.About ) ( lasting wire.About ) {
	lasting = about
	lasting.SshHosts = append( []string{} , about.SshHosts... )
	lasting.Drives = append( []wire.Drive{} , about.Drives... )
	lasting.Tasks = append( []wire.Standing{} , about.Tasks... )
	for at := range lasting.Drives { lasting.Drives[ at ].FreeBytes = 0 }
	return
}

// pollClient is a computer that asks for work.
//
// @route("POST /api/client/poll", summary="Ask for work",
//     tag="Linked computers", access=CLIENT, raw_body=wire.Poll, reply_type="application/json", errors=(400,),
//     description="Say how this computer is, and get what it should do. The reply waits up to 25 seconds "
//         "for something new.",
// )
func ( handlers *Handlers ) pollClient( c fiber.Ctx , in *apidoc.None ) ( err error ) {
	var sent wire.Poll
	if err = linkedMessage( c , &sent ); err != nil { return }
	about , known , store := trimmedAbout( sent.About ) , clientFrom( c ) , handlers.control()
	is_old := known.LastSeen == nil || time.Since( *known.LastSeen ) > 10 * time.Minute
	if is_old || reflect.DeepEqual( lastingAbout( known.About ) , lastingAbout( about ) ) == false {
		err = store.Write( func( tx *db.Tx ) ( err error ) {
			_ , err = models.ChangeClient( tx , known.ID , func( client *models.Client ) {
				now := time.Now().UTC()
				client.About , client.LastSeen = about , &now
			})
			return
		})
		if err != nil { return }
	}
	if handlers.Clients.Hears( known.ID , about ) { handlers.clientsChanged() }
	news := handlers.Clients.Wait( known.ID , sent.Seen )
	// It may have been unlinked, or its tasks changed, while this waited.
	client , err := handlers.identifyClient( c )
	if err != nil { return }
	var tasks []*models.ClientTask
	err = store.Read( func( tx *db.Tx ) ( err error ) {
		tasks , err = models.ListClientTasksOf( tx , client.ID )
		return
	})
	if err != nil { return }
	cfg := handlers.cfg()
	port := cfg.Port
	if config.InContainer() { port = cfg.Docker.HostPort }
	orders := &wire.Orders{ Seen: news.Seen , Now: time.Now().Unix() , SshHost: client.SshHost , Looks: news.Looks , Cancel: news.Cancel }
	if port > 0 && port <= 65535 { orders.Port = uint16( port ) }
	for _ , task := range tasks {
		if task.Paused == false || task.Wanted { orders.Tasks = append( orders.Tasks , orderOf( task , about.System == "windows" ) ) }
	}
	if slices.Contains( wire.Systems[ : ] , about.System ) {
		orders.Program = handlers.Clients.HashOf( handlers.programFile( about.System , false ) )
		orders.Restic = handlers.Clients.HashOf( handlers.programFile( about.System , true ) )
	}
	err = linkedAnswer( c , orders )
	return
}

func unixOf( at *time.Time ) ( seconds *int64 ) {
	if at == nil { return }
	own := at.Unix()
	seconds = &own
	return
}

// orderOf is a task as the computer gets it.
func orderOf( task *models.ClientTask , is_windows bool ) ( order wire.Task ) {
	// The groups go out as patterns, so that a list can grow without a new client.
	excludes := append( restic.ForComputer( task.Skip , task.Path , is_windows ) , task.Excludes... )
	order = wire.Task{
		ID: task.ID , Name: task.Name , Drive: task.Drive , Below: task.Below , Path: task.Path , Excludes: excludes,
		Wanted: task.Wanted , LastStart: unixOf( task.LastStart ) , LastSuccess: unixOf( task.LastSuccess ),
	}
	if task.Paused == false { order.At = task.At }
	if task.CreatedAt != nil { order.MadeAt = task.CreatedAt.Unix() }
	return
}

type lookIn struct {
	Look string `json:"look" path:"look"`
}

// answerLook is what is in a folder someone is looking at.
//
// @route("POST /api/client/looks/{look}", summary="Answer what is in a folder",
//     tag="Linked computers", access=CLIENT, raw_body=wire.Listing, errors=(400,),
//     description="Answer what is in a folder someone is looking at to pick one.",
// )
func ( handlers *Handlers ) answerLook( c fiber.Ctx , in *lookIn ) ( err error ) {
	var listing wire.Listing
	if err = linkedMessage( c , &listing ); err != nil { return }
	if len( listing.Folders ) > mostListed { listing.Folders , listing.Cut = listing.Folders[ :mostListed ] , true }
	handlers.Clients.Answer( clientFrom( c ).ID , in.Look , listing )
	err = c.SendStatus( fiber.StatusOK )
	return
}

type chosenHost struct {
	Host string `json:"host" jsonschema_description:"A host of the computer's ssh config. Empty for HTTPS."`
}

// chooseHost is how a computer reaches this server.
//
// @route("POST /api/client/ssh", summary="Choose how to reach the server",
//     tag="Linked computers", access=CLIENT, raw_body=chosenHost, errors=(400,),
//     description="Reach this server through a host of the computer's own ssh config, or over HTTPS with an empty one.",
// )
func ( handlers *Handlers ) chooseHost( c fiber.Ctx , in *apidoc.None ) ( err error ) {
	var sent chosenHost
	if err = linkedMessage( c , &sent ); err != nil { return }
	if len( sent.Host ) > 255 { return refusals.Invalid( "that is not a host" ) }
	id := clientFrom( c ).ID
	err = handlers.control().Write( func( tx *db.Tx ) ( err error ) {
		_ , err = models.ChangeClient( tx , id , func( client *models.Client ) { client.SshHost = sent.Host } )
		return
	})
	if err != nil { return }
	handlers.Clients.Wake( id )
	handlers.clientsChanged()
	err = c.SendStatus( fiber.StatusOK )
	return
}

type wantTaskIn struct {
	Task string `json:"task" path:"task"`
}

// wantTask runs one of a computer's own backups now.
//
// @route("POST /api/client/tasks/{task}/run", summary="Ask for a backup now",
//     tag="Linked computers", access=CLIENT, errors=(404,),
//     description="Run one of this computer's own backups now.",
// )
func ( handlers *Handlers ) wantTask( c fiber.Ctx , in *wantTaskIn ) ( err error ) {
	id := clientFrom( c ).ID
	err = handlers.control().Write( func( tx *db.Tx ) ( err error ) {
		_ , err = models.ChangeClientTask( tx , id , in.Task , func( task *models.ClientTask ) { task.Wanted = true } )
		return
	})
	if err != nil { return }
	handlers.Clients.Wake( id )
	handlers.clientsChanged()
	err = c.SendStatus( fiber.StatusOK )
	return
}

// Runs

// startRun starts a backup.
//
// @route("POST /api/client/runs", summary="Start a backup",
//     tag="Linked computers", access=CLIENT, raw_body=wire.Start, reply_type="application/json", errors=(400,404,409),
//     description="Start a backup, and get what restic needs for it: the repo's password among it, which "
//         "the client keeps in memory only.",
// )
func ( handlers *Handlers ) startRun( c fiber.Ctx , in *apidoc.None ) ( err error ) {
	var sent wire.Start
	if err = linkedMessage( c , &sent ); err != nil { return }
	client , store := clientFrom( c ) , handlers.control()
	var task *models.ClientTask
	var run , before *models.ClientRun
	err = store.Write( func( tx *db.Tx ) ( err error ) {
		// Looked at in the same turn as a move looks for open runs. The client tries
		// again in a while, and the run does not count as one that went wrong.
		wanted , err := models.GetClientTask( tx , client.ID , sent.Task )
		if err != nil { return }
		if own , get_err := handlers.Library.Get( wanted.Repo ); get_err == nil && own.IsClosing() {
			return refusals.Unavailable( "the repo is being moved, or a folder in it" )
		}
		task , run , before , err = models.StartClientRun( tx , client.ID , sent.Task )
		return
	})
	if err != nil { return }
	if before != nil { handlers.Runs.Clear( before ) }
	handlers.Clients.HearsRun( run.ID , nil )
	handlers.clientsChanged()
	password , ready_err := handlers.readyRun( client.ID , run.ID , task.Repo )
	if ready_err != nil {
		// It shows on the Clients screen, as any run that went wrong.
		problem := "the server could not open the repo"
		var refused *refusals.Refusal
		if errors.As( ready_err , &refused ) { problem = refused.Message }
		if err = handlers.Runs.Finish( run.ID , wire.Progress{ State: wire.Failed , Problem: problem } , nil ); err == nil { err = ready_err }
		return
	}
	handlers.systemNote( client.Name + " started the backup " + task.Name + " to " + task.Repo )
	err = linkedAnswer( c , &wire.Started{ Run: run.ID , Password: password , Host: client.Name , Tags: []string{ "client:" + client.ID , "task:" + task.ID } } )
	return
}

// readyRun makes a repo ready for a run, and answers its password.
func ( handlers *Handlers ) readyRun( client string , run string , name string ) ( password string , err error ) {
	own , err := handlers.Library.Get( name )
	if err != nil { return }
	files , err := own.FolderToAddTo()
	if err != nil { return }
	files.Sweep()
	err = handlers.control().Write( func( tx *db.Tx ) error {
		return models.ChangeClientRun( tx , client , run , func( run *models.ClientRun ) {
			run.Fingerprint = nil
			if fingerprint , ok := own.Fingerprint(); ok { run.Fingerprint = &fingerprint }
		})
	})
	if err != nil { return }
	known := own.Password()
	if known.File != "" {
		err = errors.New( "a repo of config.yaml does not accept backups" )
		return
	}
	password = known.Text
	return
}

type clientRunIn struct {
	Run string `json:"run" path:"run"`
}

func ( handlers *Handlers ) openRun( c fiber.Ctx , id string ) ( run *models.ClientRun , err error ) {
	err = handlers.control().Read( func( tx *db.Tx ) ( err error ) {
		run , err = models.GetOpenClientRun( tx , clientFrom( c ).ID , id )
		return
	})
	if err == nil { handlers.Clients.HearsRun( run.ID , nil ) }
	return
}

// reportRun is how a backup is going, or how it ended.
//
// @route("POST /api/client/runs/{run}/progress", summary="Say how a backup is going",
//     tag="Linked computers", access=CLIENT, raw_body=wire.Progress, errors=(400,410),
//     description="Say how a backup is going, or how it ended.",
// )
func ( handlers *Handlers ) reportRun( c fiber.Ctx , in *clientRunIn ) ( err error ) {
	var progress wire.Progress
	if err = linkedMessage( c , &progress ); err != nil { return }
	progress.Problem = firstRunes( progress.Problem , 1000 )
	progress.Snapshot = progress.Snapshot[ :min( len( progress.Snapshot ) , 64 ) ]
	run , err := handlers.openRun( c , in.Run )
	if err != nil { return }
	if progress.State.HasEnded() {
		handlers.systemNote( "a backup of " + clientFrom( c ).Name + " to " + run.Repo + " ended: " + progress.State.String() )
		err = handlers.finishAside( run.ID , progress )
	} else {
		handlers.Clients.HearsRun( run.ID , &progress )
		handlers.clientsChanged()
	}
	if err == nil { err = c.SendStatus( fiber.StatusOK ) }
	return
}

// finishAside ends the run now, and reads the new snapshot on its own time.
func ( handlers *Handlers ) finishAside( run string , progress wire.Progress ) ( err error ) {
	ended := make( chan bool , 2 )
	go func() {
		defer func() {
			if reason := recover(); reason != nil { log.Printf( "[clients] ending a run panicked: %v" , reason ) }
			ended <- false
		}()
		if finish_err := handlers.Runs.Finish( run , progress , func() { ended <- true } ); finish_err != nil { log.Printf( "[clients] a run was not ended: %v" , finish_err ) }
	}()
	if <-ended == false { err = refusals.Unavailable( "the run was not ended: try again" ) }
	return
}

// The repo's files

type clientFilesIn struct {
	Run  string `json:"run" path:"run"`
	Kind string `json:"kind" path:"kind" jsonschema_description:"keys, snapshots, index, data or locks."`
}

// runPlace is the run, and the files of its repo while that accepts backups.
func ( handlers *Handlers ) runPlace( c fiber.Ctx , id string ) ( run *models.ClientRun , files *repo.Files , err error ) {
	run , err = handlers.openRun( c , id )
	if err != nil { return }
	own , err := handlers.Library.Get( run.Repo )
	if err != nil { return }
	fingerprint , ok := own.Fingerprint()
	if run.Fingerprint == nil || ok == false || fingerprint != *run.Fingerprint {
		err = refusals.With( fiber.StatusGone , "this backup's repo was replaced by another" )
		return
	}
	files , err = own.FolderToAddTo()
	return
}

// listClientFiles is the names and sizes of the files of one kind.
//
// @route("GET /api/client/runs/{run}/files/{kind}", summary="List files of a repo",
//     tag="Linked computers", access=CLIENT, reply_type="application/json", errors=(404,409,410),
//     description="The names and sizes of the files of one kind in the repo of a run.",
// )
func ( handlers *Handlers ) listClientFiles( c fiber.Ctx , in *clientFilesIn ) ( err error ) {
	_ , files , err := handlers.runPlace( c , in.Run )
	if err != nil { return }
	err = answerFileList( c , files , in.Kind )
	return
}

type clientFileIn struct {
	Run    string  `json:"run" path:"run"`
	Kind   string  `json:"kind" path:"kind"`
	Name   string  `json:"name" path:"name" jsonschema_description:"The file's hash, or config."`
	Offset uint64  `json:"offset,omitempty" query:"offset"`
	Length *uint64 `json:"length,omitempty" query:"length" jsonschema_description:"Default the rest of the file."`
}

// getClientFile is a file of the repo of a run, or a part of one.
//
// @route("GET /api/client/runs/{run}/files/{kind}/{name}", summary="Read a file of a repo",
//     tag="Linked computers", access=CLIENT, reply_type="application/octet-stream", errors=(404,409,410),
//     description="A file of the repo of a run, or a part of one. HEAD answers its size in X-File-Size.",
// )
func ( handlers *Handlers ) getClientFile( c fiber.Ctx , in *clientFileIn ) ( err error ) {
	_ , files , err := handlers.runPlace( c , in.Run )
	if err != nil { return }
	name , err := repostore.NewName( in.Kind , in.Name )
	if err != nil { return }
	_ , err = answerRepoFile( c , files , name , in.Offset , in.Length , nil )
	return
}

type addClientFileIn struct {
	Run  string `json:"run" path:"run"`
	Kind string `json:"kind" path:"kind" jsonschema_description:"snapshots, index, data or locks."`
	Name string `json:"name" path:"name" jsonschema_description:"The SHA-256 of the body."`
}

// addClientFile adds a file to the repo of a run.
//
// @route("POST /api/client/runs/{run}/files/{kind}/{name}", summary="Add a file to a repo",
//     tag="Linked computers", access=CLIENT, body_type="application/octet-stream", errors=(404,409,410,413),
//     description="Add a file to the repo of a run. The body is the raw bytes. A file that is there "
//         "already is never replaced.",
// )
func ( handlers *Handlers ) addClientFile( c fiber.Ctx , in *addClientFileIn ) ( err error ) {
	err = receive( c , func( body io.Reader ) error { return handlers.addToRun( c , in , body ) } )
	if err == nil { err = c.SendStatus( fiber.StatusOK ) }
	return
}

func ( handlers *Handlers ) addToRun( c fiber.Ctx , in *addClientFileIn , body io.Reader ) ( err error ) {
	run , files , err := handlers.runPlace( c , in.Run )
	if err != nil { return }
	name , err := repostore.NewName( in.Kind , in.Name )
	if err != nil { return }
	is_lock := name.Kind == repostore.Lock
	added , err := files.Add( name , body , func() ( err error ) {
		// It may have been unlinked or cancelled, or the repo closed, meanwhile.
		if _ , _ , err = handlers.runPlace( c , in.Run ); err != nil || is_lock == false { return }
		// Written down before the lock is there, so none is ever left behind.
		// Naming another's lock does not get here, as the repo has it.
		err = handlers.control().Write( func( tx *db.Tx ) error {
			return models.ChangeClientRun( tx , run.Client , run.ID , func( run *models.ClientRun ) {
				if slices.Contains( run.Locks , name.ID() ) == false { run.Locks = append( run.Locks , name.ID() ) }
			})
		})
		return
	})
	if err != nil { return }
	// The run ended in that very moment, and has removed its locks already.
	if is_lock && added.Known == false {
		if _ , open_err := handlers.openRun( c , run.ID ); open_err != nil {
			if err = files.RemoveLock( name ); err != nil { return }
			return refusals.With( fiber.StatusGone , "this backup run is over" )
		}
	}
	handlers.Clients.HearsRun( run.ID , nil )
	return
}

type removeLockIn struct {
	Run  string `json:"run" path:"run"`
	Name string `json:"name" path:"name"`
}

// removeRunLock removes a lock a run made.
//
// @route("POST /api/client/runs/{run}/locks/{name}/delete", summary="Remove a run's own lock",
//     tag="Linked computers", access=CLIENT, errors=(403,404,409,410),
//     description="Remove a lock this run made. Nothing else in a repo can be removed.",
// )
func ( handlers *Handlers ) removeRunLock( c fiber.Ctx , in *removeLockIn ) ( err error ) {
	run , files , err := handlers.runPlace( c , in.Run )
	if err != nil { return }
	name , err := repostore.NewName( "locks" , in.Name )
	if err != nil { return }
	if slices.Contains( run.Locks , name.ID() ) == false { return refusals.With( fiber.StatusForbidden , "this run did not make that lock" ) }
	if err = files.RemoveLock( name ); err != nil { return }
	err = handlers.control().Write( func( tx *db.Tx ) error {
		return models.ChangeClientRun( tx , run.Client , run.ID , func( run *models.ClientRun ) {
			run.Locks = slices.DeleteFunc( run.Locks , func( own string ) bool { return own == name.ID() } )
		})
	})
	if err == nil { err = c.SendStatus( fiber.StatusOK ) }
	return
}

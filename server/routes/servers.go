package routes

import (
	slices "slices"
	time "time"

	fiber "github.com/gofiber/fiber/v3"

	apidoc "resticbrowser/server/apidoc"
	background "resticbrowser/server/background"
	db "resticbrowser/server/db"
	linkmsg "resticbrowser/server/linkmsg"
	logs "resticbrowser/server/logs"
	models "resticbrowser/server/models"
	refusals "resticbrowser/server/refusal"
	remote "resticbrowser/server/remote"
	restic "resticbrowser/server/restic"
)

// The Servers screen: linking this server with others of this app, and which
// repos each of them may use. What they call is in peer.go.

// serverShare is a repo of this server that a linked one may use.
type serverShare struct {
	Repo   string `json:"repo"`
	CanAdd bool   `json:"can_add" jsonschema_description:"It can add snapshots too. It can never change or delete any."`
}

// serverOffer is a repo of a linked server that this one may use.
type serverOffer struct {
	Repo       string  `json:"repo" jsonschema_description:"Its name there."`
	CanAdd     bool    `json:"can_add"`
	Connected  bool    `json:"connected" jsonschema_description:"Its drive is connected there."`
	AddedAs    *string `json:"added_as" jsonschema_description:"The name it was added under here, if it was."`
	TotalBytes *uint64 `json:"total_bytes"`
	FreeBytes  *uint64 `json:"free_bytes"`
}

type serverRow struct {
	ID       string        `json:"id"`
	Name     string        `json:"name"`
	Through  *string       `json:"through" jsonschema_description:"How it is reached now: lan, tailscale or public. Not set when it is not."`
	Address  string        `json:"address"`
	Problem  string        `json:"problem" jsonschema_description:"Why it is not reached. Empty when it is, or was not tried yet."`
	LastSeen *time.Time    `json:"last_seen" jsonschema_description:"When either of the two last heard from the other."`
	Shares   []serverShare `json:"shares"`
	Offers   []serverOffer `json:"offers"`
}

type shareableRepo struct {
	Repo   string `json:"repo"`
	CanAdd bool   `json:"can_add" jsonschema_description:"A linked server can be let add to it. Those listed in config.yaml are only read."`
}

type listServersReply struct {
	Name      string          `json:"name" jsonschema_description:"This server, as the others see it."`
	LinkPort  bool            `json:"link_port" jsonschema_description:"The link port is open: docker.link_address is set."`
	Addresses []string        `json:"addresses" jsonschema_description:"Where the others reach that port."`
	URL       string          `json:"url" jsonschema_description:"The public address they reach this one at. Empty when it has none with HTTPS."`
	Servers   []serverRow     `json:"servers"`
	Repos     []shareableRepo `json:"repos" jsonschema_description:"The repos that can be shared."`
}

// listServers is the servers this one is linked with.
//
// @route("GET /api/owner/servers", summary="The linked servers",
//     tag="Backups", role=OWNER,
//     description="The servers this one is linked with, how each is reached, and what they share.",
// )
func ( handlers *Handlers ) listServers( c fiber.Ctx , in *apidoc.None ) ( reply *listServersReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	links := library.Remotes.Links
	own , err := links.Reach()
	if err != nil { return }
	repos := library.Repos()
	added_as := func( server string , name string ) ( found *string ) {
		place := linkmsg.Prefix + server
		for _ , one := range repos {
			if far := one.Far(); far != nil && far.Remote == place && far.Folder == name {
				added := one.Entry.Name
				return &added
			}
		}
		return
	}
	var all []*models.Link
	err = handlers.control().Read( func( tx *db.Tx ) ( err error ) {
		all , err = models.ListLinks( tx )
		return
	})
	if err != nil { return }
	reply = &listServersReply{ Name: own.Name , LinkPort: links.IsListening() , Addresses: own.Addresses , URL: own.URL , Servers: []serverRow{} , Repos: []shareableRepo{} }
	if reply.Addresses == nil { reply.Addresses = []string{} }
	for _ , link := range all {
		status := links.Status( link.ID )
		row := serverRow{
			ID: link.ID , Name: link.Name , Address: status.Address , Problem: status.Problem , LastSeen: link.LastSeen,
			Shares: []serverShare{} , Offers: []serverOffer{},
		}
		if status.Through != "" {
			through := status.Through.Name()
			row.Through = &through
		}
		for _ , share := range link.Shares { row.Shares = append( row.Shares , serverShare{ Repo: share.Repo , CanAdd: share.CanAdd } ) }
		for _ , one := range status.Shared {
			row.Offers = append( row.Offers , serverOffer{
				Repo: one.Repo , CanAdd: one.CanAdd , Connected: one.IsThere , AddedAs: added_as( link.ID , one.Repo ),
				TotalBytes: one.TotalBytes , FreeBytes: one.FreeBytes,
			})
		}
		reply.Servers = append( reply.Servers , row )
	}
	for _ , one := range repos {
		if one.IsLinked() { continue }
		reply.Repos = append( reply.Repos , shareableRepo{ Repo: one.Entry.Name , CanAdd: one.IsAdded() } )
	}
	return
}

type serverCodeReply struct {
	Code      string    `json:"code" jsonschema_description:"To paste on the other server. It works once."`
	ExpiresAt time.Time `json:"expires_at"`
}

// makeServerCode makes a code that links one other server with this one.
//
// @route("POST /api/owner/servers/code", summary="Make a code to link a server",
//     tag="Backups", role=OWNER, errors=(409),
//     description="Make a code that links one other server with this one, within 15 minutes.",
// )
func ( handlers *Handlers ) makeServerCode( c fiber.Ctx , in *apidoc.None ) ( reply *serverCodeReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	code , expires_at , err := library.Remotes.Links.MakeCode()
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "code to link a server made" , fiber.Map{} )
	reply = &serverCodeReply{ Code: code , ExpiresAt: expires_at }
	return
}

type joinServerRequest struct {
	Code    string `json:"code" jsonschema:"minLength=1,maxLength=8000" jsonschema_description:"The code the other server made." error:"code must be 1 to 8000 characters"`
	Address string `json:"address,omitempty" jsonschema:"maxLength=100,default=" jsonschema_description:"An IP address of the other server that is tried first, with or without a port. It has to be the server of the code." error:"address must be at most 100 characters"`
}

// joinServer links this server with the one that made a code.
//
// @route("POST /api/owner/servers/link", summary="Link a server",
//     tag="Backups", role=OWNER, status=201, errors=(409,503),
//     description="Link this server with the one that made a code. Nothing is shared yet.",
// )
func ( handlers *Handlers ) joinServer( c fiber.Ctx , in *joinServerRequest ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	link , err := library.Remotes.Links.Join( in.Code , in.Address )
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "server linked" , fiber.Map{ "server": link.Name , "id": link.ID } )
	handlers.serversChanged()
	reply = &okReply{ Ok: true }
	return
}

type foundServer struct {
	Address string `json:"address"`
	Name    string `json:"name" jsonschema_description:"What it says it is called. Only its code proves which server it is."`
	Linked  bool   `json:"linked"`
}

type findServersReply struct {
	Servers []foundServer `json:"servers"`
}

// findServers looks for other servers of this app on the local network.
//
// @route("POST /api/owner/servers/find", summary="Find servers on the local network",
//     tag="Backups", role=OWNER, errors=(409),
//     description="Look for other servers of this app on the local network. It takes a few seconds. Only those with an "
//         "open link port are found.",
// )
func ( handlers *Handlers ) findServers( c fiber.Ctx , in *apidoc.None ) ( reply *findServersReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	found , err := library.Remotes.Links.Find()
	if err != nil { return }
	var known []*models.Link
	err = handlers.control().Read( func( tx *db.Tx ) ( err error ) {
		known , err = models.ListLinks( tx )
		return
	})
	if err != nil { return }
	reply = &findServersReply{ Servers: []foundServer{} }
	for _ , one := range found {
		linked := slices.ContainsFunc( known , func( link *models.Link ) bool { return link.ID == one.ID } )
		reply.Servers = append( reply.Servers , foundServer{ Address: one.Address , Name: one.Name , Linked: linked } )
	}
	return
}

type nameServerRequest struct {
	Name string `json:"name" jsonschema:"maxLength=60" jsonschema_description:"Empty for the name of the computer." error:"name must be at most 60 characters"`
}

// nameServer changes what other servers see this one as.
//
// @route("POST /api/owner/servers/name", summary="Name this server",
//     tag="Backups", role=OWNER,
//     description="Change what other servers see this one as.",
// )
func ( handlers *Handlers ) nameServer( c fiber.Ctx , in *nameServerRequest ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	links := library.Remotes.Links
	if _ , err = links.Own(); err != nil { return }
	err = handlers.control().Write( func( tx *db.Tx ) error { return models.RenameLinkOwn( tx , in.Name ) } )
	if err != nil { return }
	links.GreetAgain()
	handlers.audit( c , logs.KindAdmin , "server named" , fiber.Map{ "name": in.Name } )
	handlers.serversChanged()
	reply = &okReply{ Ok: true }
	return
}

type serverIDPath struct {
	ID string `json:"id" path:"id"`
}

// checkServer looks for the best way to a linked server now.
//
// @route("POST /api/owner/servers/{id}/check", summary="Try a linked server",
//     tag="Backups", role=OWNER, errors=(404),
//     description="Look for the best way to a linked server now, and ask what it shares.",
// )
func ( handlers *Handlers ) checkServer( c fiber.Ctx , in *serverIDPath ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	var link *models.Link
	err = handlers.control().Read( func( tx *db.Tx ) ( err error ) {
		link , err = models.GetLink( tx , in.ID )
		return
	})
	if err != nil { return }
	// Why it does not answer shows in the list.
	offers := library.Offers( link.Shares )
	_ = library.Remotes.Links.Connect( link.ID , &offers )
	if handlers.Jobs != nil { _ = handlers.Jobs.RunNow( background.Remotes ) }
	handlers.serversChanged()
	reply = &okReply{ Ok: true }
	return
}

type shareWithServerRequest struct {
	ID   string   `json:"id" path:"id"`
	Read []string `json:"read,omitempty" jsonschema:"default=[]" jsonschema_description:"The repos it may read."`
	Add  []string `json:"add,omitempty" jsonschema:"default=[]" jsonschema_description:"The repos it may read and add snapshots to."`
}

// shareWithServer says which repos a linked server may use.
//
// @route("POST /api/owner/servers/{id}/shares", summary="Share repos with a server",
//     tag="Backups", role=OWNER, errors=(404,409,503),
//     description="Say which repos a linked server may use. It gets the password of each, which ending the share does "
//         "not take back. It can never change or delete what is in a repo.",
// )
func ( handlers *Handlers ) shareWithServer( c fiber.Ctx , in *shareWithServerRequest ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	control := handlers.control()
	var before *models.Link
	err = control.Read( func( tx *db.Tx ) ( err error ) {
		before , err = models.GetLink( tx , in.ID )
		return
	})
	if err != nil { return }
	type wanted struct {
		name    string
		can_add bool
	}
	order := []wanted{}
	for _ , name := range in.Add { order = append( order , wanted{ name , true } ) }
	for _ , name := range in.Read { order = append( order , wanted{ name , false } ) }
	shares := []models.Share{}
	for _ , one := range order {
		if slices.ContainsFunc( shares , func( share models.Share ) bool { return share.Repo == one.name } ) {
			err = refusals.InvalidField( "read" , "%s is there twice" , one.name )
			return
		}
		// One that is shared already stays so while its drive is away.
		at := slices.IndexFunc( before.Shares , func( share models.Share ) bool { return share.Repo == one.name && share.CanAdd == one.can_add } )
		share , share_err := library.Share( one.name , one.can_add )
		if share_err != nil {
			if at < 0 {
				err = share_err
				return
			}
			share = before.Shares[ at ]
		}
		shares = append( shares , share )
	}
	if err = control.Write( func( tx *db.Tx ) error { return models.SetLinkShares( tx , in.ID , shares ) } ); err != nil { return }
	handlers.audit( c , logs.KindAdmin , "repos shared with a server" , fiber.Map{ "server": before.Name , "read": cleanupList( in.Read ) , "add": cleanupList( in.Add ) } )
	// It hears of it at once if it answers, and within minutes if not.
	id := in.ID
	go func() {
		offers := library.Offers( shares )
		_ = library.Remotes.Links.Connect( id , &offers )
		handlers.serversChanged()
	}()
	handlers.serversChanged()
	reply = &okReply{ Ok: true }
	return
}

// unlinkServer ends the link with a server.
//
// @route("POST /api/owner/servers/{id}/delete", summary="Unlink a server",
//     tag="Backups", role=OWNER, errors=(404),
//     description="End the link with a server. Neither can use the repos of the other through this app any more. A "
//         "password it got, and what it copied, stay with it.",
// )
func ( handlers *Handlers ) unlinkServer( c fiber.Ctx , in *serverIDPath ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	link , err := library.Remotes.Links.Unlink( in.ID )
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "server unlinked" , fiber.Map{ "server": link.Name , "id": link.ID } )
	handlers.serversChanged()
	reply = &okReply{ Ok: true }
	return
}

type addServerRepoRequest struct {
	ID   string `json:"id" path:"id"`
	Repo string `json:"repo" jsonschema_description:"Its name on the other server."`
	Name string `json:"name,omitempty" jsonschema:"maxLength=40,default=" jsonschema_description:"What it is called here: 1 to 40 letters, digits, - or _. Empty for the same name." error:"name must be 1 to 40 letters, digits, - or _, starting with a letter or digit"`
}

// wordedRemote puts an answer of a remote in words a linked computer gets too.
func wordedRemote( err error ) ( out error ) {
	out = err
	if failed := remote.AsFailed( err ); failed != nil {
		if failed.IsMissing {
			out = refusals.NotFound( "the repo has no such file" )
		} else {
			out = refusals.Unavailable( "the remote failed: %s" , failed.Message )
		}
	}
	return
}

// addServerRepo adds a repo that a linked server shares to the repos of this one.
//
// @route("POST /api/owner/servers/{id}/repos", summary="Add a repo of a linked server",
//     tag="Backups", role=OWNER, status=201, errors=(404,409,503),
//     description="Add a repo that a linked server shares to the repos of this one, to browse it and to copy, merge and "
//         "clone it. Its files stay there.",
// )
func ( handlers *Handlers ) addServerRepo( c fiber.Ctx , in *addServerRepoRequest ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	links := library.Remotes.Links
	place := linkmsg.Prefix + in.ID
	if links.Shared( place , in.Repo ) == nil {
		err = refusals.NotFound( "that server shares no repo of this name now" )
		return
	}
	password , err := links.Password( place , in.Repo )
	if err != nil {
		err = wordedRemote( err )
		return
	}
	name := in.Name
	if name == "" { name = in.Repo }
	added , err := library.Add( &restic.NewRepo{ Name: name , Remote: place , Path: in.Repo , Password: password , View: "merged" , MissingFiles: "grey" } )
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "repo of a linked server added" , fiber.Map{ "repo": name , "server": in.ID , "there": in.Repo } )
	handlers.reposChanged()
	// Reads the repo's snapshots on a thread of its own. How it went shows in the list of repos.
	go func() { _ , _ = library.Refresh( added , handlers.reposChanged ) }()
	handlers.serversChanged()
	reply = &okReply{ Ok: true }
	return
}

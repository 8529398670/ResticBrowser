package routes

import (
	io "io"
	os "os"
	strings "strings"

	fiber "github.com/gofiber/fiber/v3"

	apidoc "resticbrowser/server/apidoc"
	db "resticbrowser/server/db"
	linkmsg "resticbrowser/server/linkmsg"
	models "resticbrowser/server/models"
	refusals "resticbrowser/server/refusal"
	repo "resticbrowser/server/repo"
	repostore "resticbrowser/server/repostore"
	restic "resticbrowser/server/restic"
)

// What linked servers call. Each reaches the repos that are shared with it and
// nothing else. It can read them, and add to those that are shared so, but never
// change or remove what is there.

// The link

// linkServer links the server that has the token of a code with this one.
//
// @route("POST /api/peer/link", summary="Link a server",
//     tag="Linked servers", access=PUBLIC, raw_body=linkmsg.Join, reply_type="application/json",
//     errors=(400,401,409),
//     description="Use up the token of a code, sent in X-Restic-Server, and link the server that has it with this one.",
// )
func ( handlers *Handlers ) linkServer( c fiber.Ctx , in *apidoc.None ) ( err error ) {
	var sent linkmsg.Join
	if err = linkedMessage( c , &sent ); err != nil { return }
	link , own , err := handlers.Library.Remotes.Links.Accept( c.Get( linkmsg.PeerHeader ) , &sent )
	if err != nil { return }
	handlers.systemNote( "linked the server " + link.Name + " (" + link.ID + ")" )
	handlers.serversChanged()
	err = linkedAnswer( c , own )
	return
}

// greetServer hears how a server is reached now.
//
// @route("POST /api/peer/greet", summary="Greet a linked server",
//     tag="Linked servers", access=PEER, raw_body=linkmsg.Greeting, reply_type="application/json", errors=(400,),
//     description="Say how this server is reached now, and get the same back, with the repos it may use.",
// )
func ( handlers *Handlers ) greetServer( c fiber.Ctx , in *apidoc.None ) ( err error ) {
	var sent linkmsg.Greeting
	if err = linkedMessage( c , &sent ); err != nil { return }
	reach , err := models.CheckReach( sent.Reach )
	if err != nil { return }
	peer := peerFrom( c )
	if reach.ID != peer.ID { return refusals.Invalid( "that is another server than the one that was linked" ) }
	err = handlers.control().Write( func( tx *db.Tx ) error { return models.LinkHeard( tx , peer.ID , reach ) } )
	if err != nil { return }
	links := handlers.Library.Remotes.Links
	if sent.Shared != nil {
		links.Hears( peer.ID , *sent.Shared )
		handlers.serversChanged()
	}
	own , err := links.Reach()
	if err != nil { return }
	offers := handlers.Library.Offers( peer.Shares )
	err = linkedAnswer( c , &linkmsg.Greeting{ Reach: own , Shared: &offers } )
	return
}

// leaveServer ends the link.
//
// @route("POST /api/peer/leave", summary="Unlink from this server",
//     tag="Linked servers", access=PEER,
//     description="End the link, as the other server does when its owner unlinks this one.",
// )
func ( handlers *Handlers ) leaveServer( c fiber.Ctx , in *apidoc.None ) ( err error ) {
	id := peerFrom( c ).ID
	link , err := handlers.Library.Remotes.Links.Forget( id )
	if err != nil { return }
	handlers.systemNote( "the server " + link.Name + " (" + id + ") unlinked itself" )
	handlers.serversChanged()
	err = c.SendStatus( fiber.StatusOK )
	return
}

// Its repos

type peerRepoIn struct {
	Repo string `json:"repo" path:"repo"`
}

func errRepoAway() ( err error ) {
	err = refusals.Unavailable( "the drive with this repo is not connected" )
	return
}

// sharedRepo is the share of a repo, and the repo, if that is still the one that
// was shared.
func ( handlers *Handlers ) sharedRepo( c fiber.Ctx , name string ) ( share models.Share , own *restic.Repo , err error ) {
	is_shared := false
	for _ , one := range peerFrom( c ).Shares {
		if one.Repo == name {
			share , is_shared = one , true
			break
		}
	}
	if is_shared == false {
		err = refusals.With( fiber.StatusForbidden , "%s is not shared with this server" , name )
		return
	}
	own , err = handlers.Library.Get( name )
	if err != nil { return }
	fingerprint , ok := own.Fingerprint()
	switch {
	case ok == false:
		err = errRepoAway()
	case fingerprint != share.Fingerprint:
		err = refusals.With( fiber.StatusGone , "%s was replaced by another repo: share it again" , name )
	}
	return
}

func ( handlers *Handlers ) sharedToRead( c fiber.Ctx , name string ) ( files *repo.Files , err error ) {
	_ , own , err := handlers.sharedRepo( c , name )
	if err != nil { return }
	files = own.Folder()
	if files == nil { err = errRepoAway() }
	return
}

// sharedToAddTo is the same while the repo can be added to. Asked anew, as the
// share can have ended while a file was on its way.
func ( handlers *Handlers ) sharedToAddTo( c fiber.Ctx , name string ) ( files *repo.Files , err error ) {
	if _ , err = handlers.identifyPeer( c ); err != nil { return }
	share , own , err := handlers.sharedRepo( c , name )
	if err != nil { return }
	if share.CanAdd == false { return nil , refusals.With( fiber.StatusForbidden , "%s is shared to read only" , name ) }
	if own.IsClosing() { return nil , refusals.Unavailable( "%s is being moved, or a folder in it" , name ) }
	files , err = own.FolderForAdditions()
	return
}

// getSharedRepo says whether a shared repo is there now, and how much room it has.
//
// @route("GET /api/peer/repos/{repo}", summary="A shared repo",
//     tag="Linked servers", access=PEER, reply_type="application/json", errors=(403,404,410),
//     description="Whether a shared repo is there now, and how much room it has.",
// )
func ( handlers *Handlers ) getSharedRepo( c fiber.Ctx , in *peerRepoIn ) ( err error ) {
	share , _ , err := handlers.sharedRepo( c , in.Repo )
	if err != nil { return }
	offers := handlers.Library.Offers( []models.Share{ share } )
	if len( offers ) == 0 { return errRepoAway() }
	err = linkedAnswer( c , offers[ len( offers ) - 1 ] )
	return
}

// openSharedRepo gives the password of a shared repo.
//
// @route("POST /api/peer/repos/{repo}/open", summary="The password of a shared repo",
//     tag="Linked servers", access=PEER, reply_type="application/json", errors=(403,404,410),
//     description="The password of a shared repo, which the other server keeps sealed.",
// )
func ( handlers *Handlers ) openSharedRepo( c fiber.Ctx , in *peerRepoIn ) ( err error ) {
	_ , own , err := handlers.sharedRepo( c , in.Repo )
	if err != nil { return }
	password := own.Password()
	text := password.Text
	if password.File != "" {
		raw , read_err := os.ReadFile( password.File )
		if read_err != nil { return read_err }
		text = strings.TrimSpace( string( raw ) )
	}
	handlers.systemNote( peerFrom( c ).Name + " got the password of the shared repo " + in.Repo )
	err = linkedAnswer( c , &linkmsg.Opened{ Password: text } )
	return
}

type peerFilesIn struct {
	Repo string `json:"repo" path:"repo"`
	Kind string `json:"kind" path:"kind" jsonschema_description:"keys, snapshots, index, data or locks."`
}

// listPeerFiles is the names and sizes of the files of one kind in a shared repo.
//
// @route("GET /api/peer/repos/{repo}/files/{kind}", summary="List files of a shared repo",
//     tag="Linked servers", access=PEER, reply_type="application/json", errors=(403,404,410),
//     description="The names and sizes of the files of one kind in a shared repo.",
// )
func ( handlers *Handlers ) listPeerFiles( c fiber.Ctx , in *peerFilesIn ) ( err error ) {
	files , err := handlers.sharedToRead( c , in.Repo )
	if err != nil { return }
	err = answerFileList( c , files , in.Kind )
	return
}

type peerFileIn struct {
	Repo   string  `json:"repo" path:"repo"`
	Kind   string  `json:"kind" path:"kind"`
	Name   string  `json:"name" path:"name" jsonschema_description:"The file's hash, or config."`
	Offset uint64  `json:"offset,omitempty" query:"offset"`
	Length *uint64 `json:"length,omitempty" query:"length" jsonschema_description:"Default the rest of the file."`
}

// getPeerFile is a file of a shared repo, or a part of one.
//
// @route("GET /api/peer/repos/{repo}/files/{kind}/{name}", summary="Read a file of a shared repo",
//     tag="Linked servers", access=PEER, reply_type="application/octet-stream", errors=(403,404,410),
//     description="A file of a shared repo, or a part of one. HEAD answers its size in X-File-Size.",
// )
func ( handlers *Handlers ) getPeerFile( c fiber.Ctx , in *peerFileIn ) ( err error ) {
	files , err := handlers.sharedToRead( c , in.Repo )
	if err != nil { return }
	name , err := repostore.NewName( in.Kind , in.Name )
	if err != nil { return }
	// The request is open until the last of the file is sent.
	own , _ := c.Locals( turnLocal ).( *peerTurn )
	kept , err := answerRepoFile( c , files , name , in.Offset , in.Length , own.turn.Release )
	own.is_kept = kept
	return
}

type addPeerFileIn struct {
	Repo string `json:"repo" path:"repo"`
	Kind string `json:"kind" path:"kind" jsonschema_description:"snapshots, index or data."`
	Name string `json:"name" path:"name" jsonschema_description:"The SHA-256 of the body."`
}

// addPeerFile adds a file to a repo that is shared to read and add.
//
// @route("POST /api/peer/repos/{repo}/files/{kind}/{name}", summary="Add a file to a shared repo",
//     tag="Linked servers", access=PEER, body_type="application/octet-stream", errors=(403,404,409,410,413),
//     description="Add a file to a repo that is shared to read and add. The body is the raw bytes. A file "
//         "that is there already is never replaced.",
// )
func ( handlers *Handlers ) addPeerFile( c fiber.Ctx , in *addPeerFileIn ) ( err error ) {
	err = receive( c , func( body io.Reader ) ( err error ) {
		name , err := repostore.NewName( in.Kind , in.Name )
		if err != nil { return }
		// A copy makes no locks, so there are none to look after.
		if name.Kind == repostore.Lock { return refusals.Invalid( "a linked server adds no locks" ) }
		own , err := handlers.Library.Get( in.Repo )
		if err != nil { return }
		defer own.Adding()()
		files , err := handlers.sharedToAddTo( c , in.Repo )
		if err != nil { return }
		added , err := files.Add( name , body , func() ( err error ) {
			_ , err = handlers.sharedToAddTo( c , in.Repo )
			return
		})
		if err != nil { return }
		if name.Kind == repostore.Snapshot && added.Known == false { handlers.Library.Remotes.Links.Touch( in.Repo ) }
		return
	})
	if err == nil { err = c.SendStatus( fiber.StatusOK ) }
	return
}

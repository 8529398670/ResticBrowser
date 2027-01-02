package routes

import (
	bytes "bytes"
	json "encoding/json"
	io "io"
	net "net"
	strconv "strconv"
	sync "sync"
	time "time"

	fiber "github.com/gofiber/fiber/v3"

	apidoc "resticbrowser/server/apidoc"
	background "resticbrowser/server/background"
	db "resticbrowser/server/db"
	linkmsg "resticbrowser/server/linkmsg"
	logs "resticbrowser/server/logs"
	models "resticbrowser/server/models"
	refusals "resticbrowser/server/refusal"
	remotes "resticbrowser/server/remotes"
	repo "resticbrowser/server/repo"
	repostore "resticbrowser/server/repostore"
	wire "resticbrowser/server/wire"
)

// What the routes of linked computers (client.go) and linked servers (peer.go)
// share: who is calling, and files that are sent and received as they come.

// piecePatience is the longest wait between two pieces of a file, either way.
const piecePatience = 3 * time.Minute

const (
	clientLocal = "linked_client"
	peerLocal   = "linked_peer"
	turnLocal   = "linked_turn"
)

// control is the database the linked computers, servers and repos are in.
func ( handlers *Handlers ) control() ( store *db.Store ) {
	store = handlers.Instances.Control()
	return
}

// systemNote writes down something the server did itself.
func ( handlers *Handlers ) systemNote( message string ) {
	if handlers.Logs != nil { handlers.Logs.System( logs.LevelInfo , message , nil ) }
}

// answerGuard answers a guard's error.
func answerGuard( c fiber.Ctx , failure error ) ( err error ) {
	done , err := apidoc.AnswerCoded( c , failure )
	if done == false { err = failure }
	return
}

// identifyClient finds the linked computer whose token came with the request.
func ( handlers *Handlers ) identifyClient( c fiber.Ctx ) ( client *models.Client , err error ) {
	err = handlers.control().Read( func( tx *db.Tx ) ( err error ) {
		client , err = models.AuthenticateClient( tx , c.Get( wire.TokenHeader ) )
		return
	})
	if err == nil { c.Locals( clientLocal , client ) }
	return
}

// RequireClient lets a linked computer through, by its own token.
func ( handlers *Handlers ) RequireClient( c fiber.Ctx ) ( err error ) {
	if _ , who_err := handlers.identifyClient( c ); who_err != nil {
		err = answerGuard( c , who_err )
		return
	}
	err = c.Next()
	return
}

// clientFrom is the linked computer. Only a route whose access is CLIENT has one.
func clientFrom( c fiber.Ctx ) ( client *models.Client ) {
	client , _ = c.Locals( clientLocal ).( *models.Client )
	return
}

// peerTurn is the request's turn. It is given back when the request is handled,
// or once the file it answers with is sent.
type peerTurn struct {
	turn    *remotes.Turn
	is_kept bool
}

// identifyPeer finds the linked server whose token came with the request.
func ( handlers *Handlers ) identifyPeer( c fiber.Ctx ) ( link *models.Link , err error ) {
	err = handlers.control().Read( func( tx *db.Tx ) ( err error ) {
		link , err = models.AuthenticateLink( tx , c.Get( linkmsg.PeerHeader ) )
		return
	})
	if err == nil { c.Locals( peerLocal , link ) }
	return
}

// RequirePeer lets a linked server through, by its own token, while it has not
// too many requests open.
func ( handlers *Handlers ) RequirePeer( c fiber.Ctx ) ( err error ) {
	link , who_err := handlers.identifyPeer( c )
	if who_err != nil {
		err = answerGuard( c , who_err )
		return
	}
	turn := handlers.Library.Remotes.Links.Turns.Take( link.ID )
	if turn == nil {
		err = answerGuard( c , &refusals.Refusal{ Status: fiber.StatusTooManyRequests , Code: apidoc.CodeRateLimited , Message: "too many requests at once" , RetryAfter: 1 } )
		return
	}
	own := &peerTurn{ turn: turn }
	c.Locals( turnLocal , own )
	defer func() {
		if own.is_kept == false { turn.Release() }
	}()
	err = c.Next()
	return
}

// peerFrom is the linked server. Only a route whose access is PEER has one.
func peerFrom( c fiber.Ctx ) ( link *models.Link ) {
	link , _ = c.Locals( peerLocal ).( *models.Link )
	return
}

// linkedMessage reads a JSON body. These callers can be newer than this server,
// so what it does not know is left out of account.
func linkedMessage( c fiber.Ctx , into any ) ( err error ) {
	if json.Unmarshal( c.Body() , into ) != nil { err = refusals.Invalid( "malformed request body" ) }
	return
}

// linkedAnswer sends a JSON answer.
func linkedAnswer( c fiber.Ctx , value any ) ( err error ) {
	c.Set( fiber.HeaderCacheControl , "no-store" )
	err = c.JSON( value )
	return
}

// outgoing is a file on its way out. Each read moves the connection's write
// deadline along, so only one that stands still is given up.
type outgoing struct {
	from       io.ReadCloser
	connection net.Conn
	once       sync.Once
	done       func()
}

func ( file *outgoing ) Read( into []byte ) ( count int , err error ) {
	count , err = file.from.Read( into )
	if file.connection != nil { file.connection.SetWriteDeadline( time.Now().Add( piecePatience ) ) }
	return
}

func ( file *outgoing ) Close() ( err error ) {
	file.once.Do( func() {
		err = file.from.Close()
		if file.done != nil { file.done() }
	})
	return
}

// sendOpaque streams a file of this size as the answer, and closes it. done,
// when there is one, is called once it is sent or given up.
func sendOpaque( c fiber.Ctx , from io.ReadCloser , size uint64 , done func() ) {
	c.Set( fiber.HeaderContentType , fiber.MIMEOctetStream )
	c.Set( fiber.HeaderCacheControl , "private, no-store" )
	c.Set( wire.SizeHeader , strconv.FormatUint( size , 10 ) )
	c.Response().SetBodyStream( &outgoing{ from: from , connection: c.RequestCtx().Conn() , done: done } , int( size ) )
}

// incoming is a body on its way in: each read moves the connection's read
// deadline along.
type incoming struct {
	from       io.Reader
	connection net.Conn
}

func ( body *incoming ) Read( into []byte ) ( count int , err error ) {
	if body.connection != nil { body.connection.SetReadDeadline( time.Now().Add( piecePatience ) ) }
	count , err = body.from.Read( into )
	return
}

// receive gives the body of a request to add.
func receive( c fiber.Ctx , add func( body io.Reader ) error ) ( err error ) {
	var from io.Reader = c.Request().BodyStream()
	if c.Request().IsBodyStream() == false { from = bytes.NewReader( c.Body() ) }
	body := &incoming{ from: from , connection: c.RequestCtx().Conn() }
	err = add( body )
	// Read to its end, or the sender never hears why.
	if err != nil { _ , _ = io.Copy( io.Discard , io.LimitReader( body , int64( repostore.MostBytes ) ) ) }
	return
}

// answerFileList is the names and sizes of the files of one kind.
func answerFileList( c fiber.Ctx , files *repo.Files , of string ) ( err error ) {
	kind , ok := repostore.ParseKind( of )
	if ok == false { return refusals.NotFound( "a repo has no such files" ) }
	found , err := files.List( kind )
	if err != nil { return }
	all := make( []wire.RepoFile , 0 , len( found ) )
	for _ , one := range found { all = append( all , wire.RepoFile{ Name: one.Name , Size: one.Size } ) }
	err = linkedAnswer( c , all )
	return
}

// answerRepoFile is a file of a repo, or a part of one. kept says that done
// will be called once it is sent.
func answerRepoFile( c fiber.Ctx , files *repo.Files , name repostore.Name , offset uint64 , length *uint64 , done func() ) ( kept bool , err error ) {
	if c.Method() == fiber.MethodHead {
		size , size_err := files.Size( name )
		if size_err != nil { return false , size_err }
		c.Set( wire.SizeHeader , strconv.FormatUint( size , 10 ) )
		return
	}
	part , err := files.Read( name , offset , length )
	if err != nil { return }
	sendOpaque( c , part , part.Size , done )
	kept = true
	return
}

func ( handlers *Handlers ) reposChanged() { handlers.Changes.TellEveryone( background.ReposTopic ) }

func ( handlers *Handlers ) clientsChanged() { handlers.Changes.TellEveryone( background.ClientsTopic ) }

func ( handlers *Handlers ) serversChanged() { handlers.Changes.TellEveryone( background.ServersTopic ) }

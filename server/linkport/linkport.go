// Package linkport is the link port: TLS, and nothing but what linked servers
// call. The web app and its logins are not there.
package linkport

import (
	tls "crypto/tls"
	json "encoding/json"
	fmt "fmt"
	log "log"
	net "net"
	strconv "strconv"
	strings "strings"
	sync "sync"
	time "time"

	fiber "github.com/gofiber/fiber/v3"
	fasthttp "github.com/valyala/fasthttp"

	config "resticbrowser/server/config"
	apidoc "resticbrowser/server/apidoc"
	db "resticbrowser/server/db"
	linkmsg "resticbrowser/server/linkmsg"
	models "resticbrowser/server/models"
	refusal "resticbrowser/server/refusal"
	remotes "resticbrowser/server/remotes"
)

const (
	// mostConnections is how many connections there can be, and mostFromOne how
	// many of them from one address.
	mostConnections = 256
	mostFromOne     = 32
	// requestPatience is for the greeting of TLS, and for the head of a request.
	// A file that is sent moves its own deadline along.
	requestPatience = 30 * time.Second
	// idlePatience is when a connection on which nothing moves is closed.
	idlePatience = 15 * time.Minute
	// mostOfAJoin is for what a server sends to link itself, as nobody knows it
	// yet.
	mostOfAJoin = 16 << 10
)

// Port is an open link port.
type Port struct {
	Address  string
	server   *fasthttp.Server
	settings *config.Holder
	links    *remotes.Links
	store    *db.Store
	app      fasthttp.RequestHandler
	hellos   hellos
}

// Open opens the link port, if it is on: otherwise port is nil. handler is the
// app's, which answers what is let through.
func Open( settings *config.Holder , links *remotes.Links , store *db.Store , handler fasthttp.RequestHandler ) ( port *Port , err error ) {
	cfg := settings.Boot()
	if cfg.Docker.LinkAddress == "" { return }
	host := cfg.Docker.LinkAddress
	if config.InContainer() { host = "0.0.0.0" }
	own , err := links.Own()
	if err != nil { return }
	secure , err := remotes.ServerTLS( own )
	if err != nil { return }
	address := net.JoinHostPort( host , strconv.Itoa( cfg.Docker.LinkPort ) )
	listener , err := net.Listen( "tcp" , address )
	if err != nil {
		err = fmt.Errorf( "listening on %s: %w" , address , err )
		return
	}
	made := &Port{ Address: listener.Addr().String() , settings: settings , links: links , store: store , app: handler }
	made.server = &fasthttp.Server{
		Handler:               made.answer,
		NoDefaultServerHeader: true,
		ReadTimeout:           requestPatience,
		WriteTimeout:          idlePatience,
		IdleTimeout:           idlePatience,
		MaxRequestBodySize:    cfg.BodyLimit,
		StreamRequestBody:     true,
		CloseOnShutdown:       true,
		// What strangers send is not worth a line each.
		Logger: quiet{},
	}
	go func() {
		if serve_err := made.server.Serve( tls.NewListener( &gate{ Listener: listener , open: map[ string ]int{} } , secure ) ); serve_err != nil { log.Printf( "[links] the link port closed: %v" , serve_err ) }
	}()
	port = made
	return
}

// Close stops listening, and waits a moment for what is being answered.
func ( port *Port ) Close() {
	if port == nil { return }
	done := make( chan struct{} )
	go func() {
		defer close( done )
		_ = port.server.Shutdown()
	}()
	select {
	case <-done:
	case <-time.After( time.Second ):
	}
}

type quiet struct{}

func ( quiet ) Printf( string , ...any ) {}

// normalised is a path the way the router matches it.
func normalised( path string ) ( plain string ) {
	plain = strings.ToLower( path )
	if len( plain ) > 1 { plain = strings.TrimRight( plain , "/" ) }
	return
}

func ( port *Port ) answer( c *fasthttp.RequestCtx ) {
	path := normalised( string( c.URI().PathOriginal() ) )
	if path == linkmsg.HelloPath {
		port.hello( c )
		return
	}
	if strings.HasPrefix( path , "/api/peer/" ) == false {
		c.SetStatusCode( fiber.StatusNotFound )
		c.SetConnectionClose()
		return
	}
	// No proxy is in front of this port, and nobody is signed in on it.
	header := &c.Request.Header
	for _ , name := range []string{ port.settings.Get().ProxyHeader , "Cf-Connecting-Ip" , "X-Forwarded-For" , "X-Real-Ip" , "X-Forwarded-Proto" , "X-Forwarded-Host" , fiber.HeaderAuthorization } {
		if name != "" { header.Del( name ) }
	}
	header.DelAllCookies()
	header.Del( fiber.HeaderCookie )
	// What a stranger sends is not read, but for the little it takes to link.
	if path == linkmsg.LinkPath {
		length := header.ContentLength()
		if length < 0 || length > mostOfAJoin {
			refuse( c , refusal.With( fiber.StatusRequestEntityTooLarge , "request body too large" ) )
			return
		}
	} else if err := port.checkLinked( string( header.Peek( linkmsg.PeerHeader ) ) ); err != nil {
		refuse( c , err )
		return
	}
	port.app( c )
}

// refuse answers without reading the body, which ends the connection.
func refuse( c *fasthttp.RequestCtx , why error ) {
	status , body , ok := apidoc.RefusedBy( why )
	if ok == false {
		status , body = fiber.StatusServiceUnavailable , apidoc.ErrorBody( fiber.StatusServiceUnavailable , "this server cannot answer now" , "" )
	}
	raw , _ := json.Marshal( body )
	c.SetStatusCode( status )
	c.SetContentType( fiber.MIMEApplicationJSON )
	c.SetBody( raw )
	c.SetConnectionClose()
}

func ( port *Port ) checkLinked( token string ) ( err error ) {
	err = port.store.Read( func( tx *db.Tx ) ( err error ) {
		_ , err = models.AuthenticateLink( tx , token )
		return
	})
	return
}

// hello says who this server is, which anyone on the network gets to know.
func ( port *Port ) hello( c *fasthttp.RequestCtx ) {
	if cfg := port.settings.Get(); port.hellos.take( c.RemoteIP().String() , cfg.RateLimitMax , cfg.RateLimitWindow ) == false {
		c.SetStatusCode( fiber.StatusTooManyRequests )
		return
	}
	reach , err := port.links.Reach()
	if err != nil {
		c.SetStatusCode( fiber.StatusServiceUnavailable )
		return
	}
	raw , _ := json.Marshal( &linkmsg.Hello{ App: linkmsg.App , ID: reach.ID , Name: reach.Name } )
	c.SetContentType( fiber.MIMEApplicationJSON )
	c.SetBody( raw )
}

// hellos counts who asks who this server is, by address.
type hellos struct {
	mutex sync.Mutex
	since time.Time
	count map[ string ]int
}

func ( hellos *hellos ) take( from string , most int , window time.Duration ) ( ok bool ) {
	hellos.mutex.Lock()
	defer hellos.mutex.Unlock()
	if hellos.count == nil || time.Since( hellos.since ) > window { hellos.since , hellos.count = time.Now() , map[ string ]int{} }
	hellos.count[ from ]++
	ok = hellos.count[ from ] <= most
	return
}

// gate closes a connection that is one too many before anything is said on it.
// The server's own limits would answer first, and wait there for a caller that
// never begins with TLS, while nobody else gets in.
type gate struct {
	net.Listener
	mutex sync.Mutex
	all   int
	open  map[ string ]int
}

func ( gate *gate ) Accept() ( connection net.Conn , err error ) {
	for {
		connection , err = gate.Listener.Accept()
		if err != nil { return }
		from , _ , _ := net.SplitHostPort( connection.RemoteAddr().String() )
		if gate.enter( from ) {
			connection = &counted{ Conn: connection , leave: func() { gate.leave( from ) } }
			return
		}
		_ = connection.Close()
	}
}

func ( gate *gate ) enter( from string ) ( ok bool ) {
	gate.mutex.Lock()
	defer gate.mutex.Unlock()
	ok = gate.all < mostConnections && gate.open[ from ] < mostFromOne
	if ok {
		gate.all++
		gate.open[ from ]++
	}
	return
}

func ( gate *gate ) leave( from string ) {
	gate.mutex.Lock()
	defer gate.mutex.Unlock()
	gate.all--
	if gate.open[ from ]--; gate.open[ from ] == 0 { delete( gate.open , from ) }
}

// counted is a connection that gives its place back when it is closed.
type counted struct {
	net.Conn
	once  sync.Once
	leave func()
}

func ( counted *counted ) Close() ( err error ) {
	err = counted.Conn.Close()
	counted.once.Do( counted.leave )
	return
}

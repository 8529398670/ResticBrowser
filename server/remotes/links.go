package remotes

import (
	tls "crypto/tls"
	errors "errors"
	fmt "fmt"
	net "net"
	netip "net/netip"
	http "net/http"
	sort "sort"
	strings "strings"
	sync "sync"
	time "time"

	config "resticbrowser/server/config"
	db "resticbrowser/server/db"
	encryption "resticbrowser/server/encryption"
	linkmsg "resticbrowser/server/linkmsg"
	models "resticbrowser/server/models"
	refusal "resticbrowser/server/refusal"
	remote "resticbrowser/server/remote"
)

// Links with other servers of this app: who this one is to them, how each of
// them is reached now, and the calls to them. What they may do here is in
// routes. A server is reached at its link port, on the LAN or through
// Tailscale, where only the certificate it was linked with is accepted, or else
// at its public HTTPS address.

const (
	// Topic is told to pages when a linked server changed.
	Topic = "servers"
	// hostFileName is where docker/run.sh writes what the container cannot see of the host.
	hostFileName   = "host-addresses"
	connectPatience = 3 * time.Second
	// greetPatience is for an answer that has nothing to look up.
	greetPatience = 15 * time.Second
	// greetEvery is how often the way to a server is looked for anew, and it is told ours.
	greetEvery = 5 * time.Minute
	// waits is how often a call waits when the other server says it had too many.
	waits      = 10
	mostAnswer = 64 << 20
	// mostTurns is how many requests of one linked server are answered at once.
	// Each can hold a thread for as long as the other side likes.
	mostTurns = 16
)

// Through is how a server is reached now.
type Through string

const (
	Lan       Through = "lan"
	Tailscale Through = "tailscale"
	Public    Through = "public"
)

// Name is the word for it.
func ( through Through ) Name() ( name string ) {
	name = string( through )
	return
}

// way is how a server is reached now.
type way struct {
	client *http.Client
	// base is like https://192.168.1.5:32653
	base    string
	through Through
	token   string
}

// known is what is known of a linked server since this one started.
type known struct {
	way        *way
	looked     time.Time
	has_looked bool
	problem    string
	shared     []linkmsg.Shared
	// looking is held while the way to it is looked for.
	looking *sync.Mutex
}

// Status is the same, for the owner.
type Status struct {
	// Through is empty when there is no way now.
	Through Through
	Address string
	Problem string
	Shared  []linkmsg.Shared
}

// Turns are the requests of linked servers that are being answered, by link.
type Turns struct {
	lock  sync.Mutex
	taken map[ string ]int
}

// Turn is one of them, until it is released.
type Turn struct {
	turns *Turns
	id    string
	once  sync.Once
}

// Take is a turn of a linked server's, or nil when it has as many as it may.
func ( turns *Turns ) Take( id string ) ( turn *Turn ) {
	turns.lock.Lock()
	defer turns.lock.Unlock()
	if turns.taken[ id ] >= mostTurns { return }
	turns.taken[ id ]++
	turn = &Turn{ turns: turns , id: id }
	return
}

// Release gives the turn back. Doing it twice does no harm.
func ( turn *Turn ) Release() {
	turn.once.Do( func() {
		turn.turns.lock.Lock()
		defer turn.turns.lock.Unlock()
		if own , has := turn.turns.taken[ turn.id ] ; has {
			own--
			if own == 0 { delete( turn.turns.taken , turn.id ) } else { turn.turns.taken[ turn.id ] = own }
		}
	})
}

// timings are how long the calls wait. Tests shorten them.
type timings struct {
	connect time.Duration
	greet   time.Duration
	answer  time.Duration
	send    time.Duration
	read    time.Duration
}

// Links is this server's links with the others.
type Links struct {
	store *db.Store
	// address is `docker.link_address`. Empty when the link port is off.
	address   string
	port      uint16
	host_file string
	// url is the public address, if it is HTTPS.
	url_lock sync.Mutex
	url      string
	lock     sync.Mutex
	known    map[ string ]*known
	proxy_lock sync.Mutex
	proxy    *proxy
	// touched are the repos that other servers added snapshots to since they were last read.
	touched_lock sync.Mutex
	touched      map[ string ]bool
	// Turns are the requests of linked servers that are being answered.
	Turns   *Turns
	timings timings
	sleep   func( time.Duration )
}

// NewLinks is the links of a server. app_dir is where docker/run.sh writes the
// addresses of the host.
func NewLinks( cfg *config.Config , app_dir string , store *db.Store ) ( links *Links ) {
	port := uint16( 0 )
	if cfg.Docker.LinkPort >= 0 && cfg.Docker.LinkPort <= 65535 { port = uint16( cfg.Docker.LinkPort ) }
	links = &Links{
		store: store,
		address: cfg.Docker.LinkAddress,
		port: port,
		host_file: app_dir + "/" + hostFileName,
		known: map[ string ]*known{},
		touched: map[ string ]bool{},
		Turns: &Turns{ taken: map[ string ]int{} },
		timings: timings{ connect: connectPatience , greet: greetPatience , answer: AnswerPatience , send: SendPatience , read: ReadPatience },
		sleep: time.Sleep,
	}
	if cfg.URLSource == "server.public_url" { links.SetURL( cfg.URL ) }
	return
}

// SetURL is the public address, which counts when it is HTTPS.
func ( links *Links ) SetURL( url string ) {
	url = strings.TrimRight( url , "/" )
	links.url_lock.Lock()
	defer links.url_lock.Unlock()
	if strings.HasPrefix( url , "https://" ) { links.url = url } else { links.url = "" }
}

// Close ends what runs for the calls: the server restic reads through.
func ( links *Links ) Close() {
	links.proxy_lock.Lock()
	defer links.proxy_lock.Unlock()
	if links.proxy != nil {
		links.proxy.close()
		links.proxy = nil
	}
}

// entry is what is known of a server, made if there is nothing yet. The lock is held.
func ( links *Links ) entry( id string ) ( one *known ) {
	one = links.known[ id ]
	if one == nil {
		one = &known{ looking: &sync.Mutex{} }
		links.known[ id ] = one
	}
	return
}

// ---------------------------------------------------------------------------
// This server

// Own is who this server is. It is made up the first time.
func ( links *Links ) Own() ( own *models.LinkOwn , err error ) {
	err = links.store.Read( func( tx *db.Tx ) ( err error ) {
		own , err = models.GetLinkOwn( tx )
		return
	})
	if err != nil || own != nil { return }
	certificate , key , err := makeCertificate()
	if err != nil { return }
	made := &models.LinkOwn{ ID: encryption.GenerateURLToken( 9 ) , Certificate: certificate , Key: key }
	err = links.store.Write( func( tx *db.Tx ) ( err error ) {
		own , err = models.BecomeLinkOwn( tx , made )
		return
	})
	return
}

// IsListening says the link port is on.
func ( links *Links ) IsListening() ( listening bool ) {
	listening = links.address != ""
	return
}

// ListenAddress is `docker.link_address`.
func ( links *Links ) ListenAddress() ( address string ) {
	address = links.address
	return
}

// ListenPort is the link port.
func ( links *Links ) ListenPort() ( port uint16 ) {
	port = links.port
	return
}

func ( links *Links ) host() ( host HostInfo ) {
	if config.InContainer() { host = readHost( links.host_file ) } else { host = lookHost() }
	return
}

func ( links *Links ) addresses( host HostInfo ) ( all []string ) {
	all = []string{}
	if links.IsListening() == false { return }
	own , err := netip.ParseAddr( links.address )
	if err == nil && own.IsUnspecified() {
		for _ , one := range host.Networks { all = append( all , one.Address.String() ) }
	} else {
		all = append( all , links.address )
	}
	is_tailscale := func( address string ) bool {
		parsed , err := netip.ParseAddr( address )
		return err == nil && isTailscale( parsed )
	}
	sort.SliceStable( all , func( a int , b int ) bool { return is_tailscale( all[ a ] ) == false && is_tailscale( all[ b ] ) } )
	for at , address := range all { all[ at ] = withPort( address , links.port ) }
	return
}

// Reach is who this server is and how it is reached, for another one.
func ( links *Links ) Reach() ( reach linkmsg.Reach , err error ) {
	own , err := links.Own()
	if err != nil { return }
	host := links.host()
	certificate := ""
	if links.IsListening() {
		if certificate , err = Fingerprint( own ) ; err != nil { return }
	}
	name := own.Name
	if name == "" { name = host.Name }
	if name == "" { name = "Restic Browser" }
	links.url_lock.Lock()
	url := links.url
	links.url_lock.Unlock()
	reach = linkmsg.Reach{ ID: own.ID , Name: name , Addresses: links.addresses( host ) , URL: url , Certificate: certificate }
	return
}

// ---------------------------------------------------------------------------
// Linking

// MakeCode is a code another server is linked with, once and soon.
func ( links *Links ) MakeCode() ( code string , expires_at time.Time , err error ) {
	reach , err := links.Reach()
	if err != nil { return }
	if len( reach.Addresses ) == 0 && reach.URL == "" {
		err = refusal.Conflict( "no other server could reach this one: set docker.link_address, or server.public_url to an https address" )
		return
	}
	var token string
	err = links.store.Write( func( tx *db.Tx ) ( err error ) {
		token , expires_at , err = models.MakeLinkCode( tx )
		return
	})
	if err != nil { return }
	join := linkmsg.Join{ Reach: reach , Token: token }
	code = join.Code()
	return
}

// Accept is what another server gets that sent the token of a code. The link is
// there when this answers.
func ( links *Links ) Accept( token string , sent *linkmsg.Join ) ( link *models.Link , answer *linkmsg.Join , err error ) {
	other , err := models.CheckReach( sent.Reach )
	if err != nil { return }
	own , err := links.Reach()
	if err != nil { return }
	if other.ID == own.ID {
		err = refusal.Conflict( "that is this server itself" )
		return
	}
	theirs , hash := models.MakeLinkToken( other.ID )
	err = links.store.Write( func( tx *db.Tx ) ( err error ) {
		if err = models.UseLinkCode( tx , token ) ; err != nil { return }
		link , err = models.AddLink( tx , other , sent.Token , hash )
		return
	})
	if err != nil { link = nil ; return }
	answer = &linkmsg.Join{ Reach: own , Token: theirs }
	return
}

// notOne is what is said of a code that is no code of another server.
func notOne() ( err error ) {
	err = refusal.InvalidField( "code" , "that is no code of another server: copy all of it" )
	return
}

// Join links this server with the one that made a code. `address` is tried first.
func ( links *Links ) Join( code string , address string ) ( link *models.Link , err error ) {
	invitation , ok := linkmsg.FromCode( code )
	if ok == false {
		err = notOne()
		return
	}
	other , checked_err := models.CheckReach( invitation.Reach )
	if checked_err != nil {
		err = notOne()
		return
	}
	own , err := links.Reach()
	if err != nil { return }
	if other.ID == own.ID {
		err = refusal.InvalidField( "code" , "that is a code of this server: use it on the other one" )
		return
	}
	err = links.store.Read( func( tx *db.Tx ) error { return models.CheckNewLink( tx , other.ID ) } )
	if err != nil { return }
	typed , err := addressOf( address , links.port )
	if err != nil { return }
	if typed != "" { other.Addresses = putFirst( other.Addresses , typed ) }
	token , hash := models.MakeLinkToken( other.ID )
	sent := linkmsg.Join{ Reach: own , Token: token }
	problem := "it has no address this server can use"
	for _ , one := range ways( other ) {
		client , client_err := links.newClient( one.through , other.Certificate )
		if client_err != nil { err = client_err ; return }
		status , text , ask_err := links.answered( client , http.MethodPost , one.base + linkmsg.LinkPath , invitation.Token , sent )
		switch {
		case ask_err == nil && status >= 200 && status <= 299:
			answer := linkmsg.Join{}
			if json_err := decodeJSON( text , &answer ) ; json_err != nil {
				err = notTheApp()
				return
			}
			heard , heard_err := models.CheckReach( answer.Reach )
			if heard_err != nil { err = heard_err ; return }
			if heard.ID != other.ID {
				err = notTheApp()
				return
			}
			// What the code says of the certificate was handed over by a person.
			kept := heard
			if other.Certificate != "" { kept.Certificate = other.Certificate }
			err = links.store.Write( func( tx *db.Tx ) ( err error ) {
				link , err = models.AddLink( tx , kept , answer.Token , hash )
				return
			})
			if err != nil { link = nil ; return }
			if typed != "" && one.base == "https://" + typed {
				err = links.store.Write( func( tx *db.Tx ) error { return models.SetLinkTyped( tx , link.ID , typed ) } )
				if err != nil { return }
			}
			links.Connect( link.ID , nil )
			return
		// It is the right server, and it says no.
		case ask_err == nil && ( one.through != Public || said( text ) != "" ):
			message := said( text )
			if message == "" { message = "the other server answered " + statusText( status ) }
			err = withField( refusal.Conflict( "%s" , message ) , "code" )
			return
		case ask_err == nil:
			problem = one.base + " answered " + statusText( status )
		default:
			problem = one.base + ": " + ask_err.Error()
		}
	}
	err = refusal.Unavailable( "the other server does not answer: %s" , problem )
	return
}

// Unlink ends a link, and tells the other server if that answers.
func ( links *Links ) Unlink( id string ) ( link *models.Link , err error ) {
	err = links.store.Read( func( tx *db.Tx ) ( err error ) {
		_ , err = models.GetLink( tx , id )
		return
	})
	if err != nil { return }
	links.lock.Lock()
	var known_way *way
	if one := links.known[ id ] ; one != nil { known_way = one.way }
	links.lock.Unlock()
	if known_way != nil {
		links.answered( known_way.client , http.MethodPost , known_way.base + "/api/peer/leave" , known_way.token , map[ string ]any{} )
	}
	link , err = links.Forget( id )
	return
}

// Forget ends a link here only.
func ( links *Links ) Forget( id string ) ( link *models.Link , err error ) {
	err = links.store.Write( func( tx *db.Tx ) ( err error ) {
		link , err = models.RemoveLink( tx , id )
		return
	})
	if err != nil { link = nil ; return }
	links.lock.Lock()
	delete( links.known , id )
	links.lock.Unlock()
	return
}

// ---------------------------------------------------------------------------
// Reaching them

// Status is how a linked server is reached, and what it says it shares.
func ( links *Links ) Status( id string ) ( status Status ) {
	links.lock.Lock()
	defer links.lock.Unlock()
	one := links.known[ id ]
	if one == nil { return }
	if one.way != nil {
		status.Through = one.way.through
		status.Address = strings.TrimPrefix( one.way.base , "https://" )
	}
	status.Problem = one.problem
	status.Shared = append( []linkmsg.Shared{} , one.shared... )
	return
}

// Shared is what a repo of a linked server is here, as that server said last.
// Nil when it said nothing, or the place is not of a linked server.
func ( links *Links ) Shared( place string , repo string ) ( shared *linkmsg.Shared ) {
	id , ok := strings.CutPrefix( place , linkmsg.Prefix )
	if ok == false { return }
	links.lock.Lock()
	defer links.lock.Unlock()
	one := links.known[ id ]
	if one == nil { return }
	for _ , each := range one.shared {
		if each.Repo == repo {
			copied := each
			shared = &copied
			return
		}
	}
	return
}

// NameOf is the name of the linked server a place is on, and whether it is on one.
func ( links *Links ) NameOf( place string ) ( name string , is_linked bool ) {
	id , ok := strings.CutPrefix( place , linkmsg.Prefix )
	if ok == false { return }
	is_linked = true
	name = "an unlinked server"
	links.store.Read( func( tx *db.Tx ) ( err error ) {
		link , err := models.GetLink( tx , id )
		if err == nil { name = link.Name }
		return nil
	})
	return
}

// Connect looks for the best way to a server, and tells it how this one is reached.
func ( links *Links ) Connect( id string , shared *[]linkmsg.Shared ) ( err error ) {
	links.lock.Lock()
	looking := links.entry( id ).looking
	links.lock.Unlock()
	looking.Lock()
	defer looking.Unlock()
	_ , err = links.connectInTurn( id , shared )
	return
}

// Hears says what a linked server shares with this one now, as it said by itself.
func ( links *Links ) Hears( id string , shared []linkmsg.Shared ) {
	links.lock.Lock()
	defer links.lock.Unlock()
	links.entry( id ).shared = shared
}

func ( links *Links ) connectInTurn( id string , shared *[]linkmsg.Shared ) ( found *way , err error ) {
	var link *models.Link
	read_err := links.store.Read( func( tx *db.Tx ) ( err error ) {
		link , err = models.OpenedLink( tx , id )
		return
	})
	if read_err != nil {
		err = refusal.Conflict( "this server is not linked any more" )
		return
	}
	reach , err := links.Reach()
	if err != nil { return }
	greeting := linkmsg.Greeting{ Reach: reach , Shared: shared }
	found , answer , look_err := links.lookFor( link , &greeting )
	// Unlinked, and maybe linked anew, in the meantime: this is of no use then.
	var now *models.Link
	links.store.Read( func( tx *db.Tx ) ( err error ) {
		now , _ = models.GetLink( tx , id )
		return nil
	})
	if now == nil || sameTime( now.CreatedAt , link.CreatedAt ) == false {
		found = nil
		err = refusal.Conflict( "this server is not linked any more" )
		return
	}
	links.lock.Lock()
	one := links.entry( id )
	one.looked , one.has_looked = time.Now() , true
	if look_err != nil {
		one.way = nil
		one.problem = look_err.Error()
		links.lock.Unlock()
		found , err = nil , look_err
		return
	}
	one.way = found
	one.problem = ""
	one.shared = []linkmsg.Shared{}
	if answer.Shared != nil { one.shared = *answer.Shared }
	links.lock.Unlock()
	err = links.store.Write( func( tx *db.Tx ) error { return models.LinkHeard( tx , id , answer.Reach ) } )
	if err != nil { found = nil }
	return
}

// sameTime says two optional times are the same.
func sameTime( one *time.Time , other *time.Time ) ( same bool ) {
	if one == nil || other == nil { return one == other }
	same = one.Equal( *other )
	return
}

func ( links *Links ) lookFor( link *models.Link , greeting *linkmsg.Greeting ) ( found *way , answer *linkmsg.Greeting , err error ) {
	addresses := append( []string{} , link.Addresses... )
	if link.Typed != "" { addresses = putFirst( addresses , link.Typed ) }
	reach := linkmsg.Reach{ Addresses: addresses , URL: link.URL , Certificate: link.Certificate }
	problem := "it has no address this server can use"
	for _ , one := range ways( reach ) {
		client , client_err := links.newClient( one.through , link.Certificate )
		if client_err != nil { err = client_err ; return }
		status , text , ask_err := links.answered( client , http.MethodPost , one.base + "/api/peer/greet" , link.Token , greeting )
		switch {
		case ask_err == nil && status >= 200 && status <= 299:
			heard := linkmsg.Greeting{}
			if json_err := decodeJSON( text , &heard ) ; json_err == nil {
				checked , check_err := models.CheckReach( heard.Reach )
				if check_err == nil && checked.ID == link.ID {
					heard.Reach = checked
					found , answer = &way{ client: client , base: one.base , through: one.through , token: link.Token } , &heard
					return
				}
			}
			problem = one.base + " is another server"
		case ask_err == nil && status == http.StatusUnauthorized && said( text ) != "":
			err = refusal.Conflict( "the other server ended this link: unlink it here too, then link them again" )
			return
		case ask_err == nil:
			problem = one.base + " answered " + statusText( status )
		default:
			problem = ask_err.Error()
		}
	}
	err = &remote.Failed{ Message: link.Name + " does not answer: " + problem }
	return
}

// way is how a server is reached now. It looks for one if there is none.
func ( links *Links ) way( id string ) ( found *way , err error ) {
	links.lock.Lock()
	one := links.entry( id )
	if one.way != nil {
		found = one.way
		links.lock.Unlock()
		return
	}
	looking := one.looking
	links.lock.Unlock()
	// Many threads can want it at once. One looks.
	looking.Lock()
	defer looking.Unlock()
	links.lock.Lock()
	if one := links.known[ id ] ; one != nil && one.way != nil {
		found = one.way
		links.lock.Unlock()
		return
	}
	links.lock.Unlock()
	found , err = links.connectInTurn( id , nil )
	return
}

// lose says it stopped answering there. The next call looks for another way.
func ( links *Links ) lose( id string , lost *way ) {
	links.lock.Lock()
	defer links.lock.Unlock()
	if one := links.known[ id ] ; one != nil && one.way != nil && one.way.base == lost.base { one.way = nil }
}

// GreetAll greets every linked server that is due. It answers whether something changed.
func ( links *Links ) GreetAll() ( is_new bool , err error ) {
	var all []*models.Link
	err = links.store.Read( func( tx *db.Tx ) ( err error ) {
		all , err = models.ListLinks( tx )
		return
	})
	if err != nil { return }
	for _ , link := range all {
		before := links.Status( link.ID )
		links.lock.Lock()
		one := links.known[ link.ID ]
		is_due := one == nil || one.way == nil || one.has_looked == false || time.Since( one.looked ) >= greetEvery
		links.lock.Unlock()
		if is_due { links.Connect( link.ID , nil ) }
		now := links.Status( link.ID )
		if before.Through != now.Through || before.Problem != now.Problem || sameShared( before.Shared , now.Shared ) == false { is_new = true }
	}
	return
}

func sameShared( one []linkmsg.Shared , other []linkmsg.Shared ) ( same bool ) {
	if len( one ) != len( other ) { return }
	for at := range one {
		if one[ at ].Repo != other[ at ].Repo || one[ at ].CanAdd != other[ at ].CanAdd || one[ at ].IsThere != other[ at ].IsThere { return }
		if samePointer( one[ at ].TotalBytes , other[ at ].TotalBytes ) == false || samePointer( one[ at ].FreeBytes , other[ at ].FreeBytes ) == false { return }
	}
	same = true
	return
}

func samePointer( one *uint64 , other *uint64 ) ( same bool ) {
	if one == nil || other == nil { return one == other }
	same = *one == *other
	return
}

// GreetAgain says this server has another name now: the others are to hear of
// it soon.
func ( links *Links ) GreetAgain() {
	links.lock.Lock()
	defer links.lock.Unlock()
	for _ , one := range links.known { one.has_looked = false }
}

// ---------------------------------------------------------------------------
// What they did here

// Touch says another server added a snapshot to this repo.
func ( links *Links ) Touch( repo string ) {
	links.touched_lock.Lock()
	defer links.touched_lock.Unlock()
	links.touched[ repo ] = true
}

// TakeTouched is the repos that were touched since, which are not any more.
func ( links *Links ) TakeTouched() ( repos []string ) {
	links.touched_lock.Lock()
	defer links.touched_lock.Unlock()
	repos = make( []string , 0 , len( links.touched ) )
	for repo := range links.touched { repos = append( repos , repo ) }
	sort.Strings( repos )
	links.touched = map[ string ]bool{}
	return
}

// ---------------------------------------------------------------------------
// Addresses

func notTheApp() ( err error ) {
	err = refusal.Conflict( "what answered there is not the server that made the code" )
	return
}

// addressOf is an address someone typed, with a port. Empty for an empty one.
func addressOf( text string , port uint16 ) ( address string , err error ) {
	text = strings.TrimSpace( text )
	for strings.HasPrefix( text , "https://" ) { text = strings.TrimPrefix( text , "https://" ) }
	text = strings.TrimRight( text , "/" )
	if text == "" { return }
	if whole , parse_err := netip.ParseAddrPort( text ) ; parse_err == nil {
		address = whole.String()
		return
	}
	parsed , parse_err := netip.ParseAddr( text )
	if parse_err != nil {
		err = refusal.InvalidField( "address" , "address is an IP address, such as 192.168.1.5 or 192.168.1.5:32653" )
		return
	}
	address = withPort( parsed.String() , port )
	return
}

// route is a way to try, with what it goes through.
type route struct {
	base    string
	through Through
}

// ways are the ways to try, the best first.
func ways( reach linkmsg.Reach ) ( all []route ) {
	all = []route{}
	// Without its certificate, nobody could tell that it is the one.
	if reach.Certificate != "" {
		for _ , address := range reach.Addresses {
			through := Lan
			if parsed , err := netip.ParseAddrPort( address ) ; err == nil && isTailscale( parsed.Addr() ) { through = Tailscale }
			all = append( all , route{ "https://" + address , through } )
		}
	}
	sort.SliceStable( all , func( a int , b int ) bool { return all[ a ].through != Tailscale && all[ b ].through == Tailscale } )
	if reach.URL != "" { all = append( all , route{ reach.URL , Public } ) }
	return
}

func putFirst( addresses []string , address string ) ( put []string ) {
	put = []string{ address }
	for _ , one := range addresses {
		if one != address { put = append( put , one ) }
	}
	return
}

// statusText is a status as it is worded: `404 Not Found`.
func statusText( status int ) ( text string ) {
	name := http.StatusText( status )
	if name == "" { name = "<unknown status code>" }
	text = fmt.Sprintf( "%d %s" , status , name )
	return
}

// newClient is HTTP/1.1 to a server, which follows no redirect and takes no
// proxy. Through the LAN or Tailscale only the certificate it was linked with is
// believed; its public address has to be an HTTPS one with a certificate of the
// usual kind.
func ( links *Links ) newClient( through Through , certificate string ) ( client *http.Client , err error ) {
	transport := &http.Transport{
		DialContext: ( &net.Dialer{ Timeout: links.timings.connect , KeepAlive: 30 * time.Second } ).DialContext,
		// A map with nothing in it keeps it to HTTP/1.1.
		TLSNextProto:       map[ string ]func( string , *tls.Conn ) http.RoundTripper{},
		DisableCompression: true,
		MaxIdleConns:       8,
		IdleConnTimeout:    30 * time.Second,
	}
	if through != Public {
		if transport.TLSClientConfig , err = pinned( certificate ) ; err != nil { return }
	}
	var round http.RoundTripper = transport
	if through == Public { round = httpsOnly{ transport } }
	client = &http.Client{ Transport: round , CheckRedirect: func( *http.Request , []*http.Request ) error { return http.ErrUseLastResponse } }
	return
}

// httpsOnly refuses a request that is not an HTTPS one.
type httpsOnly struct {
	next http.RoundTripper
}

func ( only httpsOnly ) RoundTrip( request *http.Request ) ( response *http.Response , err error ) {
	if request.URL.Scheme != "https" {
		if request.Body != nil { request.Body.Close() }
		err = errors.New( "URL scheme is not allowed" )
		return
	}
	response , err = only.next.RoundTrip( request )
	return
}

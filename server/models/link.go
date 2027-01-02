package models

import (
	json "encoding/json"
	netip "net/netip"
	url "net/url"
	strings "strings"
	time "time"
	unicode "unicode"

	db "resticbrowser/server/db"
	linkmsg "resticbrowser/server/linkmsg"
	refusal "resticbrowser/server/refusal"
)

// Linked servers: who this server is to them, the codes they are linked with,
// and which repos each of them may use. All of it is in control.db.

const (
	// linkPurpose is the subkey that seals a link's token and this server's key.
	linkPurpose      = "links"
	linkCodeMinutes  = 15
	mostLinkAddresses = 20
	linkOwnKey       = "own"
	// MostLinks is how many servers can be linked.
	MostLinks = 50
)

// LinkOwn is who this server is to the others.
type LinkOwn struct {
	ID string `json:"id"`
	// Name is what the others see. Empty is the name of the computer.
	Name string `json:"name"`
	// Certificate is the one of the link port, in base64.
	Certificate string `json:"certificate"`
	// Key is its key. Sealed.
	Key string `json:"key"`
}

// linkCode lets one server link itself, once and soon.
type linkCode struct {
	ID         string     `json:"id"`
	SecretHash string     `json:"secret_hash"`
	ExpiresAt  *time.Time `json:"expires_at"`
}

// Share is a repo of this server that another may use.
type Share struct {
	Repo string `json:"repo"`
	// Fingerprint says which repo it is: another can get the same name.
	Fingerprint string `json:"fingerprint"`
	CanAdd      bool   `json:"can_add"`
}

// Link is a linked server.
type Link struct {
	// ID is the other server's own.
	ID   string
	Name string
	// secretHash is of what it calls this server with.
	secretHash string
	// Token is what this server calls it with. Sealed.
	Token     string
	Addresses []string
	// Typed is one the owner typed that worked. The other server does not know of it.
	Typed       string
	URL         string
	Certificate string
	CreatedAt   *time.Time
	// LastSeen is when either of the two last heard from the other.
	LastSeen *time.Time
	Shares   []Share
}

// linkJSON is how a Link is stored, secret_hash included.
type linkJSON struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	SecretHash  string     `json:"secret_hash"`
	Token       string     `json:"token"`
	Addresses   []string   `json:"addresses"`
	Typed       string     `json:"typed"`
	URL         string     `json:"url"`
	Certificate string     `json:"certificate"`
	CreatedAt   *time.Time `json:"created_at"`
	LastSeen    *time.Time `json:"last_seen"`
	Shares      []Share    `json:"shares"`
}

func ( link Link ) MarshalJSON() ( raw []byte , err error ) {
	raw , err = json.Marshal( linkJSON{
		ID: link.ID , Name: link.Name , SecretHash: link.secretHash , Token: link.Token ,
		Addresses: nonNil( link.Addresses ) , Typed: link.Typed , URL: link.URL , Certificate: link.Certificate ,
		CreatedAt: link.CreatedAt , LastSeen: link.LastSeen , Shares: nonNil( link.Shares ),
	})
	return
}

func ( link *Link ) UnmarshalJSON( raw []byte ) ( err error ) {
	var read linkJSON
	if err = json.Unmarshal( raw , &read ); err != nil { return }
	*link = Link{
		ID: read.ID , Name: read.Name , secretHash: read.SecretHash , Token: read.Token ,
		Addresses: read.Addresses , Typed: read.Typed , URL: read.URL , Certificate: read.Certificate ,
		CreatedAt: read.CreatedAt , LastSeen: read.LastSeen , Shares: read.Shares,
	}
	return
}

func noLink() ( err error ) {
	err = notAuthenticated( "this server is not linked" )
	return
}

// cleanLinkText drops control characters, cuts to most characters and trims.
func cleanLinkText( text string , most int ) ( cleaned string ) {
	kept := make( []rune , 0 , len( text ) )
	for _ , char := range text {
		if unicode.IsControl( char ) { continue }
		if len( kept ) == most { break }
		kept = append( kept , char )
	}
	cleaned = strings.TrimSpace( string( kept ) )
	return
}

// isSocketAddress says text is an address and a port, as Rust's SocketAddr reads it.
func isSocketAddress( text string ) ( ok bool ) {
	parsed , err := netip.ParseAddrPort( text )
	if err != nil { return }
	zone := parsed.Addr().Zone()
	for _ , char := range zone {
		if char < '0' || char > '9' { return }
	}
	ok = true
	return
}

// isHTTPSAddress says text is the address of a site over HTTPS, without a user name.
func isHTTPSAddress( text string ) ( ok bool ) {
	text = strings.TrimFunc( text , func( char rune ) bool { return char <= ' ' } )
	text = strings.NewReplacer( "\t" , "" , "\n" , "" , "\r" , "" ).Replace( text )
	parsed , err := url.Parse( text )
	if err != nil { return }
	ok = parsed.Scheme == "https" && parsed.Host != "" && parsed.Hostname() != "" && ( parsed.User == nil || parsed.User.Username() == "" )
	return
}

// CheckReach is what another server says of itself, cut to what it can be.
func CheckReach( reach linkmsg.Reach ) ( checked linkmsg.Reach , err error ) {
	is_id := len( reach.ID ) >= 8 && len( reach.ID ) <= 40
	for at := 0; at < len( reach.ID ); at++ {
		char := reach.ID[ at ]
		if ( char >= 'a' && char <= 'z' ) == false && ( char >= 'A' && char <= 'Z' ) == false && ( char >= '0' && char <= '9' ) == false && char != '-' && char != '_' { is_id = false }
	}
	is_certificate := reach.Certificate == ""
	if len( reach.Certificate ) == 64 {
		is_certificate = true
		for at := 0; at < 64; at++ {
			char := reach.Certificate[ at ]
			if ( char >= 'a' && char <= 'f' ) == false && ( char >= 'A' && char <= 'F' ) == false && ( char >= '0' && char <= '9' ) == false { is_certificate = false }
		}
	}
	if is_id == false || is_certificate == false {
		err = refusal.Invalid( "that is not a server of this app" )
		return
	}
	checked.ID = reach.ID
	checked.Name = cleanLinkText( reach.Name , 60 )
	if checked.Name == "" { checked.Name = "Server" }
	checked.Addresses = []string{}
	for _ , address := range reach.Addresses {
		if len( checked.Addresses ) == mostLinkAddresses { break }
		if isSocketAddress( address ) { checked.Addresses = append( checked.Addresses , address ) }
	}
	if isHTTPSAddress( reach.URL ) && len( reach.URL ) <= 300 { checked.URL = strings.TrimRight( reach.URL , "/" ) }
	checked.Certificate = strings.ToLower( reach.Certificate )
	return
}

// ---------------------------------------------------------------------------
// This server

// GetLinkOwn is who this server is, with its key opened, once it was made. Nil before.
func GetLinkOwn( tx *db.Tx ) ( own *LinkOwn , err error ) {
	found , err := getRecord[ LinkOwn ]( tx , db.BucketLinkSelf , []byte( linkOwnKey ) )
	if err != nil || found == nil { return }
	key , err := openField( tx , linkPurpose , found.Key )
	if err != nil { return }
	opened := *found
	opened.Key = key
	own = &opened
	return
}

// BecomeLinkOwn keeps what was made for this server. What is there already wins.
func BecomeLinkOwn( tx *db.Tx , made *LinkOwn ) ( own *LinkOwn , err error ) {
	have , err := GetLinkOwn( tx )
	if err != nil { return }
	if have != nil {
		own = have
		return
	}
	sealed , err := sealField( tx , linkPurpose , made.Key )
	if err != nil { return }
	stored := *made
	stored.Key = sealed
	if err = tx.Put( db.BucketLinkSelf , []byte( linkOwnKey ) , &stored ); err != nil { return }
	own = made
	return
}

func RenameLinkOwn( tx *db.Tx , name string ) ( err error ) {
	_ , err = updateRecord[ LinkOwn ]( tx , db.BucketLinkSelf , []byte( linkOwnKey ) , func( own *LinkOwn ) error {
		own.Name = cleanLinkText( name , 60 )
		return nil
	})
	return
}

// ---------------------------------------------------------------------------
// Linking

func checkLinkRoom( tx *db.Tx ) ( err error ) {
	all , err := listRecords[ Link ]( tx , db.BucketLinks )
	if err == nil && len( all ) >= MostLinks { err = refusal.Conflict( "at most %d servers can be linked" , MostLinks ) }
	return
}

// MakeLinkCode is the token of a new code, and when it ends.
func MakeLinkCode( tx *db.Tx ) ( token string , expires_at time.Time , err error ) {
	if err = deleteRecordsWhere( tx , db.BucketLinkCodes , func( code *linkCode ) bool { return isPastOrNone( code.ExpiresAt ) } ); err != nil { return }
	if err = checkLinkRoom( tx ); err != nil { return }
	id , secret := randomToken( 9 ) , randomToken( 32 )
	expires_at = nowUTC().Add( linkCodeMinutes * time.Minute )
	code := &linkCode{ ID: id , SecretHash: hashToken( secret ) , ExpiresAt: &expires_at }
	if err = tx.Put( db.BucketLinkCodes , []byte( id ) , code ); err != nil { return }
	token = joinToken( id , secret )
	return
}

// UseLinkCode uses the token of a code up.
func UseLinkCode( tx *db.Tx , token string ) ( err error ) {
	refused := func() error { return notAuthenticated( "this code was used already or is too old: make a new one" ) }
	id , secret , ok := parseToken( token )
	if ok == false {
		err = refused()
		return
	}
	code , err := getRecord[ linkCode ]( tx , db.BucketLinkCodes , []byte( id ) )
	if err != nil { return }
	if code == nil || tokenMatches( secret , code.SecretHash ) == false || isPastOrNone( code.ExpiresAt ) {
		err = refused()
		return
	}
	err = tx.Delete( db.BucketLinkCodes , []byte( id ) )
	return
}

// CheckNewLink refuses a server that is linked. It cannot take the place of
// its own link: anyone with a code could say to be it, and get what is
// shared with it.
func CheckNewLink( tx *db.Tx , id string ) ( err error ) {
	link , err := getRecord[ Link ]( tx , db.BucketLinks , []byte( id ) )
	if err != nil { return }
	if link != nil {
		err = refusal.Conflict( "%s is linked already: unlink it here first" , link.Name )
		return
	}
	err = checkLinkRoom( tx )
	return
}

// MakeLinkToken is what another server is to call this one with, and the hash to keep of it.
func MakeLinkToken( id string ) ( token string , hash string ) {
	secret := randomToken( 32 )
	token , hash = joinToken( id , secret ) , hashToken( secret )
	return
}

// AddLink keeps a link. token is what the other one is called with.
func AddLink( tx *db.Tx , reach linkmsg.Reach , token string , secret_hash string ) ( link *Link , err error ) {
	if err = CheckNewLink( tx , reach.ID ); err != nil { return }
	if _ , _ , ok := parseToken( token ); ok == false {
		err = refusal.Invalid( "that is not a server of this app" )
		return
	}
	now := nowUTC()
	sealed , err := sealField( tx , linkPurpose , token )
	if err != nil { return }
	made := &Link{
		ID: reach.ID,
		Name: reach.Name,
		secretHash: secret_hash,
		Token: sealed,
		Addresses: append( []string{} , reach.Addresses... ),
		URL: reach.URL,
		Certificate: reach.Certificate,
		CreatedAt: &now,
		LastSeen: timePointer( now ),
		Shares: []Share{},
	}
	if err = tx.Put( db.BucketLinks , []byte( made.ID ) , made ); err != nil { return }
	link = made
	return
}

// AuthenticateLink is the link a token belongs to.
func AuthenticateLink( tx *db.Tx , token string ) ( link *Link , err error ) {
	id , secret , ok := parseToken( token )
	if ok == false {
		err = noLink()
		return
	}
	found , err := getRecord[ Link ]( tx , db.BucketLinks , []byte( id ) )
	if err != nil { return }
	if found == nil || tokenMatches( secret , found.secretHash ) == false {
		err = noLink()
		return
	}
	link = found
	return
}

// ListLinks is every link, in the order they were made.
func ListLinks( tx *db.Tx ) ( all []*Link , err error ) {
	all , err = listRecords[ Link ]( tx , db.BucketLinks )
	if err != nil { return }
	sortOldestFirst( all , func( link *Link ) ( *time.Time , string ) { return link.CreatedAt , link.ID } )
	return
}

func GetLink( tx *db.Tx , id string ) ( link *Link , err error ) {
	link , err = getRecord[ Link ]( tx , db.BucketLinks , []byte( id ) )
	if err == nil && link == nil { err = refusal.NotFound( "no such server" ) }
	return
}

// OpenedLink is a link with what the other server is called with, opened.
func OpenedLink( tx *db.Tx , id string ) ( link *Link , err error ) {
	found , err := GetLink( tx , id )
	if err != nil { return }
	token , err := openField( tx , linkPurpose , found.Token )
	if err != nil { return }
	found.Token = token
	link = found
	return
}

func RemoveLink( tx *db.Tx , id string ) ( link *Link , err error ) {
	found , err := GetLink( tx , id )
	if err != nil { return }
	if err = tx.Delete( db.BucketLinks , []byte( id ) ); err != nil { return }
	link = found
	return
}

// SetLinkTyped writes down the address the owner typed that worked.
func SetLinkTyped( tx *db.Tx , id string , address string ) ( err error ) {
	_ , err = updateRecord[ Link ]( tx , db.BucketLinks , []byte( id ) , func( link *Link ) error {
		link.Typed = address
		return nil
	})
	return
}

// LinkHeard writes down what the other server said of itself. Its certificate
// stays the one it was linked with, unless it had none then.
func LinkHeard( tx *db.Tx , id string , reach linkmsg.Reach ) ( err error ) {
	_ , err = updateRecord[ Link ]( tx , db.BucketLinks , []byte( id ) , func( link *Link ) error {
		link.LastSeen = timePointer( nowUTC() )
		link.Name = reach.Name
		link.Addresses = append( []string{} , reach.Addresses... )
		link.URL = reach.URL
		if link.Certificate == "" { link.Certificate = reach.Certificate }
		return nil
	})
	return
}

// ---------------------------------------------------------------------------
// Shares

func SetLinkShares( tx *db.Tx , id string , shares []Share ) ( err error ) {
	changed , err := updateRecord[ Link ]( tx , db.BucketLinks , []byte( id ) , func( link *Link ) error {
		link.Shares = append( []Share{} , shares... )
		return nil
	})
	if err == nil && changed == nil { err = refusal.NotFound( "no such server" ) }
	return
}

// ForgetLinkRepo ends every share of a repo, as it is removed.
func ForgetLinkRepo( tx *db.Tx , repo string ) ( err error ) {
	all , err := listRecords[ Link ]( tx , db.BucketLinks )
	if err != nil { return }
	for _ , link := range all {
		shared := false
		rest := []Share{}
		for _ , share := range link.Shares {
			if share.Repo == repo { shared = true } else { rest = append( rest , share ) }
		}
		if shared == false { continue }
		if err = SetLinkShares( tx , link.ID , rest ); err != nil { return }
	}
	return
}

package remotes

import (
	context "context"
	tls "crypto/tls"
	json "encoding/json"
	net "net"
	netip "net/netip"
	http "net/http"
	sort "sort"
	sync "sync"
	time "time"

	linkmsg "resticbrowser/server/linkmsg"
)

// Looks for other servers on the LAN, when the owner asks for it: every address
// is asked at the link port whether this app is there. What answers can say what
// it wants, so nothing is taken from it but its name: linking needs the code of
// the real one.

const (
	// mostAddresses are the hosts of a /22, which is as large as a LAN at home gets.
	mostAddresses = 1024
	widest        = 22
	atOnce        = 256
	askAtOnce     = 16
	openWait      = 400 * time.Millisecond
	helloWait     = 3 * time.Second
)

// usualPorts are the usual one, and those of a second and a third server on one computer.
var usualPorts = []uint16{ 32653 , 32654 , 32655 }

// Found is a server on the LAN.
type Found struct {
	Address string
	ID      string
	Name    string
}

// lanAddresses are the addresses to ask: all of the LANs this computer is on.
func lanAddresses( networks []Network ) ( all []netip.Addr ) {
	taken := map[ uint32 ]bool{}
	for _ , one := range networks {
		if one.Address.IsPrivate() == false || isTailscale( one.Address ) { continue }
		bits := min( max( one.Bits , widest ) , 32 )
		size := uint32( 1 ) << ( 32 - uint( bits ) )
		octets := one.Address.As4()
		value := uint32( octets[ 0 ] ) << 24 | uint32( octets[ 1 ] ) << 16 | uint32( octets[ 2 ] ) << 8 | uint32( octets[ 3 ] )
		first := value &^ ( size - 1 )
		for at := uint64( first ); at <= uint64( first ) + uint64( size - 1 ); at++ { taken[ uint32( at ) ] = true }
	}
	numbers := make( []uint32 , 0 , len( taken ) )
	for number := range taken { numbers = append( numbers , number ) }
	sort.Slice( numbers , func( a int , b int ) bool { return numbers[ a ] < numbers[ b ] } )
	if len( numbers ) > mostAddresses { numbers = numbers[ : mostAddresses ] }
	all = make( []netip.Addr , 0 , len( numbers ) )
	for _ , number := range numbers {
		all = append( all , netip.AddrFrom4( [4]byte{ byte( number >> 24 ) , byte( number >> 16 ) , byte( number >> 8 ) , byte( number ) } ) )
	}
	return
}

// portsOf are the ports to ask at each address. Who has another port may have it everywhere.
func portsOf( own uint16 ) ( all []uint16 ) {
	all = append( []uint16{} , usualPorts... )
	if own > 0 {
		for _ , one := range all {
			if one == own { return }
		}
		all = append( all , own )
	}
	return
}

func isOpen( address netip.AddrPort ) ( open bool ) {
	conn , err := net.DialTimeout( "tcp" , address.String() , openWait )
	if err != nil { return }
	conn.Close()
	open = true
	return
}

// askHello asks a server who it is. Nil when it is not one of this app.
func ( links *Links ) askHello( client *http.Client , address string ) ( found *Found ) {
	ctx , cancel := context.WithTimeout( context.Background() , helloWait )
	defer cancel()
	request , err := newRequest( ctx , http.MethodGet , "https://" + address + linkmsg.HelloPath , nil )
	if err != nil { return }
	response , err := client.Do( request )
	if err != nil { return }
	one := &reply{ status: response.StatusCode , header: response.Header , body: response.Body , cancel: cancel }
	defer one.close()
	text , err := links.whole( one , 4096 )
	if err != nil { return }
	hello := linkmsg.Hello{}
	if json.Unmarshal( text , &hello ) != nil || hello.App != linkmsg.App { return }
	found = &Found{ Address: address , ID: hello.ID , Name: firstChars( withoutControls( hello.Name ) , 60 ) }
	return
}

// Find is the servers on the LAN, without this one, each once.
func ( links *Links ) Find() ( all []Found , err error ) {
	own , err := links.Own()
	if err != nil { return }
	host := links.host()
	ports := portsOf( links.port )
	client := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: anyone(),
			DialContext: ( &net.Dialer{ Timeout: links.timings.connect } ).DialContext,
			// A map with nothing in it keeps it to HTTP/1.1.
			TLSNextProto: map[ string ]func( string , *tls.Conn ) http.RoundTripper{},
			DisableCompression: true,
			DisableKeepAlives: true,
		},
		CheckRedirect: func( *http.Request , []*http.Request ) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	candidates := []netip.AddrPort{}
	for _ , address := range lanAddresses( host.Networks ) {
		for _ , port := range ports { candidates = append( candidates , netip.AddrPortFrom( address , port ) ) }
	}
	// One after the other: a firewall that looks at every connection is slow to
	// answer while there are so many.
	open := spread( candidates , atOnce , func( address netip.AddrPort ) *netip.AddrPort {
		if isOpen( address ) { return &address }
		return nil
	})
	heard := spread( open , askAtOnce , func( address netip.AddrPort ) *Found {
		return links.askHello( client , address.String() )
	})
	all = []Found{}
	for _ , one := range heard {
		if one.ID != own.ID { all = append( all , one ) }
	}
	sort.SliceStable( all , func( a int , b int ) bool {
		if all[ a ].Name != all[ b ].Name { return all[ a ].Name < all[ b ].Name }
		if all[ a ].ID != all[ b ].ID { return all[ a ].ID < all[ b ].ID }
		return all[ a ].Address < all[ b ].Address
	})
	kept := all[ : 0 ]
	for _ , one := range all {
		if len( kept ) > 0 && kept[ len( kept ) - 1 ].ID == one.ID { continue }
		kept = append( kept , one )
	}
	all = kept
	return
}

// spread does a job for each item, so many at a time, and gives what came out.
func spread[ In any , Out any ]( items []In , at_once int , job func( In ) *Out ) ( out []Out ) {
	out = []Out{}
	var lock sync.Mutex
	var group sync.WaitGroup
	seats := make( chan struct{} , at_once )
	for _ , item := range items {
		seats <- struct{}{}
		group.Add( 1 )
		go func() {
			defer group.Done()
			defer func() { <-seats }()
			if made := job( item ) ; made != nil {
				lock.Lock()
				out = append( out , *made )
				lock.Unlock()
			}
		}()
	}
	group.Wait()
	return
}


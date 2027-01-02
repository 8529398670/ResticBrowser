package remotes

import (
	net "net"
	netip "net/netip"
	os "os"
	strconv "strconv"
	strings "strings"
)

// Which addresses this computer has. In a container docker/run.sh wrote them
// down, as none of the host's can be seen from there.

// Network is an address of this computer and how large its network is.
type Network struct {
	Address netip.Addr
	Bits    uint8
}

// HostInfo is what is known of the computer.
type HostInfo struct {
	Name     string
	Networks []Network
}

// isTailscale says Tailscale gives out the address: 100.64.0.0/10.
func isTailscale( address netip.Addr ) ( is bool ) {
	address = address.Unmap()
	if address.Is4() == false { return }
	octets := address.As4()
	is = octets[ 0 ] == 100 && octets[ 1 ] & 0xc0 == 64
	return
}

func withPort( address string , port uint16 ) ( joined string ) {
	if strings.Contains( address , ":" ) { joined = "[" + address + "]:" + strconv.Itoa( int( port ) ) } else { joined = address + ":" + strconv.Itoa( int( port ) ) }
	return
}

func isUseful( address netip.Addr ) ( useful bool ) {
	useful = address.IsLoopback() == false && address.IsLinkLocalUnicast() == false && address.IsUnspecified() == false
	return
}

// readHost reads lines such as `name box` and `address 192.168.1.5/24`.
func readHost( file string ) ( host HostInfo ) {
	text , _ := os.ReadFile( file )
	host = parseHost( string( text ) )
	return
}

func parseHost( text string ) ( host HostInfo ) {
	host.Networks = []Network{}
	for _ , line := range strings.Split( text , "\n" ) {
		key , rest , ok := strings.Cut( strings.TrimSpace( line ) , " " )
		if ok == false { continue }
		switch key {
		case "name":
			host.Name = strings.TrimSpace( rest )
		case "address":
			rest = strings.TrimSpace( rest )
			address_text , bits_text , has_bits := strings.Cut( rest , "/" )
			if has_bits == false { address_text , bits_text = rest , "32" }
			address , address_err := netip.ParseAddr( address_text )
			bits , bits_err := strconv.ParseUint( bits_text , 10 , 8 )
			if address_err == nil && address.Is4() && bits_err == nil && bits <= 32 && isUseful( address ) {
				host.Networks = append( host.Networks , Network{ address , uint8( bits ) } )
			}
		}
	}
	return
}

// isVirtual says it is not of the LAN: what Docker and virtual machines make
// for themselves.
func isVirtual( interface_ string ) ( virtual bool ) {
	for _ , start := range []string{ "lo" , "docker" , "br-" , "bridge" , "veth" , "virbr" , "vmnet" , "vmenet" , "cni" , "podman" } {
		if strings.HasPrefix( interface_ , start ) { return true }
	}
	return
}

// lookHost is this computer's name and addresses.
func lookHost() ( host HostInfo ) {
	host = HostInfo{ Name: hostName() , Networks: []Network{} }
	interfaces , err := net.Interfaces()
	if err != nil { return }
	for _ , one := range interfaces {
		if isVirtual( one.Name ) { continue }
		addresses , err := one.Addrs()
		if err != nil { continue }
		for _ , found := range addresses {
			prefix , ok := found.( *net.IPNet )
			if ok == false { continue }
			address , ok := netip.AddrFromSlice( prefix.IP )
			if ok == false || address.Unmap().Is4() == false { continue }
			ones , _ := prefix.Mask.Size()
			network := Network{ address.Unmap() , uint8( ones ) }
			if isUseful( network.Address ) == false { continue }
			has := false
			for _ , known := range host.Networks {
				if known == network { has = true }
			}
			if has == false { host.Networks = append( host.Networks , network ) }
		}
	}
	return
}

func hostName() ( name string ) {
	name , err := os.Hostname()
	if err != nil { name = "" ; return }
	for strings.HasSuffix( name , ".local" ) { name = strings.TrimSuffix( name , ".local" ) }
	return
}

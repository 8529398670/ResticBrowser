package remotes

import (
	netip "net/netip"
	reflect "reflect"
	testing "testing"
)

func TestWhatDockerRunWroteIsRead( t *testing.T ) {
	host := parseHost( "name box\naddress 192.168.4.22/22\naddress 100.117.81.50/32\naddress 127.0.0.1/8\naddress nonsense\n" )
	if host.Name != "box" { t.Errorf( "name is %q" , host.Name ) }
	want := []Network{
		{ netip.MustParseAddr( "192.168.4.22" ) , 22 },
		{ netip.MustParseAddr( "100.117.81.50" ) , 32 },
	}
	if reflect.DeepEqual( host.Networks , want ) == false { t.Errorf( "got %v" , host.Networks ) }
}

func TestTailscaleIsToldFromTheLan( t *testing.T ) {
	if isTailscale( netip.MustParseAddr( "100.117.81.50" ) ) == false { t.Error( "100.117.81.50 is Tailscale" ) }
	if isTailscale( netip.MustParseAddr( "100.1.1.1" ) ) { t.Error( "100.1.1.1 is not" ) }
	if isTailscale( netip.MustParseAddr( "192.168.4.22" ) ) { t.Error( "192.168.4.22 is not" ) }
}

func TestAnAddressGetsItsPort( t *testing.T ) {
	if got := withPort( "192.168.1.5" , 32653 ) ; got != "192.168.1.5:32653" { t.Errorf( "got %q" , got ) }
	if got := withPort( "fe80::1" , 32653 ) ; got != "[fe80::1]:32653" { t.Errorf( "got %q" , got ) }
}

func TestThisComputerLooksAtItsNetworks( t *testing.T ) {
	for _ , one := range lookHost().Networks {
		if one.Address.IsLoopback() || one.Bits > 32 { t.Errorf( "%v is no network to give out" , one ) }
	}
}

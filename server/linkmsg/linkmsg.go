// Package linkmsg is what two linked servers say to each other. Either can be
// the newer one, or still the Rust version: a new field needs a default, and
// the JSON names never change.
package linkmsg

import (
	base64 "encoding/base64"
	json "encoding/json"
	strings "strings"
	unicode "unicode"
)

// Prefix begins the name a linked server has as a remote: the prefix and its id.
const Prefix = "server:"

const (
	// PeerHeader carries the token one server got from the other, or the one of a code.
	PeerHeader = "x-restic-server"
	// HelloPath is where a server says who it is, on its link port only.
	HelloPath = "/api/peer/hello"
	// LinkPath is where a server links itself with the token of a code.
	LinkPath = "/api/peer/link"
	// App is what Hello.App says.
	App = "restic-browser"

	// What a code begins with.
	codeStart = "rbl1."
)

// Hello is what anyone on the network gets to know.
type Hello struct {
	App  string `json:"app"`
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Reach is who a server is, and how it is reached.
type Reach struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Addresses are like 192.168.1.5:32653, the link port, nearest first.
	Addresses []string `json:"addresses"`
	// URL is its public HTTPS address. Empty when it has none.
	URL string `json:"url"`
	// Certificate is the SHA-256 of the certificate on its link port. Empty when that is off.
	Certificate string `json:"certificate"`
}

// Join is who a server is and a token for it. It is what a code holds, what is
// sent with the token of that code, and the answer: each gives the other the
// token to call it with.
type Join struct {
	Reach Reach  `json:"reach"`
	Token string `json:"token"`
}

func ( join *Join ) Code() ( code string ) {
	sent := *join
	if sent.Reach.Addresses == nil { sent.Reach.Addresses = []string{} }
	raw , _ := json.Marshal( &sent )
	code = codeStart + base64.RawURLEncoding.EncodeToString( raw )
	return
}

func FromCode( code string ) ( join *Join , ok bool ) {
	text := strings.Map( func( char rune ) rune {
		if unicode.IsSpace( char ) { return -1 }
		return char
	} , code )
	text , starts := strings.CutPrefix( text , codeStart )
	if starts == false { return }
	raw , err := base64.RawURLEncoding.DecodeString( text )
	if err != nil { return }
	read := &Join{}
	if json.Unmarshal( raw , read ) != nil { return }
	join , ok = read , true
	return
}

// Shared is a repo the other server may use.
type Shared struct {
	Repo   string `json:"repo"`
	CanAdd bool   `json:"can_add"`
	// IsThere says its drive or remote is there now.
	IsThere    bool    `json:"is_there"`
	TotalBytes *uint64 `json:"total_bytes"`
	FreeBytes  *uint64 `json:"free_bytes"`
}

// Greeting goes both ways, every few minutes.
type Greeting struct {
	Reach Reach `json:"reach"`
	// Shared is what the other one may use here. Nil is not said, which the
	// one that calls may leave out; an empty list is nothing shared.
	Shared *[]Shared `json:"shared"`
}

type Opened struct {
	Password string `json:"password"`
}

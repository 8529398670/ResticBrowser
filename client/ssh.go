package main

import (
	fmt "fmt"
	io "io"
	net "net"
	http "net/http"
	os "os"
	exec "os/exec"
	filepath "path/filepath"
	sort "sort"
	strings "strings"
	sync "sync"
	time "time"
	unicode "unicode"
	utf8 "unicode/utf8"
)

const (
	// sshPatience is how long a tunnel gets to open.
	sshPatience = 25 * time.Second
	// includeDepth is how deep an Include may include others: as deep as ssh goes.
	includeDepth = 16
)

// Hosts are the ones `~/.ssh/config` names, without patterns, in its order.
func Hosts( home string ) ( found []string ) {
	found = []string{}
	readConfig( filepath.Join( home , ".ssh/config" ) , home , 0 , &found )
	return
}

func isBreakRune( c rune ) ( result bool ) {
	result = unicode.IsSpace( c ) || c == '='
	return
}

func isAsciiWord( text string , word string ) ( same bool ) {
	if len( text ) != len( word ) { return }
	for at := 0; at < len( text ); at++ {
		a , b := text[ at ] , word[ at ]
		if 'A' <= a && a <= 'Z' { a += 'a' - 'A' }
		if a != b { return }
	}
	same = true
	return
}

func readConfig( file string , home string , depth int , found *[]string ) {
	raw , err := os.ReadFile( file )
	if err != nil || utf8.Valid( raw ) == false { return }
	for _ , line := range strings.Split( string( raw ) , "\n" ) {
		line = strings.TrimSpace( strings.TrimSuffix( line , "\r" ) )
		// `Host a b`, `Host=a` and `Host = a` are all the same.
		at := strings.IndexFunc( line , isBreakRune )
		if at < 0 { continue }
		word , rest := line[ : at ] , strings.TrimLeftFunc( line[ at : ] , isBreakRune )
		switch {
		case isAsciiWord( word , "host" ):
			for _ , name := range words( rest ) {
				if IsHost( name ) && contains( *found , name ) == false { *found = append( *found , name ) }
			}
		case isAsciiWord( word , "include" ) && depth < includeDepth:
			for _ , pattern := range words( rest ) {
				var path string
				switch below , ok := strings.CutPrefix( pattern , "~/" ); {
				case ok:
					path = filepath.Join( home , below )
				case filepath.IsAbs( pattern ):
					path = pattern
				default:
					path = filepath.Join( home , ".ssh" , pattern )
				}
				for _ , one := range matching( path ) { readConfig( one , home , depth + 1 , found ) }
			}
		}
	}
}

func contains( list []string , name string ) ( found bool ) {
	for _ , each := range list {
		if each == name { return true }
	}
	return
}

// words are the words of a line, up to a comment. Quotes keep spaces in one.
func words( text string ) ( all []string ) {
	word , quoted := []rune{} , false
	for _ , c := range text {
		switch {
		case c == '"':
			quoted = quoted == false
		case c == '#' && quoted == false && len( word ) == 0:
			return
		case unicode.IsSpace( c ) && quoted == false:
			if len( word ) > 0 {
				all = append( all , string( word ) )
				word = word[ : 0 ]
			}
		default:
			word = append( word , c )
		}
	}
	if len( word ) > 0 { all = append( all , string( word ) ) }
	return
}

// IsHost says it is a name that can be given to ssh, and never be taken for an
// option.
func IsHost( name string ) ( ok bool ) {
	if name == "" || len( name ) > 255 || name[ 0 ] == '-' || name[ 0 ] == '!' { return }
	for _ , c := range name {
		if unicode.IsLetter( c ) || unicode.IsNumber( c ) || strings.ContainsRune( "._-@:%+" , c ) { continue }
		return
	}
	ok = true
	return
}

// matching are the files a pattern names, with `*` and `?` in its last part.
func matching( pattern string ) ( files []string ) {
	name := filepath.Base( pattern )
	if strings.ContainsAny( name , "*?" ) == false { return []string{ pattern } }
	entries , _ := os.ReadDir( filepath.Dir( pattern ) )
	for _ , entry := range entries {
		own := entry.Name()
		if strings.HasPrefix( own , "." ) == strings.HasPrefix( name , "." ) && fits( name , own ) {
			files = append( files , filepath.Join( filepath.Dir( pattern ) , own ) )
		}
	}
	sort.Strings( files )
	return
}

// fits says whether a name is what the pattern describes, as bytes.
func fits( pattern string , name string ) ( same bool ) {
	switch {
	case pattern == "" && name == "":
		same = true
	case pattern != "" && pattern[ 0 ] == '*':
		same = fits( pattern[ 1 : ] , name ) || ( name != "" && fits( pattern , name[ 1 : ] ) )
	case pattern != "" && name != "" && pattern[ 0 ] == '?':
		same = fits( pattern[ 1 : ] , name[ 1 : ] )
	case pattern != "" && name != "":
		same = pattern[ 0 ] == name[ 0 ] && fits( pattern[ 1 : ] , name[ 1 : ] )
	}
	return
}

// Quiet makes a command that opens no window of its own on Windows.
func Quiet( program string , arguments ...string ) ( command *exec.Cmd ) {
	command = exec.Command( program , arguments... )
	hideWindow( command )
	return
}

// head keeps the first bytes written to it, and takes the rest.
type head struct {
	lock sync.Mutex
	text []byte
}

const headBytes = 4096

func ( keep *head ) Write( raw []byte ) ( written int , err error ) {
	keep.lock.Lock()
	defer keep.lock.Unlock()
	if room := headBytes - len( keep.text ); room > 0 { keep.text = append( keep.text , raw[ : min( room , len( raw ) ) ]... ) }
	written = len( raw )
	return
}

// Tunnel is a running ssh that carries one port. Close ends it.
type Tunnel struct {
	Host string
	// Port is on this computer.
	Port uint16

	command *exec.Cmd
	said    *head
	// done is closed when ssh has ended.
	done chan struct{}
}

// OpenTunnel starts ssh to a host, and has it carry a port of the computer
// there to one here. It answers why it cannot.
func OpenTunnel( host string , port uint16 , place *Place ) ( tunnel *Tunnel , problem string ) {
	if IsHost( host ) == false {
		problem = host + " is not a host for ssh"
		return
	}
	listener , err := net.Listen( "tcp4" , "127.0.0.1:0" )
	if err != nil {
		problem = err.Error()
		return
	}
	local := uint16( listener.Addr().( *net.TCPAddr ).Port )
	listener.Close()
	arguments := []string{ "-N" , "-T" , "-a" , "-x" , "-L" , fmt.Sprintf( "127.0.0.1:%d:127.0.0.1:%d" , local , port ) }
	arguments = append( arguments , sshOptions( place )... )
	arguments = append( arguments , "--" , host )
	command := Quiet( "ssh" , arguments... )
	said := &head{}
	command.Stderr = said
	if err = command.Start(); err != nil {
		problem = "ssh did not start: " + err.Error()
		return
	}
	made := &Tunnel{ Host: host , Port: local , command: command , said: said , done: make( chan struct{} ) }
	go func() {
		command.Wait()
		close( made.done )
	}()
	started := time.Now()
	// ssh only opens the port once it is let in.
	for {
		if conn , err := net.Dial( "tcp4" , fmt.Sprintf( "127.0.0.1:%d" , local ) ); err == nil {
			conn.Close()
			break
		}
		if made.IsUp() == false {
			<-made.done
			problem = fmt.Sprintf( "ssh %s did not connect: %s" , host , lastLine( strings.TrimSpace( strings.ToValidUTF8( string( said.text ) , "\uFFFD" ) ) ) )
			return
		}
		if time.Since( started ) > sshPatience {
			made.Close()
			problem = fmt.Sprintf( "ssh %s took too long" , host )
			return
		}
		time.Sleep( 100 * time.Millisecond )
	}
	// Only a server like this has it. The token is not sent before that.
	if made.isOurs() == false {
		made.Close()
		problem = fmt.Sprintf( "ssh %s works, but this server does not run on it (port %d)" , host , port )
		return
	}
	tunnel = made
	return
}

// isOurs asks the far end for the install script, which only a server like
// this one has.
func ( tunnel *Tunnel ) isOurs() ( ours bool ) {
	client := &http.Client{ Timeout: sshPatience , Transport: &http.Transport{ DisableKeepAlives: true } }
	answer , err := client.Get( fmt.Sprintf( "http://127.0.0.1:%d/api/client/install.sh" , tunnel.Port ) )
	if err != nil { return }
	defer answer.Body.Close()
	if answer.StatusCode < 200 || answer.StatusCode >= 300 { return }
	text , err := io.ReadAll( io.LimitReader( answer.Body , 10 << 20 ) )
	ours = err == nil && strings.Contains( string( text ) , "restic-client" )
	return
}

// IsUp says ssh still runs.
func ( tunnel *Tunnel ) IsUp() ( up bool ) {
	select {
	case <-tunnel.done:
	default:
		up = true
	}
	return
}

// Close ends ssh, and waits for it.
func ( tunnel *Tunnel ) Close() {
	tunnel.command.Process.Kill()
	<-tunnel.done
}

func lastLine( text string ) ( line string ) {
	lines := strings.Split( text , "\n" )
	for at := len( lines ) - 1; at >= 0; at-- {
		if strings.TrimSpace( lines[ at ] ) != "" { return strings.TrimSuffix( lines[ at ] , "\r" ) }
	}
	line = "it said nothing"
	return
}

func sshOptions( place *Place ) ( options []string ) {
	// A file of its own: many configs turn the check of a host's key off. The
	// first key seen is kept, and another one later is refused.
	known := strings.ReplaceAll( place.KnownHosts() , "\\" , "/" )
	for _ , option := range []string{
		"BatchMode=yes" ,
		"ExitOnForwardFailure=yes" ,
		"ConnectTimeout=15" ,
		"ServerAliveInterval=15" ,
		"ServerAliveCountMax=3" ,
		"StrictHostKeyChecking=accept-new" ,
		"UserKnownHostsFile=\"" + known + "\"" ,
		"ControlMaster=no" ,
		"ControlPath=none" ,
		"PermitLocalCommand=no" ,
		"RemoteCommand=none" ,
		"RequestTTY=no" ,
	} {
		options = append( options , "-o" , option )
	}
	return
}

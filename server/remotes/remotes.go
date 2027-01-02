// Package remotes is folders that are not on this computer: Samba shares,
// Google Drive and all else rclone knows, and the repos of linked servers.
// One rclone runs while they are used, reached through a socket in a folder
// nobody else can open. Its config is written there anew (ReadConfig), from the
// server's own rclone config and the remotes added in the app. In the container
// that folder is in memory, so no secret of theirs gets to a disk in the clear.
package remotes

import (
	errors "errors"
	fmt "fmt"
	io "io"
	fs "io/fs"
	http "net/http"
	os "os"
	exec "os/exec"
	filepath "path/filepath"
	runtime "runtime"
	strings "strings"
	sync "sync"
	atomic "sync/atomic"
	time "time"

	config "resticbrowser/server/config"
	db "resticbrowser/server/db"
	encryption "resticbrowser/server/encryption"
	linkmsg "resticbrowser/server/linkmsg"
	models "resticbrowser/server/models"
	refusal "resticbrowser/server/refusal"
	remote "resticbrowser/server/remote"
)

const (
	// containerRclone is where docker/run.sh mounts the folder with the server's rclone config.
	containerRclone = "/run/rclone"
	startPatience   = 15 * time.Second
	// lookEvery is how often a new server config is looked for.
	lookEvery = 5 * time.Second
)

// Remote is a remote that can be used, or not.
type Remote struct {
	Name string
	// Kind is `Samba`, `Google Drive`.
	Kind    string
	Address string
	// Root is the folder on it that everything is below.
	Root string
	// IsAdded says it was added in the app, and is not from the server's rclone config.
	IsAdded bool
	// Problem is why it cannot be used.
	Problem string
}

// child is the rclone that was started.
type child struct {
	cmd  *exec.Cmd
	done chan struct{}
}

// isRunning says it has not ended.
func ( one *child ) isRunning() ( running bool ) {
	select {
	case <-one.done:
	default:
		running = true
	}
	return
}

// hostConfig is the server's own rclone config as it was read last.
type hostConfig struct {
	looked   time.Time
	has_look bool
	stamp    *fileStamp
	sections []Section
	problem  string
}

type fileStamp struct {
	modified time.Time
	size     int64
}

type state struct {
	child  *child
	client *http.Client
	host   hostConfig
	// made_of is what rclone's config was made of.
	made_of string
	// roots are names and the folders they begin at, for those that can be used.
	roots map[ string ]string
}

// Remotes are the folders on other computers.
type Remotes struct {
	binary string
	// host_file is the server's rclone config, if there can be one.
	host_file string
	// folder is where the socket and the config for rclone are.
	folder string
	store  *db.Store
	// Links are the linked servers. A repo of one is a place like any other
	// here, named by linkmsg.Prefix and the server's id.
	Links *Links
	lock  sync.Mutex
	state state
	// HidesSizes makes it a remote that does not know how large its files are.
	// Only tests set it.
	HidesSizes atomic.Bool
	// HasDoubles makes it a remote that can have two of one name: `a~1.txt` is
	// listed as `a.txt`. Only tests set it.
	HasDoubles atomic.Bool
}

// hostFile is `docker.rclone_dir` as this process sees it.
func hostFile( cfg *config.Config ) ( file string ) {
	named := cfg.Docker.RcloneDir
	if named == "" { return }
	var folder string
	rest , has_home := strings.CutPrefix( named , "~/" )
	switch {
	case config.InContainer():
		folder = containerRclone
	case has_home:
		home , err := os.UserHomeDir()
		if err != nil || home == "" { return }
		folder = filepath.Join( home , rest )
	default:
		folder = named
	}
	file = filepath.Join( folder , "rclone.conf" )
	return
}

// New is the remotes of a server.
func New( cfg *config.Config , store *db.Store , links *Links ) ( remotes *Remotes ) {
	binary := cfg.Restic.RcloneBinary
	if config.InContainer() { binary = "/usr/local/bin/rclone" }
	remotes = &Remotes{
		binary: binary,
		host_file: hostFile( cfg ),
		folder: filepath.Join( os.TempDir() , "rb-" + encryption.GenerateURLToken( 6 ) ),
		store: store,
		Links: links,
	}
	return
}

// All is every remote, the server's own first. The second is what is wrong with
// the server's config as a whole.
func ( remotes *Remotes ) All() ( all []Remote , problem string , err error ) {
	remotes.lock.Lock()
	defer remotes.lock.Unlock()
	remotes.look()
	sections , roots , err := remotes.sections()
	if err != nil { return }
	problems := Problems( sections )
	all = []Remote{}
	for _ , one := range sections {
		kind := one.Section.Kind()
		if kind == "" { kind = one.Section.Get( "type" ) }
		all = append( all , Remote{
			Name: one.Section.Name , Kind: kind , Address: one.Section.Address() , Root: roots[ one.Section.Name ],
			IsAdded: one.Flag == false , Problem: problems[ one.Section.Name ],
		})
	}
	problem = remotes.state.host.problem
	return
}

// Get is one remote.
func ( remotes *Remotes ) Get( name string ) ( found Remote , err error ) {
	all , _ , err := remotes.All()
	if err != nil { return }
	for _ , one := range all {
		if one.Name == name { found = one ; return }
	}
	err = refusal.NotFound( "there is no remote named %s" , name )
	return
}

// Save adds remotes, or changes ones that were added before.
func ( remotes *Remotes ) Save( sections []Section , root string , is_new bool ) ( err error ) {
	remotes.lock.Lock()
	defer remotes.lock.Unlock()
	remotes.look()
	if remotes.state.child != nil {
		if err = remotes.keep() ; err != nil { return }
	}
	is_named := func( name string ) bool {
		for _ , one := range sections {
			if strings.EqualFold( asciiLower( one.Name ) , asciiLower( name ) ) { return true }
		}
		return false
	}
	all , _ , err := remotes.sections()
	if err != nil { return }
	if is_new {
		for _ , one := range all {
			if is_named( one.Section.Name ) {
				err = withField( refusal.Conflict( "there is a remote named %s already" , one.Section.Name ) , "name" )
				return
			}
		}
	}
	kept := []Placed{}
	for _ , one := range all {
		if is_named( one.Section.Name ) == false { kept = append( kept , one ) }
	}
	for _ , one := range sections { kept = append( kept , Placed{ Section: one } ) }
	problems := Problems( kept )
	for _ , one := range sections {
		if problem , is_wrong := problems[ one.Name ] ; is_wrong {
			err = refusal.Conflict( "%s cannot be used: %s" , one.Name , problem )
			return
		}
	}
	err = remotes.store.Write( func( tx *db.Tx ) ( err error ) {
		for _ , one := range sections {
			if err = models.SaveRemote( tx , one.Name , one.Write() , root , is_new ) ; err != nil { return }
		}
		return
	})
	return
}

// asciiLower is the text with its ASCII capitals in lower case, as
// eq_ignore_ascii_case compares.
func asciiLower( text string ) ( lower string ) {
	lower = strings.Map( func( char rune ) rune {
		if char >= 'A' && char <= 'Z' { return char + 32 }
		return char
	} , text )
	return
}

// Added is the settings of one that was added here.
func ( remotes *Remotes ) Added( name string ) ( section Section , err error ) {
	var saved []*models.SavedRemote
	err = remotes.store.Read( func( tx *db.Tx ) ( err error ) {
		saved , err = models.ListRemotes( tx )
		return
	})
	if err != nil { return }
	var found *models.SavedRemote
	for _ , one := range saved {
		if one.Name == name { found = one ; break }
	}
	if found == nil {
		err = refusal.NotFound( "no remote named %s was added here" , name )
		return
	}
	read , _ := ReadConfig( found.Section )
	if len( read ) == 0 {
		err = errors.New( "the saved remote does not read" )
		return
	}
	section = read[ len( read ) - 1 ]
	return
}

// look reads the server's config again if it changed.
func ( remotes *Remotes ) look() {
	if remotes.host_file == "" { return }
	host := &remotes.state.host
	if host.has_look && time.Since( host.looked ) < lookEvery { return }
	var stamp *fileStamp
	if facts , err := os.Stat( remotes.host_file ) ; err == nil { stamp = &fileStamp{ facts.ModTime() , facts.Size() } }
	if sameStamp( stamp , host.stamp ) == false {
		text , err := os.ReadFile( remotes.host_file )
		switch {
		case err == nil:
			sections , problem := ReadConfig( string( text ) )
			host.sections , host.problem = sections , problem
		case errors.Is( err , fs.ErrNotExist ):
			host.sections , host.problem = nil , ""
		default:
			var inside *fs.PathError
			if errors.As( err , &inside ) { err = inside.Err }
			host.sections , host.problem = nil , "the server's rclone config does not read: " + err.Error()
		}
		host.stamp = stamp
	}
	host.looked , host.has_look = time.Now() , true
}

func sameStamp( one *fileStamp , other *fileStamp ) ( same bool ) {
	if one == nil || other == nil { return one == other }
	same = one.modified.Equal( other.modified ) && one.size == other.size
	return
}

// LookAgain lets the next call read the server's config again, without
// waiting. Tests do not wait for lookEvery.
func ( remotes *Remotes ) LookAgain() {
	remotes.lock.Lock()
	defer remotes.lock.Unlock()
	remotes.state.host.has_look = false
}

// sections are all sections, each with whether it is the server's, and where
// the added ones begin. An added one wins over the server's of the same name, as
// it was there first.
func ( remotes *Remotes ) sections() ( all []Placed , roots map[ string ]string , err error ) {
	var saved []*models.SavedRemote
	err = remotes.store.Read( func( tx *db.Tx ) ( err error ) {
		saved , err = models.ListRemotes( tx )
		return
	})
	if err != nil { return }
	is_added := func( name string ) bool {
		for _ , one := range saved {
			if asciiLower( one.Name ) == asciiLower( name ) { return true }
		}
		return false
	}
	all = []Placed{}
	for _ , one := range remotes.state.host.sections {
		if is_added( one.Name ) == false { all = append( all , Placed{ Section: one , Flag: true } ) }
	}
	roots = map[ string ]string{}
	for _ , one := range saved {
		roots[ one.Name ] = one.Root
		read , _ := ReadConfig( one.Section )
		for _ , section := range read { all = append( all , Placed{ Section: section } ) }
	}
	return
}

// ---------------------------------------------------------------------------
// The program

func ( remotes *Remotes ) configFile() ( file string ) {
	file = filepath.Join( remotes.folder , "rclone.conf" )
	return
}

func ( remotes *Remotes ) socket() ( file string ) {
	file = filepath.Join( remotes.folder , "s" )
	return
}

// renewed is what rclone wrote into its config: a sign-in it had to renew.
func ( remotes *Remotes ) renewed() ( renewed map[ string ]Section ) {
	text , _ := os.ReadFile( remotes.configFile() )
	read , _ := ReadConfig( string( text ) )
	renewed = map[ string ]Section{}
	for _ , one := range read { renewed[ one.Name ] = one }
	return
}

// KeepSignIns saves the renewed sign-ins of remotes added in the app.
func ( remotes *Remotes ) KeepSignIns() ( err error ) {
	remotes.lock.Lock()
	defer remotes.lock.Unlock()
	if remotes.state.child != nil { err = remotes.keep() }
	return
}

// renewedRemote is a saved remote whose sign-in rclone renewed, with the new one.
type renewedRemote struct {
	saved   *models.SavedRemote
	section Section
}

// keep saves the renewed sign-ins. The lock is held.
func ( remotes *Remotes ) keep() ( err error ) {
	renewed := remotes.renewed()
	// The saved remotes whose sign-in rclone renewed, with the new one.
	changed := func( tx *db.Tx ) ( found []renewedRemote , err error ) {
		saved , err := models.ListRemotes( tx )
		if err != nil { return }
		for _ , one := range saved {
			read , _ := ReadConfig( one.Section )
			if len( read ) == 0 { continue }
			section := read[ len( read ) - 1 ]
			// One that was changed since rclone got its config is not touched.
			if strings.Contains( remotes.state.made_of , section.Write() ) == false { continue }
			token := ""
			if new_one , ok := renewed[ one.Name ] ; ok { token = new_one.Get( "token" ) }
			if token != "" && token != section.Get( "token" ) {
				section.Settings[ "token" ] = token
				found = append( found , renewedRemote{ one , section } )
			}
		}
		return
	}
	// Mostly there is none, and this is called before every use of rclone.
	var any_changed bool
	err = remotes.store.Read( func( tx *db.Tx ) ( err error ) {
		found , err := changed( tx )
		any_changed = len( found ) > 0
		return
	})
	if err != nil || any_changed == false { return }
	err = remotes.store.Write( func( tx *db.Tx ) ( err error ) {
		found , err := changed( tx )
		if err != nil { return }
		for _ , one := range found {
			if err = models.SaveRemote( tx , one.saved.Name , one.section.Write() , one.saved.Root , false ) ; err != nil { return }
		}
		return
	})
	return
}

// client has rclone running with the config as it is now.
func ( remotes *Remotes ) client() ( client *http.Client , roots map[ string ]string , err error ) {
	remotes.lock.Lock()
	defer remotes.lock.Unlock()
	remotes.look()
	is_running := remotes.state.child != nil && remotes.state.child.isRunning()
	if is_running {
		if err = remotes.keep() ; err != nil { return }
	}
	sections , roots , err := remotes.sections()
	if err != nil { return }
	problems := Problems( sections )
	usable := []Placed{}
	made_of := ""
	for _ , one := range sections {
		if _ , is_wrong := problems[ one.Section.Name ] ; is_wrong { continue }
		usable = append( usable , one )
		made_of += one.Section.Write()
	}
	if is_running == false || made_of != remotes.state.made_of {
		renewed := remotes.renewed()
		before , _ := ReadConfig( remotes.state.made_of )
		text := ""
		for _ , placed := range usable {
			one := placed.Section
			one.Settings = copySettings( one.Settings )
			// The server's own file does not have what rclone renewed here.
			if placed.Flag && containsSection( before , &one ) {
				if new_one , ok := renewed[ one.Name ] ; ok && new_one.Get( "token" ) != "" {
					one.Settings[ "token" ] = new_one.Get( "token" )
				}
			}
			text += one.Write()
		}
		if err = remotes.writeConfig( text ) ; err != nil { return }
		remotes.state.made_of = made_of
		if is_running && remotes.state.client != nil {
			if _ , err = call( remotes.state.client , "fscache/clear" , map[ string ]any{} ) ; err != nil { return }
		}
	}
	if is_running == false {
		remotes.state.client = nil
		started , start_err := remotes.start()
		if start_err != nil { err = start_err ; return }
		remotes.state.child = started
		connected , connect_err := remotes.connect()
		if connect_err != nil { err = connect_err ; return }
		remotes.state.client = connected
	}
	for name := range roots {
		if _ , is_wrong := problems[ name ] ; is_wrong { delete( roots , name ) }
	}
	for _ , one := range usable {
		if _ , has := roots[ one.Section.Name ] ; has == false { roots[ one.Section.Name ] = "" }
	}
	remotes.state.roots = roots
	if remotes.state.client == nil {
		err = errors.New( "rclone does not run" )
		return
	}
	client = remotes.state.client
	roots = copySettings( remotes.state.roots )
	return
}

func copySettings( from map[ string ]string ) ( copied map[ string ]string ) {
	copied = make( map[ string ]string , len( from ) )
	for key , value := range from { copied[ key ] = value }
	return
}

func containsSection( all []Section , one *Section ) ( found bool ) {
	for index := range all {
		if all[ index ].Equal( one ) { return true }
	}
	return
}

// writeConfig writes rclone's config, in a folder only this user can open.
func ( remotes *Remotes ) writeConfig( text string ) ( err error ) {
	if facts , stat_err := os.Stat( remotes.folder ) ; stat_err != nil || facts.IsDir() == false {
		if err = os.Mkdir( remotes.folder , 0o700 ) ; err != nil {
			err = fmt.Errorf( "making %s: %w" , remotes.folder , err )
			return
		}
	}
	aside := filepath.Join( remotes.folder , "new.conf" )
	file , err := os.OpenFile( aside , os.O_WRONLY | os.O_CREATE | os.O_TRUNC , 0o600 )
	if err != nil { return }
	_ , err = file.WriteString( text )
	closed := file.Close()
	if err == nil { err = closed }
	if err != nil { return }
	err = os.Rename( aside , remotes.configFile() )
	return
}

// start starts rclone, with a socket for its remote control and nothing of this
// environment.
func ( remotes *Remotes ) start() ( started *child , err error ) {
	os.Remove( remotes.socket() )
	command := exec.Command( remotes.binary ,
		"rcd" , "--config" , remotes.configFile() , "--cache-dir" , filepath.Join( remotes.folder , "cache" ) ,
		"--rc-addr" , "unix://" + remotes.socket() ,
		"--rc-no-auth" , "--rc-serve" , "--log-level" , "ERROR" ,
		// A large file can take longer than the hour that is the default.
		"--rc-server-read-timeout" , "240h" , "--rc-server-write-timeout" , "240h" ,
		"--contimeout" , "15s" , "--timeout" , "2m" , "--low-level-retries" , "3" )
	// Nothing of the environment: rclone takes settings from there too.
	command.Env = []string{ "HOME=" + remotes.folder }
	if path , has := os.LookupEnv( "PATH" ) ; has { command.Env = append( command.Env , "PATH=" + path ) }
	// What it says can have an address with a password in it.
	command.Stdin , command.Stdout , command.Stderr = nil , nil , nil
	if err = command.Start() ; err != nil {
		err = fmt.Errorf( "starting %s: is rclone installed?: %w" , remotes.binary , err )
		return
	}
	started = &child{ cmd: command , done: make( chan struct{} ) }
	go func() {
		command.Wait()
		close( started.done )
	}()
	return
}

// connect waits for rclone to answer.
func ( remotes *Remotes ) connect() ( client *http.Client , err error ) {
	if runtime.GOOS == "windows" {
		err = refusal.Conflict( "remotes need Linux or macOS" )
		return
	}
	client = newRcloneClient( remotes.socket() )
	until := time.Now().Add( startPatience )
	for {
		if _ , err = call( client , "rc/noop" , map[ string ]any{} ) ; err == nil { return }
		select {
		case <-remotes.state.child.done:
			client , err = nil , fmt.Errorf( "rclone ended at once (%s)" , remotes.state.child.cmd.ProcessState.String() )
			return
		default:
		}
		if time.Now().After( until ) {
			client , err = nil , errors.New( "rclone does not answer" )
			return
		}
		time.Sleep( 30 * time.Millisecond )
	}
}

// Stop ends rclone. It starts again when a remote is used.
func ( remotes *Remotes ) Stop() {
	remotes.lock.Lock()
	defer remotes.lock.Unlock()
	if remotes.state.child != nil {
		if err := remotes.keep() ; err != nil {
			fmt.Fprintf( os.Stderr , "[remotes] a renewed sign-in was not saved: %s\n" , err.Error() )
		}
	}
	if one := remotes.state.child ; one != nil {
		remotes.state.child = nil
		one.cmd.Process.Kill()
		<-one.done
	}
	if remotes.state.client != nil {
		remotes.state.client.CloseIdleConnections()
	}
	remotes.state.client = nil
	remotes.state.made_of = ""
	// Made by this process, under a name nobody else has.
	os.RemoveAll( remotes.folder )
}

// ---------------------------------------------------------------------------
// What is on them

// ready is rclone, and the folder a remote begins at.
func ( remotes *Remotes ) ready( name string ) ( client *http.Client , root string , err error ) {
	client , roots , err := remotes.client()
	if err != nil { return }
	if found , ok := roots[ name ] ; ok {
		root = found
		return
	}
	got , err := remotes.Get( name )
	if err != nil { return }
	client , err = nil , refusal.Conflict( "%s cannot be used: %s" , name , got.Problem )
	return
}

// TellsApart says whether a folder of it can have two of one name, which are
// read by their ids: Google Drive.
func ( remotes *Remotes ) TellsApart( name string ) ( tells bool ) {
	if remotes.HasDoubles.Load() { return true }
	got , err := remotes.Get( name )
	tells = err == nil && got.Kind == Drive
	return
}

// place is how rclone is asked for a path: the remote, and the path on it. With
// the id of a folder, the path is one below that.
func ( remotes *Remotes ) place( name string , root string , above *string , path string ) ( place string , full string ) {
	switch {
	case above != nil && remotes.HasDoubles.Load():
		place , full = name + ":" , join( *above , path )
	case above != nil:
		place , full = name + ",root_folder_id=" + *above + ":" , path
	default:
		place , full = name + ":" , join( root , path )
	}
	return
}

// isLinked says a place is a repo of a linked server.
func isLinked( name string ) ( linked bool ) {
	linked = strings.HasPrefix( name , linkmsg.Prefix )
	return
}

// List is what is in a folder, in no order.
func ( remotes *Remotes ) List( name string , path string ) ( listed []remote.Entry , err error ) {
	listed , err = remotes.ListBelow( name , nil , path )
	return
}

// ListBelow is what is in a folder below the one with that id.
func ( remotes *Remotes ) ListBelow( name string , above *string , path string ) ( listed []remote.Entry , err error ) {
	if isLinked( name ) {
		listed , err = remotes.Links.List( name , path )
		return
	}
	client , root , err := remotes.ready( name )
	if err != nil { return }
	place , full := remotes.place( name , root , above , path )
	ask := map[ string ]any{ "fs": place , "remote": full , "opt": map[ string ]any{ "noMimeType": true } }
	answer , err := call( client , "operations/list" , ask )
	if err != nil { return }
	listed = []remote.Entry{}
	for _ , one := range asArray( member( answer , "list" ) ) {
		made := entry( one )
		switch {
		case remotes.HidesSizes.Load():
			made.Size = nil
		case remotes.HasDoubles.Load():
			path , _ := asString( member( one , "Path" ) )
			if at := strings.Index( made.Name , "~" ) ; at >= 0 {
				end := min( at + 2 , len( made.Name ) )
				made.Name = made.Name[ : at ] + made.Name[ end : ]
			}
			made.ID = nil
			if _ , has := asString( member( one , "Path" ) ) ; has { made.ID = &path }
		}
		listed = append( listed , made )
	}
	return
}

// Space is how much there is and how much is free, if the remote says. `path`
// is a folder on it: those of one linked server can be on several drives.
func ( remotes *Remotes ) Space( name string , path string ) ( total *uint64 , free *uint64 , err error ) {
	if isLinked( name ) {
		total , free , err = remotes.Links.Space( name , path )
		return
	}
	client , _ , err := remotes.ready( name )
	if err != nil { return }
	answer , err := call( client , "operations/about" , map[ string ]any{ "fs": name + ":" } )
	if err != nil { return }
	total , free = asUint64( member( answer , "total" ) ) , asUint64( member( answer , "free" ) )
	return
}

// Obscure is a password as rclone keeps one in its config.
func ( remotes *Remotes ) Obscure( password string ) ( obscured string , err error ) {
	client , _ , err := remotes.client()
	if err != nil { return }
	answer , err := call( client , "core/obscure" , map[ string ]any{ "clear": password } )
	if err != nil { return }
	obscured , ok := asString( member( answer , "obscured" ) )
	if ok == false { err = errors.New( "rclone gave no password back" ) }
	return
}

// Walk is every file below a folder with its size, by its path there.
func ( remotes *Remotes ) Walk( name string , path string ) ( files []remote.File , err error ) {
	if isLinked( name ) {
		files , err = remotes.Links.Walk( name , path )
		return
	}
	client , root , err := remotes.ready( name )
	if err != nil { return }
	top := join( root , path )
	options := map[ string ]any{ "recurse": true , "filesOnly": true , "noModTime": true , "noMimeType": true }
	answer , err := call( client , "operations/list" , map[ string ]any{ "fs": name + ":" , "remote": top , "opt": options } )
	if err != nil { return }
	files = []remote.File{}
	for _ , one := range asArray( member( answer , "list" ) ) {
		full , _ := asString( member( one , "Path" ) )
		below := strings.TrimLeft( strings.TrimPrefix( full , top ) , "/" )
		var size uint64
		if found := asUint64( member( one , "Size" ) ) ; found != nil { size = *found }
		files = append( files , remote.File{ Path: below , Size: size } )
	}
	return
}

// Stat is how large a file is, or nil when there is none.
func ( remotes *Remotes ) Stat( name string , path string ) ( size *uint64 , err error ) {
	if isLinked( name ) {
		size , err = remotes.Links.Stat( name , path )
		return
	}
	client , root , err := remotes.ready( name )
	if err != nil { return }
	answer , err := call( client , "operations/stat" , map[ string ]any{ "fs": name + ":" , "remote": join( root , path ) } )
	if err != nil { return }
	if found := asInt64( member( member( answer , "item" ) , "Size" ) ) ; found != nil {
		var whole uint64
		if *found > 0 { whole = uint64( *found ) }
		size = &whole
	}
	return
}

// Send puts a file of this computer on a remote, whole or not at all: rclone
// compares size and hash, where the remote has one. It replaces nothing.
func ( remotes *Remotes ) Send( file string , name string , path string ) ( err error ) {
	if isLinked( name ) {
		err = remotes.Links.Send( file , name , path )
		return
	}
	client , root , err := remotes.ready( name )
	if err != nil { return }
	own := filepath.Base( file )
	if file == "" || own == "." || own == ".." || own == string( filepath.Separator ) {
		err = errors.New( "that is no file to send" )
		return
	}
	ask := map[ string ]any{
		"srcFs": filepath.Dir( file ) , "srcRemote": own,
		"dstFs": name + ":" , "dstRemote": join( root , path ),
		"_config": map[ string ]any{ "IgnoreExisting": true },
	}
	_ , err = callFor( client , "operations/copyfile" , ask , SendPatience )
	return
}

// kept_there is a refusal to delete from a linked server.
func keptThere() ( err error ) {
	err = refusal.Conflict( "nothing can be deleted from a linked server" )
	return
}

// Delete deletes a file. One that is not there is no failure.
func ( remotes *Remotes ) Delete( name string , path string ) ( err error ) {
	if isLinked( name ) {
		err = keptThere()
		return
	}
	client , root , err := remotes.ready( name )
	if err != nil { return }
	_ , err = call( client , "operations/deletefile" , map[ string ]any{ "fs": name + ":" , "remote": join( root , path ) } )
	err = unlessMissing( err )
	return
}

// DeleteEmptyFolders deletes a folder and those in it, as far as they are empty.
func ( remotes *Remotes ) DeleteEmptyFolders( name string , path string ) ( err error ) {
	if isLinked( name ) {
		err = keptThere()
		return
	}
	client , root , err := remotes.ready( name )
	if err != nil { return }
	ask := map[ string ]any{ "fs": name + ":" , "remote": join( root , path ) , "leaveRoot": false }
	_ , err = call( client , "operations/rmdirs" , ask )
	err = unlessMissing( err )
	return
}

// option is a text as restic reads `-o`: a line of a CSV file, which can have
// more than one.
func option( text string ) ( quoted string ) {
	quoted = "\"" + strings.ReplaceAll( text , "\"" , "\"\"" ) + "\""
	return
}

// quoted is a text as restic splits an option into arguments.
func quoted( text string ) ( escaped string ) {
	escaped = "\"" + strings.ReplaceAll( strings.ReplaceAll( text , "\\" , "\\\\" ) , "\"" , "\\\"" ) + "\""
	return
}

// TellRestic has restic use a repo on a remote. It starts an rclone of its own,
// which ends with it, and which can add files but not change or delete any.
func ( remotes *Remotes ) TellRestic( command *exec.Cmd , name string , path string ) ( err error ) {
	if isLinked( name ) {
		err = remotes.Links.TellRestic( command , name , path )
		return
	}
	_ , root , err := remotes.ready( name )
	if err != nil { return }
	command.Args = append( command.Args ,
		"--repo" , "rclone:" + name + ":" + join( root , path ) ,
		"-o" , option( "rclone.program=" + quoted( remotes.binary ) ) ,
		"-o" , option( "rclone.args=serve restic --stdio --append-only --config " + quoted( remotes.configFile() ) ) )
	setEnv( command , "HOME" , remotes.folder )
	return
}

// Fetch copies the file with that id to this computer. Only so can it be read
// when another has the same path: rclone gives out no file by its id, nor one
// below a folder that is named by its id.
func ( remotes *Remotes ) Fetch( name string , id string , to string , is_stopping func() bool ) ( err error ) {
	client , _ , err := remotes.ready( name )
	if err != nil { return }
	place := name + ":"
	what := "backend/command"
	ask := map[ string ]any{ "fs": place , "command": "copyid" , "arg": []any{ id , to } , "_async": true }
	if remotes.HasDoubles.Load() {
		what = "operations/copyfile"
		ask = map[ string ]any{ "srcFs": place , "srcRemote": id , "dstFs": filepath.Dir( to ) , "dstRemote": filepath.Base( to ) , "_async": true }
	}
	started , err := call( client , what , ask )
	if err != nil { return }
	job := map[ string ]any{ "jobid": member( started , "jobid" ) }
	since := time.Now()
	for {
		status , call_err := call( client , "job/status" , job )
		if call_err != nil { err = call_err ; return }
		if finished , _ := asBool( member( status , "finished" ) ) ; finished {
			if success , _ := asBool( member( status , "success" ) ) ; success { return }
			err = &remote.Failed{ Message: worded( jsonText( status ) ) }
			return
		}
		is_late := time.Since( since ) > SendPatience
		if is_late || is_stopping() {
			call( client , "job/stop" , job )
			if is_late { err = tooSlow() } else { err = errors.New( "it was stopped" ) }
			return
		}
		time.Sleep( 100 * time.Millisecond )
	}
}

// Open reads a file, all of it or what comes after its first bytes.
func ( remotes *Remotes ) Open( name string , path string , from uint64 ) ( reading io.ReadCloser , err error ) {
	reading , err = remotes.OpenPart( name , path , from , nil )
	return
}

// OpenPart reads a part of a file: from there on, that many bytes or the rest.
func ( remotes *Remotes ) OpenPart( name string , path string , from uint64 , length *uint64 ) ( reading io.ReadCloser , err error ) {
	if isLinked( name ) {
		reading , err = remotes.Links.OpenPart( name , path , from , length )
		return
	}
	client , root , err := remotes.ready( name )
	if err != nil { return }
	opened , err := openFile( client , "[" + name + ":]/" + join( root , path ) , from , length )
	if err != nil { return }
	reading = opened
	return
}

// LinkName is the name of the linked server a place is on. It says whether the
// place is one.
func ( remotes *Remotes ) LinkName( place string ) ( name string , is_linked bool ) {
	name , is_linked = remotes.Links.NameOf( place )
	return
}

// LinkShared is what a repo of a linked server is here, as that server said
// last. Nil when it said nothing.
func ( remotes *Remotes ) LinkShared( place string , repo string ) ( shared *linkmsg.Shared ) {
	shared = remotes.Links.Shared( place , repo )
	return
}

// id is an id as a remote says it, if it is one that can be put into the name
// of a remote. That of a shortcut on Google Drive is after the one it leads to.
func id( text string ) ( found *string ) {
	first , _ , _ := strings.Cut( text , "\t" )
	if first == "" { return }
	for index := 0; index < len( first ); index++ {
		each := first[ index ]
		if each >= 'a' && each <= 'z' || each >= 'A' && each <= 'Z' || each >= '0' && each <= '9' || each == '-' || each == '_' { continue }
		return
	}
	found = &first
	return
}

// entry is a listed item of rclone's answer.
func entry( from any ) ( made remote.Entry ) {
	made.Name , _ = asString( member( from , "Name" ) )
	made.IsFolder , _ = asBool( member( from , "IsDir" ) )
	made.Size = asUint64( member( from , "Size" ) )
	if text , ok := asString( member( from , "ModTime" ) ) ; ok {
		if parsed , err := time.Parse( time.RFC3339Nano , text ) ; err == nil {
			utc := parsed.UTC()
			made.Modified = &utc
		}
	}
	if text , ok := asString( member( from , "ID" ) ) ; ok { made.ID = id( text ) }
	return
}

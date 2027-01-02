// Package wire is what a linked computer and the server say to each other, as
// JSON. Both are built from it, and an older client can meet a newer server for
// a while after an update: a new field needs a default.
package wire

import (
	json "encoding/json"
	fmt "fmt"
	strconv "strconv"
	strings "strings"
)

const (
	// TokenHeader carries a client's token, or its install token when it registers.
	TokenHeader = "x-restic-client"
	// SizeHeader is the size of a file, in the reply to a HEAD request for it.
	SizeHeader = "x-file-size"
)

// Systems is every kind of computer there is a client for.
var Systems = [ 5 ]string{ "macos-arm64" , "macos-intel" , "windows" , "linux" , "linux-arm64" }

// ProgramFile is what a client's program is called where the server keeps them.
func ProgramFile( system string ) ( name string ) {
	name = "restic-client-" + system
	if system == "windows" { name += ".exe" }
	return
}

// ResticFile is restic for that computer, compressed with gzip.
func ResticFile( system string ) ( name string ) {
	name = "restic-" + system + ".gz"
	return
}

// Register is sent with the install token.
type Register struct {
	Hostname string `json:"hostname"`
	System   string `json:"system"`
	// Replaces is the token of the copy this install takes over from.
	Replaces string `json:"replaces"`
}

// Registered is the answer to a Register.
type Registered struct {
	Token string `json:"token"`
	Name  string `json:"name"`
}

// Drive is a mounted drive.
type Drive struct {
	// ID is what stays the same wherever it is mounted. Empty when the system
	// does not say, as for a network folder.
	ID   string `json:"id"`
	Name string `json:"name"`
	// Path is where it is mounted now.
	Path       string `json:"path"`
	FreeBytes  uint64 `json:"free_bytes"`
	TotalBytes uint64 `json:"total_bytes"`
}

// Via is how a client reaches the server. The zero value is Https.
type Via uint8

const (
	Https Via = iota
	Ssh
)

// String is the word in the JSON.
func ( via Via ) String() ( text string ) {
	text = "https"
	if via == Ssh { text = "ssh" }
	return
}

func ( via Via ) MarshalJSON() ( raw []byte , err error ) {
	raw , err = json.Marshal( via.String() )
	return
}

func ( via *Via ) UnmarshalJSON( raw []byte ) ( err error ) {
	var text string
	if err = json.Unmarshal( raw , &text ); err != nil { return }
	switch text {
	case "https":
		*via = Https
	case "ssh":
		*via = Ssh
	default:
		err = fmt.Errorf( "unknown variant `%s`, expected `https` or `ssh`" , text )
	}
	return
}

// Standing is how a task stands on its computer.
type Standing struct {
	Task string `json:"task"`
	// Next is when it runs next, in seconds since 1970.
	Next *int64 `json:"next"`
	// Missing says it is due, and its drive or folder is not there.
	Missing bool `json:"missing"`
}

// About is what a client says of itself each time it asks for work.
type About struct {
	Hostname string `json:"hostname"`
	System   string `json:"system"`
	Via      Via    `json:"via"`
	// SshHosts are the hosts in its ssh config.
	SshHosts []string `json:"ssh_hosts"`
	// SshProblem is why the chosen host does not work.
	SshProblem string     `json:"ssh_problem"`
	Home       string     `json:"home"`
	Drives     []Drive    `json:"drives"`
	Tasks      []Standing `json:"tasks"`
}

// MarshalJSON writes every list as a list, never null.
func ( about About ) MarshalJSON() ( raw []byte , err error ) {
	type plain About
	if about.SshHosts == nil { about.SshHosts = []string{} }
	if about.Drives == nil { about.Drives = []Drive{} }
	if about.Tasks == nil { about.Tasks = []Standing{} }
	raw , err = json.Marshal( plain( about ) )
	return
}

// Poll is what a client sends to ask for work.
type Poll struct {
	// Seen is the `seen` of the last answer. The server waits a while with an
	// answer that would say nothing new.
	Seen  uint64 `json:"seen"`
	About About  `json:"about"`
}

// Task is a folder to back up.
type Task struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Drive is the one it is on. Empty when only the path is known.
	Drive string `json:"drive"`
	// Below is the folder below where the drive is mounted.
	Below string `json:"below"`
	// Path is the whole path when the task was made.
	Path     string   `json:"path"`
	Excludes []string `json:"excludes"`
	// At is `HH:MM` by the computer's own clock, for a daily one.
	At *string `json:"at"`
	// Wanted says someone asked for it now.
	Wanted bool `json:"wanted"`
	// MadeAt, LastStart and LastSuccess are seconds since 1970.
	MadeAt      int64  `json:"made_at"`
	LastStart   *int64 `json:"last_start"`
	LastSuccess *int64 `json:"last_success"`
}

// MarshalJSON writes the excludes as a list, never null.
func ( task Task ) MarshalJSON() ( raw []byte , err error ) {
	type plain Task
	if task.Excludes == nil { task.Excludes = []string{} }
	raw , err = json.Marshal( plain( task ) )
	return
}

// Look is someone looking at a folder of the computer to pick one.
type Look struct {
	ID string `json:"id"`
	// Path is empty for the drives themselves.
	Path string `json:"path"`
}

// Orders is what the server answers a poll with.
type Orders struct {
	// Now is the server's clock, which the times of its tasks are by.
	Now  int64  `json:"now"`
	Seen uint64 `json:"seen"`
	// SshHost is the host to go through, from its ssh config. Empty for HTTPS.
	SshHost string `json:"ssh_host"`
	// Port is where the server listens on its own computer.
	Port  uint16 `json:"port"`
	Tasks []Task `json:"tasks"`
	Looks []Look `json:"looks"`
	// Cancel is the runs to end now.
	Cancel []string `json:"cancel"`
	// Program is the SHA-256 of the client the server has for this computer.
	Program string `json:"program"`
	Restic  string `json:"restic"`
}

// MarshalJSON writes every list as a list, never null.
func ( orders Orders ) MarshalJSON() ( raw []byte , err error ) {
	type plain Orders
	if orders.Tasks == nil { orders.Tasks = []Task{} }
	if orders.Looks == nil { orders.Looks = []Look{} }
	if orders.Cancel == nil { orders.Cancel = []string{} }
	raw , err = json.Marshal( plain( orders ) )
	return
}

// Listing is the folders of one that was looked at.
type Listing struct {
	// Folders are the ones in the one looked at, by name.
	Folders []string `json:"folders"`
	// Cut says there are more than the ones listed.
	Cut bool `json:"cut"`
	// Problem is why there is no list.
	Problem string `json:"problem"`
}

// MarshalJSON writes the folders as a list, never null.
func ( listing Listing ) MarshalJSON() ( raw []byte , err error ) {
	type plain Listing
	if listing.Folders == nil { listing.Folders = []string{} }
	raw , err = json.Marshal( plain( listing ) )
	return
}

// Start asks for a run of a task.
type Start struct {
	Task string `json:"task"`
}

// Started is what a backup needs to begin.
type Started struct {
	Run string `json:"run"`
	// Password is the repo's password. A client never writes it down.
	Password string `json:"password"`
	// Host is the computer's name in the snapshot.
	Host string   `json:"host"`
	Tags []string `json:"tags"`
}

// MarshalJSON writes the tags as a list, never null.
func ( started Started ) MarshalJSON() ( raw []byte , err error ) {
	type plain Started
	if started.Tags == nil { started.Tags = []string{} }
	raw , err = json.Marshal( plain( started ) )
	return
}

// Format never shows the password, whatever prints it.
func ( started Started ) Format( out fmt.State , verb rune ) {
	fmt.Fprintf( out , "Started(%s)" , started.Run )
}

// State is how a backup stands. The zero value is Running.
type State uint8

const (
	Running State = iota
	Done
	// Partial is a snapshot, but some files could not be read.
	Partial
	Failed
	Cancelled
)

var stateWords = [ ... ]string{ "running" , "done" , "partial" , "failed" , "cancelled" }

// String is the word in the JSON.
func ( state State ) String() ( text string ) {
	if int( state ) < len( stateWords ) { text = stateWords[ state ] }
	return
}

func ( state State ) MarshalJSON() ( raw []byte , err error ) {
	raw , err = json.Marshal( state.String() )
	return
}

func ( state *State ) UnmarshalJSON( raw []byte ) ( err error ) {
	var text string
	if err = json.Unmarshal( raw , &text ); err != nil { return }
	for at , word := range stateWords {
		if word == text {
			*state = State( at )
			return
		}
	}
	err = fmt.Errorf( "unknown variant `%s`, expected one of `running`, `done`, `partial`, `failed`, `cancelled`" , text )
	return
}

// HasEnded says it is not running any more.
func ( state State ) HasEnded() ( ended bool ) {
	ended = state != Running
	return
}

// Progress is how a backup is going, or how it went.
type Progress struct {
	State        State  `json:"state"`
	FilesDone    uint64 `json:"files_done"`
	FilesTotal   uint64 `json:"files_total"`
	BytesDone    uint64 `json:"bytes_done"`
	BytesTotal   uint64 `json:"bytes_total"`
	FilesNew     uint64 `json:"files_new"`
	FilesChanged uint64 `json:"files_changed"`
	// BytesAdded is what the repo grew by.
	BytesAdded uint64 `json:"bytes_added"`
	// Snapshot is the new one. Empty when nothing had changed.
	Snapshot string `json:"snapshot"`
	Problem  string `json:"problem"`
}

// RepoFile is one file of a repo, as restic's REST protocol lists it.
type RepoFile struct {
	Name string `json:"name"`
	Size uint64 `json:"size"`
}

func isBreak( c byte ) ( result bool ) {
	result = c == '/' || c == '\\'
	return
}

// Place is the drive a path is on, and the rest of the path below it. Of
// drives mounted above it, the closest is the one, and the last of two equally
// close.
func Place( drives []Drive , path string ) ( drive *Drive , below string , found bool ) {
	best := -1
	for at := range drives {
		top := strings.TrimRight( drives[ at ].Path , "/\\" )
		rest , has := strings.CutPrefix( path , top )
		if has == false { continue }
		if rest != "" && isBreak( rest[ 0 ] ) == false { continue }
		if len( top ) >= best {
			best = len( top )
			drive , below , found = &drives[ at ] , strings.Trim( rest , "/\\" ) , true
		}
	}
	return
}

// Clock reads `HH:MM` on a 24-hour clock, as hours and minutes.
func Clock( text string ) ( hours int , minutes int , ok bool ) {
	left , right , split := strings.Cut( text , ":" )
	if split == false { return }
	two := func( part string ) ( number int , good bool ) {
		if len( part ) != 2 { return }
		for at := 0; at < 2; at++ {
			if part[ at ] < '0' || part[ at ] > '9' { return }
		}
		value , err := strconv.Atoi( part )
		number , good = value , err == nil
		return
	}
	hours , first := two( left )
	minutes , second := two( right )
	ok = first && second && hours < 24 && minutes < 60
	return
}

package repostore

import (
	refusal "resticbrowser/server/refusal"
	strconv "strconv"
)

// Kind is what a file of a repo is.
type Kind int

const (
	Config Kind = iota
	Key
	Snapshot
	Index
	Data
	Lock
)

// Copied is all Kinds but the config and the locks. In this order, what a file
// needs is there before it is.
var Copied = [ 4 ]Kind{ Data , Index , Snapshot , Key }

// ParseKind reads a Kind as restic's REST protocol and the repo's own folders
// name them.
func ParseKind( text string ) ( kind Kind , ok bool ) {
	ok = true
	switch text {
	case "config": kind = Config
	case "keys": kind = Key
	case "snapshots": kind = Snapshot
	case "index": kind = Index
	case "data": kind = Data
	case "locks": kind = Lock
	default: ok = false
	}
	return
}

// Folder is the word for the Kind in the REST protocol and the repo's folders.
func ( kind Kind ) Folder() ( folder string ) {
	switch kind {
	case Config: folder = "config"
	case Key: folder = "keys"
	case Snapshot: folder = "snapshots"
	case Index: folder = "index"
	case Data: folder = "data"
	case Lock: folder = "locks"
	}
	return
}

// mayBeAdded is true of what a backup adds. A new key would be another way into
// the repo.
func ( kind Kind ) mayBeAdded() ( may bool ) {
	may = kind == Snapshot || kind == Index || kind == Data || kind == Lock
	return
}

// CheckAddable refuses a Kind a backup does not add.
func ( kind Kind ) CheckAddable() ( err error ) {
	if kind.mayBeAdded() == false { err = refusal.Invalid( "a backup does not add files of this kind" ) }
	return
}

// Name is one file of a repo. Its name has been checked, so it leads nowhere else.
type Name struct {
	Kind Kind
	id   string
}

// IsID says text is the name of a file in a repo: 64 lowercase hex digits.
func IsID( text string ) ( is_id bool ) {
	if len( text ) != 64 { return }
	for index := 0 ; index < len( text ) ; index++ {
		character := text[ index ]
		if ( character < '0' || character > '9' ) && ( character < 'a' || character > 'f' ) { return }
	}
	is_id = true
	return
}

// NewName checks the words for a file's kind and id, as they come in a request.
func NewName( kind_text string , id string ) ( name Name , err error ) {
	kind , ok := ParseKind( kind_text )
	if ok == false {
		err = refusal.NotFound( "a repo has no such files" )
		return
	}
	is_sound := IsID( id )
	if kind == Config { is_sound = id == "config" }
	if is_sound == false {
		err = refusal.Invalid( "that is not the name of a file in a repo" )
		return
	}
	name = Name{ Kind: kind , id: id }
	return
}

// ID is the name of the file, which for all but the config is the hash of its content.
func ( name Name ) ID() ( id string ) {
	id = name.id
	return
}

// folder is where the file is, in the repo at repo.
func ( name Name ) folder( repo string ) ( folder string ) {
	switch name.Kind {
	case Config: folder = repo
	case Data: folder = join( repo , "data" , name.id[ :2 ] )
	default: folder = join( repo , name.Kind.Folder() )
	}
	return
}

func ( name Name ) path( repo string ) ( path string ) {
	path = join( name.folder( repo ) , name.id )
	return
}

// Below is its path in a repo, as on a remote.
func ( name Name ) Below() ( below string ) {
	switch name.Kind {
	case Config: below = "config"
	case Data: below = "data/" + name.id[ :2 ] + "/" + name.id
	default: below = name.Kind.Folder() + "/" + name.id
	}
	return
}

// String is the kind and id, for messages.
func ( name Name ) String() ( text string ) {
	text = strconv.Quote( name.Below() )
	return
}

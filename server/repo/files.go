package repo

import (
	fmt "fmt"
	io "io"
	os "os"
	exec "os/exec"
	filepath "path/filepath"
	sort "sort"
	strings "strings"

	disk "resticbrowser/server/disk"
	repostore "resticbrowser/server/repostore"
	slots "resticbrowser/server/slots"
)

// Files is where the files of one repo are, and all that is ever done with them
// there. Whatever reads a repo or adds to it goes through this. It is a folder
// this process can open, or a folder on a remote.
type Files struct {
	folder string
	far    *Far
}

// InFolder is the files of a repo in a folder this process can open.
func InFolder( path string ) ( files *Files ) {
	files = &Files{ folder: path }
	return
}

// OnRemote is the files of a repo on a remote.
func OnRemote( far *Far ) ( files *Files ) {
	files = &Files{ far: far }
	return
}

// Part is a part of a file on its way. Close it when done.
type Part struct {
	Size   uint64
	from   io.Reader
	closer io.Closer
	left   uint64
}

func newPart( size uint64 , from io.Reader , closer io.Closer ) ( part *Part ) {
	part = &Part{ Size: size , from: from , closer: closer , left: size }
	return
}

// Read gives the part and no more. A source that ends before the part does is
// an error, not a short success.
func ( part *Part ) Read( into []byte ) ( count int , err error ) {
	if part.left == 0 { err = io.EOF ; return }
	if len( into ) == 0 { return }
	if uint64( len( into ) ) > part.left { into = into[ :part.left ] }
	count , err = part.from.Read( into )
	part.left -= uint64( count )
	if part.left == 0 && err == io.EOF { err = nil }
	if part.left > 0 && err == io.EOF { err = io.ErrUnexpectedEOF }
	return
}

// Close lets go of the file.
func ( part *Part ) Close() ( err error ) {
	if part.closer != nil { err = part.closer.Close() }
	return
}

// Sized is a file of a repo, and how large it is.
type Sized struct {
	Name repostore.Name
	Size uint64
}

// String is the folder, or the folder on its remote.
func ( files *Files ) String() ( text string ) {
	if files.far != nil { text = files.far.String() } else { text = files.folder }
	return
}

// Folder is where the files are, if this process can open it.
func ( files *Files ) Folder() ( folder string , ok bool ) {
	folder , ok = files.folder , files.far == nil
	return
}

// Far is the remote they are on, if they are on one.
func ( files *Files ) Far() ( far *Far ) {
	far = files.far
	return
}

// IsThere says whether a repo is there now. A drive that is not connected
// leaves an empty folder, or none.
func ( files *Files ) IsThere() ( there bool ) {
	if files.far != nil {
		_ , there = files.far.Fingerprint()
		return
	}
	facts , err := os.Stat( filepath.Join( files.folder , "config" ) )
	there = err == nil && facts.Mode().IsRegular()
	return
}

// Look asks now whether a repo is there. Only a remote has to be asked; that
// there is none is no failure.
func ( files *Files ) Look() ( err error ) {
	if files.far != nil { err = files.far.LookForRepo() }
	return
}

// Exists says something is at this place, whole or not.
func ( files *Files ) Exists() ( exists bool , err error ) {
	if files.far != nil { return files.far.Exists() }
	_ , stat_err := os.Stat( files.folder )
	exists = stat_err == nil
	return
}

// Overlaps says it is one place by two names, as when a drive is in two slots,
// or one inside the other.
func ( files *Files ) Overlaps( other *Files ) ( overlaps bool ) {
	switch {
	case files.far != nil && other.far != nil:
		overlaps = files.far.Overlaps( other.far )
	case files.far == nil && other.far == nil:
		overlaps = files.Is( other ) || startsWith( files.folder , other.folder ) || startsWith( other.folder , files.folder )
		// A link in one could lead to the other.
		for _ , kind := range repostore.Copied {
			if overlaps { break }
			below := filepath.Join( files.folder , kind.Folder() )
			if _ , err := os.Stat( below ) ; err == nil && isSameFolder( below , filepath.Join( other.folder , kind.Folder() ) ) { overlaps = true }
		}
	}
	return
}

// Is says whether it is the same place as the other.
func ( files *Files ) Is( other *Files ) ( same bool ) {
	switch {
	case files.far != nil && other.far != nil:
		same = files.far.Is( other.far )
	case files.far == nil && other.far == nil:
		same = isSameFolder( files.folder , other.folder )
	}
	return
}

// Fingerprint is what tells the repo from any other.
func ( files *Files ) Fingerprint() ( fingerprint string , ok bool ) {
	if files.far != nil { return files.far.Fingerprint() }
	return slots.Fingerprint( files.folder )
}

// FreeBytes is how much room is left where it is, if that is said.
func ( files *Files ) FreeBytes() ( free *uint64 ) {
	if files.far != nil {
		_ , free = files.far.Space()
		return
	}
	there := files.folder
	for {
		if facts , err := os.Stat( there ) ; err == nil && facts.IsDir() { break }
		parent := filepath.Dir( there )
		if parent == there { return }
		there = parent
	}
	if room , _ , err := disk.Space( there ) ; err == nil { free = &room }
	return
}

// CheckWritable refuses when nothing can be added there.
func ( files *Files ) CheckWritable() ( err error ) {
	if files.far != nil { return files.far.CheckWritable() }
	err = slots.Writable( files.folder )
	return
}

// IsMountedWritable says its drive is mounted to be written to, whether or not
// that is for repos.
func ( files *Files ) IsMountedWritable() ( writable bool ) {
	// A remote has no mount.
	if files.far != nil { return }
	read_only , known := disk.IsReadOnly( files.folder )
	writable = known && read_only == false
	return
}

// TellRestic has restic use this repo.
func ( files *Files ) TellRestic( command *exec.Cmd ) ( err error ) {
	if files.far != nil { return files.far.TellRestic( command ) }
	command.Args = append( command.Args , "--repo" , files.folder )
	return
}

// Cache is where to keep what is read of it over and over, if it is slow to
// read. A folder needs none.
func ( files *Files ) Cache() ( folder string , ok bool ) {
	if files.far != nil { folder , ok = files.far.Cache() , true }
	return
}

// -----------------------------------------------------------------------
// Reading

// List is the files of one kind.
func ( files *Files ) List( kind repostore.Kind ) ( found []repostore.Entry , err error ) {
	if files.far != nil { return files.far.List( kind ) }
	return repostore.List( files.folder , kind )
}

// Size is the size of a file.
func ( files *Files ) Size( name repostore.Name ) ( size uint64 , err error ) {
	if files.far != nil { return files.far.Size( name ) }
	return repostore.Size( files.folder , name )
}

// Has says there is such a file.
func ( files *Files ) Has( kind string , id string ) ( has bool ) {
	name , err := repostore.NewName( kind , id )
	if err != nil { return }
	_ , err = files.Size( name )
	has = err == nil
	return
}

// Read opens a part of a file: from offset, and length bytes or the rest.
func ( files *Files ) Read( name repostore.Name , offset uint64 , length *uint64 ) ( part *Part , err error ) {
	if files.far != nil { return files.far.Read( name , offset , length ) }
	opened , err := repostore.Read( files.folder , name , offset , length )
	if err != nil { return }
	part = newPart( opened.Size , opened , opened )
	return
}

// ReadAll is all of a file, as it is there.
func ( files *Files ) ReadAll( name repostore.Name ) ( content []byte , err error ) {
	if files.far != nil { return files.far.ReadAll( name ) }
	part , err := files.Read( name , 0 , nil )
	if err != nil { return }
	defer part.Close()
	content , err = io.ReadAll( part )
	if err != nil { content = nil }
	return
}

// Whole is the content of a file, or nil when it does not have the hash of its name.
func ( files *Files ) Whole( name repostore.Name ) ( content []byte , err error ) {
	if files.far != nil { return files.far.Whole( name ) }
	content , sound , err := repostore.Whole( files.folder , name )
	if err == nil && sound && content == nil { content = []byte{} }
	if sound == false { content = nil }
	return
}

// -----------------------------------------------------------------------
// Adding

// Add adds one file, whole and with the hash of its name, or nothing. allow is
// asked right before it counts.
func ( files *Files ) Add( name repostore.Name , from io.Reader , allow func() error ) ( added repostore.Added , err error ) {
	if files.far != nil { return files.far.Add( name , from , allow ) }
	return repostore.Add( files.folder , name , from , allow )
}

// RemoveLock removes a lock the caller's run made.
func ( files *Files ) RemoveLock( name repostore.Name ) ( err error ) {
	if files.far != nil { return files.far.RemoveLock( name ) }
	err = repostore.RemoveLock( files.folder , name )
	return
}

// Sweep removes what uploads left behind.
func ( files *Files ) Sweep() {
	if files.far == nil { repostore.Sweep( files.folder ) }
}

// -----------------------------------------------------------------------
// Whole copies

// All is every file but the config and the locks, in the order they are copied.
// It is looked for in the other order, so what a file needs is here too when a
// backup adds some meanwhile.
func ( files *Files ) All() ( all []Sized , err error ) {
	kinds := [ ][]Sized{}
	for index := len( repostore.Copied ) - 1 ; index >= 0 ; index-- {
		kind := repostore.Copied[ index ]
		// A copy that was just begun does not have all of its folders.
		is_there := files.far != nil
		if files.far == nil {
			facts , stat_err := os.Stat( filepath.Join( files.folder , kind.Folder() ) )
			is_there = stat_err == nil && facts.IsDir()
		}
		found := []repostore.Entry{}
		if is_there {
			if found , err = files.List( kind ) ; err != nil { return nil , err }
		}
		sort.Slice( found , func( a int , b int ) ( less bool ) {
			if found[ a ].Name != found[ b ].Name { return found[ a ].Name < found[ b ].Name }
			return found[ a ].Size < found[ b ].Size
		} )
		listed := make( []Sized , 0 , len( found ) )
		for _ , entry := range found {
			name , name_err := repostore.NewName( kind.Folder() , entry.Name )
			if name_err != nil { return nil , name_err }
			listed = append( listed , Sized{ Name: name , Size: entry.Size } )
		}
		kinds = append( kinds , listed )
	}
	all = []Sized{}
	for index := len( kinds ) - 1 ; index >= 0 ; index-- { all = append( all , kinds[ index ]... ) }
	return
}

// IsSound reads a file back from where it is, and says whether it has the hash
// of its name.
func ( files *Files ) IsSound( name repostore.Name ) ( sound bool , err error ) {
	if files.far != nil { return files.far.IsSound( name ) }
	return repostore.IsSound( files.folder , name )
}

// BeginCopy makes room for a copy.
func ( files *Files ) BeginCopy() ( err error ) {
	if files.far != nil { return }
	if err = os.MkdirAll( files.folder , 0o777 ) ; err != nil { err = fmt.Errorf( "making %s: %w" , files.folder , err ) }
	return
}

// AddToCopy adds a file to a copy that has no config yet, so is no repo to anyone.
func ( files *Files ) AddToCopy( name repostore.Name , content []byte ) ( err error ) {
	if files.far != nil { return files.far.AddToCopy( name , content ) }
	err = repostore.AddToCopy( files.folder , name , content )
	return
}

// AddConfig makes a repo of a copy that has all of its files.
func ( files *Files ) AddConfig( content []byte ) ( err error ) {
	if files.far != nil { return files.far.AddConfig( content ) }
	err = repostore.AddConfig( files.folder , content )
	return
}

// RemoveFromCopy removes one file of a copy that is not the repo.
func ( files *Files ) RemoveFromCopy( name repostore.Name ) ( err error ) {
	if files.far != nil { return files.far.RemoveFromCopy( name ) }
	err = repostore.RemoveFromCopy( files.folder , name )
	return
}

// RemoveFolders removes the folders of a copy whose files are gone. It answers
// how many files that are not restic's are left in it.
func ( files *Files ) RemoveFolders() ( left uint64 , err error ) {
	if files.far != nil { return files.far.RemoveFolders() }
	return repostore.RemoveFolders( files.folder )
}

// isSameFolder says one folder is there by two names, as when a drive is in two slots.
func isSameFolder( a string , b string ) ( same bool ) {
	first , first_err := os.Stat( a )
	second , second_err := os.Stat( b )
	if first_err == nil && second_err == nil && os.SameFile( first , second ) { same = true ; return }
	same = realPath( a ) == realPath( b )
	return
}

func realPath( path string ) ( real string ) {
	real = path
	resolved , err := filepath.EvalSymlinks( path )
	if err != nil { return }
	real = resolved
	if absolute , abs_err := filepath.Abs( real ) ; abs_err == nil { real = absolute }
	return
}

// startsWith is Rust's Path::starts_with: whole folder names, not letters.
func startsWith( path string , prefix string ) ( starts bool ) {
	path , prefix = filepath.Clean( path ) , filepath.Clean( prefix )
	if path == prefix { starts = true ; return }
	if strings.HasSuffix( prefix , string( filepath.Separator ) ) == false { prefix += string( filepath.Separator ) }
	starts = strings.HasPrefix( path , prefix )
	return
}

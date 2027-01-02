package restic

// A folder on a remote or a drive, as something to back up.

import (
	errors "errors"
	fmt "fmt"
	io "io"
	fs "io/fs"
	os "os"
	filepath "path/filepath"
	runtime "runtime"
	sort "sort"
	strings "strings"
	sync "sync"
	atomic "sync/atomic"
	time "time"
	unicode "unicode"
	utf8 "unicode/utf8"

	archive "resticbrowser/server/archive"
	encryption "resticbrowser/server/encryption"
	models "resticbrowser/server/models"
	names "resticbrowser/server/names"
	remote "resticbrowser/server/remote"
	remotes "resticbrowser/server/remotes"
	restic "resticbrowser/third_party/restic/restic"
)

const (
	// importMostNamed is how many files that did not read are named.
	importMostNamed = 200
	// importMostInARow: so many failures one after the other are not the files' fault.
	importMostInARow = 30
	importTries      = 3
	// importMostSizes is how many sizes are remembered.
	importMostSizes = 50_000
	// importMostKept is how many files' names are kept from one step to the next.
	importMostKept = 500_000
	// importMostUncounted: so many folders that do not open, and how much there
	// is stays unknown.
	importMostUncounted = 3
	// ImportSameName is why one of two files with the same name is left out.
	ImportSameName = "there is another one of this name in the folder"
)

// importJunk is what systems leave on every drive.
var importJunk = []string{
	"$RECYCLE.BIN" , ".DocumentRevisions-V100" , ".Spotlight-V100" , ".TemporaryItems" , ".Trashes" , ".fseventsd",
	"System Volume Information",
}

// ImportKind is what an item of a folder is.
type ImportKind int

const (
	ImportFolder ImportKind = iota
	ImportFile
	ImportLink
)

// ImportItem is a folder, file or link in a folder that is imported.
type ImportItem struct {
	Name string
	Kind ImportKind
	// Link is where a link leads, in raw bytes.
	Link string
	// Size is not known for some files of remotes.
	Size     *uint64
	Modified *time.Time
	Mode     uint32
	// ID is what the remote knows it by.
	ID *string
}

// importTwin is one of several of the same name, which only its id tells from
// the others.
type importTwin struct {
	id        string
	is_folder bool
}

// ImportFrom is where the files are: a folder on a remote or on a drive.
type ImportFrom struct {
	is_local bool
	// local is the folder on a drive.
	local string

	remotes *remotes.Remotes
	name    string
	folder  string
	// twins are those that share their name with others, by the path they get.
	twins_mutex sync.Mutex
	twins       map[ string ]importTwin
	// aside is where a file is that can be read only as a copy.
	aside string
}

func newImportRemote( all *remotes.Remotes , name string , folder string , aside string ) ( from *ImportFrom ) {
	from = &ImportFrom{ remotes: all , name: name , folder: folder , twins: map[ string ]importTwin{} , aside: aside }
	return
}

func importBelow( folder string , name string ) ( path string ) {
	path = name
	if folder != "" { path = folder + "/" + name }
	return
}

// importNumbered is `Essay (2).docx`.
func importNumbered( name string , number int , is_folder bool ) ( numbered string ) {
	is_end := func( end string ) bool {
		if len( end ) < 1 || len( end ) > 10 { return false }
		for _ , char := range end {
			if unicode.IsLetter( char ) == false && unicode.IsNumber( char ) == false { return false }
		}
		return true
	}
	if at := strings.LastIndex( name , "." ); at >= 0 {
		stem , end := name[ :at ] , name[ at + 1: ]
		if is_folder == false && stem != "" && is_end( end ) {
			numbered = fmt.Sprintf( "%s (%d).%s" , stem , number , end )
			return
		}
	}
	numbered = fmt.Sprintf( "%s (%d)" , name , number )
	return
}

// importTold is where one of several of a name is in a list, and whether it
// has a new name.
type importTold struct {
	at     int
	is_new bool
}

// importTellApart gives all but one of each name a name of its own. It is the
// same at every run as long as the same files are there. It answers where
// those are that shared a name, and whether each has a new one. Without ids
// they stay as they are.
func importTellApart( all []ImportItem ) ( twins []importTold ) {
	places := map[ string ][]int{}
	for at := range all { places[ all[ at ].Name ] = append( places[ all[ at ].Name ] , at ) }
	sorted := make( []string , 0 , len( places ) )
	taken := map[ string ]bool{}
	for name := range places {
		sorted = append( sorted , name )
		taken[ name ] = true
	}
	sort.Strings( sorted )
	for _ , name := range sorted {
		group := places[ name ]
		has_none := false
		for _ , at := range group {
			if all[ at ].ID == nil { has_none = true }
		}
		if len( group ) < 2 || has_none { continue }
		// The size of a Google Doc is not known. The file it was made from, or
		// that was made from it, keeps the name.
		sort.SliceStable( group , func( i int , j int ) bool {
			a , b := &all[ group[ i ] ] , &all[ group[ j ] ]
			if ( a.Size == nil ) != ( b.Size == nil ) { return a.Size != nil }
			return *a.ID < *b.ID
		})
		number := 2
		for index , at := range group {
			if index > 0 {
				is_folder := all[ at ].Kind == ImportFolder
				for taken[ importNumbered( name , number , is_folder ) ] { number++ }
				taken[ importNumbered( name , number , is_folder ) ] = true
				all[ at ].Name = importNumbered( name , number , is_folder )
			}
			twins = append( twins , importTold{ at: at , is_new: index > 0 } )
		}
	}
	return
}

// nameTwins names those of a folder that share one, and remembers their ids: a
// path alone could open any of them. It answers those with a new name, each
// with the one it had.
func ( from *ImportFrom ) nameTwins( folder string , all []ImportItem ) ( renamed map[ string ]string ) {
	renamed = map[ string ]string{}
	if from.is_local { return }
	before := make( []string , len( all ) )
	seen := map[ string ]bool{}
	for at := range all {
		before[ at ] = all[ at ].Name
		seen[ all[ at ].Name ] = true
	}
	if len( seen ) == len( before ) || from.remotes.TellsApart( from.name ) == false { return }
	from.twins_mutex.Lock()
	defer from.twins_mutex.Unlock()
	for _ , told := range importTellApart( all ) {
		one := &all[ told.at ]
		id := ""
		if one.ID != nil { id = *one.ID }
		from.twins[ importBelow( folder , one.Name ) ] = importTwin{ id: id , is_folder: one.Kind == ImportFolder }
		if told.is_new { renamed[ one.Name ] = before[ told.at ] }
	}
	return
}

func importJoin( folder string , path string ) ( joined string ) {
	joined = folder
	if path != "" { joined = importBelow( folder , path ) }
	return
}

// importAbove is the nearest folder at or above a path that shares its name
// with others: its id, and the path from there.
func importAbove( twins map[ string ]importTwin , path string ) ( id string , rest string , found bool ) {
	if len( twins ) == 0 { return }
	at := path
	for {
		if twin , has := twins[ at ]; has && twin.is_folder {
			id , rest , found = twin.id , strings.TrimLeft( path[ len( at ): ] , "/" ) , true
			return
		}
		cut := strings.LastIndex( at , "/" )
		if cut < 0 { return }
		at = at[ :cut ]
	}
}

// list is what is in a folder below the one that is imported.
func ( from *ImportFrom ) List( path string ) ( all []ImportItem , err error ) {
	if from.is_local == false {
		from.twins_mutex.Lock()
		id , rest , found := importAbove( from.twins , path )
		from.twins_mutex.Unlock()
		var listed []remote.Entry
		if found {
			listed , err = from.remotes.ListBelow( from.name , &id , rest )
		} else {
			listed , err = from.remotes.List( from.name , importJoin( from.folder , path ) )
		}
		if err != nil { return }
		all = make( []ImportItem , 0 , len( listed ) )
		for _ , one := range listed {
			item := ImportItem{ Kind: ImportFile , Mode: 0o644 , Name: one.Name , Size: one.Size , Modified: one.Modified , ID: one.ID }
			if one.IsFolder { item.Kind , item.Mode = ImportFolder , 0o755 }
			all = append( all , item )
		}
		return
	}
	folder := filepath.Join( from.local , names.ToOS( path ) )
	entries , err := os.ReadDir( folder )
	if err != nil { return }
	all = []ImportItem{}
	for _ , entry := range entries {
		facts , info_err := entry.Info()
		if info_err != nil {
			all , err = nil , info_err
			return
		}
		item := ImportItem{ Name: names.ToText( entry.Name() ) , Mode: 0o755 }
		switch {
		case facts.IsDir():
			item.Kind = ImportFolder
		case facts.Mode() & fs.ModeSymlink != 0:
			item.Kind = ImportLink
			if item.Link , err = os.Readlink( filepath.Join( folder , entry.Name() ) ); err != nil {
				all = nil
				return
			}
		case facts.Mode().IsRegular():
			item.Kind = ImportFile
		default:
			continue
		}
		if runtime.GOOS != "windows" { item.Mode = uint32( facts.Mode().Perm() ) }
		size := uint64( facts.Size() )
		modified := facts.ModTime().UTC()
		item.Size , item.Modified = &size , &modified
		all = append( all , item )
	}
	return
}

// open reads a file from where it is, or from the byte after the first ones.
func ( from *ImportFrom ) open( path string , id *string , start uint64 , live *ImportLive ) ( reading io.ReadCloser , err error ) {
	if from.is_local {
		file , open_err := os.Open( filepath.Join( from.local , names.ToOS( path ) ) )
		if open_err != nil {
			err = open_err
			return
		}
		if _ , err = file.Seek( int64( start ) , io.SeekStart ); err != nil {
			file.Close()
			return
		}
		reading = file
		return
	}
	from.twins_mutex.Lock()
	_ , is_twin := from.twins[ path ]
	_ , _ , is_below := importAbove( from.twins , path )
	from.twins_mutex.Unlock()
	if is_twin || is_below {
		if id == nil {
			err = errors.New( "the remote gave no id for it" )
			return
		}
		reading , err = from.fetched( *id , start , live )
		return
	}
	reading , err = from.remotes.Open( from.name , importJoin( from.folder , path ) , start )
	return
}

// fetched reads the file with that id from a copy, which is gone once it was
// read.
func ( from *ImportFrom ) fetched( id string , start uint64 , live *ImportLive ) ( reading io.ReadCloser , err error ) {
	if err = os.MkdirAll( from.aside , 0o777 ); err != nil { return }
	whole , err := filepath.Abs( from.aside )
	if err != nil { return }
	copied := filepath.Join( whole , encryption.GenerateURLToken( 9 ) )
	var file *os.File
	err = from.remotes.Fetch( from.name , id , copied , live.IsStopping )
	if err == nil { file , err = os.Open( copied ) }
	// An open file can still be read.
	_ = os.Remove( copied )
	if err != nil { return }
	if _ , err = file.Seek( int64( start ) , io.SeekStart ); err != nil {
		file.Close()
		return
	}
	reading = file
	return
}

// importStep is what the parts of one step share.
type importStep struct {
	from  *ImportFrom
	live  *ImportLive
	leave *Leave
	// rename says files that share their name are renamed, and not left out.
	rename bool
	// listed is for the count and for the steps after the first.
	listed_mutex sync.Mutex
	listed_one   *sync.Cond
	known        map[ string ][]ImportItem
	// busy is the folders that are listed right now. Nobody else asks for them
	// meanwhile.
	busy         map[ string ]bool
	listed_count atomic.Uint64
	// sizes is what files turned out to be whose size is not known before.
	sizes_mutex   sync.Mutex
	sizes         models.ImportSizes
	skipped_mutex sync.Mutex
	skipped       []models.Damaged
	skipped_count atomic.Uint64
	// same_names is left out as another has the name, and how many of each. A
	// folder that is known is not looked at again, so these stay from step to
	// step.
	names_mutex sync.Mutex
	same_names  map[ string ]uint64
	// renamed is the paths that have a new name.
	renamed  map[ string ]bool
	in_a_row atomic.Uint64
	// is_whole says the walk came to the end of everything.
	is_whole atomic.Bool
	// limit is the bytes this step reads at most, or about that.
	limit uint64
	read  atomic.Uint64
	// passed_files and passed_bytes are what this step is done with, whether it
	// had to be read or not.
	passed_files atomic.Uint64
	passed_bytes atomic.Uint64
	// has_ended says the run is over, so nothing is counted any more.
	has_ended atomic.Bool
}

func newImportStep( from *ImportFrom , live *ImportLive , leave *Leave , rename bool , limit uint64 , sizes models.ImportSizes ) ( step *importStep ) {
	if sizes == nil { sizes = models.ImportSizes{} }
	step = &importStep{
		from: from , live: live , leave: leave , rename: rename , limit: limit , sizes: sizes,
		known: map[ string ][]ImportItem{} , busy: map[ string ]bool{} , same_names: map[ string ]uint64{} , renamed: map[ string ]bool{},
	}
	step.listed_one = sync.NewCond( &step.listed_mutex )
	return
}

// restart has the next step begin at the top again.
func ( step *importStep ) restart() {
	step.skipped_mutex.Lock()
	step.skipped = nil
	step.skipped_mutex.Unlock()
	step.skipped_count.Store( 0 )
	step.in_a_row.Store( 0 )
	step.read.Store( 0 )
	step.passed_files.Store( 0 )
	step.passed_bytes.Store( 0 )
	step.is_whole.Store( false )
}

// leftOut is the files that are not in the repo, as many as are named, and how
// many there are.
func ( step *importStep ) leftOut() ( named []models.Damaged , count uint64 ) {
	step.skipped_mutex.Lock()
	named = append( []models.Damaged{} , step.skipped... )
	count = step.skipped_count.Load()
	step.skipped_mutex.Unlock()
	step.names_mutex.Lock()
	defer step.names_mutex.Unlock()
	paths := make( []string , 0 , len( step.same_names ) )
	for path := range step.same_names { paths = append( paths , path ) }
	sort.Strings( paths )
	for _ , path := range paths {
		times := step.same_names[ path ]
		count += times
		for time_at := uint64( 0 ) ; time_at < times && len( named ) < importMostNamed ; time_at++ {
			named = append( named , models.Damaged{ Path: path , Problem: ImportSameName } )
		}
	}
	return
}

func ( step *importStep ) renamedCount() ( count uint64 ) {
	step.names_mutex.Lock()
	defer step.names_mutex.Unlock()
	count = uint64( len( step.renamed ) )
	return
}

// count goes through all folders ahead of the walk, which then finds them
// listed, and says how much there is.
func ( step *importStep ) count() {
	files , bytes , failed := uint64( 0 ) , uint64( 0 ) , 0
	left := []string{ "" }
	for len( left ) > 0 {
		folder := left[ len( left ) - 1 ]
		left = left[ :len( left ) - 1 ]
		// What is not kept would be listed twice.
		is_too_much := step.listed_count.Load() >= importMostKept
		if is_too_much || step.has_ended.Load() || step.live.IsStopping() || step.isBroken() { return }
		items , err := step.items( folder )
		if err != nil {
			failed++
			if failed > importMostUncounted { return }
			continue
		}
		for at := len( items ) - 1 ; at >= 0 ; at-- {
			item := &items[ at ]
			path := importBelow( folder , item.Name )
			switch item.Kind {
			case ImportFolder:
				left = append( left , path )
			case ImportFile:
				files++
				bytes += step.size( path , item )
			}
		}
	}
	step.live.counted( files , bytes )
}

// isBroken says too much failed for it to be about single files.
func ( step *importStep ) isBroken() ( broken bool ) {
	broken = step.in_a_row.Load() >= importMostInARow
	return
}

func ( step *importStep ) skip( path string , problem string ) {
	step.skipped_count.Add( 1 )
	step.skipped_mutex.Lock()
	defer step.skipped_mutex.Unlock()
	if len( step.skipped ) < importMostNamed {
		line , _ , _ := strings.Cut( problem , "\n" )
		line = strings.TrimSuffix( line , "\r" )
		if runes := []rune( line ); len( runes ) > 300 { line = string( runes[ :300 ] ) }
		step.skipped = append( step.skipped , models.Damaged{ Path: path , Problem: line } )
	}
}

func ( step *importStep ) fail( path string , problem string ) {
	if step.live.IsStopping() { return }
	step.in_a_row.Add( 1 )
	step.skip( path , problem )
}

// size is the size to go by: the one the remote says, or the one that was read
// when the file had the date it has now.
func ( step *importStep ) size( path string , item *ImportItem ) ( size uint64 ) {
	if item.Size != nil {
		size = *item.Size
		return
	}
	step.sizes_mutex.Lock()
	defer step.sizes_mutex.Unlock()
	if known , has := step.sizes[ path ]; has && item.Modified != nil && item.Modified.UnixMilli() == known.Date { size = known.Size }
	return
}

// importPatiently does something a few times over, unless what it wants is not
// there.
func importPatiently[ T any ]( step *importStep , work func() ( T , error ) ) ( done T , err error ) {
	tried := 0
	for {
		done , err = work()
		if err == nil { return }
		tried++
		is_missing := remote.IsMissing( err ) || errors.Is( err , fs.ErrNotExist )
		if is_missing || tried == importTries || step.live.IsStopping() { return }
		time.Sleep( time.Duration( tried * tried ) * time.Second )
	}
}

// items is what is in a folder, in the order a repo wants it.
func ( step *importStep ) items( folder string ) ( items []ImportItem , err error ) {
	step.listed_mutex.Lock()
	for {
		if known , has := step.known[ folder ]; has {
			step.listed_mutex.Unlock()
			items = known
			return
		}
		if step.busy[ folder ] == false {
			step.busy[ folder ] = true
			break
		}
		step.listed_one.Wait()
	}
	step.listed_mutex.Unlock()
	defer func() {
		step.listed_mutex.Lock()
		delete( step.busy , folder )
		step.listed_mutex.Unlock()
		step.listed_one.Broadcast()
	}()
	all , err := importPatiently( step , func() ( []ImportItem , error ) { return step.from.List( folder ) } )
	if err != nil { return }
	kept := all[ :0 ]
	for _ , one := range all {
		is_name := one.Name != "" && one.Name != "." && one.Name != ".." && strings.ContainsAny( one.Name , "/\x00" ) == false
		is_junk := false
		for _ , name := range importJunk {
			if one.Name == name { is_junk = true }
		}
		if is_name && is_junk == false && step.leave.Has( importBelow( folder , one.Name ) ) == false { kept = append( kept , one ) }
	}
	all = kept
	// Google Drive can have two of one name. A folder in a repo cannot.
	same := map[ string ]uint64{}
	renamed := step.from.nameTwins( folder , all )
	if step.rename {
		step.names_mutex.Lock()
		for name := range renamed { step.renamed[ importBelow( folder , name ) ] = true }
		step.names_mutex.Unlock()
	} else {
		for _ , name := range renamed { same[ importBelow( folder , name ) ]++ }
		kept = all[ :0 ]
		for _ , one := range all {
			if _ , has := renamed[ one.Name ]; has == false { kept = append( kept , one ) }
		}
		all = kept
	}
	sort.SliceStable( all , func( i int , j int ) bool { return names.ToOS( all[ i ].Name ) < names.ToOS( all[ j ].Name ) } )
	before := ""
	kept = all[ :0 ]
	for _ , one := range all {
		is_new := one.Name != before
		if is_new == false { same[ importBelow( folder , one.Name ) ]++ }
		before = one.Name
		if is_new { kept = append( kept , one ) }
	}
	all = kept
	step.names_mutex.Lock()
	for path , times := range same { step.same_names[ path ] = times }
	step.names_mutex.Unlock()
	step.live.Folders.Add( 1 )
	step.live.tell()
	if step.listed_count.Add( uint64( len( all ) ) ) - uint64( len( all ) ) < importMostKept {
		step.listed_mutex.Lock()
		step.known[ folder ] = all
		step.listed_mutex.Unlock()
	}
	items = all
	return
}

// importLossy is a name as text with each bad part of it made into the
// replacement character, as Rust's to_string_lossy does.
func importLossy( text string ) ( lossy string ) {
	if utf8.ValidString( text ) { return text }
	var out strings.Builder
	for at := 0 ; at < len( text ) ; {
		char , size := utf8.DecodeRuneInString( text[ at: ] )
		if char != utf8.RuneError || size != 1 {
			out.WriteString( text[ at:at + size ] )
			at += size
			continue
		}
		out.WriteRune( utf8.RuneError )
		at += importBadLength( text[ at: ] )
	}
	lossy = out.String()
	return
}

// importBadLength is how many bytes at the start are the beginning of a
// sequence that was cut short.
func importBadLength( text string ) ( length int ) {
	length = 1
	first := text[ 0 ]
	need , low , high := 0 , byte( 0x80 ) , byte( 0xBF )
	switch {
	case first >= 0xC2 && first <= 0xDF: need = 2
	case first == 0xE0: need , low = 3 , 0xA0
	case first >= 0xE1 && first <= 0xEC , first == 0xEE , first == 0xEF: need = 3
	case first == 0xED: need , high = 3 , 0x9F
	case first == 0xF0: need , low = 4 , 0x90
	case first >= 0xF1 && first <= 0xF3: need = 4
	case first == 0xF4: need , high = 4 , 0x8F
	default: return
	}
	for at := 1 ; at < need && at < len( text ) ; at++ {
		if at == 1 {
			if text[ at ] < low || text[ at ] > high { return }
		} else if text[ at ] < 0x80 || text[ at ] > 0xBF { return }
		length++
	}
	return
}

// importNode is the node of a folder, file or link. Nil item is a folder that
// the source did not tell of.
func importNode( name string , item *ImportItem ) ( node *restic.Node ) {
	kind , mode := ImportFolder , uint32( 0o755 )
	if item != nil { kind , mode = item.Kind , item.Mode }
	node = &restic.Node{ Name: names.ToOS( name ) }
	switch kind {
	case ImportFolder:
		node.Type , node.Mode = restic.NodeTypeDir , os.ModeDir | os.FileMode( mode )
	case ImportFile:
		node.Type , node.Mode = restic.NodeTypeFile , os.FileMode( mode )
		if item.Size != nil { node.Size = *item.Size }
	case ImportLink:
		node.Type , node.Mode = restic.NodeTypeSymlink , os.ModeSymlink | os.FileMode( mode )
		node.LinkTarget = importLossy( item.Link )
		if utf8.ValidString( item.Link ) == false { node.LinkTargetRaw = []byte( item.Link ) }
	}
	if item != nil && item.Modified != nil {
		node.ModTime , node.AccessTime = *item.Modified , *item.Modified
	}
	return
}

// importLevel is a folder the walk is in.
type importLevel struct {
	folder string
	items  []ImportItem
	at     int
}

// importSource walks a step's files, for archive.Make.
type importSource struct {
	step *importStep
	put  string
	// first is the folder the files get, when that is not the top.
	first *archive.Entry
	// next is a folder to go into.
	next  *string
	stack []importLevel
	// pending are the files that were handed out, which are done with once
	// something else is handed out, if nothing opened them by then.
	pending []*importPass
}

func newImportSource( step *importStep , put string ) ( source *importSource ) {
	start := ""
	source = &importSource{ step: step , put: put , next: &start }
	if put != "/" {
		source.first = &archive.Entry{ Path: names.ToOS( put ) , Node: importNode( names.ToText( put[ strings.LastIndex( put , "/" ) + 1: ] ) , nil ) }
	}
	return
}

// settle is done with the files that nobody opened: they did not have to be
// read. The last one handed out may be about to be opened, so it waits for the
// next call, unless all is said.
func ( source *importSource ) settle( all bool ) {
	upto := len( source.pending )
	if all == false { upto-- }
	for at := 0 ; at < upto ; at++ {
		if source.pending[ at ].isOpened() == false { source.pending[ at ].finish() }
	}
	if upto > 0 { source.pending = source.pending[ upto: ] }
}

// Next is the next entry, or nil at the end.
func ( source *importSource ) Next() ( entry *archive.Entry , err error ) {
	step := source.step
	if source.first != nil {
		entry , source.first = source.first , nil
		return
	}
	for {
		source.settle( false )
		if step.read.Load() >= step.limit || step.live.IsStopping() || step.isBroken() {
			source.settle( true )
			return
		}
		if source.next != nil {
			folder := *source.next
			source.next = nil
			items , items_err := step.items( folder )
			if items_err != nil {
				step.fail( folder , "the folder does not open: " + items_err.Error() )
			} else {
				source.stack = append( source.stack , importLevel{ folder: folder , items: items } )
			}
			continue
		}
		if len( source.stack ) == 0 {
			step.is_whole.Store( true )
			source.settle( true )
			return
		}
		top := &source.stack[ len( source.stack ) - 1 ]
		if top.at >= len( top.items ) {
			source.stack = source.stack[ :len( source.stack ) - 1 ]
			continue
		}
		item := &top.items[ top.at ]
		top.at++
		path := importBelow( top.folder , item.Name )
		node := importNode( item.Name , item )
		var open func() ( io.ReadCloser , error )
		if item.Kind == ImportFile {
			size := step.size( path , item )
			node.Size = size
			reading := &importToRead{ pass: &importPass{ step: step , left: size } , step: step , path: path , id: item.ID , size: item.Size , modified: item.Modified }
			source.pending = append( source.pending , reading.pass )
			open = reading.open
		}
		if item.Kind == ImportFolder {
			again := path
			source.next = &again
		}
		entry = &archive.Entry{ Path: strings.TrimRight( source.put , "/" ) + "/" + names.ToOS( path ) , Node: node , Open: open }
		return
	}
}

// importMax raises a counter to at least a value.
func importMax( counter *atomic.Uint64 , value uint64 ) {
	for {
		now := counter.Load()
		if now >= value || counter.CompareAndSwap( now , value ) { return }
	}
}

// importPass is a file the step comes to. When it is finished, the step is
// done with the file: it was read, or did not have to be, or failed.
type importPass struct {
	step *importStep
	mutex sync.Mutex
	// left is the bytes of it that are not counted yet.
	left     uint64
	opened   bool
	finished bool
}

func ( pass *importPass ) isOpened() ( opened bool ) {
	pass.mutex.Lock()
	defer pass.mutex.Unlock()
	opened = pass.opened
	return
}

func ( pass *importPass ) open() {
	pass.mutex.Lock()
	defer pass.mutex.Unlock()
	pass.opened = true
}

func ( pass *importPass ) add( bytes uint64 ) {
	pass.mutex.Lock()
	defer pass.mutex.Unlock()
	pass.count( bytes )
}

func ( pass *importPass ) count( bytes uint64 ) {
	bytes = min( bytes , pass.left )
	pass.left -= bytes
	passed := pass.step.passed_bytes.Add( bytes )
	importMax( &pass.step.live.DoneBytes , passed )
}

// finish is for the end of it. What is finished at a stop was not done.
func ( pass *importPass ) finish() {
	pass.mutex.Lock()
	defer pass.mutex.Unlock()
	if pass.finished { return }
	pass.finished = true
	if pass.step.live.IsStopping() || pass.step.isBroken() { return }
	pass.count( pass.left )
	passed := pass.step.passed_files.Add( 1 )
	importMax( &pass.step.live.DoneFiles , passed )
	pass.step.live.tell()
}

// importToRead is a file that can be opened.
type importToRead struct {
	pass     *importPass
	step     *importStep
	path     string
	id       *string
	size     *uint64
	modified *time.Time
}

func ( one *importToRead ) open() ( reading io.ReadCloser , err error ) {
	one.pass.open()
	if one.step.live.IsStopping() || one.step.isBroken() {
		one.pass.finish()
		err = errors.New( "the import was stopped" )
		return
	}
	one.step.live.reads( one.path )
	from , err := importPatiently( one.step , func() ( io.ReadCloser , error ) {
		return one.step.from.open( one.path , one.id , 0 , one.step.live )
	})
	if err != nil {
		one.step.fail( one.path , err.Error() )
		one.pass.finish()
		return
	}
	reading = &importReading{ pass: one.pass , step: one.step , path: one.path , id: one.id , size: one.size , modified: one.modified , from: from }
	return
}

// importReading is a file that is read. It is of one goroutine.
type importReading struct {
	pass     *importPass
	step     *importStep
	path     string
	id       *string
	size     *uint64
	modified *time.Time
	from     io.ReadCloser
	at       uint64
	tried    int
	ended    bool
	closed   bool
	// held is an error that came with bytes, which are given first.
	held error
}

func ( reading *importReading ) failed( problem string ) ( err error ) {
	reading.step.fail( reading.path , problem )
	err = errors.New( problem )
	return
}

// Read gives the file. One that is cut off is an error, never a short end.
func ( reading *importReading ) Read( into []byte ) ( count int , err error ) {
	if len( into ) == 0 { return }
	if reading.ended {
		err = io.EOF
		return
	}
	for {
		if reading.step.live.IsStopping() {
			err = errors.New( "the import was stopped" )
			return
		}
		var read_err error
		if reading.held != nil {
			read_err , reading.held = reading.held , nil
		} else {
			count , read_err = reading.from.Read( into )
			if count > 0 {
				reading.at += uint64( count )
				reading.pass.add( uint64( count ) )
				reading.step.read.Add( uint64( count ) )
				reading.step.live.didRead( uint64( count ) )
				if read_err != nil && read_err != io.EOF { reading.held = read_err }
				if read_err == io.EOF { reading.held = io.EOF }
				return
			}
		}
		if read_err == nil || read_err == io.EOF {
			if reading.size != nil && *reading.size != reading.at {
				err = reading.failed( "it changed while it was read" )
				return
			}
			reading.ended = true
			// A remote without dates can say the beginning of 1970.
			if reading.size == nil && reading.modified != nil && reading.modified.UnixMilli() > 0 {
				reading.step.sizes_mutex.Lock()
				_ , has := reading.step.sizes[ reading.path ]
				if len( reading.step.sizes ) < importMostSizes || has {
					reading.step.sizes[ reading.path ] = models.ImportSize{ Date: reading.modified.UnixMilli() , Size: reading.at }
				}
				reading.step.sizes_mutex.Unlock()
			}
			reading.step.in_a_row.Store( 0 )
			reading.step.live.Files.Add( 1 )
			err = io.EOF
			return
		}
		reading.tried++
		// Where the size is not known, the file is made anew each time.
		if reading.tried == importTries || ( reading.size == nil && reading.at > 0 ) {
			err = reading.failed( read_err.Error() )
			return
		}
		time.Sleep( time.Duration( reading.tried ) * time.Second )
		again , open_err := reading.step.from.open( reading.path , reading.id , reading.at , reading.step.live )
		if open_err != nil {
			err = reading.failed( open_err.Error() )
			return
		}
		reading.from.Close()
		reading.from = again
	}
}

// Close lets go of the file, and the step is done with it.
func ( reading *importReading ) Close() ( err error ) {
	if reading.closed { return }
	reading.closed = true
	err = reading.from.Close()
	reading.pass.finish()
	return
}

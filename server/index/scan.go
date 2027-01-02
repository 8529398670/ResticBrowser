package index

import (
	sha256 "crypto/sha256"
	hex "encoding/hex"
	errors "errors"
	fmt "fmt"
	math "math"
	slices "slices"
	strconv "strconv"
	strings "strings"
	atomic "sync/atomic"
	time "time"
	unicode "unicode"

	db "resticbrowser/server/db"
	names "resticbrowser/server/names"
	repo "resticbrowser/server/repo"
	restic "resticbrowser/third_party/restic/restic"
)

// Brings an index up to date with its repo.
//
// All new snapshots are walked together: a folder's tree is read once however
// many snapshots share it, and its record is written once.

// batch is how many rows are gathered before they are written.
const batch = 20_000

// Watch is what a running scan tells about itself, and how it is told to stop.
type Watch struct {
	Stop *atomic.Bool
	// Progress is called with the number of folders read so far.
	Progress func( uint64 )
}

// Outcome is what a scan changed.
type Outcome struct {
	Added   int
	Removed int
}

// Refresh adds the repo's new snapshots and removes the forgotten ones. A scan
// that was cut off goes on from the start of its snapshots, which changes
// nothing that was already written. It closes opened when it is done.
func Refresh( index *Index , opened *repo.Opened , watch *Watch ) ( outcome Outcome , err error ) {
	defer opened.Close()
	start := time.Now()
	found , err := opened.Snapshots()
	if err != nil { return }
	var known []Snapshot
	var totals Totals
	err = index.Store.Read( func( tx *db.Tx ) ( tx_err error ) {
		if known , tx_err = index.Snapshots( tx ) ; tx_err != nil { return }
		totals , tx_err = index.Totals( tx )
		return
	})
	if err != nil { return }
	var forgotten []Snapshot
	for _ , old := range known {
		if slices.ContainsFunc( found , func( new repo.Found ) ( same bool ) {
			same = new.ID == old.ID
			return
		}) == false {
			forgotten = append( forgotten , old )
		}
	}
	is_first := len( known ) == 0
	fresh , err := numberNew( index , known , found )
	if err != nil { return }
	if len( fresh ) == 0 && len( forgotten ) == 0 && ( totals.Finished || len( known ) == 0 ) { return }
	totals.Finished = false
	err = index.Store.Write( func( tx *db.Tx ) ( tx_err error ) {
		tx_err = tx.Put( db.BucketResticFacts , []byte( "totals" ) , totals )
		return
	})
	if err != nil { return }

	if len( forgotten ) > 0 {
		if err = forget( index , forgotten , watch ) ; err != nil { return }
	}
	if len( fresh ) > 0 {
		dated := slices.ContainsFunc( fresh , func( one numberedFound ) ( is bool ) {
			is = one.found.IsWindows
			return
		})
		trees , listings_err := opened.Listings( dated )
		if listings_err != nil {
			err = listings_err
			return
		}
		walk := &walk{ index: index , trees: trees , is_first: is_first , folders: map[ string ][]Child{} , watch: watch }
		var tops []treeState
		for _ , one := range fresh {
			tops = addTree( tops , one.found.Tree , RunsOne( one.number ) )
		}
		if _ , err = walk.folder( "/" , tops ) ; err != nil { return }
		if err = walk.write() ; err != nil { return }
		err = index.Store.Write( func( tx *db.Tx ) ( tx_err error ) {
			for _ , one := range fresh {
				record , get_err := get[ Snapshot ]( tx , db.BucketResticSnapshots , snapshotKey( one.number ) )
				if get_err != nil {
					tx_err = get_err
					return
				}
				if record == nil { continue }
				record.Ready = true
				if tx_err = tx.Put( db.BucketResticSnapshots , snapshotKey( one.number ) , *record ) ; tx_err != nil { return }
			}
			tx_err = fillTops( index , tx )
			return
		})
		if err != nil { return }
	}
	if err = finish( index , start , watch.Stop ) ; err != nil { return }
	outcome = Outcome{ Added: len( fresh ) , Removed: len( forgotten ) }
	return
}

// numberedFound is a snapshot of the repo with the number the index gave it.
type numberedFound struct {
	number uint32
	found  repo.Found
}

// numberNew gives each new snapshot its number, and answers all that still
// need a scan.
func numberNew( index *Index , known []Snapshot , found []repo.Found ) ( fresh []numberedFound , err error ) {
	err = index.Store.Write( func( tx *db.Tx ) ( tx_err error ) {
		fresh = nil
		for _ , snapshot := range found {
			at := slices.IndexFunc( known , func( old Snapshot ) ( same bool ) {
				same = old.ID == snapshot.ID
				return
			})
			switch {
			case at >= 0 && known[ at ].Ready:
			case at >= 0:
				fresh = append( fresh , numberedFound{ known[ at ].Number , snapshot } )
			default:
				next , next_err := tx.NextSequence( db.BucketResticSnapshots )
				if next_err != nil {
					tx_err = next_err
					return
				}
				if next > math.MaxUint32 {
					tx_err = fmt.Errorf( "out of range integral type conversion attempted" )
					return
				}
				number := uint32( next )
				record := Snapshot{
					Number: number ,
					ID: snapshot.ID ,
					Time: snapshot.Time ,
					Host: snapshot.Host ,
					User: snapshot.User ,
					Tags: slices.Clone( snapshot.Tags ) ,
					Paths: slices.Clone( snapshot.Paths ) ,
					Tops: nil ,
					Size: snapshot.Size ,
					Ready: false ,
				}
				if tx_err = tx.Put( db.BucketResticSnapshots , snapshotKey( number ) , record ) ; tx_err != nil { return }
				fresh = append( fresh , numberedFound{ number , snapshot } )
			}
		}
		return
	})
	return
}

// treeState is a tree, and the snapshots that have a folder in that state.
type treeState struct {
	id   restic.ID
	runs Runs
}

func addTree( trees []treeState , id restic.ID , runs Runs ) ( more []treeState ) {
	more = trees
	for at := range more {
		if more[ at ].id == id {
			more[ at ].runs.Add( runs )
			return
		}
	}
	more = append( more , treeState{ id: id , runs: runs.Clone() } )
	return
}

// sum is what a folder's tree comes to, with everything below it.
type sum struct {
	content string
	look    string
	size    uint64
	files   uint64
}

type walk struct {
	index *Index
	trees *repo.Listings
	// is_first says nothing is in the index yet, so nothing has to be read back.
	is_first bool
	folders  map[ string ][]Child
	places   []contentPlace
	waiting  int
	read     uint64
	watch    *Watch
}

// contentPlace is a place a content is at.
type contentPlace struct {
	content string
	place   place
}

// entryOf is one node of a folder in one state: a folder to go into, or a
// version of a file.
type entryOf struct {
	name     string
	is_folder bool
	tree     restic.ID
	modified *int64
	created  *int64
	version  Version
}

// folder walks a folder in every state the new snapshots have it in, and
// answers what each state comes to, in the order of states.
func ( walking *walk ) folder( path string , states []treeState ) ( answer []sum , err error ) {
	if walking.watch.Stop.Load() {
		err = errors.New( "the scan was stopped" )
		return
	}
	children := map[ rowKey ]*Child{}
	child_of := func( name string , is_folder bool ) ( child *Child ) {
		key := rowKey{ name , is_folder }
		if children[ key ] == nil { children[ key ] = &Child{ Name: name , Versions: []Version{} } }
		child = children[ key ]
		return
	}
	// Each folder inside: its trees, and which state has which.
	inside := map[ string ][]treeState{}
	entries := make( [][]entryOf , 0 , len( states ) )
	for _ , state := range states {
		var own []entryOf
		listed , read_err := walking.trees.Read( state.id )
		if read_err != nil {
			err = read_err
			return
		}
		for _ , item := range listed {
			node := item.Node
			name := names.ToText( node.Name )
			// Nothing real has such a name, and a path could not hold it.
			if name == "" || name == "." || name == ".." || strings.Contains( name , "/" ) { continue }
			var modified *int64
			if node.ModTime.IsZero() == false {
				millis := node.ModTime.UnixMilli()
				modified = &millis
			}
			if node.Subtree != nil {
				inside[ name ] = addTree( inside[ name ] , *node.Subtree , state.runs )
				own = append( own , entryOf{ name: name , is_folder: true , tree: *node.Subtree , modified: modified , created: item.Created } )
				continue
			}
			kind := KindOther
			switch node.Type {
			case restic.NodeTypeFile:
				kind = KindFile
			case restic.NodeTypeSymlink:
				kind = KindLink
			}
			var content *string
			if len( node.Content ) > 0 {
				hash := sha256.New()
				for _ , id := range node.Content { hash.Write( []byte( id.String() ) ) }
				text := hex.EncodeToString( hash.Sum( nil )[ :16 ] )
				content = &text
			}
			var target *string
			if kind == KindLink {
				text := names.ToText( node.LinkTarget )
				target = &text
			}
			var size uint64
			if kind == KindFile { size = node.Size }
			version := Version{
				Runs: state.runs.Clone() ,
				Kind: kind ,
				Size: size ,
				Modified: modified ,
				Created: item.Created ,
				Content: content ,
				Target: target ,
			}
			own = append( own , entryOf{ name: name , version: version } )
			child_of( name , false ).Add( version )
		}
		slices.SortStableFunc( own , func( a entryOf , b entryOf ) ( order int ) {
			order = strings.Compare( a.name , b.name )
			return
		})
		entries = append( entries , own )
	}
	walking.read++
	if walking.read % 200 == 0 && walking.watch.Progress != nil {
		walking.watch.Progress( walking.read )
	}

	type below struct {
		name string
		id   restic.ID
	}
	sums := map[ below ]sum{}
	inside_names := make( []string , 0 , len( inside ) )
	for name := range inside { inside_names = append( inside_names , name ) }
	slices.Sort( inside_names )
	for _ , name := range inside_names {
		trees := inside[ name ]
		done , folder_err := walking.folder( Join( path , name ) , trees )
		if folder_err != nil {
			err = folder_err
			return
		}
		for at , tree := range trees {
			sums[ below{ name , tree.id } ] = done[ at ]
		}
	}

	answer = make( []sum , 0 , len( states ) )
	for at , own := range entries {
		runs := states[ at ].runs
		content := sha256.New()
		look := sha256.New()
		var size , files uint64
		for _ , entry := range own {
			version := entry.version
			if entry.is_folder {
				found := sums[ below{ entry.name , entry.tree } ]
				content_text , look_text , count := found.content , found.look , found.files
				version = Version{
					Runs: runs.Clone() ,
					Kind: KindFolder ,
					Size: found.size ,
					Modified: entry.modified ,
					Created: entry.created ,
					Content: &content_text ,
					Look: &look_text ,
					Files: &count ,
				}
				child_of( entry.name , true ).Add( version )
			}
			size += version.Size
			if version.Files != nil {
				files += *version.Files
			} else if version.Kind == KindFile {
				files++
			}
			common := version.Kind.debugName() + "\x00" + entry.name + "\x00" + strconv.FormatUint( version.Size , 10 ) + "\x00" + debugOptionText( version.Target ) + "\x00"
			content.Write( []byte( common ) )
			if version.Content != nil { content.Write( []byte( *version.Content ) ) }
			content.Write( []byte{ 0 } )
			look.Write( []byte( common ) )
			if version.Look != nil {
				look.Write( []byte( *version.Look ) )
			} else if version.Modified == nil {
				look.Write( []byte( "None" ) )
			} else {
				look.Write( []byte( "Some(" + strconv.FormatInt( floorDiv( *version.Modified , 1000 ) , 10 ) + ")" ) )
			}
			look.Write( []byte{ 0 } )
		}
		answer = append( answer , sum{
			content: hex.EncodeToString( content.Sum( nil )[ :16 ] ) ,
			look: hex.EncodeToString( look.Sum( nil )[ :16 ] ) ,
			size: size ,
			files: files ,
		})
	}
	keys := make( []rowKey , 0 , len( children ) )
	for key := range children { keys = append( keys , key ) }
	slices.SortFunc( keys , compareRowKeys )
	ordered := make( []Child , 0 , len( keys ) )
	for _ , key := range keys { ordered = append( ordered , *children[ key ] ) }
	err = walking.keep( path , ordered )
	return
}

func ( walking *walk ) keep( path string , children []Child ) ( err error ) {
	walking.waiting += len( children ) + 1
	for _ , child := range children {
		for _ , version := range child.Versions {
			if version.Kind != KindFile || version.Content == nil { continue }
			walking.places = append( walking.places , contentPlace{
				content: *version.Content ,
				place: place{ Path: Join( path , child.Name ) , Size: version.Size , Runs: version.Runs.Clone() } ,
			})
		}
	}
	walking.folders[ path ] = children
	if walking.waiting >= batch { err = walking.write() }
	return
}

// write stores what has been gathered, in one transaction.
func ( walking *walk ) write() ( err error ) {
	folders := walking.folders
	places := walking.places
	walking.folders = map[ string ][]Child{}
	walking.places = nil
	walking.waiting = 0
	index := walking.index
	paths := make( []string , 0 , len( folders ) )
	for path := range folders { paths = append( paths , path ) }
	slices.Sort( paths )
	err = index.Store.Write( func( tx *db.Tx ) ( tx_err error ) {
		for _ , path := range paths {
			merged := folders[ path ]
			if walking.is_first == false {
				old , folder_err := index.Folder( tx , path )
				if folder_err != nil {
					tx_err = folder_err
					return
				}
				merged = mergeChildren( old , merged )
			}
			if tx_err = index.putFolder( tx , path , merged ) ; tx_err != nil { return }
		}
		for _ , each := range places {
			if tx_err = putPlace( index , tx , each.content , each.place ) ; tx_err != nil { return }
		}
		return
	})
	return
}

// mergeChildren puts the new children into the old ones, by name, a file
// before a folder of that name.
func mergeChildren( old []Child , fresh []Child ) ( merged []Child ) {
	all := map[ rowKey ]*Child{}
	for at := range old {
		all[ rowKey{ old[ at ].Name , old[ at ].IsFolder() } ] = &old[ at ]
	}
	for _ , child := range fresh {
		key := rowKey{ child.Name , child.IsFolder() }
		if own := all[ key ] ; own != nil {
			for _ , version := range child.Versions { own.Add( version ) }
			continue
		}
		added := child
		all[ key ] = &added
	}
	merged = make( []Child , 0 , len( all ) )
	for _ , key := range sortedKeys( all ) {
		merged = append( merged , *all[ key ] )
	}
	return
}

// putPlace makes one record for each content and path: a file that is everywhere
// does not make one record grow without end.
func putPlace( index *Index , tx *db.Tx , content string , own place ) ( err error ) {
	key , err := hex.DecodeString( content )
	if err != nil { return }
	key = append( key , index.key( own.Path )... )
	old , err := get[ place ]( tx , db.BucketResticContent , key )
	if err != nil { return }
	if old != nil { own.Runs.Add( old.Runs ) }
	err = tx.Put( db.BucketResticContent , key , own )
	return
}

// forget takes the forgotten snapshots out of every record.
func forget( index *Index , forgotten []Snapshot , watch *Watch ) ( err error ) {
	is_kept := func( number uint32 ) ( kept bool ) {
		kept = slices.ContainsFunc( forgotten , func( snapshot Snapshot ) ( same bool ) {
			same = snapshot.Number == number
			return
		}) == false
		return
	}
	// Hidden first, so nobody sees half of one.
	err = index.Store.Write( func( tx *db.Tx ) ( tx_err error ) {
		for _ , snapshot := range forgotten {
			hidden := snapshot
			hidden.Ready = false
			if tx_err = tx.Put( db.BucketResticSnapshots , snapshotKey( snapshot.Number ) , hidden ) ; tx_err != nil { return }
		}
		return
	})
	if err != nil { return }
	for first := 0; first <= 255; first++ {
		if watch.Stop.Load() {
			err = errStopped
			return
		}
		err = index.Store.Write( func( tx *db.Tx ) ( tx_err error ) {
			// By folder, because taking children out can leave fewer parts.
			parts , tx_err := entriesFrom[ folderPart ]( tx , db.BucketResticFolders , []byte{ byte( first ) } )
			if tx_err != nil { return }
			folders := map[ string ][]Child{}
			for _ , part := range parts {
				folders[ part.Value.Path ] = append( folders[ part.Value.Path ] , part.Value.Children... )
			}
			paths := make( []string , 0 , len( folders ) )
			for path := range folders { paths = append( paths , path ) }
			slices.Sort( paths )
			for _ , path := range paths {
				children := folders[ path ]
				for at := range children {
					versions := children[ at ].Versions[ :0 ]
					for _ , version := range children[ at ].Versions {
						version.Runs.Keep( is_kept )
						if version.Runs.IsEmpty() == false { versions = append( versions , version ) }
					}
					children[ at ].Versions = versions
				}
				children = slices.DeleteFunc( children , func( child Child ) ( empty bool ) {
					empty = len( child.Versions ) == 0
					return
				})
				if tx_err = index.putFolder( tx , path , children ) ; tx_err != nil { return }
			}
			rows , tx_err := entriesFrom[ place ]( tx , db.BucketResticContent , []byte{ byte( first ) } )
			if tx_err != nil { return }
			for _ , row := range rows {
				own := row.Value
				before := own.Runs.Clone()
				own.Runs.Keep( is_kept )
				if own.Runs.IsEmpty() {
					tx_err = tx.Delete( db.BucketResticContent , row.Key )
				} else if own.Runs.Equal( before ) == false {
					tx_err = tx.Put( db.BucketResticContent , row.Key , own )
				}
				if tx_err != nil { return }
			}
			return
		})
		if err != nil { return }
	}
	err = index.Store.Write( func( tx *db.Tx ) ( tx_err error ) {
		for _ , snapshot := range forgotten {
			if tx_err = tx.Delete( db.BucketResticSnapshots , snapshotKey( snapshot.Number ) ) ; tx_err != nil { return }
		}
		return
	})
	return
}

// debugOptionText is an optional text as Rust's Debug writes it: None, or
// Some("...") with the text escaped.
func debugOptionText( text *string ) ( written string ) {
	if text == nil {
		written = "None"
		return
	}
	written = "Some(" + debugText( *text ) + ")"
	return
}

// debugText is a text as Rust's Debug for str writes it: in double quotes,
// with quotes, backslashes and control characters escaped, and marks that
// join the character before them, and what cannot be printed, as \u{...}.
func debugText( text string ) ( written string ) {
	var out strings.Builder
	out.WriteByte( '"' )
	for _ , char := range text {
		switch {
		case char == 0:
			out.WriteString( "\\0" )
		case char == '\t':
			out.WriteString( "\\t" )
		case char == '\r':
			out.WriteString( "\\r" )
		case char == '\n':
			out.WriteString( "\\n" )
		case char == '\\':
			out.WriteString( "\\\\" )
		case char == '"':
			out.WriteString( "\\\"" )
		case isGraphemeExtend( char ) || unicode.IsPrint( char ) == false:
			out.WriteString( "\\u{" + strconv.FormatInt( int64( char ) , 16 ) + "}" )
		default:
			out.WriteRune( char )
		}
	}
	out.WriteByte( '"' )
	written = out.String()
	return
}

func isGraphemeExtend( char rune ) ( result bool ) {
	result = char == '\u200C' || unicode.In( char , unicode.Mn , unicode.Me )
	return
}

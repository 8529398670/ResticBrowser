package index

import (
	slices "slices"
	strings "strings"
	time "time"

	db "resticbrowser/server/db"
	refusal "resticbrowser/server/refusal"
)

// Answers what a page asks, from the indexes of one repo or several at once.
//
// A page asks for a shown path. With PathsBackup that starts at the folder that
// was backed up, so repos made on different computers line up; with PathsFull
// it is the real path.

// MostMatches is how many matches a search looks for.
const MostMatches = 2000

// lookInto is how many folders are looked into to see whether a gone folder
// only moved.
const lookInto = 500
const mostCopies = 200

// View is which snapshots a page shows and how it treats moved files.
type View int

const (
	ViewMerged View = iota
	ViewMoved
	ViewNewest
	ViewPoint
)

// Paths is whether a page's paths are the real ones or start at the backed-up
// folder.
type Paths int

const (
	PathsFull Paths = iota
	PathsBackup
)

// Ask is what a page wants to see.
type Ask struct {
	View  View
	Paths Paths
	// At is, for ViewPoint, milliseconds since 1970.
	At          int64
	HideMissing bool
}

// Source is one repo to look in.
type Source struct {
	Name  string
	Index *Index
}

// Row is one file or folder.
type Row struct {
	// Path is where it is in the tree that was asked for.
	Path string `json:"path"`
	Name string `json:"name"`
	// Kind is folder, file, link or other.
	Kind string `json:"kind"`
	// Snapshots is how many snapshots hold it.
	Snapshots uint64 `json:"snapshots"`
	// Versions is how many different contents it had.
	Versions  uint64 `json:"versions"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
	// Modified is the newest version's own date.
	Modified *time.Time `json:"modified"`
	// Created is when the file was created. Only backups made on Windows have it.
	Created *time.Time `json:"created"`
	// Size is the newest version's size in bytes. A folder's is the total of its files.
	Size uint64 `json:"size"`
	// Files is how many files a folder holds, in its newest version.
	Files *uint64 `json:"files"`
	// Missing says it is not in the latest snapshot of its files.
	Missing bool `json:"missing"`
	// Repos are the repos that hold it.
	Repos []string `json:"repos"`
	// MovedFrom is how many other places it was at before, in the moved view.
	MovedFrom uint64 `json:"moved_from"`
	// Newest is where its newest version is, to download it.
	Newest Pick `json:"newest"`
}

// Pick is one version in one snapshot.
type Pick struct {
	Repo string `json:"repo"`
	// Snapshot is the snapshot's id.
	Snapshot string `json:"snapshot"`
	// Path is the real path in the snapshot.
	Path string `json:"path"`
}

// VersionRow is one version of a path.
type VersionRow struct {
	Repo string `json:"repo"`
	// Path is the real path it had.
	Path     string     `json:"path"`
	Kind     string     `json:"kind"`
	Size     uint64     `json:"size"`
	Files    *uint64    `json:"files"`
	Modified *time.Time `json:"modified"`
	// Created is when the file was created. Only backups made on Windows have it.
	Created *time.Time `json:"created"`
	// Snapshots are the ids of the snapshots that hold this version, oldest first.
	Snapshots []string  `json:"snapshots"`
	LastSeen  time.Time `json:"last_seen"`
	// Content: versions with the same number have the same content.
	Content uint64 `json:"content"`
	// Likely says the content could not be compared, because each repo cuts big
	// files its own way: the size and the date are the same, so it is likely the
	// same.
	Likely bool `json:"likely"`
	// Target is where a link points.
	Target *string `json:"target"`
}

// Copy is another place with the same content.
type Copy struct {
	Repo string `json:"repo"`
	Path string `json:"path"`
	Size uint64 `json:"size"`
	// Current says it is in the latest snapshot there.
	Current bool `json:"current"`
	// Likely says only the name, the size and the date are the same.
	Likely bool `json:"likely"`
}

// Difference is one path that differs between two snapshots.
type Difference struct {
	Path string `json:"path"`
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Status is added, removed, changed, or likely_same when the repos cut the
	// file differently and only its size and date could be compared.
	Status         string     `json:"status"`
	SizeBefore     *uint64    `json:"size_before"`
	SizeAfter      *uint64    `json:"size_after"`
	ModifiedBefore *time.Time `json:"modified_before"`
	ModifiedAfter  *time.Time `json:"modified_after"`
	// Before is where it is in the first snapshot, to download it.
	Before *Pick `json:"before"`
	// After is where it is in the second snapshot, to download it.
	After *Pick `json:"after"`
}

// The earliest and latest moment a time can have, in milliseconds: the range
// of the time type of the Rust server.
const (
	earliest_ms int64 = -377705023201 * 1000
	latest_ms   int64 = 253402207200*1000 + 999
)

// TimeOf is a moment from milliseconds since 1970, in UTC. One that is out of
// range is 1970.
func TimeOf( ms int64 ) ( moment time.Time ) {
	if ms < earliest_ms || ms > latest_ms {
		ms = 0
	}
	moment = time.UnixMilli( ms ).UTC()
	return
}

func timeOrNil( ms *int64 ) ( moment *time.Time ) {
	if ms == nil { return }
	at := TimeOf( *ms )
	moment = &at
	return
}

func kindName( kind Kind ) ( name string ) {
	switch kind {
	case KindFolder:
		name = "folder"
	case KindFile:
		name = "file"
	case KindLink:
		name = "link"
	default:
		name = "other"
	}
	return
}

// eye is one repo in a fixed moment, seen through a view.
type eye struct {
	name  string
	index *Index
	tx    *db.Tx
	// shown are the snapshots the view shows, by number.
	shown map[ uint32 ]Snapshot
	// current are the ones a file has to be in not to be missing.
	current map[ uint32 ]bool
	// tops are the backed-up folders of the shown snapshots, in order.
	tops []string
	// read are the folders already read: a search asks for one many times.
	read map[ string ][]Child
}

// state is a version somewhere, as a view shows it.
type state struct {
	eye     int
	path    string
	version Version
	// last is when it was last seen.
	last  int64
	first int64
}

func ( one *eye ) folder( path string ) ( children []Child , err error ) {
	if known , found := one.read[ path ] ; found {
		children = known
		return
	}
	all , err := one.index.Folder( one.tx , path )
	if err != nil { return }
	for _ , child := range all {
		kept := child.Versions[ :0 ]
		for _ , version := range child.Versions {
			version.Runs.Keep( func( number uint32 ) ( shown bool ) {
				_ , shown = one.shown[ number ]
				return
			})
			if version.Runs.IsEmpty() == false {
				kept = append( kept , version )
			}
		}
		child.Versions = kept
		if len( kept ) > 0 {
			children = append( children , child )
		}
	}
	one.read[ path ] = children
	return
}

func ( one *eye ) at( path string , is_folder bool ) ( found *Child , err error ) {
	folder , name , ok := Split( path )
	if ok == false { return }
	children , err := one.folder( folder )
	if err != nil { return }
	for _ , child := range children {
		if child.Name == name && child.IsFolder() == is_folder {
			own := child
			found = &own
			return
		}
	}
	return
}

func ( one *eye ) isCurrent( child Child ) ( result bool ) {
	for _ , version := range child.Versions {
		if one.holdsCurrent( version ) {
			result = true
			return
		}
	}
	return
}

func ( one *eye ) holdsCurrent( version Version ) ( result bool ) {
	result = version.Runs.Any( func( number uint32 ) ( is bool ) {
		is = one.current[ number ]
		return
	})
	return
}

// real is the real paths a shown path stands for here.
func ( one *eye ) real( shown string , paths Paths ) ( found []string ) {
	if paths == PathsFull {
		found = []string{ shown }
		return
	}
	rest := strings.TrimLeft( shown , "/" )
	first , below , has_below := strings.Cut( rest , "/" )
	for _ , top := range one.tops {
		_ , name , ok := Split( top )
		switch {
		case ok == false:
			found = append( found , shown )
		case name == first:
			if has_below {
				found = append( found , Join( top , below ) )
			} else {
				found = append( found , top )
			}
		}
	}
	return
}

// shownAt is the path a real one is shown at.
func ( one *eye ) shownAt( real string , paths Paths ) ( shown string , ok bool ) {
	if paths == PathsFull {
		shown , ok = real , true
		return
	}
	var top string
	for _ , candidate := range one.tops {
		matches := candidate == "/" || real == candidate ||
			( strings.HasPrefix( real , candidate ) && strings.HasPrefix( real[ len( candidate ): ] , "/" ) )
		// The last of equally long ones, as max_by_key does.
		if matches && ( ok == false || len( candidate ) >= len( top ) ) {
			top , ok = candidate , true
		}
	}
	if ok == false { return }
	_ , name , named := Split( top )
	if named == false {
		shown = real
		return
	}
	shown = "/" + name + real[ len( top ): ]
	return
}

// placed is a child with its real path.
type placed struct {
	path  string
	child Child
}

// inside is the children of a shown folder, each with its real path.
func ( one *eye ) inside( shown string , paths Paths ) ( found []placed , err error ) {
	if paths == PathsBackup && shown == "/" {
		for _ , top := range one.tops {
			if top == "/" {
				children , folder_err := one.folder( "/" )
				if folder_err != nil {
					err = folder_err
					return
				}
				for _ , child := range children {
					found = append( found , placed{ Join( "/" , child.Name ) , child } )
				}
				continue
			}
			for _ , is_folder := range []bool{ true , false } {
				child , at_err := one.at( top , is_folder )
				if at_err != nil {
					err = at_err
					return
				}
				if child != nil { found = append( found , placed{ top , *child } ) }
			}
		}
		return
	}
	for _ , folder := range one.real( shown , paths ) {
		children , folder_err := one.folder( folder )
		if folder_err != nil {
			err = folder_err
			return
		}
		for _ , child := range children {
			found = append( found , placed{ Join( folder , child.Name ) , child } )
		}
	}
	return
}

// onlyMoved says whether everything in a gone folder is somewhere else now.
func ( one *eye ) onlyMoved( path string , left *int ) ( result bool , err error ) {
	if *left == 0 { return }
	*left--
	children , err := one.folder( path )
	if err != nil { return }
	for _ , child := range children {
		own := Join( path , child.Name )
		var moved bool
		if child.IsFolder() {
			if moved , err = one.onlyMoved( own , left ) ; err != nil { return }
		} else {
			record , moved_err := one.index.Moved( one.tx , own )
			if moved_err != nil {
				err = moved_err
				return
			}
			moved = record != nil && record.To != nil
		}
		if moved == false { return }
	}
	result = true
	return
}

func ( one *eye ) states( at int , path string , child Child ) ( found []state ) {
	for _ , version := range child.Versions {
		var first , last int64
		seen := false
		for number := range version.Runs.All() {
			snapshot , ok := one.shown[ number ]
			if ok == false { continue }
			if seen == false || snapshot.Time < first { first = snapshot.Time }
			if seen == false || snapshot.Time > last { last = snapshot.Time }
			seen = true
		}
		if seen == false { continue }
		found = append( found , state{ eye: at , path: path , version: version , first: first , last: last } )
	}
	return
}

// lastHolding is the last snapshot that holds a version.
func ( one *eye ) lastHolding( version Version ) ( found *Snapshot ) {
	for number := range version.Runs.All() {
		snapshot , ok := one.shown[ number ]
		if ok == false { continue }
		if found == nil || snapshot.Time > found.Time || ( snapshot.Time == found.Time && snapshot.Number > found.Number ) {
			own := snapshot
			found = &own
		}
	}
	return
}

// outermost is the backed-up folders, without those inside another one: they
// show there. Sorted, and each once.
func outermost( paths []string ) ( tops []string ) {
	all := map[ string ]bool{}
	for _ , path := range paths {
		if strings.HasPrefix( path , "/" ) == false { continue }
		if len( path ) > 1 { path = strings.TrimRight( path , "/" ) }
		all[ path ] = true
	}
	is_inside := func( path string ) ( inside bool ) {
		if path == "/" { return }
		for end := 0; end < len( path ); end++ {
			if path[ end ] != '/' { continue }
			above := path[ :end ]
			if end == 0 { above = "/" }
			if all[ above ] {
				inside = true
				return
			}
		}
		return
	}
	tops = []string{}
	for path := range all {
		if is_inside( path ) == false { tops = append( tops , path ) }
	}
	slices.Sort( tops )
	return
}

// choosing says which snapshots of a source are shown and which are current.
type choosing func( at int , snapshots []Snapshot ) ( shown []uint32 , current []uint32 )

// look runs work with every source open at one moment.
func look[ R any ]( sources []Source , choose choosing , work func( eyes []*eye ) ( R , error ) ) ( result R , err error ) {
	var open func( eyes []*eye ) error
	open = func( eyes []*eye ) ( open_err error ) {
		at := len( eyes )
		if at >= len( sources ) {
			result , open_err = work( eyes )
			return
		}
		source := sources[ at ]
		build := func( tx *db.Tx ) ( tx_err error ) {
			snapshots , tx_err := source.Index.Snapshots( tx )
			if tx_err != nil { return }
			wanted , current := choose( at , snapshots )
			is_wanted := map[ uint32 ]bool{}
			for _ , number := range wanted { is_wanted[ number ] = true }
			shown := map[ uint32 ]Snapshot{}
			var tops []string
			for _ , snapshot := range snapshots {
				if snapshot.Ready && is_wanted[ snapshot.Number ] {
					shown[ snapshot.Number ] = snapshot
				}
			}
			for _ , snapshot := range snapshots {
				if _ , ok := shown[ snapshot.Number ] ; ok {
					tops = append( tops , snapshot.Tops... )
				}
			}
			is_current := map[ uint32 ]bool{}
			for _ , number := range current { is_current[ number ] = true }
			more := make( []*eye , 0 , at + 1 )
			more = append( more , eyes... )
			more = append( more , &eye{
				name: source.Name , index: source.Index , tx: tx , shown: shown , current: is_current ,
				tops: outermost( tops ) , read: map[ string ][]Child{} ,
			})
			tx_err = open( more )
			return
		}
		// One index twice is read in one transaction: a second one inside the
		// first would wait for a writer that waits for the first.
		for _ , earlier := range eyes {
			if earlier.index == source.Index {
				open_err = build( earlier.tx )
				return
			}
		}
		open_err = source.Index.Store.Read( build )
		return
	}
	err = open( nil )
	return
}

func see[ R any ]( sources []Source , ask *Ask , work func( eyes []*eye ) ( R , error ) ) ( result R , err error ) {
	choose := func( _ int , snapshots []Snapshot ) ( shown []uint32 , current []uint32 ) {
		at := int64( 1 << 63 - 1 )
		if ask.View == ViewPoint { at = ask.At }
		current = Latest( snapshots , at )
		if ask.View == ViewPoint {
			shown = current
			return
		}
		for _ , snapshot := range snapshots {
			shown = append( shown , snapshot.Number )
		}
		return
	}
	result , err = look( sources , choose , work )
	return
}

type match int

const (
	matchSame match = iota
	matchLikely
	matchDifferent
)

// seconds is the date of a version in whole seconds.
func seconds( version Version ) ( whole *int64 ) {
	if version.Modified == nil { return }
	floor := floorDiv( *version.Modified , 1000 )
	whole = &floor
	return
}

// floorDiv is div_euclid for a positive divisor.
func floorDiv( a int64 , b int64 ) ( quotient int64 ) {
	quotient = a / b
	if a % b < 0 { quotient-- }
	return
}

func compare( a state , b state ) ( result match ) {
	one , other := a.version , b.version
	if one.Kind != other.Kind || one.Size != other.Size || equalText( one.Target , other.Target ) == false {
		result = matchDifferent
		return
	}
	if equalText( one.Content , other.Content ) {
		result = matchSame
		return
	}
	var looks_same bool
	if one.Kind == KindFolder {
		looks_same = one.Look != nil && equalText( one.Look , other.Look )
	} else {
		looks_same = one.Size >= NeverCut && one.Modified != nil && equalMillis( seconds( one ) , seconds( other ) )
	}
	if a.eye != b.eye && looks_same {
		result = matchLikely
		return
	}
	result = matchDifferent
	return
}

// numbered is the number a content got, and whether it is only likely the same.
type numbered struct {
	number uint64
	likely bool
}

// numberContents numbers the contents of states, and marks the ones only likely
// the same.
func numberContents( states []state ) ( numbers []numbered ) {
	var firsts []int
	numbers = make( []numbered , 0 , len( states ) )
	for at , one := range states {
		find := func( wanted match ) ( position int ) {
			position = -1
			for where , first := range firsts {
				if compare( states[ first ] , one ) == wanted {
					position = where
					return
				}
			}
			return
		}
		if same := find( matchSame ) ; same >= 0 {
			numbers = append( numbers , numbered{ uint64( same ) , false } )
			continue
		}
		if likely := find( matchLikely ) ; likely >= 0 {
			numbers = append( numbers , numbered{ uint64( likely ) , true } )
			continue
		}
		firsts = append( firsts , at )
		numbers = append( numbers , numbered{ uint64( len( firsts ) - 1 ) , false } )
	}
	return
}

// compareMillis orders optional dates, none first.
func compareMillis( a *int64 , b *int64 ) ( order int ) {
	switch {
	case a == nil && b == nil:
	case a == nil:
		order = -1
	case b == nil:
		order = 1
	case *a < *b:
		order = -1
	case *a > *b:
		order = 1
	}
	return
}

// compareStates orders by when it was last seen, then by its date.
func compareStates( a state , b state ) ( order int ) {
	switch {
	case a.last < b.last:
		order = -1
	case a.last > b.last:
		order = 1
	default:
		order = compareMillis( a.version.Modified , b.version.Modified )
	}
	return
}

// newest is the state seen last. Of equal ones the last wins, as max_by_key does.
func newest( states []state ) ( found *state ) {
	for at := range states {
		if found == nil || compareStates( states[ at ] , *found ) >= 0 {
			found = &states[ at ]
		}
	}
	return
}

// created is the newest version's creation date, or that of the last one that
// has any.
func created( states []state , newest *state ) ( found *int64 ) {
	if newest.version.Created != nil {
		found = newest.version.Created
		return
	}
	var dated *state
	for at := range states {
		if states[ at ].version.Created == nil { continue }
		if dated == nil || compareStates( states[ at ] , *dated ) >= 0 {
			dated = &states[ at ]
		}
	}
	if dated != nil { found = dated.version.Created }
	return
}

func pick( eyes []*eye , one state ) ( picked Pick ) {
	seen := eyes[ one.eye ]
	picked = Pick{ Repo: seen.name , Path: one.path }
	if snapshot := seen.lastHolding( one.version ) ; snapshot != nil {
		picked.Snapshot = snapshot.ID
	}
	return
}

// gathered is everything that goes into one row.
type gathered struct {
	states    []state
	movedFrom uint64
}

// gather adds one repo's file or folder to its row, the way the view wants it.
func gather( eyes []*eye , at int , ask *Ask , path string , child Child , into *gathered ) ( err error ) {
	seen := eyes[ at ]
	if ask.View == ViewMoved {
		if child.IsFolder() {
			left := lookInto
			if seen.isCurrent( child ) == false {
				only , only_err := seen.onlyMoved( path , &left )
				if only_err != nil {
					err = only_err
					return
				}
				if only { return }
			}
		} else {
			moved , moved_err := seen.index.Moved( seen.tx , path )
			if moved_err != nil {
				err = moved_err
				return
			}
			if moved != nil {
				if moved.To != nil { return }
				for _ , from := range moved.From {
					before , at_err := seen.at( from , false )
					if at_err != nil {
						err = at_err
						return
					}
					if before != nil {
						into.states = append( into.states , seen.states( at , from , *before )... )
						into.movedFrom++
					}
				}
			}
		}
	}
	into.states = append( into.states , seen.states( at , path , child )... )
	return
}

func makeRow( eyes []*eye , path string , name string , from gathered ) ( found *Row ) {
	states := from.states
	top := newest( states )
	if top == nil { return }
	held := map[ [ 2 ]uint32 ]bool{}
	for _ , one := range states {
		for number := range one.version.Runs.All() {
			held[ [ 2 ]uint32{ uint32( one.eye ) , number } ] = true
		}
	}
	contents := numberContents( states )
	distinct := map[ uint64 ]bool{}
	for _ , content := range contents { distinct[ content.number ] = true }
	repos_at := map[ int ]bool{}
	for _ , one := range states { repos_at[ one.eye ] = true }
	order := make( []int , 0 , len( repos_at ) )
	for at := range repos_at { order = append( order , at ) }
	slices.Sort( order )
	repos := make( []string , 0 , len( order ) )
	for _ , at := range order { repos = append( repos , eyes[ at ].name ) }
	first := states[ 0 ].first
	missing := true
	for _ , one := range states {
		first = min( first , one.first )
		if eyes[ one.eye ].holdsCurrent( one.version ) { missing = false }
	}
	found = &Row{
		Path: path ,
		Name: name ,
		Kind: kindName( top.version.Kind ) ,
		Snapshots: uint64( len( held ) ) ,
		Versions: uint64( len( distinct ) ) ,
		FirstSeen: TimeOf( first ) ,
		LastSeen: TimeOf( top.last ) ,
		Modified: timeOrNil( top.version.Modified ) ,
		Created: timeOrNil( created( states , top ) ) ,
		Size: top.version.Size ,
		Files: top.version.Files ,
		Missing: missing ,
		Repos: repos ,
		MovedFrom: from.movedFrom ,
		Newest: pick( eyes , *top ) ,
	}
	return
}

// rowKey is how rows are told apart and ordered: by name, a file before a
// folder of that name.
type rowKey struct {
	name      string
	is_folder bool
}

func compareRowKeys( a rowKey , b rowKey ) ( order int ) {
	if order = strings.Compare( a.name , b.name ) ; order != 0 { return }
	switch {
	case a.is_folder == b.is_folder:
	case a.is_folder:
		order = 1
	default:
		order = -1
	}
	return
}

// sortedKeys is the keys of a map of rows, in order.
func sortedKeys[ V any ]( rows map[ rowKey ]V ) ( keys []rowKey ) {
	keys = make( []rowKey , 0 , len( rows ) )
	for key := range rows { keys = append( keys , key ) }
	slices.SortFunc( keys , compareRowKeys )
	return
}

// Tree is what a shown folder holds.
func Tree( sources []Source , ask *Ask , folder string ) ( rows []Row , err error ) {
	rows , err = see( sources , ask , func( eyes []*eye ) ( found []Row , see_err error ) {
		found = []Row{}
		by := map[ rowKey ]*gathered{}
		for at , one := range eyes {
			children , inside_err := one.inside( folder , ask.Paths )
			if inside_err != nil {
				see_err = inside_err
				return
			}
			for _ , child := range children {
				key := rowKey{ child.child.Name , child.child.IsFolder() }
				if by[ key ] == nil { by[ key ] = &gathered{} }
				if see_err = gather( eyes , at , ask , child.path , child.child , by[ key ] ) ; see_err != nil { return }
			}
		}
		for _ , key := range sortedKeys( by ) {
			row := makeRow( eyes , Join( folder , key.name ) , key.name , *by[ key ] )
			if row == nil || ( ask.HideMissing && row.Missing ) { continue }
			found = append( found , *row )
		}
		return
	})
	return
}

// Search is the rows whose name has every word of words, by path. A word with
// a / in it is looked for in the whole path. The answer also says whether there
// may be more.
func Search( sources []Source , ask *Ask , words string ) ( rows []Row , more bool , err error ) {
	rows = []Row{}
	var wanted []string
	for _ , word := range strings.Fields( words ) {
		wanted = append( wanted , lowercase( word ) )
	}
	if len( wanted ) == 0 { return }
	type answer struct {
		rows []Row
		more bool
	}
	result , err := see( sources , ask , func( eyes []*eye ) ( found answer , see_err error ) {
		found.rows = []Row{}
		type at_path struct {
			path      string
			is_folder bool
		}
		by := map[ at_path ]*gathered{}
		for at , one := range eyes {
			var failure error
			each_err := one.index.eachName( one.tx , func( name_row nameRow ) ( carry_on bool ) {
				path := lowercase( name_row.Path )
				_ , name , _ := Split( path )
				for _ , word := range wanted {
					if strings.Contains( word , "/" ) {
						if strings.Contains( path , word ) == false { return true }
					} else if strings.Contains( name , word ) == false {
						return true
					}
				}
				add := func() ( add_err error ) {
					child , at_err := one.at( name_row.Path , name_row.IsFolder )
					if at_err != nil || child == nil {
						add_err = at_err
						return
					}
					// Above the backed-up folder there is nothing to show.
					shown , ok := one.shownAt( name_row.Path , ask.Paths )
					if ok == false { return }
					if ask.HideMissing && one.isCurrent( *child ) == false && len( sources ) == 1 { return }
					var own gathered
					if add_err = gather( eyes , at , ask , name_row.Path , *child , &own ) ; add_err != nil { return }
					if len( own.states ) > 0 {
						key := at_path{ shown , name_row.IsFolder }
						if by[ key ] == nil { by[ key ] = &gathered{} }
						by[ key ].states = append( by[ key ].states , own.states... )
						by[ key ].movedFrom += own.movedFrom
					}
					return
				}
				if add_err := add() ; add_err != nil {
					failure = add_err
					return false
				}
				found.more = len( by ) >= MostMatches
				carry_on = found.more == false
				return
			})
			if each_err != nil {
				see_err = each_err
				return
			}
			if failure != nil {
				see_err = failure
				return
			}
		}
		keys := make( []at_path , 0 , len( by ) )
		for key := range by { keys = append( keys , key ) }
		slices.SortFunc( keys , func( a at_path , b at_path ) ( order int ) {
			order = compareRowKeys( rowKey{ a.path , a.is_folder } , rowKey{ b.path , b.is_folder } )
			return
		})
		for _ , key := range keys {
			_ , name , _ := Split( key.path )
			row := makeRow( eyes , key.path , name , *by[ key ] )
			if row == nil || ( ask.HideMissing && row.Missing ) { continue }
			found.rows = append( found.rows , *row )
		}
		return
	})
	if err != nil { return }
	rows , more = result.rows , result.more
	return
}

// Versions is every version of what is at a shown path, newest first.
type Versions struct {
	Versions  []VersionRow
	MovedFrom []string
	MovedTo   *string
}

// VersionsOf is every version of what is at a shown path, newest first.
func VersionsOf( sources []Source , ask *Ask , path string , is_folder bool ) ( found Versions , err error ) {
	found , err = see( sources , ask , func( eyes []*eye ) ( answer Versions , see_err error ) {
		var from gathered
		answer.MovedFrom = []string{}
		for at , one := range eyes {
			for _ , real := range one.real( path , ask.Paths ) {
				child , at_err := one.at( real , is_folder )
				if at_err != nil {
					see_err = at_err
					return
				}
				if child == nil { continue }
				if see_err = gather( eyes , at , ask , real , *child , &from ) ; see_err != nil { return }
				if is_folder == false {
					moved , moved_err := one.index.Moved( one.tx , real )
					if moved_err != nil {
						see_err = moved_err
						return
					}
					if moved != nil {
						answer.MovedFrom = append( answer.MovedFrom , moved.From... )
						if answer.MovedTo == nil { answer.MovedTo = moved.To }
					}
				}
			}
		}
		states := from.states
		if len( states ) == 0 {
			see_err = refusal.NotFound( "nothing is at this path in these snapshots" )
			return
		}
		// Newest first; of equal ones, the earlier stays first.
		slices.SortStableFunc( states , func( a state , b state ) ( order int ) {
			order = compareStates( b , a )
			return
		})
		contents := numberContents( states )
		answer.Versions = make( []VersionRow , 0 , len( states ) )
		for at , one := range states {
			seen := eyes[ one.eye ]
			var held []Snapshot
			for number := range one.version.Runs.All() {
				if snapshot , ok := seen.shown[ number ] ; ok { held = append( held , snapshot ) }
			}
			slices.SortFunc( held , func( a Snapshot , b Snapshot ) ( order int ) {
				switch {
				case a.Time < b.Time:
					order = -1
				case a.Time > b.Time:
					order = 1
				case a.Number < b.Number:
					order = -1
				case a.Number > b.Number:
					order = 1
				}
				return
			})
			ids := make( []string , 0 , len( held ) )
			for _ , snapshot := range held { ids = append( ids , snapshot.ID ) }
			answer.Versions = append( answer.Versions , VersionRow{
				Repo: seen.name ,
				Path: one.path ,
				Kind: kindName( one.version.Kind ) ,
				Size: one.version.Size ,
				Files: one.version.Files ,
				Modified: timeOrNil( one.version.Modified ) ,
				Created: timeOrNil( one.version.Created ) ,
				Snapshots: ids ,
				LastSeen: TimeOf( one.last ) ,
				Content: contents[ at ].number ,
				Likely: contents[ at ].likely ,
				Target: one.version.Target ,
			})
		}
		return
	})
	return
}

// Located is what is at a real path in one snapshot.
type Located struct {
	Path     string
	Version  Version
	Snapshot Snapshot
}

// Copies are the other places, in any of the repos, that have what one version
// holds.
func Copies( sources []Source , of *Located , repo string ) ( found []Copy , err error ) {
	found = []Copy{}
	ask := &Ask{ View: ViewMerged , Paths: PathsFull , At: 0 , HideMissing: false }
	if of.Version.Content == nil || of.Version.Kind != KindFile { return }
	content := *of.Version.Content
	_ , name , _ := Split( of.Path )
	found , err = see( sources , ask , func( eyes []*eye ) ( copies []Copy , see_err error ) {
		copies = []Copy{}
		for _ , one := range eyes {
			exact := map[ string ]bool{}
			places , places_err := one.index.places( one.tx , content )
			if places_err != nil {
				see_err = places_err
				return
			}
			for _ , each := range places {
				is_shown := each.Runs.Any( func( number uint32 ) ( shown bool ) {
					_ , shown = one.shown[ number ]
					return
				})
				is_own := one.name == repo && each.Path == of.Path
				if is_shown == false || is_own || len( copies ) >= mostCopies { continue }
				exact[ each.Path ] = true
				copies = append( copies , Copy{
					Repo: one.name ,
					Current: each.Runs.Any( func( number uint32 ) ( current bool ) {
						current = one.current[ number ]
						return
					}) ,
					Path: each.Path ,
					Size: each.Size ,
					Likely: false ,
				})
			}
			if one.name == repo || of.Version.Size < NeverCut { continue }
			var candidates []string
			names_err := one.index.eachName( one.tx , func( row nameRow ) ( carry_on bool ) {
				_ , other , ok := Split( row.Path )
				if row.IsFolder == false && ok && other == name && exact[ row.Path ] == false {
					candidates = append( candidates , row.Path )
				}
				carry_on = len( candidates ) < mostCopies
				return
			})
			if names_err != nil {
				see_err = names_err
				return
			}
			for _ , path := range candidates {
				child , at_err := one.at( path , false )
				if at_err != nil {
					see_err = at_err
					return
				}
				if child == nil { continue }
				var like *Version
				for at := range child.Versions {
					version := &child.Versions[ at ]
					if version.Size == of.Version.Size && equalMillis( seconds( *version ) , seconds( of.Version ) ) {
						like = version
						break
					}
				}
				if like != nil && len( copies ) < mostCopies {
					current := one.holdsCurrent( *like )
					copies = append( copies , Copy{ Repo: one.name , Path: path , Size: like.Size , Current: current , Likely: true } )
				}
			}
		}
		return
	})
	return
}

// SnapshotOf finds a snapshot by its id, or by the start of it.
func SnapshotOf( index *Index , id string ) ( found Snapshot , err error ) {
	var all []Snapshot
	err = index.Store.Read( func( tx *db.Tx ) ( tx_err error ) {
		all , tx_err = index.Snapshots( tx )
		return
	})
	if err != nil { return }
	var matches []Snapshot
	for _ , snapshot := range all {
		if snapshot.Ready && strings.HasPrefix( snapshot.ID , id ) {
			matches = append( matches , snapshot )
		}
	}
	if len( matches ) != 1 || len( id ) < 8 {
		err = refusal.NotFound( "no such snapshot" )
		return
	}
	found = matches[ 0 ]
	return
}

// Locate is what is at a real path in a snapshot.
func Locate( index *Index , id string , path string ) ( located *Located , err error ) {
	snapshot , err := SnapshotOf( index , id )
	if err != nil { return }
	var version *Version
	err = index.Store.Read( func( tx *db.Tx ) ( tx_err error ) {
		children , tx_err := index.At( tx , path )
		if tx_err != nil { return }
		for _ , child := range children {
			for at := range child.Versions {
				if child.Versions[ at ].Runs.Has( snapshot.Number ) {
					own := child.Versions[ at ]
					version = &own
					return
				}
			}
		}
		return
	})
	if err != nil { return }
	if version == nil {
		err = refusal.NotFound( "nothing is at this path in this snapshot" )
		return
	}
	located = &Located{ Path: path , Version: *version , Snapshot: snapshot }
	return
}

// CurrentHolder is the id of a latest snapshot that has a file at this real
// path.
func CurrentHolder( index *Index , path string ) ( holder *string , err error ) {
	err = index.Store.Read( func( tx *db.Tx ) ( tx_err error ) {
		snapshots , tx_err := index.Snapshots( tx )
		if tx_err != nil { return }
		current := map[ uint32 ]bool{}
		for _ , number := range Latest( snapshots , int64( 1 << 63 - 1 ) ) { current[ number ] = true }
		children , tx_err := index.At( tx , path )
		if tx_err != nil { return }
		held := map[ uint32 ]bool{}
		for _ , child := range children {
			for _ , version := range child.Versions {
				for number := range version.Runs.All() { held[ number ] = true }
			}
		}
		for at := len( snapshots ) - 1; at >= 0; at-- {
			one := snapshots[ at ]
			if current[ one.Number ] && held[ one.Number ] {
				id := one.ID
				holder = &id
				return
			}
		}
		return
	})
	return
}

// Differences is what differs in one shown folder between two snapshots, which
// may be of two repos. A folder is changed when anything below it is.
func Differences( before Source , before_number uint32 , after Source , after_number uint32 , paths Paths , folder string ) ( found []Difference , err error ) {
	// Each side is one snapshot of its own repo. For one repo both sides look
	// at the same place, so "another repo" is asked of the names.
	sources := []Source{ before , after }
	numbers := []uint32{ before_number , after_number }
	one_repo := before.Name == after.Name
	choose := func( at int , _ []Snapshot ) ( shown []uint32 , current []uint32 ) {
		shown , current = []uint32{ numbers[ at ] } , []uint32{ numbers[ at ] }
		return
	}
	found , err = look( sources , choose , func( eyes []*eye ) ( differences []Difference , look_err error ) {
		differences = []Difference{}
		sides := map[ rowKey ]*[ 2 ][]state{}
		for at , one := range eyes {
			children , inside_err := one.inside( folder , paths )
			if inside_err != nil {
				look_err = inside_err
				return
			}
			for _ , child := range children {
				key := rowKey{ child.child.Name , child.child.IsFolder() }
				if sides[ key ] == nil { sides[ key ] = &[ 2 ][]state{} }
				sides[ key ][ at ] = append( sides[ key ][ at ] , one.states( at , child.path , child.child )... )
			}
		}
		for _ , key := range sortedKeys( sides ) {
			old , new := sides[ key ][ 0 ] , sides[ key ][ 1 ]
			var status string
			switch {
			case len( old ) > 0 && len( new ) > 0:
				switch compare( old[ 0 ] , new[ 0 ] ) {
				case matchSame:
					continue
				case matchLikely:
					if one_repo == false {
						status = "likely_same"
					} else {
						status = "changed"
					}
				default:
					status = "changed"
				}
			case len( new ) > 0:
				status = "added"
			case len( old ) > 0:
				status = "removed"
			default:
				continue
			}
			var either *state
			if len( old ) > 0 {
				either = &old[ 0 ]
			} else {
				either = &new[ 0 ]
			}
			difference := Difference{ Path: Join( folder , key.name ) , Name: key.name , Status: status }
			if key.is_folder {
				difference.Kind = "folder"
			} else {
				difference.Kind = kindName( either.version.Kind )
			}
			if len( old ) > 0 {
				size := old[ 0 ].version.Size
				difference.SizeBefore = &size
				difference.ModifiedBefore = timeOrNil( old[ 0 ].version.Modified )
				picked := pick( eyes , old[ 0 ] )
				difference.Before = &picked
			}
			if len( new ) > 0 {
				size := new[ 0 ].version.Size
				difference.SizeAfter = &size
				difference.ModifiedAfter = timeOrNil( new[ 0 ].version.Modified )
				picked := pick( eyes , new[ 0 ] )
				difference.After = &picked
			}
			differences = append( differences , difference )
		}
		return
	})
	return
}

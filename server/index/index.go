// Package index is the index of one repo: every path that was in any
// snapshot, once. It has a database of its own, and can always be made again
// from the repo.
package index

import (
	crypto_hmac "crypto/hmac"
	sha256 "crypto/sha256"
	binary "encoding/binary"
	hex "encoding/hex"
	json "encoding/json"
	errors "errors"
	fmt "fmt"
	os "os"
	slices "slices"
	strconv "strconv"
	strings "strings"

	db "resticbrowser/server/db"
	encryption "resticbrowser/server/encryption"
)

// formatVersion goes up when the records change shape: an index of another
// version is made again.
const formatVersion uint32 = 2

// PART is how many children one record of a folder holds: a folder with more
// is kept in several records.
const PART = 2000

// NeverCut is the size below which restic never cuts a file, so two different
// hashes of such files are two different files, in any repos.
const NeverCut uint64 = 512 * 1024

// Kind is what a path is.
type Kind string

const (
	KindFolder Kind = "d"
	KindFile   Kind = "f"
	KindLink   Kind = "l"
	KindOther  Kind = "o"
)

// debugName is the name Rust's Debug gives the kind, which goes into hashes.
func ( kind Kind ) debugName() ( name string ) {
	switch kind {
	case KindFolder:
		name = "Folder"
	case KindFile:
		name = "File"
	case KindLink:
		name = "Link"
	default:
		name = "Other"
	}
	return
}

// Version is one state a path was in, and the snapshots it was in it.
type Version struct {
	Runs Runs `json:"r"`
	Kind Kind `json:"k"`
	// Size of a folder is the total of its files.
	Size uint64 `json:"s"`
	// Modified is milliseconds since 1970.
	Modified *int64 `json:"m,omitempty"`
	// Created is milliseconds since 1970. Only backups made on Windows have it.
	Created *int64 `json:"b,omitempty"`
	// Content: equal ones are equal content. A folder's covers everything
	// below it. An empty file has none.
	Content *string `json:"c,omitempty"`
	// Look is a folder's names, sizes and dates in one hash, to compare
	// folders of two repos that cut their files differently.
	Look *string `json:"q,omitempty"`
	// Files is how many files a folder holds.
	Files *uint64 `json:"n,omitempty"`
	// Target is where a link points.
	Target *string `json:"t,omitempty"`
}

// equalText says whether two optional texts are both there and equal, or both
// not there.
func equalText( a *string , b *string ) ( result bool ) {
	if a == nil || b == nil {
		result = a == b
		return
	}
	result = *a == *b
	return
}

func equalMillis( a *int64 , b *int64 ) ( result bool ) {
	if a == nil || b == nil {
		result = a == b
		return
	}
	result = *a == *b
	return
}

// IsSame says whether this is the same state seen in another snapshot.
func ( version Version ) IsSame( other Version ) ( result bool ) {
	result = version.Kind == other.Kind &&
		version.Size == other.Size &&
		equalText( version.Content , other.Content ) &&
		equalText( version.Target , other.Target ) &&
		( version.Kind == KindFolder || equalMillis( version.Modified , other.Modified ) )
	return
}

// Child is one name in a folder. A file and a folder that had one name at
// different times are two.
type Child struct {
	Name     string    `json:"n"`
	Versions []Version `json:"v"`
}

// IsFolder says whether its first version is a folder.
func ( child Child ) IsFolder() ( result bool ) {
	result = len( child.Versions ) > 0 && child.Versions[ 0 ].Kind == KindFolder
	return
}

// Add puts a version in: into the one it is the same as, or as a new one.
func ( child *Child ) Add( version Version ) {
	for at := range child.Versions {
		own := &child.Versions[ at ]
		if own.IsSame( version ) == false { continue }
		own.Runs.Add( version.Runs )
		own.Modified = maxMillis( own.Modified , version.Modified )
		own.Created = minMillis( own.Created , version.Created )
		return
	}
	child.Versions = append( child.Versions , version )
}

// maxMillis is the larger one, where none is smaller than any.
func maxMillis( a *int64 , b *int64 ) ( larger *int64 ) {
	larger = a
	if a == nil || ( b != nil && *b > *a ) {
		larger = b
	}
	return
}

// minMillis is the smaller one of those there are.
func minMillis( a *int64 , b *int64 ) ( smaller *int64 ) {
	smaller = a
	if a == nil || ( b != nil && *b < *a ) {
		smaller = b
	}
	return
}

// folderPart is a folder's children, or some of them.
type folderPart struct {
	Path     string  `json:"path"`
	Children []Child `json:"children"`
}

// Snapshot is a snapshot of the repo, as the index knows it.
type Snapshot struct {
	Number uint32   `json:"number"`
	ID     string   `json:"id"`
	Time   int64    `json:"time"`
	Host   string   `json:"host"`
	User   string   `json:"user"`
	Tags   []string `json:"tags"`
	// Paths are the backed-up folders as they were recorded. The tree may not
	// have them there.
	Paths []string `json:"paths"`
	// Tops is where they are in the tree. nil until that is worked out; an
	// empty list is a snapshot that has none.
	Tops []string `json:"tops"`
	// Size is the size of all files restic went through for it, if it was noted.
	Size *uint64 `json:"size"`
	// Ready says its scan is finished. Until then nothing shows it.
	Ready bool `json:"ready"`
}

// MarshalJSON writes lists that are not there as [], as the Rust server does.
func ( snapshot Snapshot ) MarshalJSON() ( raw []byte , err error ) {
	type plain Snapshot
	if snapshot.Tags == nil { snapshot.Tags = []string{} }
	if snapshot.Paths == nil { snapshot.Paths = []string{} }
	raw , err = json.Marshal( plain( snapshot ) )
	return
}

// place is one place a content was, while it had it.
type place struct {
	Path string `json:"path"`
	Size uint64 `json:"size"`
	Runs Runs   `json:"runs"`
}

// nameRow is one row of the list search walks.
type nameRow struct {
	Path     string `json:"p"`
	IsFolder bool   `json:"d"`
}

// Moved is where a file went, and where it had been.
type Moved struct {
	To   *string  `json:"to"`
	From []string `json:"from"`
}

// MarshalJSON writes From as [] when it is empty.
func ( moved Moved ) MarshalJSON() ( raw []byte , err error ) {
	type plain Moved
	if moved.From == nil { moved.From = []string{} }
	raw , err = json.Marshal( plain( moved ) )
	return
}

// Totals is what the last scan found.
type Totals struct {
	Files   uint64 `json:"files"`
	Folders uint64 `json:"folders"`
	// ScanSeconds is the seconds the last scan that found something took.
	ScanSeconds uint64 `json:"scan_seconds"`
	// ScannedAt is seconds since 1970.
	ScannedAt int64 `json:"scanned_at"`
	// Finished says the lists made after a scan match the snapshots.
	Finished bool `json:"finished"`
}

// Duplicate is files with one content in the latest snapshots.
type Duplicate struct {
	Size  uint64 `json:"size"`
	Count uint64 `json:"count"`
	// Paths are some of the places; Count is how many there are.
	Paths []string `json:"paths"`
}

// MarshalJSON writes Paths as [] when it is empty.
func ( duplicate Duplicate ) MarshalJSON() ( raw []byte , err error ) {
	type plain Duplicate
	if duplicate.Paths == nil { duplicate.Paths = []string{} }
	raw , err = json.Marshal( plain( duplicate ) )
	return
}

// Waste is the bytes the copies take beyond the first.
func ( duplicate Duplicate ) Waste() ( bytes uint64 ) {
	bytes = duplicate.Size * ( duplicate.Count - 1 )
	return
}

// Index is the index of one repo.
type Index struct {
	Store *db.Store
	// path_key: record keys are not sealed, so a path is never one: its keyed
	// hash is.
	path_key string
}

// Open opens a repo's index. One that this key or this build cannot read is
// replaced by an empty one, because the repo still has everything. root is
// the key the index's records are sealed under. A file another process holds
// is an error, and is left alone.
func Open( file string , root string , encrypt bool ) ( index *Index , err error ) {
	store , version , err := openStore( file , root , encrypt )
	if err != nil && db.IsLocked( err ) { return }
	if err != nil || version != formatVersion {
		err = nil
		if store != nil { store.Close() }
		store = nil
		if _ , stat_err := os.Stat( file ) ; stat_err == nil {
			if err = os.Remove( file ) ; err != nil { return }
		}
		if store , err = db.OpenPath( file , root , encrypt ) ; err != nil { return }
		err = store.Write( func( tx *db.Tx ) ( tx_err error ) {
			tx_err = tx.Put( db.BucketResticFacts , []byte( "version" ) , formatVersion )
			return
		})
		if err != nil {
			store.Close()
			return
		}
	}
	index = &Index{ Store: store , path_key: encryption.SubKey( store.Root() , "index-paths" ) }
	waiting := false
	err = index.Store.Read( func( tx *db.Tx ) ( tx_err error ) {
		var snapshots []Snapshot
		if snapshots , tx_err = index.Snapshots( tx ) ; tx_err != nil { return }
		waiting = slices.ContainsFunc( snapshots , isWaiting )
		return
	})
	if err == nil && waiting {
		err = index.Store.Write( func( tx *db.Tx ) ( tx_err error ) {
			tx_err = fillTops( index , tx )
			return
		})
	}
	if err != nil {
		store.Close()
		index = nil
	}
	return
}

// openStore opens the file and reads its version; 0 when it has none.
func openStore( file string , root string , encrypt bool ) ( store *db.Store , version uint32 , err error ) {
	if store , err = db.OpenPath( file , root , encrypt ) ; err != nil {
		store = nil
		return
	}
	err = store.Read( func( tx *db.Tx ) ( tx_err error ) {
		found , tx_err := get[ uint32 ]( tx , db.BucketResticFacts , []byte( "version" ) )
		if found != nil { version = *found }
		return
	})
	return
}

// Close lets go of the database file.
func ( index *Index ) Close() ( err error ) {
	err = index.Store.Close()
	return
}

// key is what a path is stored under.
func ( index *Index ) key( path string ) ( key []byte ) {
	mac := crypto_hmac.New( sha256.New , []byte( index.path_key ) )
	mac.Write( []byte( path ) )
	key = slices.Clone( mac.Sum( nil )[ :16 ] )
	return
}

func ( index *Index ) partKey( path string , part int ) ( key []byte ) {
	key = index.key( path )
	key = binary.BigEndian.AppendUint32( key , uint32( part ) )
	return
}

// Snapshots is every snapshot, oldest first, those still being scanned included.
func ( index *Index ) Snapshots( tx *db.Tx ) ( all []Snapshot , err error ) {
	found , err := entriesFrom[ Snapshot ]( tx , db.BucketResticSnapshots , nil )
	if err != nil { return }
	all = make( []Snapshot , 0 , len( found ) )
	for _ , entry := range found {
		all = append( all , entry.Value )
	}
	slices.SortStableFunc( all , func( a Snapshot , b Snapshot ) ( order int ) {
		switch {
		case a.Time < b.Time:
			order = -1
		case a.Time > b.Time:
			order = 1
		default:
			order = strings.Compare( a.ID , b.ID )
		}
		return
	})
	return
}

// Folder is what a folder held in any snapshot, by name. / is the top.
func ( index *Index ) Folder( tx *db.Tx , path string ) ( children []Child , err error ) {
	parts , err := entriesFrom[ folderPart ]( tx , db.BucketResticFolders , index.key( path ) )
	if err != nil { return }
	for _ , part := range parts {
		children = append( children , part.Value.Children... )
	}
	return
}

func ( index *Index ) putFolder( tx *db.Tx , path string , children []Child ) ( err error ) {
	old , err := countFrom( tx , db.BucketResticFolders , index.key( path ) )
	if err != nil { return }
	part := 0
	for len( children ) > 0 {
		size := min( len( children ) , PART )
		record := folderPart{ Path: path , Children: children[ :size ] }
		if err = tx.Put( db.BucketResticFolders , index.partKey( path , part ) , record ) ; err != nil { return }
		children = children[ size: ]
		part++
	}
	for left := part; left < old; left++ {
		if err = tx.Delete( db.BucketResticFolders , index.partKey( path , left ) ) ; err != nil { return }
	}
	return
}

// At is the names at a path: a file, a folder, or one of each at other times.
func ( index *Index ) At( tx *db.Tx , path string ) ( found []Child , err error ) {
	folder , name , ok := Split( path )
	if ok == false { return }
	children , err := index.Folder( tx , folder )
	if err != nil { return }
	for _ , child := range children {
		if child.Name == name {
			found = append( found , child )
		}
	}
	return
}

// Moved is where a file went and where it came from, or nil.
func ( index *Index ) Moved( tx *db.Tx , path string ) ( moved *Moved , err error ) {
	moved , err = get[ Moved ]( tx , db.BucketResticMoves , index.key( path ) )
	return
}

// places are the places that had this content.
func ( index *Index ) places( tx *db.Tx , content string ) ( found []place , err error ) {
	prefix , err := hex.DecodeString( content )
	if err != nil { return }
	rows , err := entriesFrom[ place ]( tx , db.BucketResticContent , prefix )
	if err != nil { return }
	for _ , row := range rows {
		found = append( found , row.Value )
	}
	return
}

// Totals is what the last scan found; zero before there was one.
func ( index *Index ) Totals( tx *db.Tx ) ( totals Totals , err error ) {
	found , err := get[ Totals ]( tx , db.BucketResticFacts , []byte( "totals" ) )
	if found != nil { totals = *found }
	return
}

// Duplicates are the files that take the most room more than once, largest
// waste first.
func ( index *Index ) Duplicates( tx *db.Tx ) ( found []Duplicate , err error ) {
	record , err := get[ []Duplicate ]( tx , db.BucketResticFacts , []byte( "duplicates" ) )
	if record != nil { found = *record }
	if found == nil { found = []Duplicate{} }
	return
}

// eachName goes through search's rows, a block at a time, until each answers
// false.
func ( index *Index ) eachName( tx *db.Tx , each func( nameRow ) bool ) ( err error ) {
	blocks_found , err := get[ uint32 ]( tx , db.BucketResticFacts , []byte( "name-blocks" ) )
	if err != nil { return }
	var blocks uint32
	if blocks_found != nil { blocks = *blocks_found }
	for block := uint32( 0 ); block < blocks; block++ {
		var rows []nameRow
		found , get_err := get[ []nameRow ]( tx , db.BucketResticNames , encryption.Uint64ToBytes( uint64( block ) ) )
		if get_err != nil {
			err = get_err
			return
		}
		if found != nil { rows = *found }
		for _ , row := range rows {
			if each( row ) == false { return }
		}
	}
	return
}

// Split is the folder and the name of a path. The top has none.
func Split( path string ) ( folder string , name string , ok bool ) {
	at := strings.LastIndexByte( path , '/' )
	if at < 0 { return }
	folder , name = path[ :at ] , path[ at + 1: ]
	if name == "" {
		folder , name = "" , ""
		return
	}
	if folder == "" { folder = "/" }
	ok = true
	return
}

// Join is the path of a name in a folder.
func Join( folder string , name string ) ( path string ) {
	if folder == "/" {
		path = "/" + name
		return
	}
	path = folder + "/" + name
	return
}

// Latest is, for each host and set of folders, the last snapshot up to until.
// Two backups of different folders say nothing about each other's files.
func Latest( snapshots []Snapshot , until int64 ) ( numbers []uint32 ) {
	type last struct {
		host   string
		paths  []string
		number uint32
	}
	at := map[ string ]int{}
	var all []last
	for _ , snapshot := range snapshots {
		if snapshot.Ready == false || snapshot.Time > until { continue }
		paths := slices.Clone( snapshot.Paths )
		slices.Sort( paths )
		var id strings.Builder
		id.WriteString( strconv.Itoa( len( snapshot.Host ) ) + ":" + snapshot.Host )
		for _ , path := range paths {
			id.WriteString( "," + strconv.Itoa( len( path ) ) + ":" + path )
		}
		if found , known := at[ id.String() ] ; known {
			all[ found ].number = snapshot.Number
			continue
		}
		at[ id.String() ] = len( all )
		all = append( all , last{ host: snapshot.Host , paths: paths , number: snapshot.Number } )
	}
	slices.SortFunc( all , func( a last , b last ) ( order int ) {
		if order = strings.Compare( a.host , b.host ) ; order == 0 {
			order = slices.Compare( a.paths , b.paths )
		}
		return
	})
	numbers = make( []uint32 , 0 , len( all ) )
	for _ , one := range all {
		numbers = append( numbers , one.number )
	}
	return
}

// errStopped is what a job that was told to stop answers.
var errStopped = errors.New( "the server is stopping" )

func wrap( what string , err error ) ( wrapped error ) {
	wrapped = fmt.Errorf( "%s: %w" , what , err )
	return
}

// snapshotKey is what a snapshot's record is stored under: its number, as
// 8 bytes, biggest first.
func snapshotKey( number uint32 ) ( key []byte ) {
	key = encryption.Uint64ToBytes( uint64( number ) )
	return
}

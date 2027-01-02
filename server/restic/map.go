package restic

// Reconstruction maps: a repo without the contents of its files. A map holds
// the repo's own files, byte for byte: its config, keys, snapshots and index,
// and of the packs only those with folder listings in them. That is the file
// tree, the ordered chunk hashes of every file, and where each chunk is. It is
// still sealed with the repo's password, and restic can list files from it.

import (
	context "context"
	sha256 "crypto/sha256"
	hex "encoding/hex"
	errors "errors"
	fmt "fmt"
	io "io"
	os "os"
	filepath "path/filepath"
	sort "sort"
	strings "strings"
	atomic "sync/atomic"
	time "time"
	utf8 "unicode/utf8"

	disk "resticbrowser/server/disk"
	refusal "resticbrowser/server/refusal"
	repo "resticbrowser/server/repo"
	repostore "resticbrowser/server/repostore"
	restic "resticbrowser/third_party/restic/restic"
)

// mapWhole are the folders whose files are all in a map. Snapshots go before
// the index and the index before the packs: restic writes them the other way
// round, so a backup that runs meanwhile cannot leave a snapshot here without
// its folders.
var mapWhole = []string{ "snapshots" , "index" , "keys" }

const (
	// mapHeadroom is left free on the disk the maps are on.
	mapHeadroom uint64 = 256 << 20
	mapPiece           = 1 << 20
	mapUnfinished      = ".making"
)

// Facts is what a map comes to.
type Facts struct {
	Files     uint64 `json:"files"`
	Bytes     uint64 `json:"bytes"`
	Snapshots uint64 `json:"snapshots"`
}

// mapNames is the names of the files of one folder of a repo.
func mapNames( files *repo.Files , folder string ) ( found map[string]bool , err error ) {
	kind , ok := repostore.ParseKind( folder )
	if ok == false {
		err = errors.New( "a repo has no such files" )
		return
	}
	entries , err := files.List( kind )
	if err != nil { return }
	found = map[string]bool{}
	for _ , entry := range entries { found[ entry.Name ] = true }
	return
}

// mapSortedNames is mapNames in order.
func mapSortedNames( files *repo.Files , folder string ) ( sorted []string , err error ) {
	found , err := mapNames( files , folder )
	if err != nil { return }
	for name := range found { sorted = append( sorted , name ) }
	sort.Strings( sorted )
	return
}

func mapPathOf( kind string , name string ) ( path string ) {
	if kind == "data" { path = "data/" + name[ :2 ] + "/" + name } else { path = kind + "/" + name }
	return
}

// mapPass reads a file to its end into `into` and answers its size and hash.
func mapPass( file io.Reader , from string , into io.Writer ) ( size uint64 , hash string , err error ) {
	hasher := sha256.New()
	piece := make( []byte , mapPiece )
	for {
		read , read_err := file.Read( piece )
		if read > 0 {
			hasher.Write( piece[ :read ] )
			if _ , err = into.Write( piece[ :read ] ); err != nil { return }
			size += uint64( read )
		}
		if read_err == io.EOF {
			hash = hex.EncodeToString( hasher.Sum( nil ) )
			return
		}
		if read_err != nil {
			err = fmt.Errorf( "reading %s: %w" , from , read_err )
			return
		}
	}
}

// mapCopy is a map being made.
type mapCopy struct {
	source   *repo.Files
	previous string
	into     string
	stop     *atomic.Bool
	facts    Facts
}

func ( copying *mapCopy ) count( size uint64 ) {
	copying.facts.Files++
	copying.facts.Bytes += size
}

// file puts one file named by its hash in the map. One the last map has is
// linked and takes no room, if it is still whole there.
func ( copying *mapCopy ) file( kind string , name string ) ( err error ) {
	path := mapPathOf( kind , name )
	if copying.stop != nil && copying.stop.Load() { return errors.New( "the map was stopped" ) }
	to := filepath.Join( copying.into , filepath.FromSlash( path ) )
	if copying.previous != "" {
		old := filepath.Join( copying.previous , filepath.FromSlash( path ) )
		if size , linked := mapLink( old , to , path , name ); linked {
			copying.count( size )
			return
		}
	}
	file , err := os.OpenFile( to , os.O_WRONLY | os.O_CREATE | os.O_EXCL , 0o666 )
	if err != nil { return }
	defer file.Close()
	name_of , err := repostore.NewName( kind , name )
	if err != nil { return }
	part , err := copying.source.Read( name_of , 0 , nil )
	if err != nil { return }
	size , hash , err := mapPass( part , path , file )
	part.Close()
	if err != nil { return }
	if hash != name {
		err = fmt.Errorf( "%s in the repo is damaged: its contents do not match its name" , path )
		return
	}
	if err = file.Sync(); err != nil { return }
	copying.count( size )
	return
}

// mapLink links a file of the last map, when it is still whole.
func mapLink( old string , to string , path string , name string ) ( size uint64 , linked bool ) {
	kept , err := os.Open( old )
	if err != nil { return }
	defer kept.Close()
	size , hash , err := mapPass( kept , path , io.Discard )
	if err != nil || hash != name { return }
	linked = os.Link( old , to ) == nil
	return
}

// mapListingPacks is the packs with folder listings, by the index of the repo
// that is open, with the size each comes to. Old versions of restic put both
// kinds in one pack, so every entry counts, not the first.
func mapListingPacks( opened *repo.Opened ) ( packs map[string]uint64 , err error ) {
	type seen struct {
		has_tree bool
		size     uint64
		offsets  map[uint]bool
	}
	found := map[restic.ID]*seen{}
	err = opened.Repo.ListBlobs( context.Background() , func( blob restic.PackedBlob ) {
		one := found[ blob.PackID ]
		if one == nil {
			// The pack's length field, and the header's own overhead.
			one = &seen{ size: 32 + 4 , offsets: map[uint]bool{} }
			found[ blob.PackID ] = one
		}
		if one.offsets[ blob.Offset ] { return }
		one.offsets[ blob.Offset ] = true
		entry := uint64( 37 )
		if blob.UncompressedLength != 0 { entry = 41 }
		one.size += uint64( blob.Length ) + entry
		if blob.Type == restic.TreeBlob { one.has_tree = true }
	})
	if err != nil { return }
	packs = map[string]uint64{}
	for id , one := range found {
		if one.has_tree { packs[ id.String() ] = one.size }
	}
	return
}

// CopyMap makes a map of the repo at source in the empty folder into.
// previous is the last map of it, or empty.
func CopyMap( source *repo.Files , password repo.Password , previous string , into string , stop *atomic.Bool ) ( facts Facts , err error ) {
	copying := &mapCopy{ source: source , previous: previous , into: into , stop: stop }
	if err = mapPrivateDir( filepath.Join( into , "data" ) ); err != nil { return }
	for _ , folder := range mapWhole {
		if err = mapPrivateDir( filepath.Join( into , folder ) ); err != nil { return }
		names , names_err := mapSortedNames( source , folder )
		if names_err != nil { return Facts{} , names_err }
		for _ , name := range names {
			if err = copying.file( folder , name ); err != nil { return }
			if folder == "snapshots" { copying.facts.Snapshots++ }
		}
	}
	config_name , err := repostore.NewName( "config" , "config" )
	if err != nil { return }
	config , err := source.ReadAll( config_name )
	if err != nil {
		err = fmt.Errorf( "reading the repo's config: %w" , err )
		return
	}
	if err = os.WriteFile( filepath.Join( into , "config" ) , config , 0o666 ); err != nil { return }
	copying.count( uint64( len( config ) ) )

	// The copy's own index says what is needed, so the two always agree.
	opened , err := repo.Open( repo.InFolder( into ) , password )
	if err != nil { return }
	defer opened.Close()
	listings , err := opened.Listings( false )
	if err != nil { return }
	packs , err := mapListingPacks( opened )
	if err != nil { return }
	var needed uint64
	names := make( []string , 0 , len( packs ) )
	for name , size := range packs {
		names = append( names , name )
		if previous == "" { needed += size ; continue }
		if _ , stat_err := os.Stat( filepath.Join( previous , filepath.FromSlash( mapPathOf( "data" , name ) ) ) ); stat_err != nil { needed += size }
	}
	sort.Strings( names )
	if free , _ , space_err := disk.Space( into ); space_err == nil && free < needed + mapHeadroom {
		err = fmt.Errorf( "there is not enough free space for the map: it needs %d MB more" , ( needed + 999_999 ) / 1_000_000 )
		return
	}
	for _ , name := range names {
		if err = mapPrivateDir( filepath.Join( into , "data" , name[ :2 ] ) ); err != nil { return }
		if err = copying.file( "data" , name ); err != nil { return }
	}
	facts = copying.facts
	snapshots , err := opened.Snapshots()
	if err != nil { return }
	for _ , snapshot := range snapshots {
		if _ , read_err := listings.Read( snapshot.Tree ); read_err != nil {
			err = fmt.Errorf( "the folders of snapshot %s do not read: %w" , snapshot.ID[ :8 ] , read_err )
			return
		}
	}
	return
}

// -----------------------------------------------------------------------
// The maps the server keeps

// Kept is a kept map.
type Kept struct {
	// ID is `<repo>-<start of its fingerprint>/<when>`.
	ID          string    `json:"-"`
	Repo        string    `json:"repo"`
	Fingerprint string    `json:"fingerprint"`
	MadeAt      time.Time `json:"made_at"`
	Facts
}

// UnmarshalJSON reads a note as strictly as the server that made it: every
// field has to be there, and be of its kind.
func ( kept *Kept ) UnmarshalJSON( raw []byte ) ( err error ) {
	fields , err := outsideObject( raw )
	if err != nil { return }
	var read Kept
	for _ , name := range []string{ "repo" , "fingerprint" , "made_at" , "files" , "bytes" , "snapshots" } {
		if fields[ name ] == nil { return fmt.Errorf( "missing field %s" , name ) }
	}
	var made_at string
	if err = outsideString( fields[ "repo" ] , &read.Repo ); err != nil { return }
	if err = outsideString( fields[ "fingerprint" ] , &read.Fingerprint ); err != nil { return }
	if err = outsideString( fields[ "made_at" ] , &made_at ); err != nil { return }
	if read.MadeAt , err = time.Parse( time.RFC3339Nano , made_at ); err != nil { return }
	read.MadeAt = read.MadeAt.UTC()
	if read.Files , err = outsideU64( fields[ "files" ] ); err != nil { return }
	if read.Bytes , err = outsideU64( fields[ "bytes" ] ); err != nil { return }
	if read.Snapshots , err = outsideU64( fields[ "snapshots" ] ); err != nil { return }
	*kept = read
	return
}

// Maps is the folder the maps are kept in.
type Maps struct {
	folder string
}

// NewMaps is the maps kept in folder.
func NewMaps( folder string ) ( maps *Maps ) {
	maps = &Maps{ folder: folder }
	return
}

// mapFolders is the names of the folders in a folder.
func mapFolders( folder string ) ( names []string ) {
	entries , _ := os.ReadDir( folder )
	for _ , entry := range entries {
		if entry.Type().IsDir() && utf8.ValidString( entry.Name() ) { names = append( names , entry.Name() ) }
	}
	return
}

// List is every kept map, newest first, those of removed repos included.
func ( maps *Maps ) List() ( all []Kept ) {
	all = []Kept{}
	for _ , name := range mapFolders( maps.folder ) { all = append( all , maps.of( name )... ) }
	sort.SliceStable( all , func( a int , b int ) ( less bool ) {
		if all[ a ].MadeAt.Equal( all[ b ].MadeAt ) == false { return all[ a ].MadeAt.After( all[ b ].MadeAt ) }
		return all[ a ].ID < all[ b ].ID
	})
	return
}

// of is the maps in one repo's folder, oldest first.
func ( maps *Maps ) of( own string ) ( found []Kept ) {
	for _ , stamp := range mapFolders( filepath.Join( maps.folder , own ) ) {
		text , err := os.ReadFile( filepath.Join( maps.folder , own , stamp + ".json" ) )
		if err != nil { continue }
		var kept Kept
		if kept.UnmarshalJSON( text ) != nil { continue }
		kept.ID = own + "/" + stamp
		found = append( found , kept )
	}
	sort.Slice( found , func( a int , b int ) ( less bool ) { return found[ a ].ID < found[ b ].ID })
	return
}

// Newest is the newest map of a repo, or nil.
func ( maps *Maps ) Newest( name string , fingerprint string ) ( newest *Kept ) {
	found := maps.of( mapOwnFolder( name , fingerprint ) )
	if len( found ) > 0 { newest = &found[ len( found ) - 1 ] }
	return
}

// Find is the map and its folder, for an id List gave.
func ( maps *Maps ) Find( id string ) ( kept Kept , folder string , err error ) {
	for _ , one := range maps.List() {
		if one.ID == id {
			kept , folder = one , filepath.Join( maps.folder , filepath.FromSlash( one.ID ) )
			return
		}
	}
	err = refusal.NotFound( "no such map" )
	return
}

// Make makes a map and removes the repo's oldest ones past keep. It answers nil
// when the repo has not changed since the last one. Only one may run at a time
// for one repo.
func ( maps *Maps ) Make( name string , source *repo.Files , password repo.Password , keep int , stop *atomic.Bool ) ( made *Kept , err error ) {
	fingerprint , ok := source.Fingerprint()
	if ok == false {
		err = errors.New( "the repo is not there: is the drive connected?" )
		return
	}
	own := mapOwnFolder( name , fingerprint )
	folder := filepath.Join( maps.folder , own )
	if err = mapPrivateDir( folder ); err != nil { return }
	for _ , left := range mapFolders( folder ) {
		if strings.HasPrefix( left , mapUnfinished ) == false { continue }
		if err = os.RemoveAll( filepath.Join( folder , left ) ); err != nil { return }
	}
	previous := ""
	if found := maps.of( own ); len( found ) > 0 { previous = filepath.Join( maps.folder , filepath.FromSlash( found[ len( found ) - 1 ].ID ) ) }
	if previous != "" {
		unchanged , unchanged_err := mapIsUnchanged( source , previous )
		if unchanged_err != nil { return nil , unchanged_err }
		if unchanged { return }
	}
	now := time.Now().UTC()
	stamp := now.Format( "20060102-150405" )
	if _ , stat_err := os.Stat( filepath.Join( folder , stamp ) ); stat_err == nil {
		err = refusal.Conflict( "a map was made just now: try again in a moment" )
		return
	}
	scratch , err := newMapScratch( folder , mapUnfinished )
	if err != nil { return }
	defer scratch.remove()
	facts , err := CopyMap( source , password , previous , scratch.path , stop )
	if err != nil { return }
	kept := Kept{ ID: own + "/" + stamp , Repo: name , Fingerprint: fingerprint , MadeAt: now , Facts: facts }
	note , err := mapNote( &kept )
	if err != nil { return }
	// Without its folder the note is ignored, so it can go first.
	if err = os.WriteFile( filepath.Join( folder , stamp + ".json" ) , note , 0o666 ); err != nil { return }
	if err = os.Rename( scratch.path , filepath.Join( folder , stamp ) ); err != nil { return }
	all := maps.of( own )
	most := keep
	if most < 1 { most = 1 }
	if len( all ) > most {
		for _ , old := range all[ :len( all ) - most ] {
			path := filepath.Join( maps.folder , filepath.FromSlash( old.ID ) )
			if err = os.RemoveAll( path ); err != nil { return }
			if err = os.Remove( path + ".json" ); err != nil { return }
		}
	}
	made = &kept
	return
}

// mapOwnFolder is the folder of one repo's maps. The fingerprint keeps another
// repo that gets the name later from counting these as its own old ones.
func mapOwnFolder( name string , fingerprint string ) ( folder string ) {
	start := fingerprint
	if len( start ) > 8 { start = start[ :8 ] }
	folder = name + "-" + start
	return
}

func mapIsUnchanged( source *repo.Files , map_folder string ) ( unchanged bool , err error ) {
	kept := repo.InFolder( map_folder )
	for _ , folder := range mapWhole {
		one , err := mapSortedNames( source , folder )
		if err != nil { return false , err }
		other , err := mapSortedNames( kept , folder )
		if err != nil { return false , err }
		if strings.Join( one , "\n" ) != strings.Join( other , "\n" ) || len( one ) != len( other ) { return false , nil }
	}
	unchanged = true
	return
}

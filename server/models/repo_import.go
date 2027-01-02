package models

import (
	json "encoding/json"
	fmt "fmt"
	time "time"
	_ "time/tzdata"

	db "resticbrowser/server/db"
	places "resticbrowser/server/places"
	refusal "resticbrowser/server/refusal"
	wire "resticbrowser/server/wire"
)

// Folders that are imported into a repo, once or every day: from where, and
// how far the last run of each came. All of it is in control.db.

// MostImports is how many imports can be added.
const MostImports = 100

// Import is a folder that is imported into a repo.
type Import struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Remote is the one it reads. Empty for a folder on a drive in a slot.
	Remote string `json:"remote"`
	// Folder is the folder on the remote.
	Folder string `json:"folder"`
	// Place is the folder on a drive.
	Place places.Place `json:"place"`
	Repo  string       `json:"repo"`
	// Put is the folder the files get in the repo, such as /gdrive/Photos.
	Put      string   `json:"put"`
	Excludes []string `json:"excludes"`
	// Skip is the groups of the usual junk it leaves out (restic/junk.rs).
	Skip []string `json:"skip"`
	// Rename says that of files with the same name in one folder, all but one
	// get a new name in the repo. Otherwise they are left out.
	Rename bool `json:"rename"`
	// At is HH:MM for every day, by the clock of Zone.
	At      *string  `json:"at"`
	Zone    string   `json:"zone"`
	Paused  bool     `json:"paused"`
	State   JobState `json:"state"`
	Problem string   `json:"problem"`
	// RetryAt is when one that waits is tried again.
	RetryAt *time.Time `json:"retry_at"`
	// Held is the last step's snapshot, which is not in the repo.
	Held string `json:"held"`
	// Files, Bytes and Written are what this run read, and what of it the repo did not have yet.
	Files   uint64 `json:"files"`
	Bytes   uint64 `json:"bytes"`
	Written uint64 `json:"written"`
	// Skipped is some of the files this run could not read, and SkippedCount how many there were.
	Skipped      []Damaged `json:"skipped"`
	SkippedCount uint64    `json:"skipped_count"`
	// Renamed is how many got a new name in this run.
	Renamed uint64 `json:"renamed"`
	// Snapshot is the newest one it made.
	Snapshot string `json:"snapshot"`
	// Unchanged says the last run found nothing that the snapshot before did not have.
	Unchanged   bool       `json:"unchanged"`
	CreatedAt   *time.Time `json:"created_at"`
	StartedAt   *time.Time `json:"started_at"`
	EndedAt     *time.Time `json:"ended_at"`
	LastSuccess *time.Time `json:"last_success"`
}

// MarshalJSON writes the lists as lists, never null.
func ( one Import ) MarshalJSON() ( raw []byte , err error ) {
	type plain Import
	one.Excludes = nonNil( one.Excludes )
	one.Skip = nonNil( one.Skip )
	one.Skipped = nonNil( one.Skipped )
	raw , err = json.Marshal( plain( one ) )
	return
}

// Begin starts a new run, from the beginning.
func ( one *Import ) Begin() {
	one.State , one.Problem , one.RetryAt = StateRunning , "" , nil
	one.Files , one.Bytes , one.Written , one.SkippedCount = 0 , 0 , 0 , 0
	one.Skipped , one.Renamed , one.Unchanged = []Damaged{} , 0 , false
	one.StartedAt , one.EndedAt = timePointer( nowUTC() ) , nil
}

// Next is when it runs next by itself.
func ( one *Import ) Next() ( next *time.Time ) {
	if one.Paused || one.At == nil { return }
	last := one.StartedAt
	if last == nil { last = one.CreatedAt }
	if last == nil { return }
	next = nextDay( *one.At , one.Zone , *last )
	return
}

// IsDue says it is to be run now.
func ( one *Import ) IsDue() ( due bool ) {
	if one.State.IsActive() {
		due = isPastOrNone( one.RetryAt )
		return
	}
	next := one.Next()
	due = next != nil && isPast( *next )
	return
}

// nextDay is the first HH:MM after last, by the clock of zone. A zone that is
// not known is UTC.
func nextDay( at string , zone string , last time.Time ) ( next *time.Time ) {
	hour , minute , ok := wire.Clock( at )
	if ok == false { return }
	location := time.UTC
	if zone != "" && zone != "Local" {
		if found , err := time.LoadLocation( zone ); err == nil { location = found }
	}
	year , month , day := last.In( location ).Date()
	for offset := 0; offset < 2; offset++ {
		moment := zonedClock( location , year , month , day + offset , hour , minute )
		if moment.After( last ) {
			next = timePointer( time.Unix( moment.Unix() , 0 ).UTC() )
			return
		}
	}
	return
}

// zonedClock is the moment a wall clock shows in a zone. A time the clocks
// skip is put forward by the length of the skip, and one they show twice is
// the first of the two.
func zonedClock( location *time.Location , year int , month time.Month , day int , hour int , minute int ) ( moment time.Time ) {
	naive := time.Date( year , month , day , hour , minute , 0 , 0 , time.UTC )
	_ , before := naive.Add( -24 * time.Hour ).In( location ).Zone()
	_ , after := naive.Add( 24 * time.Hour ).In( location ).Zone()
	offsets := []int{ before }
	if after != before { offsets = append( offsets , after ) }
	found := false
	for _ , offset := range offsets {
		instant := naive.Add( -time.Duration( offset ) * time.Second )
		if _ , shown := instant.In( location ).Zone(); shown != offset { continue }
		if found == false || instant.Before( moment ) { moment = instant }
		found = true
	}
	if found == false { moment = naive.Add( -time.Duration( before ) * time.Second ) }
	return
}

// ListImports is every import, in the order they were added.
func ListImports( tx *db.Tx ) ( all []*Import , err error ) {
	all , err = listRecords[ Import ]( tx , db.BucketImports )
	if err != nil { return }
	sortOldestFirst( all , func( one *Import ) ( *time.Time , string ) { return one.CreatedAt , one.ID } )
	return
}

func GetImport( tx *db.Tx , id string ) ( one *Import , err error ) {
	one , err = getRecord[ Import ]( tx , db.BucketImports , []byte( id ) )
	if err == nil && one == nil { err = refusal.NotFound( "no such import" ) }
	return
}

func AddImport( tx *db.Tx , one *Import ) ( added *Import , err error ) {
	all , err := listRecords[ Import ]( tx , db.BucketImports )
	if err != nil { return }
	if len( all ) >= MostImports {
		err = refusal.Conflict( "at most %d imports can be added" , MostImports )
		return
	}
	made := *one
	made.ID = randomToken( 9 )
	made.CreatedAt = timePointer( nowUTC() )
	made.Begin()
	if err = tx.Put( db.BucketImports , []byte( made.ID ) , &made ); err != nil { return }
	added = &made
	return
}

// ChangeImport changes one as it is in the database, so what a run and the
// owner write at the same time does not undo each other.
func ChangeImport( tx *db.Tx , id string , change func( one *Import ) error ) ( one *Import , err error ) {
	one , err = GetImport( tx , id )
	if err != nil { return }
	if err = change( one ); err != nil {
		one = nil
		return
	}
	if err = tx.Put( db.BucketImports , []byte( id ) , one ); err != nil { one = nil }
	return
}

func RemoveImport( tx *db.Tx , id string ) ( err error ) {
	one , err := GetImport( tx , id )
	if err != nil { return }
	if one.State.IsActive() {
		err = refusal.Conflict( "stop the import first" )
		return
	}
	if err = tx.Delete( db.BucketImportSizes , []byte( id ) ); err != nil { return }
	err = tx.Delete( db.BucketImports , []byte( id ) )
	return
}

// ImportSize is what a file whose remote does not say how large it is had
// when it was read: its date and its size then. It is stored as [ date , size ].
type ImportSize struct {
	Date int64
	Size uint64
}

func ( size ImportSize ) MarshalJSON() ( raw []byte , err error ) {
	raw , err = json.Marshal( []any{ size.Date , size.Size } )
	return
}

func ( size *ImportSize ) UnmarshalJSON( raw []byte ) ( err error ) {
	var pair []json.RawMessage
	if err = json.Unmarshal( raw , &pair ); err != nil { return }
	if len( pair ) != 2 {
		err = fmt.Errorf( "invalid length %d, expected a tuple of size 2" , len( pair ) )
		return
	}
	var read ImportSize
	if err = json.Unmarshal( pair[ 0 ] , &read.Date ); err != nil { return }
	if err = json.Unmarshal( pair[ 1 ] , &read.Size ); err != nil { return }
	*size = read
	return
}

// ImportSizes are such files by path. Without them nothing would tell that
// such a file, a Google Doc for one, did not change.
type ImportSizes map[ string ]ImportSize

// GetImportSizes is what is kept of an import, empty when nothing is.
func GetImportSizes( tx *db.Tx , id string ) ( sizes ImportSizes , err error ) {
	found , err := getRecord[ ImportSizes ]( tx , db.BucketImportSizes , []byte( id ) )
	if err != nil { return }
	sizes = ImportSizes{}
	if found != nil && *found != nil { sizes = *found }
	return
}

func SaveImportSizes( tx *db.Tx , id string , sizes ImportSizes ) ( err error ) {
	if sizes == nil { sizes = ImportSizes{} }
	err = tx.Put( db.BucketImportSizes , []byte( id ) , sizes )
	return
}

// CheckImportRepoFree refuses while an import goes into this repo.
func CheckImportRepoFree( tx *db.Tx , repo string ) ( err error ) {
	one , err := findRecord[ Import ]( tx , db.BucketImports , func( one *Import ) bool { return one.Repo == repo } )
	if err == nil && one != nil { err = refusal.Conflict( "the import %s goes into %s: remove it first" , one.Name , repo ) }
	return
}

// CheckImportRemoteFree refuses while an import reads this remote.
func CheckImportRemoteFree( tx *db.Tx , remote string ) ( err error ) {
	one , err := findRecord[ Import ]( tx , db.BucketImports , func( one *Import ) bool { return one.Remote == remote } )
	if err == nil && one != nil { err = refusal.Conflict( "the import %s reads %s: remove it first" , one.Name , remote ) }
	return
}

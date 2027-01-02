package restic

import (
	errors "errors"
	sync "sync"
	atomic "sync/atomic"

	pace "resticbrowser/server/pace"
)

// Told to pages when one of these changed or went on.
const (
	MergesTopic      = "merges"
	MovesTopic       = "moves"
	ImportsTopic     = "imports"
	FolderMovesTopic = "folder_moves"
	ClonesTopic      = "clones"
)

// run is what everything that runs for long has: an id, and a way to end it.
type run struct {
	ID   string
	stop atomic.Bool
	// by_owner says the owner stopped it, and not the end of this program.
	by_owner atomic.Bool
	changed  func()
}

// begin fills in what every run has. changed tells the pages.
func ( one *run ) begin( id string , changed func() ) {
	one.ID , one.changed = id , changed
}

func ( one *run ) id() ( id string ) { return one.ID }

// halt has it end soon.
func ( one *run ) halt( by_owner bool ) {
	if by_owner { one.by_owner.Store( true ) }
	one.stop.Store( true )
}

func ( one *run ) IsStopping() ( stopping bool ) { return one.stop.Load() }

// running holds the one that runs, if one does.
type running[ L interface{ comparable ; id() string ; halt( by_owner bool ) } ] struct {
	mutex sync.Mutex
	now   L
}

// Live is the one with this id, if it is the one that runs.
func ( one *running[ L ] ) Live( id string ) ( live L , ok bool ) {
	one.mutex.Lock()
	defer one.mutex.Unlock()
	var none L
	if one.now == none || one.now.id() != id { return }
	live , ok = one.now , true
	return
}

// Stop is for the end of this program. What runs goes on at its next start.
func ( one *running[ L ] ) Stop() {
	one.mutex.Lock()
	defer one.mutex.Unlock()
	var none L
	if one.now != none { one.now.halt( false ) }
}

// isIdle says nothing runs.
func ( one *running[ L ] ) isIdle() ( idle bool ) {
	one.mutex.Lock()
	defer one.mutex.Unlock()
	var none L
	idle = one.now == none
	return
}

// end lets the next one run. It changes nothing once another one does.
func ( one *running[ L ] ) end( live L ) {
	one.mutex.Lock()
	defer one.mutex.Unlock()
	var none L
	if one.now == live { one.now = none }
}

// ---------------------------------------------------------------------------
// Merges and copies

type MergePhase int

const (
	// MergeReading counts what there is to copy.
	MergeReading MergePhase = iota
	MergeCopying
	MergeChecking
	MergeCombining
	// MergeClosing runs restic check over the new repo.
	MergeClosing
)

func ( phase MergePhase ) Name() ( name string ) {
	name = [ ... ]string{ "reading" , "copying" , "checking" , "combining" , "closing" }[ phase ]
	return
}

// MergeNow is what a merge does right now.
type MergeNow struct {
	Phase    MergePhase
	Part     int
	Snapshot int
	File     string
}

// MergeLive is the merge that runs, as others see it.
type MergeLive struct {
	run
	mutex sync.Mutex
	now   MergeNow
	// read is the bytes of files since the record was last saved.
	read    atomic.Uint64
	written atomic.Uint64
	folders atomic.Uint64
	pace    pace.Pace
}

// tell tells the pages, but not at every file.
func ( live *MergeLive ) tell() {
	if live.pace.IsDue() { live.changed() }
}

func ( live *MergeLive ) enter( phase MergePhase , part int , snapshot int ) {
	live.mutex.Lock()
	before := live.now
	live.now = MergeNow{ Phase: phase , Part: part , Snapshot: snapshot }
	live.mutex.Unlock()
	live.read.Store( 0 )
	if before.Phase != phase { live.pace.Restart() }
	live.changed()
}

// reads says which file is read, as text.
func ( live *MergeLive ) reads( shown string ) {
	live.mutex.Lock()
	defer live.mutex.Unlock()
	live.now.File = shown
}

func ( live *MergeLive ) didRead( bytes uint64 ) {
	live.read.Add( bytes )
	live.pace.Add( bytes )
	live.tell()
}

func ( live *MergeLive ) wrote( bytes uint64 ) { live.written.Add( bytes ) }

func ( live *MergeLive ) Now() ( now MergeNow ) {
	live.mutex.Lock()
	defer live.mutex.Unlock()
	now = live.now
	return
}

// JustRead is the bytes of files that the record does not have yet.
func ( live *MergeLive ) JustRead() ( bytes uint64 ) { return live.read.Load() }

func ( live *MergeLive ) JustWritten() ( bytes uint64 ) { return live.written.Load() }

func ( live *MergeLive ) Folders() ( count uint64 ) { return live.folders.Load() }

// Speed is the bytes of files in a second.
func ( live *MergeLive ) Speed() ( speed *uint64 ) { return live.pace.Speed() }

// sizeKey is a repo by its folder and its number of snapshots.
type sizeKey struct {
	folder    string
	snapshots int
}

// Merger has the running merge, if one is.
type Merger struct {
	running[ *MergeLive ]
	sizes_mutex sync.Mutex
	sizes       map[ sizeKey ]uint64
}

var errMergeStopped = errors.New( "the merge was stopped" )

// ---------------------------------------------------------------------------
// Moves and clones of a repo

type MovePhase int

const (
	MoveCopying MovePhase = iota
	MoveChecking
	// MoveWaiting is while a backup to the repo runs: it has to end first.
	MoveWaiting
	// MoveSwitching is the last look, with backups held up.
	MoveSwitching
	MoveDeleting
)

func ( phase MovePhase ) Name() ( name string ) {
	name = [ ... ]string{ "copying" , "checking" , "waiting" , "switching" , "deleting" }[ phase ]
	return
}

// MoveLive is the move or clone that runs, as others see it.
type MoveLive struct {
	run
	phase atomic.Int32
	Done  atomic.Uint64
	Total atomic.Uint64
	pace  pace.Pace
}

func newMoveLive( id string , changed func() ) ( live *MoveLive ) {
	live = &MoveLive{}
	live.begin( id , changed )
	return
}

func ( live *MoveLive ) Phase() ( phase MovePhase ) { return MovePhase( live.phase.Load() ) }

// Speed is the bytes in a second.
func ( live *MoveLive ) Speed() ( speed *uint64 ) { return live.pace.Speed() }

func ( live *MoveLive ) enter( phase MovePhase , done uint64 , total uint64 ) {
	live.phase.Store( int32( phase ) )
	live.Done.Store( done )
	live.Total.Store( total )
	live.pace.Restart()
	live.changed()
}

func ( live *MoveLive ) did( bytes uint64 ) {
	live.Done.Add( bytes )
	live.pace.Add( bytes )
	if live.pace.IsDue() { live.changed() }
}

// goOn is an error once it is to stop.
func ( live *MoveLive ) goOn() ( err error ) {
	if live.IsStopping() { err = errMoveStopped }
	return
}

var errMoveStopped = errors.New( "the move was stopped" )

// Mover has the running move, if one is.
type Mover struct{ running[ *MoveLive ] }

// Cloner has the running clone, if one is.
type Cloner struct{ running[ *MoveLive ] }

// ---------------------------------------------------------------------------
// Imports

// Counted is files and bytes.
type Counted struct {
	Files uint64
	Bytes uint64
}

// ImportLive is the import that runs, as others see it.
type ImportLive struct {
	run
	mutex sync.Mutex
	file  string
	total *Counted
	// Files, Bytes and Written are since the record was last saved.
	Files   atomic.Uint64
	Bytes   atomic.Uint64
	Written atomic.Uint64
	// Folders is how many were listed.
	Folders atomic.Uint64
	// DoneFiles and DoneBytes are how far the run is through all there is, with
	// what did not have to be read.
	DoneFiles atomic.Uint64
	DoneBytes atomic.Uint64
	pace      pace.Pace
}

func ( live *ImportLive ) File() ( file string ) {
	live.mutex.Lock()
	defer live.mutex.Unlock()
	file = live.file
	return
}

// Speed is the bytes in a second.
func ( live *ImportLive ) Speed() ( speed *uint64 ) { return live.pace.Speed() }

// Total is all there is, once it is counted.
func ( live *ImportLive ) Total() ( total *Counted ) {
	live.mutex.Lock()
	defer live.mutex.Unlock()
	total = live.total
	return
}

func ( live *ImportLive ) counted( files uint64 , bytes uint64 ) {
	live.mutex.Lock()
	live.total = &Counted{ Files: files , Bytes: bytes }
	live.mutex.Unlock()
	live.changed()
}

func ( live *ImportLive ) tell() {
	if live.pace.IsDue() { live.changed() }
}

func ( live *ImportLive ) reads( path string ) {
	live.mutex.Lock()
	defer live.mutex.Unlock()
	live.file = path
}

func ( live *ImportLive ) didRead( bytes uint64 ) {
	live.Bytes.Add( bytes )
	live.pace.Add( bytes )
	live.tell()
}

var errImportStopped = errors.New( "the import was stopped" )

// Importer has the running import, if one is.
type Importer struct{ running[ *ImportLive ] }

// ---------------------------------------------------------------------------
// Moves of a folder inside the snapshots

// FolderMoveLive is the move of a folder that runs, as others see it. It counts
// snapshots.
type FolderMoveLive struct {
	run
	mutex sync.Mutex
	phase string
	Done  atomic.Uint64
	Total atomic.Uint64
}

func ( live *FolderMoveLive ) Phase() ( phase string ) {
	live.mutex.Lock()
	defer live.mutex.Unlock()
	phase = live.phase
	return
}

func ( live *FolderMoveLive ) enter( phase string , total int ) {
	live.mutex.Lock()
	live.phase = phase
	live.mutex.Unlock()
	live.Done.Store( 0 )
	live.Total.Store( uint64( total ) )
	live.changed()
}

// didOne says one more snapshot is done. It is an error once it is to stop.
func ( live *FolderMoveLive ) didOne() ( err error ) {
	live.Done.Add( 1 )
	live.changed()
	err = live.goOn()
	return
}

func ( live *FolderMoveLive ) goOn() ( err error ) {
	if live.IsStopping() { err = errMoveStopped }
	return
}

// Rearranger has the running move of a folder, if one is.
type Rearranger struct{ running[ *FolderMoveLive ] }

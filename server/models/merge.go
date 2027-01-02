package models

import (
	bytes "bytes"
	json "encoding/json"
	time "time"

	db "resticbrowser/server/db"
	refusal "resticbrowser/server/refusal"
)

// Merges of several restic repos into a new one, and copies of the snapshots
// of one into another: what was asked, and how far each has come, so one goes
// on after a restart. All of it is in control.db.

// JobState is how far a merge, copy, move, import or clone has come. The zero
// value is Running.
type JobState uint8

const (
	StateRunning JobState = iota
	// StateWaiting is a drive that is not connected. It goes on when the drive is back.
	StateWaiting
	StateStopped
	StateFailed
	StateDone
)

var jobStateWords = []string{ "running" , "waiting" , "stopped" , "failed" , "done" }

// Name is the word in the JSON.
func ( state JobState ) Name() ( name string ) {
	name = jobStateWords[ state ]
	return
}

// IsActive says it goes on without being asked.
func ( state JobState ) IsActive() ( active bool ) {
	active = state == StateRunning || state == StateWaiting
	return
}

func ( state JobState ) MarshalJSON() ( raw []byte , err error ) {
	raw , err = json.Marshal( state.Name() )
	return
}

func ( state *JobState ) UnmarshalJSON( raw []byte ) ( err error ) {
	index , err := readEnum( raw , jobStateWords )
	if err == nil { *state = JobState( index ) }
	return
}

// MergeKind is what a record is. A record from before there were copies is a merge.
type MergeKind uint8

const (
	// KindMerge is several repos into a new one, and a snapshot that holds everything.
	KindMerge MergeKind = iota
	// KindCopy is the snapshots of one repo, as they are, into another that is there.
	KindCopy
)

var mergeKindWords = []string{ "merge" , "copy" }

func ( kind MergeKind ) Name() ( name string ) {
	name = mergeKindWords[ kind ]
	return
}

func ( kind MergeKind ) MarshalJSON() ( raw []byte , err error ) {
	raw , err = json.Marshal( kind.Name() )
	return
}

func ( kind *MergeKind ) UnmarshalJSON( raw []byte ) ( err error ) {
	index , err := readEnum( raw , mergeKindWords )
	if err == nil { *kind = MergeKind( index ) }
	return
}

// MergeLayout is where the files of the old repos go.
type MergeLayout uint8

const (
	// LayoutClean is a folder for each repo, without the old path above its files.
	LayoutClean MergeLayout = iota
	// LayoutFull is a folder for each repo, with the whole old path in it.
	LayoutFull
	// LayoutBlended is the old paths of all repos in one tree.
	LayoutBlended
)

var mergeLayoutWords = []string{ "clean" , "full" , "blended" }

// ParseMergeLayout reads a word of a request: any other is clean.
func ParseMergeLayout( text string ) ( layout MergeLayout ) {
	switch text {
	case "full":
		layout = LayoutFull
	case "blended":
		layout = LayoutBlended
	}
	return
}

func ( layout MergeLayout ) Name() ( name string ) {
	name = mergeLayoutWords[ layout ]
	return
}

func ( layout MergeLayout ) MarshalJSON() ( raw []byte , err error ) {
	raw , err = json.Marshal( layout.Name() )
	return
}

func ( layout *MergeLayout ) UnmarshalJSON( raw []byte ) ( err error ) {
	index , err := readEnum( raw , mergeLayoutWords )
	if err == nil { *layout = MergeLayout( index ) }
	return
}

// Damaged is a file of an old repo that could not be read.
type Damaged struct {
	// Path is where it would be in the new repo.
	Path    string `json:"path"`
	Problem string `json:"problem"`
}

// MergeCopied is one old snapshot and the new one made from it.
type MergeCopied struct {
	// ID is the old snapshot.
	ID   string `json:"id"`
	Host string `json:"host"`
	// Time is in milliseconds since 1970.
	Time int64 `json:"time"`
	// Strip is the folder of the old snapshot whose contents are taken.
	Strip string `json:"strip"`
	// Put is where they are put.
	Put string `json:"put"`
	// Paths are the backed-up folders, as they are named in the new repo.
	Paths []string `json:"paths"`
	// Counted says how much is to be read, once it was counted.
	Counted bool   `json:"counted"`
	Bytes   uint64 `json:"bytes"`
	Files   uint64 `json:"files"`
	// Alone says a file changed and kept its size and dates, so nothing is
	// taken over from the snapshot before.
	Alone bool `json:"alone"`
	// Held is the last step's snapshot, which is not in the repo, and Reached how far it came.
	Held    string `json:"held"`
	Reached uint64 `json:"reached"`
	Read    uint64 `json:"read"`
	// Added is what of it the new repo did not have yet.
	Added   uint64    `json:"added"`
	Damaged []Damaged `json:"damaged"`
	// LeftOut is damaged files the owner goes on without.
	LeftOut []Damaged `json:"left_out"`
	// Made is the new snapshot.
	Made string `json:"made"`
	// Anew says the one that was there already is not the same, so no other is looked for.
	Anew    bool `json:"anew"`
	Checked bool `json:"checked"`
}

// MarshalJSON writes the lists as lists, never null.
func ( copied MergeCopied ) MarshalJSON() ( raw []byte , err error ) {
	type plain MergeCopied
	copied.Paths = nonNil( copied.Paths )
	copied.Damaged = nonNil( copied.Damaged )
	copied.LeftOut = nonNil( copied.LeftOut )
	raw , err = json.Marshal( plain( copied ) )
	return
}

// MergePart is one old repo.
type MergePart struct {
	Repo string `json:"repo"`
	// Volume is the folder it gets in the new repo. Empty in a blended tree.
	Volume    string        `json:"volume"`
	Snapshots []MergeCopied `json:"snapshots"`
}

// MarshalJSON writes the snapshots as a list, never null.
func ( part MergePart ) MarshalJSON() ( raw []byte , err error ) {
	type plain MergePart
	part.Snapshots = nonNil( part.Snapshots )
	raw , err = json.Marshal( plain( part ) )
	return
}

// IsDone says every snapshot was checked.
func ( part *MergePart ) IsDone() ( done bool ) {
	done = true
	for _ , copied := range part.Snapshots {
		if copied.Checked == false { done = false }
	}
	return
}

// Merge is one merge or copy.
type Merge struct {
	ID   string `json:"id"`
	Kind MergeKind `json:"kind"`
	// Target is the name of the repo that is written to.
	Target string      `json:"target"`
	Layout MergeLayout `json:"layout"`
	// Check says every file is read back.
	Check   bool       `json:"check"`
	State   JobState   `json:"state"`
	Problem string     `json:"problem"`
	Parts   []MergePart `json:"parts"`
	// Known is every snapshot a copied repo had when it was last asked for,
	// picked or not. Any other is new.
	Known []string `json:"known"`
	// Combined is the snapshot that holds everything. A copy has none.
	Combined string `json:"combined"`
	// Written is how much was written to the new repo.
	Written   uint64     `json:"written"`
	StartedAt *time.Time `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	// At is every day at this time, HH:MM. Only a copy can have one.
	At     *string `json:"at"`
	Zone   string  `json:"zone"`
	Paused bool    `json:"paused"`
	// LastStart is when it last began by itself, or had nothing to do.
	LastStart *time.Time `json:"last_start"`
	// RetryAt is when to look again, as a repo was not there.
	RetryAt *time.Time `json:"retry_at"`
	// LastSuccess is when everything was last copied.
	LastSuccess *time.Time `json:"last_success"`
}

// MarshalJSON writes the lists as lists, never null.
func ( merge Merge ) MarshalJSON() ( raw []byte , err error ) {
	type plain Merge
	merge.Parts = nonNil( merge.Parts )
	merge.Known = nonNil( merge.Known )
	raw , err = json.Marshal( plain( merge ) )
	return
}

// Next is when it runs next by itself.
func ( merge *Merge ) Next() ( next *time.Time ) {
	if merge.Paused || merge.State.IsActive() || merge.At == nil { return }
	if merge.RetryAt != nil {
		next = merge.RetryAt
		return
	}
	last := laterTime( merge.LastStart , merge.StartedAt )
	if last == nil { return }
	next = nextDay( *merge.At , merge.Zone , *last )
	return
}

func ( merge *Merge ) IsDue() ( due bool ) {
	next := merge.Next()
	due = next != nil && isPast( *next )
	return
}

// needsRepos says it is not done, and other work has to leave its repos alone.
// A daily copy that waits for its next try does not hold anything up.
func ( merge *Merge ) needsRepos() ( needs bool ) {
	needs = merge.State.IsActive() || ( merge.State != StateDone && merge.At == nil )
	return
}

// usesRepo says the repo is the target or one of the parts.
func ( merge *Merge ) usesRepo( repo string ) ( uses bool ) {
	uses = merge.Target == repo
	for _ , part := range merge.Parts {
		if part.Repo == repo { uses = true }
	}
	return
}

// checkNoneMoves refuses while a repo it needs is on its way to another place.
func ( merge *Merge ) checkNoneMoves( tx *db.Tx ) ( err error ) {
	if err = CheckRepoMoveFree( tx , merge.Target ); err != nil { return }
	for index := range merge.Parts {
		if merge.Parts[ index ].IsDone() { continue }
		if err = CheckRepoMoveFree( tx , merge.Parts[ index ].Repo ); err != nil { return }
	}
	return
}

// LeaveOutDamaged means the files that could not be read are no longer asked for.
func ( merge *Merge ) LeaveOutDamaged() {
	for part := range merge.Parts {
		for index := range merge.Parts[ part ].Snapshots {
			one := &merge.Parts[ part ].Snapshots[ index ]
			one.LeftOut = append( one.LeftOut , one.Damaged... )
			one.Damaged = []Damaged{}
		}
	}
}

// sameMerge says two merges would be stored the same.
func sameMerge( a *Merge , b *Merge ) ( same bool ) {
	left , left_err := json.Marshal( a )
	right , right_err := json.Marshal( b )
	same = left_err == nil && right_err == nil && bytes.Equal( left , right )
	return
}

// cloneMerge is a copy that shares nothing with merge.
func cloneMerge( merge *Merge ) ( clone *Merge ) {
	raw , _ := json.Marshal( merge )
	clone = &Merge{}
	json.Unmarshal( raw , clone )
	return
}

// ListMerges is every merge, newest first.
func ListMerges( tx *db.Tx ) ( all []*Merge , err error ) {
	all , err = listRecords[ Merge ]( tx , db.BucketMerges )
	if err != nil { return }
	sortNewestFirst( all , func( one *Merge ) ( *time.Time , string ) { return one.StartedAt , one.ID } )
	return
}

func GetMerge( tx *db.Tx , id string ) ( merge *Merge , err error ) {
	merge , err = getRecord[ Merge ]( tx , db.BucketMerges , []byte( id ) )
	if err == nil && merge == nil { err = refusal.NotFound( "no such merge" ) }
	return
}

// GetMergeOfKind is one of this kind. The other kind has its own screen and is not found here.
func GetMergeOfKind( tx *db.Tx , kind MergeKind , id string ) ( merge *Merge , err error ) {
	merge , err = getRecord[ Merge ]( tx , db.BucketMerges , []byte( id ) )
	if err != nil { return }
	if merge == nil || merge.Kind != kind {
		merge = nil
		err = refusal.NotFound( "no such %s" , kind.Name() )
	}
	return
}

// ActiveMerge is the merge that runs, or that goes on by itself.
func ActiveMerge( tx *db.Tx ) ( merge *Merge , err error ) {
	merge , err = findRecord[ Merge ]( tx , db.BucketMerges , func( one *Merge ) bool { return one.State.IsActive() } )
	return
}

// CheckNoMergeActive refuses while a merge runs or waits.
func CheckNoMergeActive( tx *db.Tx ) ( err error ) {
	active , err := ActiveMerge( tx )
	if err == nil && active != nil { err = refusal.Conflict( "another merge or copy is running: only one runs at a time" ) }
	return
}

func AddMerge( tx *db.Tx , merge *Merge ) ( added *Merge , err error ) {
	if err = CheckNoMergeActive( tx ); err != nil { return }
	if err = merge.checkNoneMoves( tx ); err != nil { return }
	made := *merge
	made.ID = randomToken( 9 )
	made.State = StateRunning
	made.StartedAt = timePointer( nowUTC() )
	if err = tx.Put( db.BucketMerges , []byte( made.ID ) , &made ); err != nil { return }
	added = &made
	return
}

// SaveMerge writes down how far a run came. The schedule stays as the owner
// may have changed it meanwhile.
func SaveMerge( tx *db.Tx , merge *Merge ) ( err error ) {
	own , err := GetMerge( tx , merge.ID )
	if err != nil { return }
	saved := *merge
	saved.At , saved.Zone , saved.Paused = own.At , own.Zone , own.Paused
	err = tx.Put( db.BucketMerges , []byte( merge.ID ) , &saved )
	return
}

// ChangeMerge changes one as it is in the database.
func ChangeMerge( tx *db.Tx , id string , change func( merge *Merge ) error ) ( merge *Merge , err error ) {
	merge , err = GetMerge( tx , id )
	if err != nil { return }
	if err = change( merge ); err != nil {
		merge = nil
		return
	}
	if err = tx.Put( db.BucketMerges , []byte( id ) , merge ); err != nil { merge = nil }
	return
}

// AddMergeBack adds the way back of a daily copy, which runs once that one is done.
func AddMergeBack( tx *db.Tx , there *Merge ) ( back *Merge , err error ) {
	target := ""
	if len( there.Parts ) > 0 { target = there.Parts[ 0 ].Repo }
	var at *string
	if there.At != nil {
		text := *there.At
		at = &text
	}
	back = &Merge{
		ID: randomToken( 9 ),
		Kind: KindCopy,
		Target: target,
		Check: there.Check,
		State: StateDone,
		Parts: []MergePart{ { Repo: there.Target } },
		StartedAt: there.StartedAt,
		At: at,
		Zone: there.Zone,
		RetryAt: there.StartedAt,
	}
	if err = tx.Put( db.BucketMerges , []byte( back.ID ) , back ); err != nil { back = nil }
	return
}

// ForgetMergeRepo means no copy from or into this repo runs by itself any more.
func ForgetMergeRepo( tx *db.Tx , repo string ) ( err error ) {
	all , err := listRecords[ Merge ]( tx , db.BucketMerges )
	if err != nil { return }
	for _ , one := range all {
		if one.At != nil && one.usesRepo( repo ) {
			one.At , one.RetryAt = nil , nil
			if err = tx.Put( db.BucketMerges , []byte( one.ID ) , one ); err != nil { return }
		}
	}
	return
}

// GoOnMerge changes a merge that is not running and has it go on.
func GoOnMerge( tx *db.Tx , id string , change func( merge *Merge ) error ) ( merge *Merge , err error ) {
	found , err := GetMerge( tx , id )
	if err != nil { return }
	if err = CheckNoMergeActive( tx ); err != nil { return }
	if err = change( found ); err != nil { return }
	if err = found.checkNoneMoves( tx ); err != nil { return }
	found.State = StateRunning
	found.Problem = ""
	found.EndedAt , found.RetryAt = nil , nil
	if err = tx.Put( db.BucketMerges , []byte( id ) , found ); err != nil { return }
	merge = found
	return
}

func RemoveMerge( tx *db.Tx , id string ) ( err error ) {
	merge , err := GetMerge( tx , id )
	if err != nil { return }
	if merge.State.IsActive() {
		err = refusal.Conflict( "stop the %s first" , merge.Kind.Name() )
		return
	}
	err = tx.Delete( db.BucketMerges , []byte( id ) )
	return
}

// CheckMergeRepoFree refuses while a merge that is not done needs this repo.
func CheckMergeRepoFree( tx *db.Tx , repo string ) ( err error ) {
	busy , err := findRecord[ Merge ]( tx , db.BucketMerges , func( merge *Merge ) bool {
		return merge.needsRepos() && merge.usesRepo( repo )
	})
	if err == nil && busy != nil {
		kind := busy.Kind.Name()
		err = refusal.Conflict( "a %s that is not done needs this repo: finish or remove the %s first" , kind , kind )
	}
	return
}

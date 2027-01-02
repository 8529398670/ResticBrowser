package models

import (
	time "time"

	db "resticbrowser/server/db"
	places "resticbrowser/server/places"
	refusal "resticbrowser/server/refusal"
)

// Clones of repos that are kept somewhere else, made once or brought up to
// date every day: where each is, and how far it is. All of it is in
// control.db.

// MostClones is how many clones can be added.
const MostClones = 100

// RepoClone is a clone of a repo.
type RepoClone struct {
	ID   string       `json:"id"`
	Repo string       `json:"repo"`
	To   places.Place `json:"to"`
	// At is HH:MM for every day, by the clock of Zone.
	At      *string  `json:"at"`
	Zone    string   `json:"zone"`
	Paused  bool     `json:"paused"`
	State   JobState `json:"state"`
	Problem string   `json:"problem"`
	// RetryAt is when one that waits is tried again.
	RetryAt *time.Time `json:"retry_at"`
	// IsWhole says all of it was there once, and was read back. From then on
	// only new files are read back.
	IsWhole bool `json:"is_whole"`
	// Checked says that until then, every file up to this one was.
	Checked string `json:"checked"`
	// Bytes is how large the repo was at the last look.
	Bytes uint64 `json:"bytes"`
	// SentFiles and SentBytes are what the last run sent.
	SentFiles uint64     `json:"sent_files"`
	SentBytes uint64     `json:"sent_bytes"`
	CreatedAt *time.Time `json:"created_at"`
	StartedAt *time.Time `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	// LastSuccess is when the clone had all the repo had then.
	LastSuccess *time.Time `json:"last_success"`
}

// Begin starts a new run.
func ( one *RepoClone ) Begin() {
	one.State , one.Problem , one.RetryAt = StateRunning , "" , nil
	one.SentFiles , one.SentBytes = 0 , 0
	one.StartedAt , one.EndedAt = timePointer( nowUTC() ) , nil
}

// Next is when it runs next by itself.
func ( one *RepoClone ) Next() ( next *time.Time ) {
	if one.Paused || one.At == nil { return }
	last := one.StartedAt
	if last == nil { last = one.CreatedAt }
	if last == nil { return }
	next = nextDay( *one.At , one.Zone , *last )
	return
}

// IsDue says it is to be run now.
func ( one *RepoClone ) IsDue() ( due bool ) {
	if one.State.IsActive() {
		due = isPastOrNone( one.RetryAt )
		return
	}
	next := one.Next()
	due = next != nil && isPast( *next )
	return
}

// ListClones is every clone, in the order they were added.
func ListClones( tx *db.Tx ) ( all []*RepoClone , err error ) {
	all , err = listRecords[ RepoClone ]( tx , db.BucketClones )
	if err != nil { return }
	sortOldestFirst( all , func( one *RepoClone ) ( *time.Time , string ) { return one.CreatedAt , one.ID } )
	return
}

func GetClone( tx *db.Tx , id string ) ( one *RepoClone , err error ) {
	one , err = getRecord[ RepoClone ]( tx , db.BucketClones , []byte( id ) )
	if err == nil && one == nil { err = refusal.NotFound( "no such clone" ) }
	return
}

func AddClone( tx *db.Tx , one *RepoClone ) ( added *RepoClone , err error ) {
	all , err := listRecords[ RepoClone ]( tx , db.BucketClones )
	if err != nil { return }
	if len( all ) >= MostClones {
		err = refusal.Conflict( "at most %d clones can be added" , MostClones )
		return
	}
	for _ , other := range all {
		if other.To.Is( &one.To ) {
			err = conflictField( "folder" , "there is a clone in that folder already" )
			return
		}
	}
	made := *one
	made.ID = randomToken( 9 )
	made.CreatedAt = timePointer( nowUTC() )
	made.Begin()
	if err = tx.Put( db.BucketClones , []byte( made.ID ) , &made ); err != nil { return }
	added = &made
	return
}

// ChangeClone changes one as it is in the database, so what a run and the
// owner write at the same time does not undo each other.
func ChangeClone( tx *db.Tx , id string , change func( one *RepoClone ) error ) ( one *RepoClone , err error ) {
	one , err = GetClone( tx , id )
	if err != nil { return }
	if err = change( one ); err != nil {
		one = nil
		return
	}
	if err = tx.Put( db.BucketClones , []byte( id ) , one ); err != nil { one = nil }
	return
}

func RemoveClone( tx *db.Tx , id string ) ( removed *RepoClone , err error ) {
	one , err := GetClone( tx , id )
	if err != nil { return }
	if one.State.IsActive() {
		err = refusal.Conflict( "stop the clone first" )
		return
	}
	if err = tx.Delete( db.BucketClones , []byte( id ) ); err != nil { return }
	removed = one
	return
}

// ForgetCloneRepo forgets the clones of a repo that is removed from this app. Their files stay.
func ForgetCloneRepo( tx *db.Tx , repo string ) ( err error ) {
	all , err := ListClones( tx )
	if err != nil { return }
	for _ , one := range all {
		if one.Repo != repo { continue }
		if _ , err = RemoveClone( tx , one.ID ); err != nil { return }
	}
	return
}

// CheckCloneRemoteFree refuses while there is a clone on this remote.
func CheckCloneRemoteFree( tx *db.Tx , remote string ) ( err error ) {
	one , err := findRecord[ RepoClone ]( tx , db.BucketClones , func( one *RepoClone ) bool { return one.To.Remote == remote } )
	if err == nil && one != nil { err = refusal.Conflict( "a clone of %s is on %s: remove it first" , one.Repo , remote ) }
	return
}

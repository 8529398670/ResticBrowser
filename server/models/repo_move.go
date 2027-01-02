package models

import (
	json "encoding/json"
	time "time"

	db "resticbrowser/server/db"
	places "resticbrowser/server/places"
	refusal "resticbrowser/server/refusal"
)

// Repos on their way to another place: what was asked, and how far each has
// come, so one goes on after a restart. All of it is in control.db.

// MoveStep is where a move is.
type MoveStep uint8

const (
	// StepCopying is to the new place, and reading it back there.
	StepCopying MoveStep = iota
	// StepDeleting is the repo at its new place, and the old copy going.
	StepDeleting
	// StepUndoing is the move given up, and the unfinished copy going.
	StepUndoing
)

var moveStepWords = []string{ "copying" , "deleting" , "undoing" }

func ( step MoveStep ) Name() ( name string ) {
	name = moveStepWords[ step ]
	return
}

func ( step MoveStep ) MarshalJSON() ( raw []byte , err error ) {
	raw , err = json.Marshal( step.Name() )
	return
}

func ( step *MoveStep ) UnmarshalJSON( raw []byte ) ( err error ) {
	index , err := readEnum( raw , moveStepWords )
	if err == nil { *step = MoveStep( index ) }
	return
}

// RepoMove is a repo on its way to another place.
type RepoMove struct {
	ID      string   `json:"id"`
	Repo    string   `json:"repo"`
	State   JobState `json:"state"`
	Problem string   `json:"problem"`
	// RetryAt is when one that waits for a remote is tried again.
	RetryAt *time.Time   `json:"retry_at"`
	Step    MoveStep     `json:"step"`
	KeepOld bool         `json:"keep_old"`
	From    places.Place `json:"from"`
	To      places.Place `json:"to"`
	// Checked says every file of the new copy up to this one was read back.
	Checked string `json:"checked"`
	Bytes   uint64 `json:"bytes"`
	// Renaming says the folder is about to be renamed, which leaves nothing at the old place.
	Renaming bool `json:"renaming"`
	// Deleting says files are being deleted, so what is left of that copy is not whole.
	Deleting bool `json:"deleting"`
	// Left is what was not restic's in the deleted copy, and stays.
	Left      uint64     `json:"left"`
	StartedAt *time.Time `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
}

// ListRepoMoves is every move, newest first.
func ListRepoMoves( tx *db.Tx ) ( all []*RepoMove , err error ) {
	all , err = listRecords[ RepoMove ]( tx , db.BucketMoves )
	if err != nil { return }
	sortNewestFirst( all , func( one *RepoMove ) ( *time.Time , string ) { return one.StartedAt , one.ID } )
	return
}

func GetRepoMove( tx *db.Tx , id string ) ( one *RepoMove , err error ) {
	one , err = getRecord[ RepoMove ]( tx , db.BucketMoves , []byte( id ) )
	if err == nil && one == nil { err = refusal.NotFound( "no such move" ) }
	return
}

func AddRepoMove( tx *db.Tx , one *RepoMove ) ( added *RepoMove , err error ) {
	if err = CheckRepoMoveFree( tx , one.Repo ); err != nil { return }
	made := *one
	made.ID = randomToken( 9 )
	made.State = StateRunning
	made.StartedAt = timePointer( nowUTC() )
	if err = SaveRepoMove( tx , &made ); err != nil { return }
	added = &made
	return
}

func SaveRepoMove( tx *db.Tx , one *RepoMove ) ( err error ) {
	err = tx.Put( db.BucketMoves , []byte( one.ID ) , one )
	return
}

func RemoveRepoMove( tx *db.Tx , id string ) ( err error ) {
	err = tx.Delete( db.BucketMoves , []byte( id ) )
	return
}

// CheckRepoMoveFree refuses while a move of this repo is not done.
func CheckRepoMoveFree( tx *db.Tx , repo string ) ( err error ) {
	active , err := FolderMoveIsActive( tx , repo )
	if err != nil { return }
	if active {
		err = refusal.Conflict( "a folder of %s is being moved: wait for it or stop it first" , repo )
		return
	}
	found , err := findRecord[ RepoMove ]( tx , db.BucketMoves , func( one *RepoMove ) bool { return one.State != StateDone && one.Repo == repo } )
	if err == nil && found != nil { err = refusal.Conflict( "a move of %s is not done: finish it or remove it from the list first" , repo ) }
	return
}

// CheckMoveRemoteFree refuses while a move to or from this remote is not done.
func CheckMoveRemoteFree( tx *db.Tx , remote string ) ( err error ) {
	found , err := findRecord[ RepoMove ]( tx , db.BucketMoves , func( one *RepoMove ) bool {
		return one.State != StateDone && ( one.From.Remote == remote || one.To.Remote == remote )
	})
	if err == nil && found != nil { err = refusal.Conflict( "a move of %s uses %s: finish it or remove it from the list first" , found.Repo , remote ) }
	return
}

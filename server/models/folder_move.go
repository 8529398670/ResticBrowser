package models

import (
	json "encoding/json"
	time "time"

	db "resticbrowser/server/db"
	refusal "resticbrowser/server/refusal"
)

// Folders that are moved to another place inside their repo: what was asked,
// and how far each has come, so one goes on after a restart. All of it is in
// control.db.

// FolderPair is a snapshot that has the folder, and the one that takes its place.
type FolderPair struct {
	Old string `json:"old"`
	// New is empty until it is made.
	New string `json:"new"`
}

// FolderMove is a folder on its way to another place inside its repo.
type FolderMove struct {
	ID   string `json:"id"`
	Repo string `json:"repo"`
	// From is the whole path of the folder, and To the one it gets: /Misc/Notes.
	From      string       `json:"from"`
	To        string       `json:"to"`
	State     JobState     `json:"state"`
	Problem   string       `json:"problem"`
	Snapshots []FolderPair `json:"snapshots"`
	// Clashes are files that would get the same path, which is why it failed.
	Clashes []string `json:"clashes"`
	// Followed says what refers to the old snapshots or the old place was changed.
	Followed  bool       `json:"followed"`
	StartedAt *time.Time `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
}

// MarshalJSON writes the lists as lists, never null.
func ( one FolderMove ) MarshalJSON() ( raw []byte , err error ) {
	type plain FolderMove
	one.Snapshots = nonNil( one.Snapshots )
	one.Clashes = nonNil( one.Clashes )
	raw , err = json.Marshal( plain( one ) )
	return
}

// ListFolderMoves is every one, newest first.
func ListFolderMoves( tx *db.Tx ) ( all []*FolderMove , err error ) {
	all , err = listRecords[ FolderMove ]( tx , db.BucketFolderMoves )
	if err != nil { return }
	sortNewestFirst( all , func( one *FolderMove ) ( *time.Time , string ) { return one.StartedAt , one.ID } )
	return
}

func GetFolderMove( tx *db.Tx , id string ) ( one *FolderMove , err error ) {
	one , err = getRecord[ FolderMove ]( tx , db.BucketFolderMoves , []byte( id ) )
	if err == nil && one == nil { err = refusal.NotFound( "no such move" ) }
	return
}

func SaveFolderMove( tx *db.Tx , one *FolderMove ) ( err error ) {
	err = tx.Put( db.BucketFolderMoves , []byte( one.ID ) , one )
	return
}

func AddFolderMove( tx *db.Tx , one *FolderMove ) ( added *FolderMove , err error ) {
	if err = checkFolderMoveStartable( tx , one.Repo ); err != nil { return }
	made := *one
	made.ID = randomToken( 9 )
	made.State = StateRunning
	made.StartedAt = timePointer( nowUTC() )
	if err = SaveFolderMove( tx , &made ); err != nil { return }
	added = &made
	return
}

// GoOnFolderMove has a stopped or failed one go on.
func GoOnFolderMove( tx *db.Tx , id string ) ( one *FolderMove , err error ) {
	found , err := GetFolderMove( tx , id )
	if err != nil { return }
	if found.State.IsActive() || found.State == StateDone {
		err = refusal.Conflict( "the move is running or done" )
		return
	}
	if err = checkFolderMoveStartable( tx , found.Repo ); err != nil { return }
	found.State , found.Problem , found.EndedAt = StateRunning , "" , nil
	found.Clashes = []string{}
	if err = SaveFolderMove( tx , found ); err != nil { return }
	one = found
	return
}

func RemoveFolderMove( tx *db.Tx , id string ) ( err error ) {
	one , err := GetFolderMove( tx , id )
	if err != nil { return }
	if one.State.IsActive() {
		err = refusal.Conflict( "stop the move first" )
		return
	}
	err = tx.Delete( db.BucketFolderMoves , []byte( id ) )
	return
}

// FolderMoveIsActive says whether a folder of this repo is being moved.
func FolderMoveIsActive( tx *db.Tx , repo string ) ( active bool , err error ) {
	found , err := findRecord[ FolderMove ]( tx , db.BucketFolderMoves , func( one *FolderMove ) bool { return one.State.IsActive() && one.Repo == repo } )
	active = found != nil
	return
}

// checkFolderMoveStartable refuses while something else that is not done needs the repo as it is.
func checkFolderMoveStartable( tx *db.Tx , repo string ) ( err error ) {
	if err = CheckRepoMoveFree( tx , repo ); err != nil { return }
	if err = CheckFolderMoveSettled( tx , repo ); err != nil { return }
	found , err := findRecord[ Import ]( tx , db.BucketImports , func( one *Import ) bool { return one.Repo == repo && one.State.IsActive() } )
	if err == nil && found != nil { err = refusal.Conflict( "the import %s into %s is not done: wait for it or stop it first" , found.Name , repo ) }
	return
}

// CheckFolderMoveSettled refuses while an import, merge or copy is half way:
// it goes on from snapshots that are to be replaced.
func CheckFolderMoveSettled( tx *db.Tx , repo string ) ( err error ) {
	half , err := findRecord[ Import ]( tx , db.BucketImports , func( one *Import ) bool { return one.Repo == repo && one.Held != "" } )
	if err != nil { return }
	if half != nil {
		err = refusal.Conflict( "the import %s into %s was cut off half way: finish or remove it first" , half.Name , repo )
		return
	}
	needs , err := findRecord[ Merge ]( tx , db.BucketMerges , func( one *Merge ) bool { return one.State != StateDone && one.usesRepo( repo ) } )
	if err == nil && needs != nil {
		kind := needs.Kind.Name()
		err = refusal.Conflict( "a %s that is not done needs this repo: finish or remove the %s first" , kind , kind )
	}
	return
}

// FollowFolderMove has imports, merges and copies refer to the new
// snapshots, and imports into the moved folder go to its new place. place
// answers the new path of one. It answers false, with nothing changed, while
// an import runs.
func FollowFolderMove( tx *db.Tx , one *FolderMove , place func( path string ) string ) ( followed bool , err error ) {
	renamed := map[ string ]string{}
	for _ , pair := range one.Snapshots { renamed[ pair.Old ] = pair.New }
	change := func( id *string ) {
		if new , found := renamed[ *id ]; found { *id = new }
	}
	all , err := listRecords[ Import ]( tx , db.BucketImports )
	if err != nil { return }
	imports := []*Import{}
	for _ , import_ := range all {
		if import_.Repo == one.Repo { imports = append( imports , import_ ) }
	}
	for _ , import_ := range imports {
		if import_.State == StateRunning { return }
	}
	for _ , import_ := range imports {
		change( &import_.Snapshot )
		if one.Followed == false { import_.Put = place( import_.Put ) }
		if err = tx.Put( db.BucketImports , []byte( import_.ID ) , import_ ); err != nil { return }
	}
	merges , err := listRecords[ Merge ]( tx , db.BucketMerges )
	if err != nil { return }
	for _ , merge := range merges {
		before := cloneMerge( merge )
		if merge.Target == one.Repo {
			change( &merge.Combined )
			for part := range merge.Parts {
				for index := range merge.Parts[ part ].Snapshots { change( &merge.Parts[ part ].Snapshots[ index ].Made ) }
			}
		}
		is_read := false
		for part := range merge.Parts {
			if merge.Parts[ part ].Repo != one.Repo { continue }
			is_read = true
			for index := range merge.Parts[ part ].Snapshots { change( &merge.Parts[ part ].Snapshots[ index ].ID ) }
		}
		if is_read {
			for index := range merge.Known { change( &merge.Known[ index ] ) }
		}
		if sameMerge( merge , before ) == false {
			if err = tx.Put( db.BucketMerges , []byte( merge.ID ) , merge ); err != nil { return }
		}
	}
	one.Followed = true
	if err = SaveFolderMove( tx , one ); err != nil { return }
	followed = true
	return
}

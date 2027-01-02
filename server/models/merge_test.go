package models

import (
	testing "testing"
	time "time"

	db "resticbrowser/server/db"
	places "resticbrowser/server/places"
)

func TestEnumsAreWordsAndZeroIsTheirDefault( t *testing.T ) {
	roundTrip( t , `"waiting"` , new( JobState ) )
	roundTrip( t , `"copy"` , new( MergeKind ) )
	roundTrip( t , `"blended"` , new( MergeLayout ) )
	roundTrip( t , `"undoing"` , new( MoveStep ) )
	if StateRunning != 0 || KindMerge != 0 || LayoutClean != 0 || StepCopying != 0 { t.Error( "a zero is not the Rust default" ) }
	for _ , word := range []string{ `"Running"` , `"paused"` , `null` , `1` } {
		var state JobState
		if err := state.UnmarshalJSON( []byte( word ) ); err == nil { t.Errorf( "%s was a state" , word ) }
	}
	if ParseMergeLayout( "full" ) != LayoutFull || ParseMergeLayout( "blended" ) != LayoutBlended || ParseMergeLayout( "x" ) != LayoutClean { t.Error( "layout words" ) }
	if StateWaiting.IsActive() == false || StateStopped.IsActive() || StateDone.IsActive() || StateFailed.IsActive() { t.Error( "active states" ) }
}

func TestAMergeRoundTripsAsSerdeWritesIt( t *testing.T ) {
	roundTrip( t , `{"id":"m1","kind":"copy","target":"main","layout":"full","check":true,"state":"stopped","problem":"p","parts":[{"repo":"old","volume":"v","snapshots":[{"id":"s","host":"h","time":1700000000000,"strip":"/a","put":"/b","paths":["/b/a"],"counted":true,"bytes":5,"files":2,"alone":false,"held":"","reached":1,"read":2,"added":3,"damaged":[{"path":"/x","problem":"gone"}],"left_out":[],"made":"n","anew":true,"checked":false}]}],"known":["s"],"combined":"","written":9,"started_at":"2026-07-01T06:00:00Z","ended_at":null,"at":"04:00","zone":"Europe/Oslo","paused":false,"last_start":null,"retry_at":"2026-07-01T06:00:00.5Z","last_success":null}` , &Merge{} )
	defaults( t , `{"id":"","kind":"merge","target":"","layout":"clean","check":false,"state":"running","problem":"","parts":[],"known":[],"combined":"","written":0,"started_at":null,"ended_at":null,"at":null,"zone":"","paused":false,"last_start":null,"retry_at":null,"last_success":null}` , &Merge{} )
	defaults( t , `{"repo":"","volume":"","snapshots":[]}` , &MergePart{} )
	defaults( t , `{"id":"","host":"","time":0,"strip":"","put":"","paths":[],"counted":false,"bytes":0,"files":0,"alone":false,"held":"","reached":0,"read":0,"added":0,"damaged":[],"left_out":[],"made":"","anew":false,"checked":false}` , &MergeCopied{} )
	roundTrip( t , `{"path":"/a","problem":"p"}` , &Damaged{} )
}

func TestOnlyOneMergeRunsAtATime( t *testing.T ) {
	store := testStore( t )
	var first *Merge
	inWrite( t , store , func( tx *db.Tx ) ( err error ) {
		first , err = AddMerge( tx , &Merge{ Target: "main" , Parts: []MergePart{ { Repo: "old" } } , Problem: "x" } )
		return
	})
	if first.ID == "" || first.State != StateRunning || first.StartedAt == nil { t.Fatalf( "%+v" , first ) }
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { _ , err := AddMerge( tx , &Merge{ Target: "other" } ) ; return err } ) , 409 )
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { return RemoveMerge( tx , first.ID ) } ) , 409 )
	store.Read( func( tx *db.Tx ) error {
		mustRefuse( t , CheckMergeRepoFree( tx , "old" ) , 409 )
		mustRefuse( t , CheckMergeRepoFree( tx , "main" ) , 409 )
		if CheckMergeRepoFree( tx , "elsewhere" ) != nil { t.Error( "an unrelated repo is not free" ) }
		mustRefuse( t , CheckFolderMoveSettled( tx , "old" ) , 409 )
		active , err := ActiveMerge( tx )
		if err != nil || active == nil || active.ID != first.ID { t.Errorf( "%v %v" , active , err ) }
		_ , err = GetMergeOfKind( tx , KindCopy , first.ID )
		mustRefuse( t , err , 404 )
		if _ , err = GetMergeOfKind( tx , KindMerge , first.ID ); err != nil { t.Error( err ) }
		return nil
	})
	// A run that finished keeps its schedule as the owner set it meanwhile.
	inWrite( t , store , func( tx *db.Tx ) error {
		if _ , err := ChangeMerge( tx , first.ID , func( merge *Merge ) error { merge.At , merge.Zone , merge.Paused = text( "05:00" ) , "UTC" , true ; return nil } ); err != nil { return err }
		done := *first
		done.State , done.Written = StateDone , 7
		return SaveMerge( tx , &done )
	})
	store.Read( func( tx *db.Tx ) error {
		got , err := GetMerge( tx , first.ID )
		if err != nil || got.State != StateDone || got.Written != 7 || got.At == nil || *got.At != "05:00" || got.Paused == false { t.Errorf( "%+v %v" , got , err ) }
		return nil
	})
	// One that is done with no schedule needs no repo.
	inWrite( t , store , func( tx *db.Tx ) error {
		if _ , err := ChangeMerge( tx , first.ID , func( merge *Merge ) error { merge.At = nil ; return nil } ); err != nil { return err }
		return CheckMergeRepoFree( tx , "old" )
	})
	inWrite( t , store , func( tx *db.Tx ) error { return RemoveMerge( tx , first.ID ) } )
}

func TestAMergeGoesOnAndItsRepoStaysFreeOfMoves( t *testing.T ) {
	store := testStore( t )
	var merge *Merge
	inWrite( t , store , func( tx *db.Tx ) ( err error ) {
		merge , err = AddMerge( tx , &Merge{ Target: "main" , Parts: []MergePart{ { Repo: "old" , Snapshots: []MergeCopied{ { ID: "s" } } } } } )
		if err != nil { return }
		_ , err = ChangeMerge( tx , merge.ID , func( one *Merge ) error { one.State , one.Problem , one.EndedAt = StateFailed , "boom" , timePointer( time.Now() ) ; return nil } )
		return
	})
	inWrite( t , store , func( tx *db.Tx ) error {
		got , err := GoOnMerge( tx , merge.ID , func( one *Merge ) error { one.Check = true ; return nil } )
		if err != nil || got.State != StateRunning || got.Problem != "" || got.EndedAt != nil || got.Check == false { t.Errorf( "%+v %v" , got , err ) }
		return nil
	})
	// A second go-on finds the merge running itself.
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { _ , err := GoOnMerge( tx , merge.ID , func( *Merge ) error { return nil } ) ; return err } ) , 409 )
	// A merge does not start while one of its repos is being moved.
	inWrite( t , store , func( tx *db.Tx ) error {
		_ , err := ChangeMerge( tx , merge.ID , func( one *Merge ) error { one.State = StateDone ; return nil } )
		if err != nil { return err }
		_ , err = AddRepoMove( tx , &RepoMove{ Repo: "old" } )
		return err
	})
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { _ , err := AddMerge( tx , &Merge{ Target: "x" , Parts: []MergePart{ { Repo: "old" , Snapshots: []MergeCopied{ { ID: "s" } } } } } ) ; return err } ) , 409 )
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { _ , err := GoOnMerge( tx , merge.ID , func( *Merge ) error { return nil } ) ; return err } ) , 409 )
	// A part that is checked all through is not held up by a move.
	inWrite( t , store , func( tx *db.Tx ) error {
		_ , err := AddMerge( tx , &Merge{ Target: "x" , Parts: []MergePart{ { Repo: "old" , Snapshots: []MergeCopied{ { Checked: true } } } } } )
		return err
	})
}

func TestADailyCopyIsDueAndComesBack( t *testing.T ) {
	store := testStore( t )
	started := time.Now().UTC().Add( -48 * time.Hour )
	there := &Merge{ Kind: KindCopy , Target: "b" , Parts: []MergePart{ { Repo: "a" } } , State: StateDone , StartedAt: &started , At: text( "03:00" ) , Zone: "UTC" , Check: true }
	if there.IsDue() == false { t.Error( "a daily copy two days old is not due" ) }
	there.RetryAt = timePointer( time.Now().UTC().Add( time.Hour ) )
	if there.IsDue() { t.Error( "one that waits for its next try is due" ) }
	there.RetryAt = nil
	if there.needsRepos() { t.Error( "a done daily copy holds up other work" ) }
	there.State = StateFailed
	if there.needsRepos() { t.Error( "a failed daily copy holds up other work" ) }
	there.At = nil
	if there.needsRepos() == false { t.Error( "a failed one-off does not hold its repos" ) }
	there.At = text( "03:00" )
	there.LastStart = timePointer( time.Now().UTC() )
	if got := there.Next(); got == nil || got.Before( time.Now() ) { t.Errorf( "next %v" , got ) }
	there.Paused = true
	if there.Next() != nil { t.Error( "a paused copy has a next time" ) }

	inWrite( t , store , func( tx *db.Tx ) error {
		back , err := AddMergeBack( tx , there )
		if err != nil { return err }
		if back.Kind != KindCopy || back.Target != "a" || len( back.Parts ) != 1 || back.Parts[ 0 ].Repo != "b" || back.State != StateDone || back.Check == false || back.RetryAt == nil || *back.At != "03:00" { t.Errorf( "%+v" , back ) }
		if back.ID == "" { t.Error( "no id" ) }
		return ForgetMergeRepo( tx , "a" )
	})
	store.Read( func( tx *db.Tx ) error {
		all , err := ListMerges( tx )
		if err != nil || len( all ) != 1 || all[ 0 ].At != nil || all[ 0 ].RetryAt != nil { t.Errorf( "%v %v" , all , err ) }
		return nil
	})
	damaged := &Merge{ Parts: []MergePart{ { Snapshots: []MergeCopied{ { Damaged: []Damaged{ { Path: "/x" } } , LeftOut: []Damaged{ { Path: "/y" } } } } } } }
	damaged.LeaveOutDamaged()
	if one := damaged.Parts[ 0 ].Snapshots[ 0 ]; len( one.Damaged ) != 0 || len( one.LeftOut ) != 2 || one.LeftOut[ 1 ].Path != "/x" { t.Errorf( "%+v" , one ) }
}

func TestRepoMovesAndFolderMovesHoldEachOtherOff( t *testing.T ) {
	store := testStore( t )
	var move *RepoMove
	inWrite( t , store , func( tx *db.Tx ) ( err error ) {
		move , err = AddRepoMove( tx , &RepoMove{ Repo: "main" , From: places.Place{ Remote: "nas" , Path: "a" } , To: places.Place{ Remote: "far" , Path: "b" } } )
		return
	})
	if move.State != StateRunning || move.Step != StepCopying || move.StartedAt == nil { t.Fatalf( "%+v" , move ) }
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { _ , err := AddRepoMove( tx , &RepoMove{ Repo: "main" } ) ; return err } ) , 409 )
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { _ , err := AddFolderMove( tx , &FolderMove{ Repo: "main" } ) ; return err } ) , 409 )
	store.Read( func( tx *db.Tx ) error {
		mustRefuse( t , CheckMoveRemoteFree( tx , "nas" ) , 409 )
		mustRefuse( t , CheckMoveRemoteFree( tx , "far" ) , 409 )
		if CheckMoveRemoteFree( tx , "elsewhere" ) != nil { t.Error( "elsewhere is not free" ) }
		return nil
	})
	inWrite( t , store , func( tx *db.Tx ) error {
		move.State = StateDone
		return SaveRepoMove( tx , move )
	})
	var folder *FolderMove
	inWrite( t , store , func( tx *db.Tx ) ( err error ) {
		folder , err = AddFolderMove( tx , &FolderMove{ Repo: "main" , From: "/a" , To: "/b" , Snapshots: []FolderPair{ { Old: "s1" , New: "s2" } } } )
		return
	})
	store.Read( func( tx *db.Tx ) error {
		active , err := FolderMoveIsActive( tx , "main" )
		if err != nil || active == false { t.Errorf( "%v %v" , active , err ) }
		mustRefuse( t , CheckRepoMoveFree( tx , "main" ) , 409 )
		if free := CheckRepoMoveFree( tx , "other" ); free != nil { t.Error( free ) }
		return nil
	})
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { return RemoveFolderMove( tx , folder.ID ) } ) , 409 )
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { _ , err := GoOnFolderMove( tx , folder.ID ) ; return err } ) , 409 )
	inWrite( t , store , func( tx *db.Tx ) error {
		folder.State , folder.Problem , folder.Clashes = StateFailed , "clash" , []string{ "/b/x" }
		return SaveFolderMove( tx , folder )
	})
	inWrite( t , store , func( tx *db.Tx ) error {
		got , err := GoOnFolderMove( tx , folder.ID )
		if err != nil || got.State != StateRunning || got.Problem != "" || len( got.Clashes ) != 0 { t.Errorf( "%+v %v" , got , err ) }
		return nil
	})
	inWrite( t , store , func( tx *db.Tx ) error { folder.State = StateDone ; return SaveFolderMove( tx , folder ) } )
	mustRefuse( t , store.Write( func( tx *db.Tx ) error { _ , err := GoOnFolderMove( tx , folder.ID ) ; return err } ) , 409 )
	inWrite( t , store , func( tx *db.Tx ) error { return RemoveFolderMove( tx , folder.ID ) } )
	inWrite( t , store , func( tx *db.Tx ) error { return RemoveRepoMove( tx , move.ID ) } )
	store.Read( func( tx *db.Tx ) error {
		all , err := ListRepoMoves( tx )
		folders , _ := ListFolderMoves( tx )
		if err != nil || len( all ) != 0 || len( folders ) != 0 { t.Errorf( "%v %v" , all , err ) }
		_ , err = GetRepoMove( tx , move.ID )
		mustRefuse( t , err , 404 )
		_ , err = GetFolderMove( tx , folder.ID )
		mustRefuse( t , err , 404 )
		return nil
	})
}

func TestAFolderMoveIsFollowedByImportsAndMerges( t *testing.T ) {
	store := testStore( t )
	var running , merge *Merge
	inWrite( t , store , func( tx *db.Tx ) error {
		if _ , err := AddImport( tx , &Import{ Name: "i" , Repo: "main" , Put: "/gdrive" , Snapshot: "old1" } ); err != nil { return err }
		if _ , err := AddImport( tx , &Import{ Name: "j" , Repo: "other" , Put: "/gdrive" , Snapshot: "old1" } ); err != nil { return err }
		var err error
		merge , err = AddMerge( tx , &Merge{ Target: "main" , Combined: "old1" , Known: []string{ "old1" , "keep" } , Parts: []MergePart{
			{ Repo: "main" , Snapshots: []MergeCopied{ { ID: "old1" , Made: "old1" } } },
			{ Repo: "src" , Snapshots: []MergeCopied{ { ID: "old1" , Made: "old1" } } },
		}})
		running = merge
		return err
	})
	folder := &FolderMove{ ID: "f1" , Repo: "main" , Snapshots: []FolderPair{ { Old: "old1" , New: "new1" } } }
	place := func( path string ) string { return "/moved" + path }
	// An import that runs holds it off, and nothing changes.
	store.Write( func( tx *db.Tx ) error {
		done , err := FollowFolderMove( tx , folder , place )
		if err != nil || done || folder.Followed { t.Errorf( "%v %v" , done , err ) }
		return nil
	})
	inWrite( t , store , func( tx *db.Tx ) error {
		all , _ := ListImports( tx )
		for _ , one := range all {
			if _ , err := ChangeImport( tx , one.ID , func( each *Import ) error { each.State = StateDone ; return nil } ); err != nil { return err }
		}
		_ , err := ChangeMerge( tx , running.ID , func( each *Merge ) error { each.State = StateDone ; return nil } )
		return err
	})
	inWrite( t , store , func( tx *db.Tx ) error {
		done , err := FollowFolderMove( tx , folder , place )
		if err != nil || done == false || folder.Followed == false { t.Errorf( "%v %v" , done , err ) }
		return nil
	})
	store.Read( func( tx *db.Tx ) error {
		imports , _ := ListImports( tx )
		for _ , one := range imports {
			switch one.Repo {
			case "main":
				if one.Snapshot != "new1" || one.Put != "/moved/gdrive" { t.Errorf( "main import %+v" , one ) }
			default:
				if one.Snapshot != "old1" || one.Put != "/gdrive" { t.Errorf( "other import %+v" , one ) }
			}
		}
		got , _ := GetMerge( tx , merge.ID )
		if got.Combined != "new1" || got.Known[ 0 ] != "new1" || got.Known[ 1 ] != "keep" { t.Errorf( "merge %+v" , got ) }
		if got.Parts[ 0 ].Snapshots[ 0 ].Made != "new1" || got.Parts[ 0 ].Snapshots[ 0 ].ID != "new1" { t.Errorf( "target part %+v" , got.Parts[ 0 ] ) }
		if got.Parts[ 1 ].Snapshots[ 0 ].Made != "new1" || got.Parts[ 1 ].Snapshots[ 0 ].ID != "old1" { t.Errorf( "source part %+v" , got.Parts[ 1 ] ) }
		return nil
	})
	// Followed once, so the path of an import is not moved again.
	inWrite( t , store , func( tx *db.Tx ) error { _ , err := FollowFolderMove( tx , folder , place ) ; return err } )
	store.Read( func( tx *db.Tx ) error {
		imports , _ := ListImports( tx )
		for _ , one := range imports {
			if one.Repo == "main" && one.Put != "/moved/gdrive" { t.Errorf( "moved twice: %q" , one.Put ) }
		}
		return nil
	})
}

func TestAFolderMoveAndAMoveRoundTripAsSerdeWritesThem( t *testing.T ) {
	roundTrip( t , `{"id":"f","repo":"main","from":"/Misc/Notes","to":"/Notes","state":"failed","problem":"clash","snapshots":[{"old":"a","new":""}],"clashes":["/Notes/x"],"followed":true,"started_at":"2026-07-01T06:00:00Z","ended_at":null}` , &FolderMove{} )
	defaults( t , `{"id":"","repo":"","from":"","to":"","state":"running","problem":"","snapshots":[],"clashes":[],"followed":false,"started_at":null,"ended_at":null}` , &FolderMove{} )
	roundTrip( t , `{"id":"m","repo":"main","state":"waiting","problem":"","retry_at":"2026-07-01T06:00:00Z","step":"deleting","keep_old":true,"from":{"remote":"","path":"1/a","inside":"/a/","drive":{"device":"","label":"","model":"","connection":"","filesystem":"","uuid":""}},"to":{"remote":"nas","path":"b","inside":"","drive":{"device":"","label":"","model":"","connection":"","filesystem":"","uuid":""}},"checked":"ab","bytes":12,"renaming":false,"deleting":true,"left":3,"started_at":"2026-07-01T06:00:00Z","ended_at":null}` , &RepoMove{} )
	defaults( t , `{"id":"","repo":"","state":"running","problem":"","retry_at":null,"step":"copying","keep_old":false,"from":{"remote":"","path":"","inside":"","drive":{"device":"","label":"","model":"","connection":"","filesystem":"","uuid":""}},"to":{"remote":"","path":"","inside":"","drive":{"device":"","label":"","model":"","connection":"","filesystem":"","uuid":""}},"checked":"","bytes":0,"renaming":false,"deleting":false,"left":0,"started_at":null,"ended_at":null}` , &RepoMove{} )
}

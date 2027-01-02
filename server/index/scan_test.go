package index

import (
	json "encoding/json"
	fmt "fmt"
	os "os"
	exec "os/exec"
	filepath "path/filepath"
	slices "slices"
	strings "strings"
	atomic "sync/atomic"
	testing "testing"
	time "time"

	db "resticbrowser/server/db"
	repo "resticbrowser/server/repo"
)

// These need restic, and the repos scripts/make_test_repos.sh makes: in
// .run/test-repos, or where the folder in RESTIC_TEST_REPOS is. They are
// copied first, so nothing in the original is ever written.

const docs = "/documents"

// made is a copy of the test repos, or the test is skipped.
func made( t *testing.T ) ( folder string ) {
	t.Helper()
	if _ , err := exec.LookPath( "restic" ) ; err != nil { t.Skip( "restic is not installed" ) }
	from := os.Getenv( "RESTIC_TEST_REPOS" )
	if from == "" { from = filepath.Join( ".." , ".." , ".run" , "test-repos" ) }
	if _ , err := os.Stat( filepath.Join( from , "test.pass" ) ) ; err != nil { t.Skip( "the test repos are not made: scripts/make_test_repos.sh" ) }
	folder = filepath.Join( t.TempDir() , "repos" )
	if out , err := exec.Command( "cp" , "-R" , from , folder ).CombinedOutput() ; err != nil { t.Fatalf( "%v: %s" , err , out ) }
	return
}

func resticIn( t *testing.T , password string , repo_folder string , arguments ...string ) ( out string ) {
	t.Helper()
	command := exec.Command( "restic" , append( []string{ "--repo" , repo_folder , "--password-file" , password , "--no-cache" } , arguments... )... )
	raw , err := command.Output()
	if err != nil { t.Fatalf( "restic %v: %v" , arguments , err ) }
	out = string( raw )
	return
}

// refresh scans the repo into the index; stop is whether it is told to stop.
func refresh( t *testing.T , index *Index , folder string , pass string , stop bool ) ( outcome Outcome , err error ) {
	t.Helper()
	stopping := &atomic.Bool{}
	stopping.Store( stop )
	opened , err := repo.Open( repo.InFolder( folder ) , repo.Password{ File: pass } )
	if err != nil { t.Fatal( err ) }
	outcome , err = Refresh( index , opened , &Watch{ Stop: stopping , Progress: func( uint64 ) {} } )
	return
}

func emptyIndex( t *testing.T , folder string , name string ) ( index *Index ) {
	index = openIndex( t , filepath.Join( folder , name + ".db" ) , newKey() )
	t.Cleanup( func() { index.Close() } )
	return
}

type listed struct {
	kind     Kind
	size     uint64
	modified int64
}

func snapshotsOf( t *testing.T , index *Index ) ( snapshots []Snapshot ) {
	t.Helper()
	err := index.Store.Read( func( tx *db.Tx ) ( tx_err error ) {
		snapshots , tx_err = index.Snapshots( tx )
		return
	})
	if err != nil { t.Fatal( err ) }
	return
}

// walkOf is what the index has of one snapshot.
func walkOf( t *testing.T , index *Index , number uint32 ) ( found map[ string ]listed ) {
	t.Helper()
	found = map[ string ]listed{}
	err := index.Store.Read( func( tx *db.Tx ) ( tx_err error ) {
		folders := []string{ "/" }
		for len( folders ) > 0 {
			folder := folders[ len( folders ) - 1 ]
			folders = folders[ :len( folders ) - 1 ]
			children , folder_err := index.Folder( tx , folder )
			if folder_err != nil {
				tx_err = folder_err
				return
			}
			for _ , child := range children {
				var held []Version
				for _ , version := range child.Versions {
					if version.Runs.Has( number ) { held = append( held , version ) }
				}
				if len( held ) == 0 { continue }
				if len( held ) != 1 { t.Errorf( "two versions of %s in one snapshot" , child.Name ) }
				path := Join( folder , child.Name )
				// A folder's own date is the newest it had, so it is not compared.
				if held[ 0 ].Kind == KindFolder {
					folders = append( folders , path )
					found[ path ] = listed{ kind: KindFolder }
				} else {
					found[ path ] = listed{ held[ 0 ].Kind , held[ 0 ].Size , floorDiv( *held[ 0 ].Modified , 1000 ) }
				}
			}
		}
		return
	})
	if err != nil { t.Fatal( err ) }
	return
}

// listOf is what restic says is in a snapshot.
func listOf( t *testing.T , pass string , folder string , id string ) ( found map[ string ]listed ) {
	t.Helper()
	found = map[ string ]listed{}
	for _ , line := range strings.Split( resticIn( t , pass , folder , "ls" , "--json" , id ) , "\n" ) {
		if line == "" { continue }
		var node map[ string ]any
		if err := json.Unmarshal( []byte( line ) , &node ) ; err != nil { t.Fatal( err ) }
		path , has_path := node[ "path" ].(string)
		if has_path == false { continue }
		kind := KindOther
		switch node[ "type" ] {
		case "dir":
			kind = KindFolder
		case "file":
			kind = KindFile
		case "symlink":
			kind = KindLink
		}
		if kind == KindFolder {
			found[ path ] = listed{ kind: kind }
			continue
		}
		moment , err := time.Parse( time.RFC3339Nano , node[ "mtime" ].(string) )
		if err != nil { t.Fatal( err ) }
		size , _ := node[ "size" ].(float64)
		found[ path ] = listed{ kind , uint64( size ) , moment.Unix() }
	}
	return
}

func assertMatches( t *testing.T , index *Index , pass string , folder string , wanted int ) {
	t.Helper()
	snapshots := snapshotsOf( t , index )
	if len( snapshots ) != wanted { t.Fatalf( "%d snapshots, wanted %d" , len( snapshots ) , wanted ) }
	for _ , snapshot := range snapshots {
		if snapshot.Ready == false { t.Errorf( "%s is not ready" , snapshot.ID ) }
		own := walkOf( t , index , snapshot.Number )
		if len( own ) <= 4 { t.Errorf( "%d paths" , len( own ) ) }
		want := listOf( t , pass , folder , snapshot.ID )
		if len( own ) != len( want ) { t.Errorf( "%s: %d paths, restic says %d" , snapshot.ID , len( own ) , len( want ) ) }
		for path , entry := range want {
			if own[ path ] != entry { t.Errorf( "%s: %s is %+v, restic says %+v" , snapshot.ID , path , own[ path ] , entry ) }
		}
		for path := range own {
			if _ , known := want[ path ] ; known == false { t.Errorf( "%s: %s is not in restic's list" , snapshot.ID , path ) }
		}
	}
}

func TestTheIndexIsWhatResticLists( t *testing.T ) {
	folder := made( t )
	pass := filepath.Join( folder , "test.pass" )
	for name , snapshots := range map[ string ]int{ "alpha": 6 , "beta": 1 , "empty": 0 } {
		index := emptyIndex( t , t.TempDir() , name )
		outcome , err := refresh( t , index , filepath.Join( folder , name ) , pass , false )
		if err != nil || outcome.Added != snapshots { t.Fatalf( "%s: %+v, %v" , name , outcome , err ) }
		assertMatches( t , index , pass , filepath.Join( folder , name ) , snapshots )
		if again , err := refresh( t , index , filepath.Join( folder , name ) , pass , false ) ; err != nil || again != ( Outcome{} ) { t.Errorf( "%s again: %+v, %v" , name , again , err ) }
	}
}

func TestFollowsForgottenAndNewSnapshotsAndSurvivesAStop( t *testing.T ) {
	folder := made( t )
	pass := filepath.Join( folder , "test.pass" )
	repo_folder := filepath.Join( folder , "alpha" )
	index := emptyIndex( t , t.TempDir() , "own" )
	if _ , err := refresh( t , index , repo_folder , pass , true ) ; err == nil { t.Fatal( "a stopped scan did not fail" ) }
	shown := snapshotsOf( t , index )
	for _ , snapshot := range shown { if snapshot.Ready { t.Error( "a snapshot of a stopped scan is ready" ) } }
	if len( Latest( shown , 1 << 62 ) ) != 0 { t.Error( "a stopped scan shows snapshots" ) }
	if outcome , err := refresh( t , index , repo_folder , pass , false ) ; err != nil || outcome.Added != 6 { t.Fatalf( "%+v, %v" , outcome , err ) }
	assertMatches( t , index , pass , repo_folder , 6 )

	snapshots := snapshotsOf( t , index )
	resticIn( t , pass , repo_folder , "forget" , snapshots[ 0 ].ID , snapshots[ 4 ].ID )
	if outcome , err := refresh( t , index , repo_folder , pass , false ) ; err != nil || outcome != ( Outcome{ Added: 0 , Removed: 2 } ) { t.Fatalf( "%+v, %v" , outcome , err ) }
	assertMatches( t , index , pass , repo_folder , 4 )
	// What is left is what a new index of the same repo has.
	sources := []Source{ { Name: "own" , Index: index } }
	if got := find( t , sources , full( ViewMerged ) , "new.txt" ); len( got ) != 0 { t.Errorf( "found %v" , got ) }

	more := filepath.Join( t.TempDir() , "more" )
	if err := os.Mkdir( more , 0o700 ) ; err != nil { t.Fatal( err ) }
	for number := 0; number < 5; number++ {
		os.WriteFile( filepath.Join( more , fmt.Sprintf( "%d.txt" , number ) ) , []byte( "x" ) , 0o600 )
	}
	resticIn( t , pass , repo_folder , "backup" , more )
	if outcome , err := refresh( t , index , repo_folder , pass , false ) ; err != nil || outcome != ( Outcome{ Added: 1 , Removed: 0 } ) { t.Fatalf( "%+v, %v" , outcome , err ) }
	assertMatches( t , index , pass , repo_folder , 5 )
}

func scanned( t *testing.T , folder string , name string ) ( source Source ) {
	t.Helper()
	index := emptyIndex( t , t.TempDir() , name )
	if _ , err := refresh( t , index , filepath.Join( folder , name ) , filepath.Join( folder , "test.pass" ) , false ) ; err != nil { t.Fatal( err ) }
	source = Source{ Name: name , Index: index }
	return
}

func ask( view View ) ( asked *Ask ) {
	asked = &Ask{ View: view , Paths: PathsBackup }
	return
}

func full( view View ) ( asked *Ask ) {
	asked = ask( view )
	asked.Paths = PathsFull
	return
}

func find( t *testing.T , sources []Source , asked *Ask , words string ) ( paths []string ) {
	t.Helper()
	rows , _ , err := Search( sources , asked , words )
	if err != nil { t.Fatal( err ) }
	paths = []string{}
	for _ , row := range rows { paths = append( paths , row.Path ) }
	return
}

func namesOf( t *testing.T , sources []Source , asked *Ask , path string ) ( names []string ) {
	t.Helper()
	rows , err := Tree( sources , asked , path )
	if err != nil { t.Fatal( err ) }
	names = []string{}
	for _ , row := range rows { names = append( names , row.Name ) }
	return
}

func rowOf( t *testing.T , sources []Source , asked *Ask , folder string , name string ) ( found *Row ) {
	t.Helper()
	rows , err := Tree( sources , asked , folder )
	if err != nil { t.Fatal( err ) }
	for _ , row := range rows {
		if row.Name == name {
			own := row
			found = &own
		}
	}
	return
}

func expect[ T comparable ]( t *testing.T , what string , got T , want T ) {
	t.Helper()
	if got != want { t.Errorf( "%s: got %v, want %v" , what , got , want ) }
}

func expectList( t *testing.T , what string , got []string , want ...string ) {
	t.Helper()
	if want == nil { want = []string{} }
	if slices.Equal( got , want ) == false { t.Errorf( "%s: got %q, want %q" , what , got , want ) }
}

func TestTheViewsAnswerWhatTheySay( t *testing.T ) {
	folder := made( t )
	all := []Source{ scanned( t , folder , "alpha" ) , scanned( t , folder , "beta" ) }
	alpha := all[ :1 ]

	// The backed-up folders are the top.
	expectList( t , "top" , namesOf( t , alpha , ask( ViewMerged ) , "/" ) , "documents" , "elsewhere" )
	snapshots := snapshotsOf( t , alpha[ 0 ].Index )
	above := strings.Split( strings.TrimPrefix( snapshots[ 0 ].Paths[ 0 ] , "/" ) , "/" )[ 0 ]
	expectList( t , "full top" , namesOf( t , alpha , full( ViewMerged ) , "/" ) , above )

	// Merged: everything that ever was.
	merged := ask( ViewMerged )
	expectList( t , "documents" , namesOf( t , alpha , merged , docs ) , "many" , "notes" , "old-layout" , "photos" , "thesis" )
	todo := rowOf( t , alpha , merged , "/documents/notes" , "todo.txt" )
	expect( t , "todo versions" , todo.Versions , 3 )
	expect( t , "todo snapshots" , todo.Snapshots , 5 )
	expect( t , "todo missing" , todo.Missing , false )
	deleted := rowOf( t , alpha , merged , "/documents/notes" , "deleted.txt" )
	expect( t , "deleted versions" , deleted.Versions , 1 )
	expect( t , "deleted snapshots" , deleted.Snapshots , 2 )
	expect( t , "deleted missing" , deleted.Missing , true )
	// A later backup of another folder does not make these look deleted.
	expect( t , "documents missing" , rowOf( t , alpha , merged , "/" , "documents" ).Missing , false )
	hidden := *merged
	hidden.HideMissing = true
	if rowOf( t , alpha , &hidden , "/documents/notes" , "deleted.txt" ) != nil { t.Error( "a hidden missing file is shown" ) }
	if rowOf( t , alpha , &hidden , docs , "old-layout" ) != nil { t.Error( "a hidden missing folder is shown" ) }

	// Moved: the old places are part of the new one.
	moved := ask( ViewMoved )
	if rowOf( t , alpha , moved , docs , "old-layout" ) != nil { t.Error( "old-layout is shown in the moved view" ) }
	intro := rowOf( t , alpha , moved , "/documents/thesis" , "introduction.md" )
	expect( t , "intro versions" , intro.Versions , 1 )
	expect( t , "intro snapshots" , intro.Snapshots , 5 )
	expect( t , "intro moved from" , intro.MovedFrom , 2 )
	if rowOf( t , alpha , moved , "/documents/thesis" , "chapter1.md" ) != nil { t.Error( "chapter1.md is shown in the moved view" ) }
	expect( t , "deleted is missing in the moved view" , rowOf( t , alpha , moved , "/documents/notes" , "deleted.txt" ).Missing , true )
	versions , err := VersionsOf( alpha , moved , "/documents/thesis/introduction.md" , false )
	if err != nil || len( versions.Versions ) != 3 { t.Fatalf( "%d versions, %v" , len( versions.Versions ) , err ) }
	for _ , version := range versions.Versions {
		if version.Content != 0 || version.Likely { t.Errorf( "version %+v" , version ) }
	}

	// Point in time: as it was.
	march := time.Date( 2025 , 3 , 15 , 0 , 0 , 0 , 0 , time.UTC )
	point := ask( ViewPoint )
	point.At = march.UnixMilli()
	expectList( t , "point top" , namesOf( t , alpha , point , "/" ) , "documents" )
	expectList( t , "point documents" , namesOf( t , alpha , point , docs ) , "many" , "notes" , "photos" , "thesis" )
	if rowOf( t , alpha , point , "/documents/notes" , "new.txt" ) != nil { t.Error( "new.txt was there in March" ) }
	expect( t , "point todo versions" , rowOf( t , alpha , point , "/documents/notes" , "todo.txt" ).Versions , 1 )

	// Two repos: one row, and the content they share is one version.
	both := rowOf( t , all , merged , "/documents/notes" , "todo.txt" )
	expect( t , "both versions" , both.Versions , 3 )
	expect( t , "both snapshots" , both.Snapshots , 6 )
	expectList( t , "repos" , both.Repos , "alpha" , "beta" )
	expect( t , "newest repo" , both.Newest.Repo , "beta" )
	large , err := VersionsOf( all , merged , "/documents/thesis/figures/large.bin" , false )
	if err != nil || len( large.Versions ) != 2 { t.Fatalf( "%d versions, %v" , len( large.Versions ) , err ) }
	expect( t , "large content" , large.Versions[ 0 ].Content , large.Versions[ 1 ].Content )
	if large.Versions[ 0 ].Likely == false && large.Versions[ 1 ].Likely == false { t.Error( "neither is likely" ) }
}

func TestSearchCopiesDuplicatesAndDifferences( t *testing.T ) {
	folder := made( t )
	all := []Source{ scanned( t , folder , "alpha" ) , scanned( t , folder , "beta" ) }
	alpha := all[ :1 ]
	merged := ask( ViewMerged )
	expectList( t , "INTRO" , find( t , alpha , merged , "INTRO" ) , "/documents/thesis/introduction.md" )
	expect( t , "thesis/ch" , len( find( t , alpha , merged , "thesis/ch" ) ) , 2 )
	expect( t , "japanese" , len( find( t , alpha , merged , "日本語" ) ) , 1 )
	expectList( t , "moved" , find( t , alpha , ask( ViewMoved ) , "chapter1" ) )
	rows , more , err := Search( alpha , merged , "file-" )
	if err != nil || more == false || len( rows ) != MostMatches { t.Errorf( "%d rows, more %v, %v" , len( rows ) , more , err ) }

	index := alpha[ 0 ].Index
	var duplicates []Duplicate
	index.Store.Read( func( tx *db.Tx ) ( err error ) { duplicates , err = index.Duplicates( tx ); return } )
	if len( duplicates ) != 1 { t.Fatalf( "%d duplicates" , len( duplicates ) ) }
	expect( t , "duplicate count" , duplicates[ 0 ].Count , 2 )
	expect( t , "duplicate size" , duplicates[ 0 ].Size , 8893 )

	snapshots := snapshotsOf( t , index )
	top := find( t , alpha , full( ViewMerged ) , "report" )
	var report string
	for _ , path := range top {
		if strings.HasSuffix( path , "/notes/report.txt" ) { report = path }
	}
	if report == "" { t.Fatalf( "no report in %v" , top ) }
	located , err := Locate( index , snapshots[ 0 ].ID , report )
	if err != nil { t.Fatal( err ) }
	copies , err := Copies( all , located , "alpha" )
	if err != nil || len( copies ) != 3 { t.Fatalf( "%d copies, %v: %+v" , len( copies ) , err , copies ) }
	for _ , copy := range copies {
		if copy.Current == false || copy.Likely { t.Errorf( "copy %+v" , copy ) }
	}
	if _ , err = Locate( index , snapshots[ 5 ].ID , report ) ; err == nil { t.Error( "report was in the last snapshot" ) }
	large := find( t , alpha , full( ViewMerged ) , "thesis/figures/large" )
	located , err = Locate( index , snapshots[ 4 ].ID , large[ len( large ) - 1 ] )
	if err != nil { t.Fatal( err ) }
	copies , err = Copies( all , located , "alpha" )
	likely := false
	for _ , copy := range copies {
		if copy.Likely && copy.Repo == "beta" { likely = true }
	}
	if err != nil || likely == false { t.Errorf( "no likely copy in beta: %+v, %v" , copies , err ) }

	differ := func( after Source , after_number uint32 , path string ) ( found [][ 2 ]string ) {
		differences , err := Differences( alpha[ 0 ] , snapshots[ 3 ].Number , after , after_number , PathsBackup , path )
		if err != nil { t.Fatal( err ) }
		for _ , one := range differences { found = append( found , [ 2 ]string{ one.Name , one.Status } ) }
		return
	}
	pair := func( name string , status string ) ( both [ 2 ]string ) { both = [ 2 ]string{ name , status }; return }
	expectPairs := func( what string , got [][ 2 ]string , want ...[ 2 ]string ) {
		t.Helper()
		if slices.Equal( got , want ) == false { t.Errorf( "%s: got %v, want %v" , what , got , want ) }
	}
	expectPairs( "documents" , differ( alpha[ 0 ] , snapshots[ 4 ].Number , docs ) , pair( "notes" , "changed" ) )
	expectPairs( "notes" , differ( alpha[ 0 ] , snapshots[ 4 ].Number , "/documents/notes" ) , pair( "new.txt" , "added" ) )
	beta := snapshotsOf( t , all[ 1 ].Index )
	expectPairs( "beta" , differ( all[ 1 ] , beta[ 0 ].Number , docs ) , pair( "notes" , "changed" ) , pair( "thesis" , "likely_same" ) )
}

// backUp backs up path from inside folder.
func backUp( t *testing.T , repo_folder string , pass string , folder string , path string ) {
	t.Helper()
	command := exec.Command( "restic" , "--repo" , repo_folder , "--password-file" , pass , "--no-cache" , "backup" , "--host" , "testhost" , path )
	command.Dir = folder
	if out , err := command.CombinedOutput() ; err != nil { t.Fatalf( "%v: %s" , err , out ) }
}

func TestABackupOfARelativePathShowsWhereItsFilesAre( t *testing.T ) {
	if _ , err := exec.LookPath( "restic" ) ; err != nil { t.Skip( "restic is not installed" ) }
	base , err := filepath.EvalSymlinks( t.TempDir() )
	if err != nil { t.Fatal( err ) }
	repo_folder := filepath.Join( base , "repo" )
	pass := filepath.Join( base , "pass" )
	os.WriteFile( pass , []byte( "test-only\n" ) , 0o600 )
	for path , text := range map[ string ]string{ "one/HDNA/relative.txt": "r" , "two/HDNA/absolute.txt": "a" } {
		os.MkdirAll( filepath.Dir( filepath.Join( base , path ) ) , 0o700 )
		os.WriteFile( filepath.Join( base , path ) , []byte( text ) , 0o600 )
	}
	resticIn( t , pass , repo_folder , "init" )
	backUp( t , repo_folder , pass , filepath.Join( base , "one" ) , "HDNA" )
	backUp( t , repo_folder , pass , base , filepath.Join( base , "two" , "HDNA" ) )

	file , key := filepath.Join( base , "own.db" ) , newKey()
	recorded := filepath.Join( base , "one" , "HDNA" )
	absolute := filepath.Join( base , "two" , "HDNA" )
	check := func( index *Index ) {
		t.Helper()
		snapshots := snapshotsOf( t , index )
		expectList( t , "recorded" , snapshots[ 0 ].Paths , recorded )
		expectList( t , "first tops" , snapshots[ 0 ].Tops , "/HDNA" )
		expectList( t , "second tops" , snapshots[ 1 ].Tops , absolute )
		sources := []Source{ { Name: "own" , Index: index } }
		merged := ask( ViewMerged )
		top , err := Tree( sources , merged , "/" )
		if err != nil || len( top ) != 1 || top[ 0 ].Path != "/HDNA" || top[ 0 ].Snapshots != 2 { t.Fatalf( "top %+v, %v" , top , err ) }
		rows , err := Tree( sources , merged , "/HDNA" )
		if err != nil || len( rows ) != 2 { t.Fatalf( "rows %+v, %v" , rows , err ) }
		expect( t , "first row" , rows[ 0 ].Name , "absolute.txt" )
		expect( t , "second row" , rows[ 1 ].Name , "relative.txt" )
		expect( t , "relative path" , rows[ 1 ].Newest.Path , "/HDNA/relative.txt" )
		expect( t , "absolute path" , rows[ 0 ].Newest.Path , absolute + "/absolute.txt" )
		expectList( t , "search" , find( t , sources , merged , "relative" ) , "/HDNA/relative.txt" )
		versions , err := VersionsOf( sources , merged , "/HDNA/relative.txt" , false )
		if err != nil || len( versions.Versions ) != 1 { t.Errorf( "%+v, %v" , versions , err ) }
	}

	index := openIndex( t , file , key )
	if _ , err = refresh( t , index , repo_folder , pass , false ) ; err != nil { t.Fatal( err ) }
	check( index )
	index.Close()

	// An index made before tops were kept has records without them.
	index = openIndex( t , file , key )
	err = index.Store.Write( func( tx *db.Tx ) ( tx_err error ) {
		snapshots , tx_err := index.Snapshots( tx )
		if tx_err != nil { return }
		for _ , snapshot := range snapshots {
			raw , _ := json.Marshal( snapshot )
			var old map[ string ]any
			json.Unmarshal( raw , &old )
			delete( old , "tops" )
			if tx_err = tx.Put( db.BucketResticSnapshots , snapshotKey( snapshot.Number ) , old ) ; tx_err != nil { return }
		}
		return
	})
	if err != nil { t.Fatal( err ) }
	for _ , snapshot := range snapshotsOf( t , index ) {
		if snapshot.Tops != nil { t.Error( "tops were kept" ) }
	}
	index.Close()
	index = openIndex( t , file , key )
	defer index.Close()
	check( index )
}

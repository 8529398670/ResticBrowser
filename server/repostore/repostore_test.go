package repostore

import (
	bytes "bytes"
	sha256 "crypto/sha256"
	hex "encoding/hex"
	errors "errors"
	io "io"
	os "os"
	refusal "resticbrowser/server/refusal"
	filepath "path/filepath"
	strings "strings"
	sync "sync"
	testing "testing"
	time "time"
)

func nothing() ( err error ) { return }

func repo( t *testing.T ) ( folder string ) {
	folder = t.TempDir()
	for _ , name := range [ ]string{ "keys" , "snapshots" , "index" , "data" , "locks" } {
		if err := os.Mkdir( filepath.Join( folder , name ) , 0o777 ); err != nil { t.Fatal( err ) }
	}
	if err := os.WriteFile( filepath.Join( folder , "config" ) , []byte( "config" ) , 0o666 ); err != nil { t.Fatal( err ) }
	return
}

func hashOf( content []byte ) ( id string ) {
	sum := sha256.Sum256( content )
	id = hex.EncodeToString( sum[ : ] )
	return
}

func named( t *testing.T , kind string , content []byte ) ( name Name ) {
	name , err := NewName( kind , hashOf( content ) )
	if err != nil { t.Fatal( err ) }
	return
}

func status( err error ) ( code int ) {
	var refused *refusal.Refusal
	if errors.As( err , &refused ) == false { return 0 }
	return refused.Status
}

func files( folder string ) ( count int ) {
	entries , _ := os.ReadDir( folder )
	count = len( entries )
	return
}

func addPlain( t *testing.T , folder string , name Name , from io.Reader , free *uint64 ) ( Added , error ) {
	return addWith( folder , name , from , free , nothing )
}

func bytesFree( value uint64 ) ( free *uint64 ) { return &value }

// cut gives one byte, and then the connection breaks.
type cut struct { sent bool }

func ( reader *cut ) Read( into []byte ) ( count int , err error ) {
	if reader.sent { return 0 , errors.New( "gone" ) }
	reader.sent = true
	into[ 0 ] = 'x'
	return 1 , nil
}

// repeat is the same byte, as many times as the limit.
func repeat( value byte , count uint64 ) ( reader io.Reader ) {
	return io.LimitReader( zeros{ value } , int64( count ) )
}

type zeros struct { value byte }

func ( reader zeros ) Read( into []byte ) ( count int , err error ) {
	for index := range into { into[ index ] = reader.value }
	return len( into ) , nil
}

func TestAFileDoesNotCountOnceItIsNoLongerAllowed( t *testing.T ) {
	folder := repo( t )
	name := named( t , "data" , []byte( "hello" ) )
	_ , err := addWith( folder , name , strings.NewReader( "hello" ) , nil , func() error { return &refusal.Refusal{ Status: 410 , Message: "over" } } )
	if status( err ) != 410 { t.Errorf( "status %d: %v" , status( err ) , err ) }
	listed , err := List( folder , Data )
	if err != nil || len( listed ) != 0 { t.Errorf( "listed %v %v" , listed , err ) }
	if count := files( filepath.Join( folder , "data" , name.ID()[ :2 ] ) ); count != 0 { t.Errorf( "%d files left" , count ) }
}

func TestAFileIsAddedReadAndListed( t *testing.T ) {
	folder := repo( t )
	name := named( t , "data" , []byte( "hello" ) )
	added , err := addPlain( t , folder , name , strings.NewReader( "hello" ) , nil )
	if err != nil || added != ( Added{ Size: 5 } ) { t.Fatalf( "added %v %v" , added , err ) }
	if facts , err := os.Stat( filepath.Join( folder , "data" , name.ID()[ :2 ] , name.ID() ) ); err != nil || facts.Mode().IsRegular() == false { t.Error( "not in place" ) }
	added , err = addPlain( t , folder , name , strings.NewReader( "hello" ) , nil )
	if err != nil || added.Known == false { t.Errorf( "second add %v %v" , added , err ) }
	listed , err := List( folder , Data )
	if err != nil || len( listed ) != 1 || listed[ 0 ] != ( Entry{ Name: name.ID() , Size: 5 } ) { t.Errorf( "listed %v %v" , listed , err )	}
	length := uint64( 3 )
	part , err := Read( folder , name , 1 , &length )
	if err != nil { t.Fatal( err ) }
	text , _ := io.ReadAll( part )
	part.Close()
	if string( text ) != "ell" || part.Size != 3 { t.Errorf( "read %q size %d" , text , part.Size ) }
	three , two := uint64( 3 ) , uint64( 2 )
	for _ , try := range []struct{ offset uint64 ; length *uint64 }{ { 3 , &three } , { 6 , nil } , { ^uint64( 0 ) , &two } } {
		if part , err = Read( folder , name , try.offset , try.length ); status( err ) != 400 { t.Errorf( "offset %d gave %v" , try.offset , err ) }
	}
	rest , err := Read( folder , name , 2 , nil )
	if err != nil || rest.Size != 3 { t.Errorf( "the rest: %v" , err ) } else { rest.Close() }
	if size , err := Size( folder , name ); err != nil || size != 5 { t.Errorf( "size %d %v" , size , err ) }
	if _ , err := Size( folder , named( t , "data" , []byte( "other" ) ) ); status( err ) != 404 { t.Errorf( "size of a missing file: %v" , err ) }
	if _ , err := Read( folder , named( t , "data" , []byte( "other" ) ) , 0 , nil ); status( err ) != 404 { t.Errorf( "read of a missing file: %v" , err ) }
}

func TestAFileThatIsNotWholeLeavesNothing( t *testing.T ) {
	folder := repo( t )
	name := named( t , "index" , []byte( "hello" ) )
	if _ , err := addPlain( t , folder , name , strings.NewReader( "hellO" ) , nil ); status( err ) != 400 { t.Errorf( "wrong hash: %v" , err ) }
	if _ , err := addPlain( t , folder , name , &cut{} , nil ); status( err ) != 400 { t.Errorf( "cut: %v" , err ) }
	if _ , err := addPlain( t , folder , name , repeat( 0 , MostBytes + 1 ) , nil ); status( err ) != 413 { t.Errorf( "too big: %v" , err ) }
	if count := files( filepath.Join( folder , "index" ) ); count != 0 { t.Errorf( "%d files left" , count ) }
}

func TestAnUploadCutOffHalfWayLeavesNoFileUnderItsRealName( t *testing.T ) {
	folder := repo( t )
	content := bytes.Repeat( []byte{ 9 } , 3 << 20 )
	for _ , kind := range []string{ "data" , "snapshots" , "index" , "locks" } {
		name := named( t , kind , content )
		// Three quarters of it arrives, and then the connection breaks.
		from := io.MultiReader( bytes.NewReader( content[ :len( content ) * 3 / 4 ] ) , &cut{ sent: true } )
		_ , err := addPlain( t , folder , name , from , nil )
		if status( err ) != 400 || err.Error() != "the upload was cut short" { t.Errorf( "%s: %v" , kind , err ) }
		if _ , err = os.Lstat( name.path( folder ) ); os.IsNotExist( err ) == false { t.Errorf( "%s: a file is there: %v" , kind , err ) }
		if count := files( name.folder( folder ) ); count != 0 { t.Errorf( "%s: %d files left in %s" , kind , count , name.folder( folder ) ) }
	}
}

func TestAFileWithTheWrongHashIsRefusedAndRemoved( t *testing.T ) {
	folder := repo( t )
	name := named( t , "snapshots" , []byte( "what it should be" ) )
	_ , err := addPlain( t , folder , name , strings.NewReader( "what it is" ) , nil )
	if status( err ) != 400 || err.Error() != "the file does not have the hash it is named by" { t.Errorf( "got %v" , err ) }
	if count := files( filepath.Join( folder , "snapshots" ) ); count != 0 { t.Errorf( "%d files left" , count ) }
	// Not even a file of the right size is taken for it.
	_ , err = addPlain( t , folder , name , strings.NewReader( "what it is it" ) , nil )
	if status( err ) != 400 { t.Errorf( "got %v" , err ) }
	if count := files( filepath.Join( folder , "snapshots" ) ); count != 0 { t.Errorf( "%d files left" , count ) }
}

func TestAFileThatIsThereIsNeverReplaced( t *testing.T ) {
	folder := repo( t )
	name := named( t , "snapshots" , []byte( "hello" ) )
	path := filepath.Join( folder , "snapshots" , name.ID() )
	if err := os.WriteFile( path , []byte( "damaged file" ) , 0o666 ); err != nil { t.Fatal( err ) }
	if _ , err := addPlain( t , folder , name , strings.NewReader( "hello" ) , nil ); status( err ) != 409 { t.Errorf( "got %v" , err ) }
	if text , _ := os.ReadFile( path ); string( text ) != "damaged file" { t.Errorf( "now %q" , text ) }
	if count := files( filepath.Join( folder , "snapshots" ) ); count != 1 { t.Errorf( "%d files" , count ) }
	// One of the same size is the same file to a sender that heard no answer: it is not replaced either.
	if err := os.WriteFile( path , []byte( "HELLO" ) , 0o666 ); err != nil { t.Fatal( err ) }
	added , err := addPlain( t , folder , name , strings.NewReader( "hello" ) , nil )
	if err != nil || added.Known == false { t.Errorf( "got %v %v" , added , err ) }
	if text , _ := os.ReadFile( path ); string( text ) != "HELLO" { t.Errorf( "now %q" , text ) }
	// Nor is a file that is a link, or a folder.
	other := named( t , "index" , []byte( "other" ) )
	if err := os.Symlink( path , filepath.Join( folder , "index" , other.ID() ) ); err == nil {
		if _ , err := addPlain( t , folder , other , strings.NewReader( "other" ) , nil ); status( err ) != 409 { t.Errorf( "link: %v" , err ) }
	}
	third := named( t , "locks" , []byte( "third" ) )
	if err := os.Mkdir( filepath.Join( folder , "locks" , third.ID() ) , 0o777 ); err != nil { t.Fatal( err ) }
	if _ , err := addPlain( t , folder , third , strings.NewReader( "third" ) , nil ); status( err ) != 409 { t.Errorf( "folder: %v" , err ) }
	if count := files( filepath.Join( folder , "locks" ) ); count != 1 { t.Errorf( "%d in locks" , count ) }
}

func TestABackupAddsNoKeyOrConfig( t *testing.T ) {
	folder := repo( t )
	if _ , err := addPlain( t , folder , named( t , "keys" , []byte( "k" ) ) , strings.NewReader( "k" ) , nil ); status( err ) != 400 { t.Errorf( "key: %v" , err ) }
	config , _ := NewName( "config" , "config" )
	if _ , err := addPlain( t , folder , config , strings.NewReader( "k" ) , nil ); status( err ) != 400 { t.Errorf( "config: %v" , err ) }
	if text , _ := os.ReadFile( filepath.Join( folder , "config" ) ); string( text ) != "config" { t.Errorf( "config is %q" , text ) }
}

func TestANameLeadsNowhereElse( t *testing.T ) {
	id := strings.Repeat( "a" , 64 )
	for _ , try := range [ ][ 2 ]string{
		{ "data" , "../../../etc/passwd" } , { "data" , "" } , { "locks" , "config" } , { "config" , id } ,
		{ "index" , strings.ToUpper( id ) } , { "index" , id[ 1: ] } , { "../data" , id } , { "" , id } ,
	} {
		if _ , err := NewName( try[ 0 ] , try[ 1 ] ); err == nil { t.Errorf( "%s/%s was taken for a name" , try[ 0 ] , try[ 1 ] ) }
	}
	if _ , err := NewName( "nonsense" , id ); status( err ) != 404 { t.Errorf( "an unknown kind: %v" , err ) }
	if _ , err := NewName( "data" , "nonsense" ); status( err ) != 400 { t.Errorf( "an unsound name: %v" , err ) }
}

func TestNamesAndKindsAreTheWordsOfTheRepo( t *testing.T ) {
	id := strings.Repeat( "ab" , 32 )
	for _ , try := range []struct{ kind string ; below string ; folder string }{
		{ "config" , "config" , "config" } , { "keys" , "keys/" + id , "keys" } , { "snapshots" , "snapshots/" + id , "snapshots" } ,
		{ "index" , "index/" + id , "index" } , { "data" , "data/ab/" + id , "data" } , { "locks" , "locks/" + id , "locks" } ,
	} {
		name_id := id
		if try.kind == "config" { name_id = "config" }
		name , err := NewName( try.kind , name_id )
		if err != nil { t.Fatal( err ) }
		if name.Below() != try.below || name.Kind.Folder() != try.folder || name.ID() != name_id { t.Errorf( "%s: %s %s" , try.kind , name.Below() , name.Kind.Folder() ) }
	}
	if Copied != [ 4 ]Kind{ Data , Index , Snapshot , Key } { t.Error( "the order of copying changed" ) }
}

func TestOnlyALockIsRemoved( t *testing.T ) {
	folder := repo( t )
	lock , pack := named( t , "locks" , []byte( "lock" ) ) , named( t , "data" , []byte( "pack" ) )
	// A drive that is almost full still takes a lock.
	if _ , err := addPlain( t , folder , lock , strings.NewReader( "lock" ) , bytesFree( 10 ) ); err != nil { t.Fatal( err ) }
	if _ , err := addPlain( t , folder , pack , strings.NewReader( "pack" ) , bytesFree( Headroom - 1 ) ); status( err ) != 413 { t.Errorf( "almost full: %v" , err ) }
	if _ , err := addPlain( t , folder , pack , strings.NewReader( "pack" ) , bytesFree( Headroom ) ); err != nil { t.Fatal( err ) }
	if err := RemoveLock( folder , lock ); err != nil { t.Error( err ) }
	if err := RemoveLock( folder , lock ); err != nil { t.Error( err ) }
	if err := RemoveLock( folder , pack ); status( err ) != 400 { t.Errorf( "removing a pack: %v" , err ) }
	locks , _ := List( folder , Lock )
	packs , _ := List( folder , Data )
	if len( locks ) != 0 || len( packs ) != 1 { t.Errorf( "%d locks %d packs" , len( locks ) , len( packs ) ) }
}

func TestAnUnpluggedDriveGetsNothing( t *testing.T ) {
	folder := t.TempDir()
	name := named( t , "data" , []byte( "hello" ) )
	if _ , err := addPlain( t , folder , name , strings.NewReader( "hello" ) , nil ); status( err ) != 503 { t.Errorf( "got %v" , err ) }
	if count := files( folder ); count != 0 { t.Errorf( "%d files" , count ) }
}

func TestTwoUploadsOfOneFileDoNotCross( t *testing.T ) {
	folder := repo( t )
	content := bytes.Repeat( []byte{ 7 } , 1 << 20 )
	name := named( t , "data" , content )
	results := make( []Added , 8 )
	var group sync.WaitGroup
	for index := range results {
		group.Add( 1 )
		go func() {
			defer group.Done()
			added , err := addPlain( t , folder , name , bytes.NewReader( content ) , nil )
			if err != nil { t.Error( err ) }
			results[ index ] = added
		}()
	}
	group.Wait()
	news := 0
	for _ , added := range results { if added.Known == false { news++ } }
	if news != 1 { t.Errorf( "%d uploads were new" , news ) }
	if count := files( filepath.Join( folder , "data" , name.ID()[ :2 ] ) ); count != 1 { t.Errorf( "%d files" , count ) }
}

func TestManyUploadsAtOnceGiveOneWholeFileEach( t *testing.T ) {
	folder := repo( t )
	var group sync.WaitGroup
	for file := 0 ; file < 4 ; file++ {
		content := bytes.Repeat( []byte{ byte( file ) } , 300_000 + file )
		name := named( t , "index" , content )
		news := make( []Added , 16 )
		var inner sync.WaitGroup
		for index := range news {
			inner.Add( 1 )
			go func() {
				defer inner.Done()
				added , err := addPlain( t , folder , name , bytes.NewReader( content ) , nil )
				if err != nil { t.Error( err ) }
				news[ index ] = added
			}()
		}
		group.Add( 1 )
		go func() {
			defer group.Done()
			inner.Wait()
			count := 0
			for _ , added := range news { if added.Known == false { count++ } }
			if count != 1 { t.Errorf( "file %d: %d uploads were new" , file , count ) }
			if sound , err := IsSound( folder , name ); err != nil || sound == false { t.Errorf( "file %d is not sound: %v" , file , err ) }
		}()
	}
	group.Wait()
	if count := files( filepath.Join( folder , "index" ) ); count != 4 { t.Errorf( "%d files in index" , count ) }
}

func TestEnterWaitsForTheOneBefore( t *testing.T ) {
	leave := Enter( "remote:a/b" )
	entered := make( chan struct{} )
	go func() {
		other := Enter( "remote:a/b" )
		close( entered )
		other()
	}()
	select {
	case <- entered: t.Fatal( "entered while it was taken" )
	case <- time.After( 50 * time.Millisecond ):
	}
	leave()
	leave()
	select {
	case <- entered:
	case <- time.After( 5 * time.Second ): t.Fatal( "never entered" )
	}
}

func TestOldLeftoversAreSweptAndNothingElse( t *testing.T ) {
	folder := repo( t )
	id := strings.Repeat( "b" , 64 )
	index := filepath.Join( folder , "index" )
	old := time.Now().Add( -unfinishedKept * 2 )
	for _ , name := range []string{ id + unfinished + "abc" , id , "note" + unfinished + "x" } {
		if err := os.WriteFile( filepath.Join( index , name ) , []byte( "x" ) , 0o666 ); err != nil { t.Fatal( err ) }
		if err := os.Chtimes( filepath.Join( index , name ) , old , old ); err != nil { t.Fatal( err ) }
	}
	if err := os.WriteFile( filepath.Join( index , id + unfinished + "new" ) , []byte( "x" ) , 0o666 ); err != nil { t.Fatal( err ) }
	Sweep( folder )
	if count := files( index ); count != 3 { t.Errorf( "%d files" , count ) }
	if _ , err := os.Stat( filepath.Join( index , id + unfinished + "abc" ) ); os.IsNotExist( err ) == false { t.Error( "the old one is still there" ) }
}

func TestAWholeFileIsReadBackAndChecked( t *testing.T ) {
	folder := repo( t )
	name := named( t , "data" , []byte( "hello" ) )
	if _ , err := addPlain( t , folder , name , strings.NewReader( "hello" ) , nil ); err != nil { t.Fatal( err ) }
	content , sound , err := Whole( folder , name )
	if err != nil || sound == false || string( content ) != "hello" { t.Errorf( "whole %q %v %v" , content , sound , err ) }
	if sound , err = IsSound( folder , name ); err != nil || sound == false { t.Errorf( "sound %v %v" , sound , err ) }
	if err = os.WriteFile( name.path( folder ) , []byte( "hellO" ) , 0o666 ); err != nil { t.Fatal( err ) }
	content , sound , err = Whole( folder , name )
	if err != nil || sound || content != nil { t.Errorf( "damaged whole %q %v %v" , content , sound , err ) }
	if sound , err = IsSound( folder , name ); err != nil || sound { t.Errorf( "damaged sound %v %v" , sound , err ) }
	if _ , err = IsSound( folder , named( t , "data" , []byte( "absent" ) ) ); err == nil { t.Error( "a missing file was read" ) }
	if _ , _ , err = Whole( folder , named( t , "data" , []byte( "absent" ) ) ); err == nil { t.Error( "a missing file was read whole" ) }
}

func TestACopyTakesFilesThenAConfigThenLosesThemAgain( t *testing.T ) {
	copy := t.TempDir()
	key , pack := named( t , "keys" , []byte( "key" ) ) , named( t , "data" , []byte( "pack" ) )
	if err := AddToCopy( copy , key , []byte( "key" ) ); err != nil { t.Fatal( err ) }
	if err := AddToCopy( copy , pack , []byte( "pack" ) ); err != nil { t.Fatal( err ) }
	if err := AddToCopy( copy , pack , []byte( "pack" ) ); err != nil { t.Errorf( "again: %v" , err ) }
	if err := AddToCopy( filepath.Join( copy , "nowhere" ) , pack , []byte( "pack" ) ); status( err ) != 503 { t.Errorf( "no drive: %v" , err ) }
	if _ , err := os.Stat( filepath.Join( copy , "nowhere" ) ); os.IsNotExist( err ) == false { t.Error( "a folder was made where the drive should be" ) }
	if err := AddToCopy( copy , named( t , "snapshots" , []byte( "s" ) ) , []byte( "t" ) ); status( err ) != 400 { t.Errorf( "wrong content: %v" , err ) }
	if err := AddConfig( copy , []byte( "the config" ) ); err != nil { t.Fatal( err ) }
	if text , _ := os.ReadFile( filepath.Join( copy , "config" ) ); string( text ) != "the config" { t.Errorf( "config is %q" , text ) }
	for _ , folder := range []string{ "data" , "index" , "snapshots" , "keys" , "locks" } {
		if facts , err := os.Stat( filepath.Join( copy , folder ) ); err != nil || facts.IsDir() == false { t.Errorf( "no %s" , folder ) }
	}
	if _ , err := os.Stat( filepath.Join( copy , "config" + unfinished ) ); os.IsNotExist( err ) == false { t.Error( "the config aside is still there" ) }
	// Leftovers, and a file that is not a repo's own.
	stray := filepath.Join( copy , "data" , pack.ID()[ :2 ] , pack.ID() + unfinished + "zzz" )
	if err := os.WriteFile( stray , []byte( "x" ) , 0o666 ); err != nil { t.Fatal( err ) }
	for _ , name := range []Name{ key , pack } { if err := RemoveFromCopy( copy , name ); err != nil { t.Fatal( err ) } }
	if err := RemoveFromCopy( copy , pack ); err != nil { t.Errorf( "removing twice: %v" , err ) }
	if err := os.WriteFile( filepath.Join( copy , "index" , "notes.txt" ) , []byte( "mine" ) , 0o666 ); err != nil { t.Fatal( err ) }
	if err := os.Remove( filepath.Join( copy , "config" ) ); err != nil { t.Fatal( err ) }
	left , err := RemoveFolders( copy )
	if err != nil || left != 1 { t.Errorf( "left %d %v" , left , err ) }
	if _ , err = os.Stat( filepath.Join( copy , "index" , "notes.txt" ) ); err != nil { t.Error( "a file that is not the repo's was removed" ) }
	if _ , err = os.Stat( filepath.Join( copy , "data" ) ); os.IsNotExist( err ) == false { t.Error( "data is still there" ) }
}

func TestListingWhatIsNotAKindOrAFolderFails( t *testing.T ) {
	folder := repo( t )
	if _ , err := List( folder , Config ); status( err ) != 400 { t.Errorf( "config: %v" , err ) }
	if _ , err := List( filepath.Join( folder , "gone" ) , Snapshot ); err == nil || strings.HasPrefix( err.Error() , "listing " ) == false { t.Errorf( "missing folder: %v" , err ) }
	// What is not named by a hash is not a file of the repo.
	if err := os.WriteFile( filepath.Join( folder , "snapshots" , "notes" ) , []byte( "x" ) , 0o666 ); err != nil { t.Fatal( err ) }
	if listed , err := List( folder , Snapshot ); err != nil || len( listed ) != 0 || listed == nil { t.Errorf( "listed %v %v" , listed , err ) }
}

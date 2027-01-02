package clients

import (
	os "os"
	filepath "path/filepath"
	testing "testing"
	time "time"

	wire "resticbrowser/server/wire"
)

// untilWaiting waits for the client to wait.
func untilWaiting( t *testing.T , hub *Hub , client string ) {
	t.Helper()
	for range 2000 {
		hub.mutex.Lock()
		waiting := hub.client( client ).waiting
		hub.mutex.Unlock()
		if waiting == 1 { return }
		time.Sleep( 5 * time.Millisecond )
	}
	t.Fatal( "it never waited" )
}

func soon[ T any ]( t *testing.T , answers chan T ) ( answer T ) {
	t.Helper()
	select {
	case answer = <-answers:
	case <-time.After( patience / 2 ): t.Fatal( "it was not let go" )
	}
	return
}

func TestAClientThatWaitsHearsOfAChangeAtOnce( t *testing.T ) {
	t.Parallel()
	hub := NewHub()
	first := hub.Wait( "a" , 0 )
	answers := make( chan News , 1 )
	go func() { answers <- hub.Wait( "a" , first.Seen ) }()
	untilWaiting( t , hub , "a" )
	hub.Cancel( "a" , "run" )
	if news := soon( t , answers ); len( news.Cancel ) != 1 || news.Cancel[ 0 ] != "run" { t.Errorf( "got %v" , news ) }
	hub.forgetRun( "a" , "run" )
	if news := hub.Wait( "a" , 0 ); len( news.Cancel ) != 0 { t.Errorf( "got %v" , news ) }
}

func TestALookIsAnsweredByTheComputerItWasFor( t *testing.T ) {
	t.Parallel()
	hub := NewHub()
	if _ , err := hub.Look( "a" , "/" ); err == nil { t.Error( "one that is not there was asked" ) }
	if hub.Hears( "a" , wire.About{} ) == false || hub.Hears( "a" , wire.About{ Drives: []wire.Drive{} } ) { t.Error( "what is news is told wrong" ) }
	answers := make( chan wire.Listing , 1 )
	go func() {
		listing , _ := hub.Look( "a" , "/home" )
		answers <- listing
	}()
	var look wire.Look
	for look.ID == "" {
		if looks := hub.Wait( "a" , 0 ).Looks; len( looks ) > 0 { look = looks[ 0 ] }
		time.Sleep( time.Millisecond )
	}
	if look.Path != "/home" { t.Errorf( "got %v" , look ) }
	hub.Answer( "b" , look.ID , wire.Listing{ Problem: "not mine" } )
	hub.Answer( "a" , look.ID , wire.Listing{ Folders: []string{ "her" } } )
	if listing := soon( t , answers ); len( listing.Folders ) != 1 || listing.Folders[ 0 ] != "her" { t.Errorf( "got %v" , listing ) }
	if looks := hub.Wait( "a" , 0 ).Looks; len( looks ) != 0 { t.Errorf( "got %v" , looks ) }
}

func TestAClientUnlinkedWhileItWaitsIsLetGo( t *testing.T ) {
	t.Parallel()
	hub := NewHub()
	seen := hub.Wait( "a" , 0 ).Seen
	answers := make( chan News , 1 )
	go func() { answers <- hub.Wait( "a" , seen ) }()
	untilWaiting( t , hub , "a" )
	hub.Forget( "a" )
	soon( t , answers )
}

func TestClosingLetsEveryoneGo( t *testing.T ) {
	t.Parallel()
	hub := NewHub()
	seen := hub.Wait( "a" , 0 ).Seen
	hub.Close()
	answers := make( chan News , 1 )
	go func() { answers <- hub.Wait( "a" , seen ) }()
	soon( t , answers )
}

func TestTheHashOfAProgramFollowsTheFile( t *testing.T ) {
	t.Parallel()
	hub , path := NewHub() , filepath.Join( t.TempDir() , "program" )
	if hash := hub.HashOf( path ); hash != "" { t.Errorf( "got %s" , hash ) }
	for text , wanted := range map[ string ]string{ "abc": "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" , "": "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" } {
		if err := os.WriteFile( path , []byte( text ) , 0o600 ); err != nil { t.Fatal( err ) }
		for range 2 {
			if hash := hub.HashOf( path ); hash != wanted { t.Errorf( "got %s for %q" , hash , text ) }
		}
	}
}

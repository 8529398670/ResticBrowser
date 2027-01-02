package restic

import (
	exec "os/exec"
	os "os"
	filepath "path/filepath"
	strings "strings"
	testing "testing"
)

func TestEveryPatternCanBeRead( t *testing.T ) {
	for _ , group := range Groups {
		for _ , pattern := range group.Patterns {
			if strings.HasPrefix( pattern , "/" ) || strings.HasPrefix( pattern , "!" ) || strings.HasSuffix( pattern , "/" ) { t.Errorf( "%s" , pattern ) }
			if _ , err := Patterns( []string{ pattern } ); err != nil { t.Errorf( "%s: %v" , pattern , err ) }
		}
	}
	if Check( Usual() ) != nil { t.Error( "the usual ones are not all groups" ) }
	if Check( []string{ "nothing" } ) == nil { t.Error( "nothing is a group" ) }
}

func TestJunkGoesAndFilesStay( t *testing.T ) {
	set , err := Patterns( Of( Usual() ) )
	if err != nil { t.Fatal( err ) }
	for _ , path := range []string{
		"Root/Android/data/com.groupme.android/cache",
		"Android/data/org.app/files/a/cache",
		"DCIM/.thumbnails",
		"DCIM/.trashed-1700000000-photo.jpg",
		"home/ann/.cache",
		"Users/Ann/AppData/Local/Google/Chrome/User Data/Default/Cache",
		"Users/Ann/AppData/Local/Temp",
		"Users/ann/Library/Caches",
		"code/app/node_modules",
		"code/app/target/x86_64-unknown-linux-gnu/release",
		"code/app/.git/objects",
		"code/app/.git/HEAD",
		"code/app/.git/index",
		"data/set/.git/annex/journal",
		"data/set/.git/annex/othertmp",
		"Documents/~$letter.docx",
		"$RECYCLE.BIN",
	} {
		if set.IsMatch( path ) == false { t.Errorf( "%s stays" , path ) }
	}
	for _ , path := range []string{
		"DCIM/Camera/photo.jpg",
		"Android/data/org.app/files/save.dat",
		"Android/media/com.whatsapp/WhatsApp/Databases/msgstore.db.crypt14",
		"Users/ann/Library/Application Support/MobileSync/Backup",
		"code/app/.git",
		"code/app/.git/config",
		"code/app/.gitignore",
		"data/set/.git/annex",
		"data/set/.git/annex/objects",
		"data/set/.git/annex/objects/0f/Zq/MD5E-s1--a.nii/MD5E-s1--a.nii",
		"data/set/.git/modules/sub/a/annex/objects/0f/Zq/k/k",
		"code/app/.env",
		"code/app/target",
		"code/app/build",
		"Documents/cache",
		"dev",
		"tmp",
		"Games/steamapps/common",
	} {
		if set.IsMatch( path ) { t.Errorf( "%s goes" , path ) }
	}
}

func TestThePickedFolderIsNeverLeftOut( t *testing.T ) {
	has := func( path string , is_windows bool , pattern string ) ( result bool ) {
		for _ , one := range ForComputer( Usual() , path , is_windows ) {
			if one == pattern { result = true }
		}
		return
	}
	checks := []struct {
		path       string
		is_windows bool
		pattern    string
		want       bool
	}{
		{ "/home/ann" , false , ".cache" , true },
		{ "/home/ann/.cache/thing" , false , ".cache" , false },
		{ "/home/ann/.cache/thing" , false , "node_modules" , true },
		{ "/" , false , "/proc" , true },
		{ "/tmp/work" , false , "/tmp" , false },
		{ "C:\\Users\\Ann\\AppData\\Local\\Temp\\x" , true , "AppData/Local/Temp" , false },
		{ "C:\\" , true , "/dev" , false },
	}
	for _ , check := range checks {
		if has( check.path , check.is_windows , check.pattern ) != check.want { t.Errorf( "%s and %s" , check.path , check.pattern ) }
	}
	if len( ForComputer( nil , "/" , false ) ) != 0 { t.Error( "no groups, but patterns" ) }
}

func TestResticReadsThePatternsTheSameWay( t *testing.T ) {
	if _ , err := exec.LookPath( "restic" ); err != nil { t.Skip( "needs restic" ) }
	folder := t.TempDir()
	from := filepath.Join( folder , "from" )
	kept := []string{ "Android/data/a/files/x" , "app/.git/config" , "app/.git/annex/objects/0f/Zq/k/k" , "app/.git/modules/sub/a/annex/objects/0f/Zq/k/k" , "app/target/notes" }
	junk := []string{ "Android/data/a/cache/x" , "Android/data/a/files/b/cache/x" , "app/node_modules/x" , "app/.git/HEAD" , "app/.git/objects/0f/x" , "app/.git/annex/index" , "app/.git/annex/othertmp/x" , "app/target/debug/x" , "~$x.docx" , "$RECYCLE.BIN/x" , ".~lock.x#" }
	for _ , name := range append( append( []string{} , kept... ) , junk... ) {
		if err := os.MkdirAll( filepath.Dir( filepath.Join( from , name ) ) , 0o755 ); err != nil { t.Fatal( err ) }
		if err := os.WriteFile( filepath.Join( from , name ) , []byte( name ) , 0o644 ); err != nil { t.Fatal( err ) }
	}
	restic := func( arguments ...string ) ( text string ) {
		command := exec.Command( "restic" , append( []string{ "-q" , "--no-cache" , "--password-command" , "echo test-only" , "-r" , filepath.Join( folder , "repo" ) } , arguments... )... )
		out , err := command.Output()
		if err != nil {
			t.Fatalf( "restic %v: %v" , arguments , err )
		}
		text = string( out )
		return
	}
	restic( "init" )
	resolved , err := filepath.EvalSymlinks( from )
	if err != nil { t.Fatal( err ) }
	has := func( listed string , name string ) ( result bool ) {
		for _ , line := range strings.Split( listed , "\n" ) {
			if line == filepath.Join( resolved , name ) { result = true }
		}
		return
	}
	// The picked folder is one that would be left out itself.
	for _ , picked := range []string{ resolved , filepath.Join( resolved , "app/node_modules" ) } {
		arguments := []string{ "backup" }
		for _ , one := range ForComputer( Usual() , picked , false ) { arguments = append( arguments , "--exclude=" + one ) }
		restic( append( arguments , "--" , picked )... )
		listed := restic( "ls" , "latest" )
		if picked == resolved {
			for _ , name := range kept { if has( listed , name ) == false { t.Errorf( "%s is not kept in %s" , name , listed ) } }
			for _ , name := range junk { if has( listed , name ) { t.Errorf( "%s is not left out in %s" , name , listed ) } }
		} else if has( listed , "app/node_modules/x" ) == false {
			t.Errorf( "the picked folder is empty: %s" , listed )
		}
	}
}

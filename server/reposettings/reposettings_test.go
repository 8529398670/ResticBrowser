package reposettings

import (
	json "encoding/json"
	strings "strings"
	testing "testing"
)

func entry( name string , path string ) ( text string ) {
	raw , _ := json.Marshal( map[string]string{ "name": name , "path": path , "password_file": "/p" } )
	text = string( raw )
	return
}

func wrong( entries ...string ) ( text string ) {
	_ , problems := Read( entries )
	text = strings.Join( problems , "\n" )
	return
}

func TestAnEntryNeedsOnlyThreeKeys( t *testing.T ) {
	repos , problems := Read( []string{ entry( "School" , "/mnt/school" ) } )
	if len( problems ) != 0 { t.Fatalf( "problems: %v" , problems ) }
	if repos[ 0 ].View != "merged" { t.Errorf( "view is %q" , repos[ 0 ].View ) }
	if repos[ 0 ].MissingFiles != "grey" { t.Errorf( "missing_files is %q" , repos[ 0 ].MissingFiles ) }
}

func TestWhatIsWrongIsSaid( t *testing.T ) {
	checks := []struct {
		entries []string
		says    string
	}{
		{ []string{ entry( "../up" , "/a" ) } , "name must be" },
		{ []string{ entry( "a" , "/a" ) , entry( "A" , "/b" ) } , "used twice" },
		{ []string{ entry( "a" , "relative" ) } , "absolute path" },
		{ []string{ entry( "a" , "/a:/etc" ) } , "absolute path" },
		{ []string{ `{"name":"a"}` } , "missing field" },
		{ []string{ `{"nam":"a"}` } , "unknown field" },
	}
	for _ , check := range checks {
		if got := wrong( check.entries... ); strings.Contains( got , check.says ) == false {
			t.Errorf( "%v: %q does not say %q" , check.entries , got , check.says )
		}
	}
}

func TestAProblemIsSaidTheWayRustSaidIt( t *testing.T ) {
	checks := map[string]string{
		`{"name":"a"}`: "entry 1 needs name, path and password_file, and may have view and missing_files: missing field `path`",
		`{"nam":"a"}`:  "entry 1 needs name, path and password_file, and may have view and missing_files: unknown field `nam`, expected one of `name`, `path`, `password_file`, `view`, `missing_files`",
		`{"name":1}`:   "entry 1 needs name, path and password_file, and may have view and missing_files: invalid type: integer `1`, expected a string",
		`[]`:           "entry 1 needs name, path and password_file, and may have view and missing_files: invalid type: sequence, expected struct RepoEntry",
		`{"name":"a","name":"b"}`: "entry 1 needs name, path and password_file, and may have view and missing_files: duplicate field `name`",
		`not json`:     "entry 1 needs name, path and password_file, and may have view and missing_files: expected ident",
		`abc`:          "entry 1 needs name, path and password_file, and may have view and missing_files: expected value",
		``:             "entry 1 needs name, path and password_file, and may have view and missing_files: EOF while parsing a value",
	}
	for text , want := range checks {
		if got := wrong( text ); got != want { t.Errorf( "%s: got %q" , text , got ) }
	}
}

func TestViewAndMissingFilesAreChecked( t *testing.T ) {
	text := `{"name":"a","path":"/a","password_file":"/p","view":"sideways","missing_files":"never"}`
	got := wrong( text )
	if strings.Contains( got , "entry 1: view must be merged, moved, newest, point" ) == false { t.Errorf( "got %q" , got ) }
	if strings.Contains( got , "entry 1: missing_files must be grey or hidden" ) == false { t.Errorf( "got %q" , got ) }
	repos , problems := Read( []string{ `{"name":"a","path":"/a","password_file":"/p","view":"newest","missing_files":"hidden"}` } )
	if len( problems ) != 0 || repos[ 0 ].View != "newest" || repos[ 0 ].MissingFiles != "hidden" { t.Errorf( "got %v %v" , repos , problems ) }
}

func TestANameIsAFolder( t *testing.T ) {
	for _ , good := range []string{ "a" , "Photos" , "a-b_c" , "7" , strings.Repeat( "x" , 40 ) } {
		if ValidName( good ) == false { t.Errorf( "%q is refused" , good ) }
	}
	for _ , bad := range []string{ "" , "-a" , "_a" , "a b" , "../up" , "a/b" , "é" , strings.Repeat( "x" , 41 ) } {
		if ValidName( bad ) { t.Errorf( "%q is taken" , bad ) }
	}
}

func TestTheContainerHasItsOwnPlaces( t *testing.T ) {
	repo := RepoEntry{ Name: "Photos" , Path: "/mnt/photos" , PasswordFile: "/home/me/photos.pass" }
	if repo.Folder() != "/mnt/photos" || repo.Password() != "/home/me/photos.pass" { t.Errorf( "host: %q %q" , repo.Folder() , repo.Password() ) }
	InContainer = func() bool { return true }
	defer func() { InContainer = nil }()
	if repo.Folder() != "/repos/Photos" || repo.Password() != "/run/restic/Photos.pass" { t.Errorf( "container: %q %q" , repo.Folder() , repo.Password() ) }
}

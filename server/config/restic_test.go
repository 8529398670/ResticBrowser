package config

import (
	errors "errors"
	json "encoding/json"
	os "os"
	filepath "path/filepath"
	reflect "reflect"
	strings "strings"
	testing "testing"

	reposettings "resticbrowser/server/reposettings"
)

// reposYAML is restic.repos as a person writes it in config.yaml.
const reposYAML = `restic:
  repos:
    - name: A
      path: /r/A x
      password_file: /p/A
      view: newest
    - name: B
      path: /r/B x
      password_file: /p/B
`

func shellValue( t *testing.T , section string , file *File , name string ) ( value string ) {
	t.Helper()
	lines , err := ShellLines( section , file , "/project/config/config.yaml" , false )
	if err != nil { t.Fatal( err ) }
	for _ , line := range lines {
		if line[ 0 ] == name { return line[ 1 ] }
	}
	t.Fatalf( "%s has no %s" , section , name )
	return
}

func TestTheDockerSectionListsTheReposToMount( t *testing.T ) {
	useTestDefaults( t )
	// A mapping written on one line is an entry too.
	file , err := Parse( []byte( `restic:
  repos:
    - name: A
      path: "/r/A x"
      password_file: /p/A
    - {name: B, path: "/r/B x", password_file: /p/B}
` ) , "test" )
	if err != nil { t.Fatal( err ) }
	if got := shellValue( t , "docker" , file , "docker_repos" ); got != "A\t/r/A x\t/p/A\nB\t/r/B x\t/p/B" {
		t.Errorf( "got %q" , got )
	}
	file , err = Parse( []byte( `restic:
  repos:
    - '{"name":"A","path":"/r/A x","password_file":"/p/A"}'
    - '{"name":"B","path":"/r/B x","password_file":"/p/B"}'
` ) , "test" )
	if err != nil { t.Fatal( err ) }
	if got := shellValue( t , "docker" , file , "docker_repos" ); got != "A\t/r/A x\t/p/A\nB\t/r/B x\t/p/B" {
		t.Errorf( "got %q" , got )
	}
}

func TestTheDockerSectionNamesTheSlotsAndTheLinkPort( t *testing.T ) {
	useTestDefaults( t )
	file , _ := Defaults()
	want := map[string]string{
		"docker_slots_dir":       "~/restic-slots",
		"docker_rclone_dir":      "~/.config/rclone",
		"docker_restic_jobs_dir": "",
		"docker_link_publish":    "",
		"docker_user":            "",
		"docker_repos":           "",
	}
	for name , value := range want {
		if got := shellValue( t , "docker" , file , name ); got != value { t.Errorf( "%s is %q" , name , got ) }
	}
	file.Docker.LinkAddress , file.Docker.LinkPort = "0.0.0.0" , 32653
	if got := shellValue( t , "docker" , file , "docker_link_publish" ); got != "0.0.0.0:32653:32653" { t.Errorf( "got %q" , got ) }
	file.Docker.LinkAddress = "fd00::1"
	if got := shellValue( t , "docker" , file , "docker_link_publish" ); got != "[fd00::1]:32653:32653" { t.Errorf( "got %q" , got ) }
}

func TestDockerPublishBracketsAnIPv6Address( t *testing.T ) {
	useTestDefaults( t )
	file , _ := Defaults()
	file.Docker.BindAddress , file.Docker.HostPort , file.Server.Port = "::1" , 9000 , 8080
	if got := shellValue( t , "docker" , file , "docker_publish" ); got != "[::1]:9000:8080" { t.Errorf( "got %q" , got ) }
}

func TestTheConfigFileHoldsTheEntriesAsAList( t *testing.T ) {
	useTestDefaults( t )
	file , err := Parse( []byte( reposYAML ) , "test" )
	if err != nil { t.Fatal( err ) }
	want := []string{
		`{"name":"A","password_file":"/p/A","path":"/r/A x","view":"newest"}`,
		`{"name":"B","password_file":"/p/B","path":"/r/B x"}`,
	}
	if reflect.DeepEqual( []string( file.Restic.Repos ) , want ) == false { t.Fatalf( "got %q" , file.Restic.Repos ) }
	repos , problems := reposettings.Read( file.Restic.Repos )
	if len( problems ) != 0 || repos[ 0 ].View != "newest" || repos[ 1 ].View != "merged" { t.Errorf( "got %+v %v" , repos , problems )  }
	if got := shellValue( t , "docker" , file , "docker_repos" ); got != "A\t/r/A x\t/p/A\nB\t/r/B x\t/p/B" { t.Errorf( "docker_repos is %q" , got ) }

	_ , err = Parse( []byte( strings.Replace( reposYAML , "newest" , "sideways" , 1 ) ) , "test" )
	var validation *ValidationError
	if errors.As( err , &validation ) == false || strings.HasPrefix( validation.Problems[ 0 ] , "restic.repos entry 1: view" ) == false {
		t.Errorf( "got %v" , err )
	}
}

func TestAnEntryHoldsSingleValuesOnly( t *testing.T ) {
	useTestDefaults( t )
	checks := map[string]string{
		"restic:\n  repos:\n    - name: [a]\n": "restic.repos: name must be a single value, found a list (line 3)",
		"restic:\n  repos:\n    - [a]\n":       "restic.repos: a list holds only single values, found a list (line 3)",
		"restic:\n  repos:\n    -\n":            "restic.repos: a list holds only single values, found nothing (line 3)",
		"restic:\n  repos: a\n":                "restic.repos: expected a list, found a single value (line 2)",
		"restic:\n  bays:\n    - number: 1\n      number: 2\n": "line 4: duplicate key `number`",
	}
	for text , want := range checks {
		_ , err := Parse( []byte( text ) , "test" )
		if err == nil || strings.Contains( err.Error() , want ) == false { t.Errorf( "%q: got %v, want %q" , text , err , want ) }
	}
	// A key with no value is read as if the line were not there.
	file , err := Parse( []byte( "restic:\n  repos:\n    - name: A\n      path: /a\n      password_file: /p\n      view:\n" ) , "test" )
	if err != nil || file.Restic.Repos[ 0 ] != `{"name":"A","password_file":"/p","path":"/a"}` { t.Errorf( "got %v %q" , err , file.Restic.Repos ) }
	// Text is written as serde_json writes it.
	file , err = Parse( []byte( "restic:\n  bays:\n    - number: 1\n      bridge: \"a<b>&\\\"\\t\\u00e9\\u2028\"\n" ) , "test" )
	if err != nil || file.Restic.Bays[ 0 ] != "{\"bridge\":\"a<b>&\\\"\\t\u00e9\u2028\",\"number\":\"1\"}" { t.Errorf( "got %v %q" , err , file.Restic.Bays ) }
}

func TestEntriesOfTheBaysAreChecked( t *testing.T ) {
	read := func( all ...string ) ( []BayEntry , []string ) { return ReadBays( all ) }
	if bays , problems := read( `{"number":"1","bridge":"A"}` ); len( problems ) != 0 || !reflect.DeepEqual( bays , []BayEntry{ { 1 , "A" } } ) { t.Errorf( "got %v %v" , bays , problems ) }
	if _ , problems := read( `{"number":"1","bridge":"A"}` , `{"number":"1","bridge":"B"}` ); len( problems ) != 1 || strings.Contains( problems[ 0 ] , "used once" ) == false { t.Errorf( "got %v" , problems ) }
	for _ , text := range [][]string{
		{ `{"number":"1","bridge":"A"}` , `{"number":"2","bridge":"A"}` },
		{ `{"number":"one","bridge":"A"}` },
		{ `{"number":"1"}` },
		{ `{"number":"1","bridge":""}` },
		{ `{"number":"100","bridge":"A"}` },
		{ `{"number":1,"bridge":"A"}` },
		{ `{"number":"1","bridge":"A","more":"x"}` },
		{ `{"Number":"1","bridge":"A"}` },
		{ `{"number":"1","number":"2","bridge":"A"}` },
		{ `nonsense` },
	} {
		if _ , problems := ReadBays( text ); len( problems ) == 0 { t.Errorf( "%v is taken" , text ) }
	}
	if _ , problems := read( `{"number":"1"}` ); len( problems ) != 1 || problems[ 0 ] != "entry 1 needs number, a whole number, and bridge, a text in quotes, and nothing else" { t.Errorf( "got %v" , problems ) }
	if bays , _ := read( `{"number":" +7 ","bridge":"A"}` ); len( bays ) != 1 || bays[ 0 ].Number != 7 { t.Errorf( "got %v" , bays ) }
}

func TestTheBaysAreReadAsTheyAreWrittenInTheConfig( t *testing.T ) {
	useTestDefaults( t )
	file , err := Parse( []byte( "restic:\n  bays:\n    - number: 1\n      bridge: \"0123\"\n" ) , "test" )
	if err != nil { t.Fatal( err ) }
	bays , problems := ReadBays( file.Restic.Bays )
	if len( problems ) != 0 || !reflect.DeepEqual( bays , []BayEntry{ { 1 , "0123" } } ) { t.Errorf( "got %v %v" , bays , problems ) }
	_ , err = Parse( []byte( "restic:\n  bays:\n    - number: 1\n      bridge: \"\"\n" ) , "test" )
	if err == nil || strings.Contains( err.Error() , "restic.bays entry 1: bridge must not be empty and is used once" ) == false { t.Errorf( "got %v" , err ) }
}

func TestTheFolderIsAWholePath( t *testing.T ) {
	for _ , good := range []string{ "" , "/mnt/slots" , "~/restic-slots" } {
		if ValidHostFolder( good ) == false { t.Errorf( "%q is refused" , good ) }
	}
	for _ , bad := range []string{ "slots" , "./slots" , "/" , "~/" , "/a:/b" , "/a\nb" , "~root/x" } {
		if ValidHostFolder( bad ) { t.Errorf( "%q is taken" , bad ) }
	}
}

func TestTheUserIsTwoNumbers( t *testing.T ) {
	for _ , good := range []string{ "" , "1000:1000" , "1:2" } {
		if validUser( good ) == false { t.Errorf( "%q is refused" , good ) }
	}
	for _ , bad := range []string{ "1000" , "0:0" , "1000:" , ":1000" , "a:b" , "01:2" , "+1:2" , "1:2:3" , "-1:2" , "4294967296:1" } {
		if validUser( bad ) { t.Errorf( "%q is taken" , bad ) }
	}
}

// problemsOf is what Validate says of the defaults after change.
func problemsOf( t *testing.T , change func( file *File ) ) ( problems []string ) {
	t.Helper()
	useTestDefaults( t )
	file , err := Defaults()
	if err != nil { t.Fatal( err ) }
	change( file )
	var validation *ValidationError
	if err = file.Validate(); err != nil {
		if errors.As( err , &validation ) == false { t.Fatal( err ) }
		problems = validation.Problems
	}
	return
}

func TestTheAppsOwnValuesAreHeldToTheirRules( t *testing.T ) {
	checks := []struct {
		change func( file *File )
		says   string
	}{
		{ func( file *File ) { file.Server.RateLimitClientMax = 0 } , "server.rate_limit_client_max must be positive" },
		{ func( file *File ) { file.Restic.Binary = " " } , "restic.binary must not be empty" },
		{ func( file *File ) { file.Restic.RcloneBinary = "" } , "restic.rclone_binary must not be empty" },
		{ func( file *File ) { file.Restic.RefreshMinutes = 10081 } , "restic.refresh_minutes must be 1 to 10080 (a week)" },
		{ func( file *File ) { file.Restic.MaxProcesses = 33 } , "restic.max_processes must be 1 to 32" },
		{ func( file *File ) { file.Restic.PreviewMaxMB = 0 } , "restic.preview_max_mb must be 1 to 2048" },
		{ func( file *File ) { file.Restic.MapIntervalHours = -1 } , "restic.map_interval_hours must be 0 (off) to 8760 (a year)" },
		{ func( file *File ) { file.Restic.MapsKeep = 1001 } , "restic.maps_keep must be 1 to 1000" },
		{ func( file *File ) { file.Restic.Bays = []string{ "x" } } , "restic.bays entry 1 needs number" },
		{ func( file *File ) { file.Restic.Repos = []string{ `{"name":"a"}` } } , "restic.repos entry 1 needs name, path and password_file, and may have view and missing_files: missing field `path`" },
		{ func( file *File ) { file.Docker.LinkAddress = "example.com" } , "docker.link_address must be empty (off) or an IP address" },
		{ func( file *File ) { file.Docker.LinkPort = 0 } , "docker.link_port must be 1 to 65535" },
		{ func( file *File ) { file.Docker.LinkPort = file.Docker.HostPort } , "docker.link_port must not be the port of the web app" },
		{ func( file *File ) { file.Docker.LinkPort = file.Server.Port } , "docker.link_port must not be the port of the web app" },
		{ func( file *File ) { file.Docker.RcloneDir = "rclone" } , "docker.rclone_dir must be empty, or start with / or ~/ and not contain : or a line break" },
		{ func( file *File ) { file.Docker.ResticJobsDir = "/" } , "docker.restic_jobs_dir must be empty, or start with / or ~/ and not contain : or a line break" },
		{ func( file *File ) { file.Docker.SlotsDir = "/a:b" } , "docker.slots_dir must be empty, or start with / or ~/ and not contain : or a line break" },
		{ func( file *File ) { file.Docker.User = "root" } , "docker.user must be empty or user:group in numbers, such as 1000:1000" },
	}
	for _ , check := range checks {
		problems := problemsOf( t , check.change )
		if strings.Contains( strings.Join( problems , "\n" ) , check.says ) == false { t.Errorf( "%q is not said: %v" , check.says , problems ) }
	}
	if problems := problemsOf( t , func( file *File ) {} ); len( problems ) != 0 { t.Errorf( "the defaults have problems: %v" , problems ) }
	// The link port may be off, and the rest of the docker section is free of it.
	if problems := problemsOf( t , func( file *File ) { file.Docker.LinkAddress = "" ; file.Docker.User = "1000:1000" } ); len( problems ) != 0 { t.Errorf( "got %v" , problems ) }
}

func TestTheServerReadsTheAppsOwnSettings( t *testing.T ) {
	useTestDefaults( t )
	file , err := Parse( []byte( reposYAML ) , "test" )
	if err != nil { t.Fatal( err ) }
	paths := ResolvePaths( file , "/project/config/config.yaml" )
	cfg := build( file , "/project/config/config.yaml" , paths , GenerateSecret() )
	if cfg.RateLimitClientMax != 6000 { t.Errorf( "rate_limit_client_max is %d" , cfg.RateLimitClientMax ) }
	restic := cfg.Restic
	if restic.Binary != "restic" || restic.RcloneBinary != "rclone" || restic.RefreshMinutes != 60 || restic.MaxProcesses != 3 ||
		restic.PreviewMaxMB != 50 || restic.MapIntervalHours != 24 || restic.MapsKeep != 7 { t.Errorf( "got %+v" , restic ) }
	if restic.Instances == nil || len( restic.Instances ) != 0 || len( restic.Repos ) != 2 || restic.Bays == nil { t.Errorf( "got %+v" , restic ) }
	want := DockerConfig{ HostPort: 32652 , SlotsDir: "~/restic-slots" , RcloneDir: "~/.config/rclone" , LinkPort: 32653 }
	if cfg.Docker != want { t.Errorf( "got %+v" , cfg.Docker ) }
	if cfg.ClientsDir != "/project/dist/clients" { t.Errorf( "clients are in %s" , cfg.ClientsDir ) }
	inContainer( t , "/app/config/config.yaml" , "/app/data" )
	if got := ResolvePaths( file , "/app/config/config.yaml" ).ClientsDir; got != "/app/clients" { t.Errorf( "clients are in %s in the container" , got ) }
	if reposettings.InContainer == nil || reposettings.InContainer() == false { t.Error( "reposettings is not told of the container" ) }
}

func TestTheReposAreInTheContainer( t *testing.T ) {
	repo := reposettings.RepoEntry{ Name: "A" , Path: "/r/A" , PasswordFile: "/p/A" }
	if repo.Folder() != "/r/A" { t.Errorf( "on the host: %s" , repo.Folder() ) }
	inContainer( t , "/app/config/config.yaml" , "/app/data" )
	if repo.Folder() != "/repos/A" || repo.Password() != "/run/restic/A.pass" { t.Errorf( "in the container: %s %s" , repo.Folder() , repo.Password() ) }
}

func TestTheLiveKeysOfTheAppAreApplied( t *testing.T ) {
	holder , path := newTestHolder( t )
	result , err := holder.Save( currentVersion( t , path ) , map[string]any{
		"restic.preview_max_mb":      json.Number( "7" ),
		"restic.map_interval_hours":  json.Number( "0" ),
		"restic.maps_keep":           json.Number( "3" ),
		"restic.instances":           []any{ "abc" },
		"restic.refresh_minutes":     json.Number( "5" ),
		"server.rate_limit_client_max": json.Number( "9" ),
	})
	if err != nil { t.Fatal( err ) }
	cfg := holder.Get()
	if cfg.Restic.PreviewMaxMB != 7 || cfg.Restic.MapIntervalHours != 0 || cfg.Restic.MapsKeep != 3 ||
		reflect.DeepEqual( cfg.Restic.Instances , []string{ "abc" } ) == false || cfg.RateLimitClientMax != 9 { t.Errorf( "got %+v" , cfg.Restic ) }
	if cfg.Restic.RefreshMinutes != 60 { t.Errorf( "refresh_minutes was applied without a restart: %d" , cfg.Restic.RefreshMinutes ) }
	if strings.Join( result.Restart , "," ) != "restic.refresh_minutes" { t.Errorf( "got %+v" , result ) }
}

func TestThePathsAndTheRecordListsAreForTheFileOnly( t *testing.T ) {
	holder , path := newTestHolder( t )
	for _ , key := range []string{ "restic.binary" , "restic.rclone_binary" , "restic.repos" , "restic.bays" , "docker.slots_dir" , "docker.rclone_dir" , "docker.restic_jobs_dir" } {
		value := any( "x" )
		if key == "restic.repos" || key == "restic.bays" { value = []any{} }
		_ , err := holder.Save( currentVersion( t , path ) , map[string]any{ key: value } )
		if errors.Is( err , ErrFileOnly ) == false { t.Errorf( "%s: got %v" , key , err ) }
	}
}

func TestTheSettingsShowTheEntriesAndSaveAroundThem( t *testing.T ) {
	useTestDefaults( t )
	dir := t.TempDir()
	path := filepath.Join( dir , "config.yaml" )
	if _ , err := WriteNew( path ); err != nil { t.Fatal( err ) }
	raw , _ := os.ReadFile( path )
	sparse := strings.Replace( string( raw ) , "  repos: []\n" , strings.TrimPrefix( reposYAML , "restic:\n" ) + "\n  # kept\n" , 1 )
	if sparse == string( raw ) { t.Fatal( "repos: [] is not in the file" ) }
	if err := os.WriteFile( path , []byte( sparse ) , 0o600 ); err != nil { t.Fatal( err ) }
	file , err := ReadFile( path )
	if err != nil { t.Fatal( err ) }
	key , _ := ReadSecret( SecretPathFor( path ) )
	cfg := build( file , path , ResolvePaths( file , path ) , key )
	cfg.raw = []byte( sparse )
	holder := NewHolder( cfg )

	snapshot , err := holder.Snapshot()
	if err != nil { t.Fatal( err ) }
	shown := false
	for _ , section := range snapshot.Sections {
		for _ , one := range section.Keys {
			if one.Key == "restic.repos" {
				shown = true
				items , _ := one.Value.( []string )
				if len( items ) != 2 || items[ 0 ] != `{"name":"A","password_file":"/p/A","path":"/r/A x","view":"newest"}` { t.Errorf( "restic.repos is shown as %#v" , one.Value ) }
			}
		}
	}
	if shown == false { t.Fatal( "restic.repos is not in the settings" ) }

	if _ , err = holder.Save( currentVersion( t , path ) , map[string]any{ "restic.preview_max_mb": json.Number( "8" ) } ); err != nil { t.Fatal( err ) }
	after , _ := os.ReadFile( path )
	if strings.Replace( string( after ) , "preview_max_mb: 8" , "preview_max_mb: 50" , 1 ) != sparse {
		t.Errorf( "the list did not come through the save as it was:\n%s" , after )
	}
	if holder.Get().Restic.PreviewMaxMB != 8 || len( holder.Get().file.Restic.Repos ) != 2 { t.Errorf( "got %+v" , holder.Get().Restic ) }
}

func TestTheEditorCarriesAListOfMappings( t *testing.T ) {
	useTestDefaults( t )
	text := "restic:\n  refresh_minutes: 60\n  repos:\n    # the first\n    - name: A\n      path: /a\n      password_file: /p\n    - name: B\n      path: /b\n      password_file: /q\n  bays: []\n"
	// A change elsewhere leaves the entries as they are.
	edited , _ , err := EditChanges( []byte( text ) , map[string]any{ "restic.refresh_minutes": 5 } , "test" , false )
	if err != nil || string( edited ) != strings.Replace( text , "60" , "5" , 1 ) { t.Fatalf( "got %v:\n%s" , err , edited ) }

	// The list itself is written back as the text of its entries, one to a line.
	entries := []string{ `{"name":"C","password_file":"/p","path":"/c"}` }
	edited , _ , err = EditChanges( []byte( text ) , map[string]any{ "restic.repos": entries } , "test" , false )
	if err != nil { t.Fatal( err ) }
	want := "restic:\n  refresh_minutes: 60\n  repos:\n    # the first\n    - \"{\\\"name\\\":\\\"C\\\",\\\"password_file\\\":\\\"/p\\\",\\\"path\\\":\\\"/c\\\"}\"\n  bays: []\n"
	if string( edited ) != want { t.Errorf( "got:\n%s\nwant:\n%s" , edited , want ) }
	file , err := Parse( edited , "test" )
	if err != nil || reflect.DeepEqual( []string( file.Restic.Repos ) , entries ) == false { t.Errorf( "read back %v %q" , err , file.Restic.Repos ) }

	// And emptied.
	edited , _ , err = EditChanges( []byte( text ) , map[string]any{ "restic.repos": []string{} } , "test" , false )
	if err != nil || string( edited ) != "restic:\n  refresh_minutes: 60\n  repos: []\n    # the first\n  bays: []\n" { t.Errorf( "got %v:\n%s" , err , edited ) }

	// A flow entry is left to a hand edit.
	_ , _ , err = EditChanges( []byte( "restic:\n  repos:\n    - {name: A, path: /a, password_file: /p}\n" ) , map[string]any{ "restic.repos": entries } , "test" , false )
	if errors.Is( err , ErrHandEdit ) == false { t.Errorf( "got %v" , err ) }
}

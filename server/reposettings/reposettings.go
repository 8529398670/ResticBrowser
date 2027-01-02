// Package reposettings is the entries of restic.repos: read, checked, and
// turned into the paths this process uses.
package reposettings

import (
	json "encoding/json"
	fmt "fmt"
	io "io"
	filepath "path/filepath"
	slices "slices"
	strconv "strconv"
	strings "strings"
)

// ContainerRepos is where docker/run.sh mounts the repos, and ContainerPasswords
// the folder of their password files.
const (
	ContainerRepos     = "/repos"
	ContainerPasswords = "/run/restic"
)

// Views and Missing are what view and missing_files can be; the first is the default.
var (
	Views   = []string{ "merged" , "moved" , "newest" , "point" }
	Missing = []string{ "grey" , "hidden" }
)

// InContainer says whether this process runs in the image, where the repos and
// their passwords are at the fixed places above. config sets it, as this
// package cannot import config: config checks restic.repos with it.
var InContainer func() bool

// RepoEntry is one entry of restic.repos.
type RepoEntry struct {
	Name string
	// Path is the repo's folder on the host.
	Path string
	// PasswordFile is the file on the host that holds the repo's password.
	PasswordFile string
	View         string
	MissingFiles string
}

// repoFields are the keys an entry may have, in the order serde lists them.
var repoFields = []string{ "name" , "path" , "password_file" , "view" , "missing_files" }

func IsView( text string ) ( ok bool ) {
	ok = slices.Contains( Views , text )
	return
}

func IsMissing( text string ) ( ok bool ) {
	ok = slices.Contains( Missing , text )
	return
}

func inContainer() ( result bool ) {
	result = InContainer != nil && InContainer()
	return
}

// Folder is the repo's folder as this process sees it.
func ( repo *RepoEntry ) Folder() ( folder string ) {
	if inContainer() {
		folder = filepath.Join( ContainerRepos , repo.Name )
		return
	}
	folder = repo.Path
	return
}

// Password is the password file as this process sees it.
func ( repo *RepoEntry ) Password() ( file string ) {
	if inContainer() {
		file = filepath.Join( ContainerPasswords , repo.Name + ".pass" )
		return
	}
	file = repo.PasswordFile
	return
}

// Read reads every entry. When anything is wrong with them it answers all of
// it in problems, and repos is nil.
func Read( entries []string ) ( repos []RepoEntry , problems []string ) {
	found := []RepoEntry{}
	names := map[string]bool{}
	for at , text := range entries {
		place := at + 1
		repo , why := decodeEntry( text )
		if why != "" {
			problems = append( problems , fmt.Sprintf(
				"entry %d needs name, path and password_file, and may have view and missing_files: %s" , place , why ) )
			continue
		}
		if ValidName( repo.Name ) == false {
			problems = append( problems , fmt.Sprintf(
				"entry %d: name must be 1 to 40 letters, digits, - or _, starting with a letter or digit" , place ) )
		}
		// A name is a folder on disk, and some disks do not tell case apart.
		lower := strings.ToLower( repo.Name )
		if names[ lower ] {
			problems = append( problems , fmt.Sprintf( "entry %d: the name %s is used twice" , place , repo.Name ) )
		}
		names[ lower ] = true
		for _ , one := range [][2]string{ { "path" , repo.Path } , { "password_file" , repo.PasswordFile } } {
			if validPath( one[ 1 ] ) == false {
				problems = append( problems , fmt.Sprintf(
					"entry %d: %s must be an absolute path without : or a line break" , place , one[ 0 ] ) )
			}
		}
		if IsView( repo.View ) == false {
			problems = append( problems , fmt.Sprintf( "entry %d: view must be %s" , place , strings.Join( Views , ", " ) ) )
		}
		if IsMissing( repo.MissingFiles ) == false {
			problems = append( problems , fmt.Sprintf( "entry %d: missing_files must be %s" , place , strings.Join( Missing , " or " ) ) )
		}
		found = append( found , repo )
	}
	if len( problems ) == 0 {
		repos = found
	}
	return
}

// ValidName says a repo can have the name: it is a folder on disk and a file
// name in the container.
func ValidName( name string ) ( ok bool ) {
	if len( name ) < 1 || len( name ) > 40 { return }
	for at := 0; at < len( name ); at++ {
		each := name[ at ]
		alphanumeric := each >= 'a' && each <= 'z' || each >= 'A' && each <= 'Z' || each >= '0' && each <= '9'
		if alphanumeric == false && ( at == 0 || each != '-' && each != '_' ) { return }
	}
	ok = true
	return
}

// validPath: these become docker run -v arguments, where a colon separates the parts.
func validPath( path string ) ( ok bool ) {
	ok = filepath.IsAbs( path ) && strings.ContainsAny( path , ":\n\r\t" ) == false
	return
}

// decodeEntry reads the text of one entry as serde does for Rust's RepoEntry:
// every key a text, unknown and repeated keys refused, view and missing_files
// optional. why is serde's message without its position, or empty.
func decodeEntry( text string ) ( repo RepoEntry , why string ) {
	decoder := json.NewDecoder( strings.NewReader( text ) )
	decoder.UseNumber()
	first , err := decoder.Token()
	if err != nil {
		why = syntaxProblem( text , err )
		return
	}
	if first != json.Delim( '{' ) {
		why = "invalid type: " + describeToken( first ) + ", expected struct RepoEntry"
		return
	}
	values := map[string]string{}
	for decoder.More() {
		token , token_err := decoder.Token()
		if token_err != nil {
			why = syntaxProblem( text , token_err )
			return
		}
		key , is_key := token.( string )
		if is_key == false {
			why = "key must be a string"
			return
		}
		if slices.Contains( repoFields , key ) == false {
			quoted := []string{}
			for _ , field := range repoFields {
				quoted = append( quoted , "`" + field + "`" )
			}
			why = fmt.Sprintf( "unknown field `%s`, expected one of %s" , key , strings.Join( quoted , ", " ) )
			return
		}
		if _ , repeated := values[ key ]; repeated {
			why = fmt.Sprintf( "duplicate field `%s`" , key )
			return
		}
		var value any
		if err = decoder.Decode( &value ); err != nil {
			why = syntaxProblem( text , err )
			return
		}
		word , is_text := value.( string )
		if is_text == false {
			why = "invalid type: " + describeValue( value ) + ", expected a string"
			return
		}
		values[ key ] = word
	}
	if _ , err = decoder.Token(); err != nil {
		why = syntaxProblem( text , err )
		return
	}
	if _ , err = decoder.Token(); err != io.EOF {
		why = "trailing characters"
		return
	}
	for _ , field := range repoFields[ :3 ] {
		if _ , there := values[ field ]; there == false {
			why = fmt.Sprintf( "missing field `%s`" , field )
			return
		}
	}
	repo = RepoEntry{ Name: values[ "name" ] , Path: values[ "path" ] , PasswordFile: values[ "password_file" ] , View: Views[ 0 ] , MissingFiles: Missing[ 0 ] }
	if word , there := values[ "view" ]; there {
		repo.View = word
	}
	if word , there := values[ "missing_files" ]; there {
		repo.MissingFiles = word
	}
	return
}

// syntaxProblem is serde_json's words for a text that is not JSON, as far as
// the common ways of it go.
func syntaxProblem( text string , err error ) ( why string ) {
	switch {
	case strings.TrimSpace( text ) == "" , err == io.EOF , err == io.ErrUnexpectedEOF:
		why = "EOF while parsing a value"
	case strings.HasPrefix( err.Error() , "invalid character" ):
		// A word that starts like null, true or false is read as one of them.
		why = "expected value"
		if first := strings.TrimSpace( text ); strings.ContainsAny( first[ :1 ] , "ntf" ) {
			why = "expected ident"
		}
	default:
		why = err.Error()
	}
	return
}

// describeToken is serde's name for the JSON value a token starts.
func describeToken( token json.Token ) ( text string ) {
	switch typed := token.( type ) {
	case json.Delim:
		if typed == '[' {
			text = "sequence"
		} else {
			text = "map"
		}
	default:
		text = describeValue( typed )
	}
	return
}

// describeValue is serde's name for a decoded JSON value, for "invalid type".
func describeValue( value any ) ( text string ) {
	switch typed := value.( type ) {
	case nil:
		text = "null"
	case bool:
		text = "boolean `" + strconv.FormatBool( typed ) + "`"
	case json.Number:
		if strings.ContainsAny( typed.String() , ".eE" ) {
			parsed , _ := typed.Float64()
			text = "floating point `" + strconv.FormatFloat( parsed , 'f' , -1 , 64 ) + "`"
		} else {
			text = "integer `" + typed.String() + "`"
		}
	case string:
		text = "string " + strconv.Quote( typed )
	case []any:
		text = "sequence"
	default:
		text = "map"
	}
	return
}

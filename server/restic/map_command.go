package restic

// `server map ...`: makes and checks a reconstruction map by itself. It needs
// no server, config or database, only the repo and its password.

import (
	bufio "bufio"
	errors "errors"
	fmt "fmt"
	os "os"
	filepath "path/filepath"
	strings "strings"
	atomic "sync/atomic"

	repo "resticbrowser/server/repo"
)

const mapUsage = `usage: server map <command>

A reconstruction map is a copy of everything in a restic repo but the contents
of the files: the file tree, the ordered chunk hashes, and where each chunk is.
It stays sealed with the repo's password.

  create --repo <folder> --password-file <file> --out <map.tar>
      makes a map of the repo
  check --map <map.tar or folder> [--password-file <file>]
      checks every file in a map; with the password, that every folder reads
      and the place of every chunk is known

--password-file - reads the password from the input.`

// MapUsage is what `map help` says.
func MapUsage() ( text string ) {
	text = mapUsage
	return
}

// RunMapCommand runs `map` with the words after it. main.go calls it for the
// command `map` and prints what it answers as "error: ...".
func RunMapCommand( arguments []string ) ( err error ) {
	if len( arguments ) == 0 { return errors.New( mapUsage ) }
	rest := arguments[ 1: ]
	switch arguments[ 0 ] {
	case "create":
		var flags mapFlags
		if flags , err = parseMapFlags( "map create" , rest , []string{ "repo" , "password-file" , "out" } ); err != nil { return }
		err = mapCreate( flags )
	case "check":
		var flags mapFlags
		if flags , err = parseMapFlags( "map check" , rest , []string{ "map" , "password-file" } ); err != nil { return }
		err = mapCheck( flags )
	case "help" , "-h" , "--help":
		fmt.Println( mapUsage )
	default:
		err = fmt.Errorf( "unknown command `%s`\n\n%s" , arguments[ 0 ] , mapUsage )
	}
	return
}

// mapFlags are the flags a command line said.
type mapFlags map[string]string

// required is the value, or the refusal that names the flag.
func ( flags mapFlags ) required( name string ) ( value string , err error ) {
	value = flags[ name ]
	if strings.TrimSpace( value ) == "" { err = fmt.Errorf( "--%s is required" , name ) }
	return
}

// parseMapFlags reads `--name value`, `--name=value`, or either with one dash.
func parseMapFlags( command string , arguments []string , known []string ) ( flags mapFlags , err error ) {
	flags = mapFlags{}
	for index := 0; index < len( arguments ); {
		arg := arguments[ index ]
		index++
		spelled := strings.TrimPrefix( arg , "-" )
		if strings.HasPrefix( arg , "--" ) { spelled = strings.TrimPrefix( arg , "--" ) }
		if spelled == arg || spelled == "" || strings.HasPrefix( spelled , "-" ) || strings.HasPrefix( spelled , "=" ) {
			err = fmt.Errorf( "%s takes no argument `%s`: flags look like --name value" , command , arg )
			return nil , err
		}
		name , inline , has_inline := strings.Cut( spelled , "=" )
		is_known := false
		for _ , one := range known {
			if one == name { is_known = true }
		}
		if is_known == false {
			options := " (it takes no options)"
			if len( known ) > 0 {
				dashed := make( []string , len( known ) )
				for at , one := range known { dashed[ at ] = "--" + one }
				options = " (options: " + strings.Join( dashed , ", " ) + ")"
			}
			err = fmt.Errorf( "unknown option `%s` for %s%s" , arg , command , options )
			return nil , err
		}
		if has_inline == false {
			if index >= len( arguments ) {
				err = fmt.Errorf( "option `%s` needs a value" , arg )
				return nil , err
			}
			inline = arguments[ index ]
			index++
		}
		flags[ name ] = inline
	}
	return
}

// mapPassword is the password named by --password-file, or from the input.
func mapPassword( named string ) ( password repo.Password , err error ) {
	if named != "-" {
		password = repo.Password{ File: named }
		return
	}
	line , _ := bufio.NewReader( os.Stdin ).ReadString( '\n' )
	password = repo.Password{ Text: strings.TrimRight( line , "\r\n" ) }
	return
}

func mapFolderOf( file string ) ( folder string ) {
	folder = filepath.Dir( file )
	return
}

func mapMegabytes( bytes uint64 ) ( text string ) {
	text = fmt.Sprintf( "%.1f MB" , float64( bytes ) / 1_000_000.0 )
	return
}

func mapCreate( flags mapFlags ) ( err error ) {
	from , err := flags.required( "repo" )
	if err != nil { return }
	named , err := flags.required( "password-file" )
	if err != nil { return }
	password , err := mapPassword( named )
	if err != nil { return }
	out , err := flags.required( "out" )
	if err != nil { return }
	if _ , stat_err := os.Stat( out ); stat_err == nil {
		err = fmt.Errorf( "%s already exists" , out )
		return
	}
	scratch , err := newMapScratch( mapFolderOf( out ) , ".map" )
	if err != nil { return }
	defer scratch.remove()
	whole := filepath.Join( scratch.path , "map" )
	var never atomic.Bool
	facts , err := CopyMap( repo.InFolder( from ) , password , "" , whole , &never )
	if err != nil { return }
	// Under its own name only once it is all there.
	part := filepath.Join( scratch.path , "map.tar" )
	file , err := os.OpenFile( part , os.O_WRONLY | os.O_CREATE | os.O_EXCL , 0o666 )
	if err != nil { return }
	writer := bufio.NewWriter( file )
	if err = PackMap( whole , writer ); err == nil { err = writer.Flush() }
	if err == nil { err = file.Sync() }
	if close_err := file.Close(); err == nil { err = close_err }
	if err != nil { return }
	if err = os.Rename( part , out ); err != nil { return }
	fmt.Printf( "wrote %s: %d snapshots, %s\n" , out , facts.Snapshots , mapMegabytes( facts.Bytes ) )
	return
}

func mapCheck( flags mapFlags ) ( err error ) {
	named , err := flags.required( "map" )
	if err != nil { return }
	folder := named
	if info , stat_err := os.Stat( named ); stat_err != nil || info.IsDir() == false {
		file , open_err := os.Open( named )
		if open_err != nil { return fmt.Errorf( "opening %s: %w" , named , open_err ) }
		defer file.Close()
		scratch , scratch_err := newMapScratch( mapFolderOf( named ) , ".map" )
		if scratch_err != nil { return scratch_err }
		defer scratch.remove()
		if err = UnpackMap( bufio.NewReader( file ) , scratch.path ); err != nil { return }
		folder = scratch.path
	}
	facts , err := CheckMapFiles( folder )
	if err != nil { return }
	fmt.Printf( "ok: %d files, %s, %d snapshots\n" , facts.Files , mapMegabytes( facts.Bytes ) , facts.Snapshots )
	password_file , has_password := flags[ "password-file" ]
	if has_password == false {
		fmt.Println( "not checked, for want of --password-file: that every folder reads" )
		return
	}
	password , err := mapPassword( password_file )
	if err != nil { return }
	done , err := CheckMapContents( folder , password )
	if err != nil { return }
	fmt.Printf( "ok: %d folders read, and the places of %d chunks in %d files known\n" , done.Folders , done.Chunks , done.Files )
	return
}

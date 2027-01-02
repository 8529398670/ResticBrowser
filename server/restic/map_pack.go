package restic

// A map as one file: a tar of the folders and files a map has, and nothing
// else, however the tar is made.

import (
	tar "archive/tar"
	errors "errors"
	fmt "fmt"
	io "io"
	os "os"
	filepath "path/filepath"
	sort "sort"
	strings "strings"
	time "time"
	utf8 "unicode/utf8"
)

// mapContents is every file and folder of a map, below it, as paths with "/".
func mapContents( map_folder string ) ( found []string , err error ) {
	found = []string{ "config" }
	waiting := []string{ "keys" , "snapshots" , "index" , "data" }
	for len( waiting ) > 0 {
		folder := waiting[ len( waiting ) - 1 ]
		waiting = waiting[ :len( waiting ) - 1 ]
		found = append( found , folder )
		entries , read_err := os.ReadDir( filepath.Join( map_folder , filepath.FromSlash( folder ) ) )
		if read_err != nil { return nil , read_err }
		for _ , entry := range entries {
			path := folder + "/" + entry.Name()
			if entry.IsDir() { waiting = append( waiting , path ) } else { found = append( found , path ) }
		}
	}
	sort.Strings( found )
	return
}

// PackMap writes a map as a tar. Unpacked, it is a folder restic can open.
func PackMap( map_folder string , into io.Writer ) ( err error ) {
	paths , err := mapContents( map_folder )
	if err != nil { return }
	writer := tar.NewWriter( into )
	for _ , path := range paths {
		whole := filepath.Join( map_folder , filepath.FromSlash( path ) )
		info , stat_err := os.Stat( whole )
		if stat_err != nil { return stat_err }
		header , header_err := tar.FileInfoHeader( info , "" )
		if header_err != nil { return header_err }
		header.Name = path
		header.Uname , header.Gname = "" , ""
		header.AccessTime , header.ChangeTime = time.Time{} , time.Time{}
		if info.IsDir() { header.Name += "/" }
		if err = writer.WriteHeader( header ); err != nil { return }
		if info.IsDir() { continue }
		file , open_err := os.Open( whole )
		if open_err != nil { return open_err }
		_ , err = io.Copy( writer , file )
		file.Close()
		if err != nil { return }
	}
	err = writer.Close()
	return
}

// UnpackMap unpacks a map's tar. Only paths a map has are taken.
func UnpackMap( from io.Reader , into string ) ( err error ) {
	reader := tar.NewReader( from )
	for {
		header , next_err := reader.Next()
		if next_err == io.EOF { return }
		if next_err != nil && ( errors.Is( next_err , tar.ErrInsecurePath ) == false || header == nil ) { return next_err }
		path := header.Name
		if utf8.ValidString( path ) == false { path = "" }
		path = strings.TrimRight( path , "/" )
		if mapIsPath( path ) == false {
			err = fmt.Errorf( "this is not a map: it holds %q" , path )
			return
		}
		to := filepath.Join( into , filepath.FromSlash( path ) )
		switch header.Typeflag {
		case tar.TypeDir:
			if err = mapPrivateDir( to ); err != nil { return }
		case tar.TypeReg , tar.TypeGNUSparse , tar.TypeCont:
			if err = mapPrivateDir( filepath.Dir( to ) ); err != nil { return }
			file , open_err := os.OpenFile( to , os.O_WRONLY | os.O_CREATE | os.O_EXCL , 0o666 )
			if open_err != nil { return open_err }
			_ , err = io.Copy( file , reader )
			if close_err := file.Close(); err == nil { err = close_err }
			if err != nil { return }
		default:
			err = fmt.Errorf( "this is not a map: %q is a link" , path )
			return
		}
	}
}

// mapIsName is a file's name in a repo: 64 hex digits.
func mapIsName( name string ) ( is_name bool ) {
	if len( name ) != 64 { return }
	for _ , char := range name {
		if ( char >= '0' && char <= '9' ) == false && ( char >= 'a' && char <= 'f' ) == false && ( char >= 'A' && char <= 'F' ) == false { return }
	}
	is_name = true
	return
}

func mapIsWhole( folder string ) ( is_whole bool ) {
	for _ , one := range mapWhole {
		if one == folder { is_whole = true }
	}
	return
}

// mapIsPath says whether a path in a tar is one a map has.
func mapIsPath( path string ) ( is_path bool ) {
	parts := strings.Split( path , "/" )
	switch len( parts ) {
	case 1:
		is_path = parts[ 0 ] == "config" || parts[ 0 ] == "data" || mapIsWhole( parts[ 0 ] )
	case 2:
		if parts[ 0 ] == "data" {
			is_path = len( parts[ 1 ] ) == 2 && mapIsHex( parts[ 1 ] )
		} else {
			is_path = mapIsWhole( parts[ 0 ] ) && mapIsName( parts[ 1 ] )
		}
	case 3:
		is_path = parts[ 0 ] == "data" && len( parts[ 1 ] ) == 2 && mapIsName( parts[ 2 ] ) && strings.HasPrefix( parts[ 2 ] , parts[ 1 ] )
	}
	return
}

func mapIsHex( text string ) ( is_hex bool ) {
	is_hex = true
	for _ , char := range text {
		if ( char >= '0' && char <= '9' ) == false && ( char >= 'a' && char <= 'f' ) == false && ( char >= 'A' && char <= 'F' ) == false { is_hex = false }
	}
	return
}

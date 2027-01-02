// Command redb-import makes a database of the Go version from what
// tools/redb-export wrote of one of the Rust version. Both versions seal a
// record the same way, bound to its table and key, so values are copied as they
// are and no key is needed.
//
//	redb-import <new database> < <export>
//
// It writes beside the new database and renames that into place at the end, and
// refuses a path that is taken, an export that was cut short, and one from a
// version with another schema.
package main

import (
	bufio "bufio"
	hex "encoding/hex"
	errors "errors"
	fmt "fmt"
	io "io"
	os "os"
	strconv "strconv"
	strings "strings"
	time "time"

	bolt "go.etcd.io/bbolt"
)

const (
	schemaTable = "schema"
	// What both versions write in a database that had no migration yet.
	wantedVersion = "0"
	wantedSealing = "2"
)

func main() {
	if len( os.Args ) != 2 {
		fmt.Fprintln( os.Stderr , "Usage: redb-import <new database> < <export>" )
		os.Exit( 2 )
	}
	records , err := run( os.Args[ 1 ] , os.Stdin )
	if err != nil {
		fmt.Fprintf( os.Stderr , "error: %v\n" , err )
		os.Exit( 1 )
	}
	fmt.Printf( "%s: %d records\n" , os.Args[ 1 ] , records )
}

func run( path string , from io.Reader ) ( records int , err error ) {
	if _ , stat_err := os.Lstat( path ); errors.Is( stat_err , os.ErrNotExist ) == false {
		err = fmt.Errorf( "%s exists already" , path )
		return
	}
	aside := path + ".importing"
	// Left by a run that was cut off.
	if err = os.Remove( aside ); err != nil && errors.Is( err , os.ErrNotExist ) == false { return }
	handle , err := bolt.Open( aside , 0o600 , &bolt.Options{ Timeout: 5 * time.Second } )
	if err != nil { return }
	err = handle.Update( func( tx *bolt.Tx ) ( tx_err error ) {
		records , tx_err = fill( tx , from )
		return
	})
	if close_err := handle.Close(); err == nil { err = close_err }
	if err != nil {
		_ = os.Remove( aside )
		return
	}
	err = os.Rename( aside , path )
	return
}

func fill( tx *bolt.Tx , from io.Reader ) ( records int , err error ) {
	reader := bufio.NewReaderSize( from , 1 << 20 )
	lines , ended := 0 , false
	for ended == false {
		// Not a Scanner: a record can be longer than any line it would take.
		line , read_err := reader.ReadString( '\n' )
		if read_err != nil {
			err = fmt.Errorf( "the export was cut short after %d lines" , lines )
			return
		}
		fields := strings.Split( strings.TrimSuffix( line , "\n" ) , " " )
		switch {
		case fields[ 0 ] == "#end" && len( fields ) == 2:
			if fields[ 1 ] != strconv.Itoa( lines ) {
				err = fmt.Errorf( "the export has %d lines and should have %s" , lines , fields[ 1 ] )
				return
			}
			ended = true
			continue
		case len( fields ) != 3:
			err = fmt.Errorf( "line %d does not read" , lines + 1 )
			return
		}
		lines++
		key , key_err := hex.DecodeString( fields[ 1 ] )
		if key_err != nil {
			err = fmt.Errorf( "line %d: %w" , lines , key_err )
			return
		}
		if fields[ 0 ] == "#sequences" {
			if err = setSequence( tx , string( key ) , fields[ 2 ] ); err != nil { return }
			continue
		}
		value , value_err := hex.DecodeString( fields[ 2 ] )
		if value_err != nil {
			err = fmt.Errorf( "line %d: %w" , lines , value_err )
			return
		}
		bucket , bucket_err := tx.CreateBucketIfNotExists( []byte( fields[ 0 ] ) )
		if bucket_err != nil {
			err = bucket_err
			return
		}
		if err = bucket.Put( key , value ); err != nil { return }
		records++
	}
	if _ , more := reader.ReadByte(); more != io.EOF {
		err = errors.New( "the export goes on after its end" )
		return
	}
	err = checkSchema( tx )
	return
}

func setSequence( tx *bolt.Tx , name string , last string ) ( err error ) {
	number , err := strconv.ParseUint( last , 10 , 64 )
	if err != nil { return }
	bucket , err := tx.CreateBucketIfNotExists( []byte( name ) )
	if err != nil { return }
	err = bucket.SetSequence( number )
	return
}

func checkSchema( tx *bolt.Tx ) ( err error ) {
	bucket := tx.Bucket( []byte( schemaTable ) )
	if bucket == nil {
		err = errors.New( "this is not an export of one of this app's databases" )
		return
	}
	version , sealing := string( bucket.Get( []byte( "version" ) ) ) , string( bucket.Get( []byte( "sealing" ) ) )
	if version != wantedVersion || sealing != wantedSealing {
		err = fmt.Errorf( "the database has schema %q and sealing %q, and this reads only %q and %q" , version , sealing , wantedVersion , wantedSealing )
	}
	return
}

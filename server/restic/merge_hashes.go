package restic

import (
	sha256 "crypto/sha256"
	hex "encoding/hex"
	errors "errors"
	fmt "fmt"
	fs "io/fs"
	os "os"
	slices "slices"
	sync "sync"

	db "resticbrowser/server/db"
	restic "resticbrowser/third_party/restic/restic"
)

// hashesBatch is how many are gathered before they are written.
const hashesBatch = 2000

type contentHash [ sha256.Size ]byte

type waitingHash struct {
	key  contentHash
	hash contentHash
}

// mergeHashes is the SHA-256 of the contents that were copied, and the ones
// that were read back and found right. One database for each merge, removed at
// its end.
type mergeHashes struct {
	store   *db.Store
	mutex   sync.Mutex
	waiting []waitingHash
	checked map[ contentHash ]bool
}

// needsHash says whether a content has to be hashed: the hash of one that is
// one piece is the name of the piece.
func needsHash( content restic.IDs ) ( needs bool ) { return len( content ) > 1 }

func contentKey( content restic.IDs ) ( key contentHash ) {
	hash := sha256.New()
	for _ , id := range content { hash.Write( []byte( id.String() ) ) }
	hash.Sum( key[ :0 ] )
	return
}

// contentPair is one for an old content and the new one made of it.
func contentPair( old restic.IDs , now restic.IDs ) ( pair contentHash ) {
	first , second := contentKey( old ) , contentKey( now )
	pair = sha256.Sum256( append( first[ : ] , second[ : ]... ) )
	return
}

// openMergeHashes opens them. A file that does not read, such as one of the
// program from before this one, is replaced: what was in it is only worked out
// again.
func openMergeHashes( file string , root string , encrypt bool ) ( hashes *mergeHashes , err error ) {
	store , err := db.OpenPath( file , root , encrypt )
	if err != nil && db.IsLocked( err ) == false {
		if remove_err := os.Remove( file ); remove_err != nil && errors.Is( remove_err , fs.ErrNotExist ) == false { return }
		store , err = db.OpenPath( file , root , encrypt )
	}
	if err != nil { return }
	hashes = &mergeHashes{ store: store , checked: map[ contentHash ]bool{} }
	return
}

func ( hashes *mergeHashes ) close() { hashes.store.Close() }

func ( hashes *mergeHashes ) add( content restic.IDs , hash contentHash ) {
	hashes.mutex.Lock()
	hashes.waiting = append( hashes.waiting , waitingHash{ key: contentKey( content ) , hash: hash } )
	is_full := len( hashes.waiting ) >= hashesBatch
	hashes.mutex.Unlock()
	if is_full == false { return }
	// One that is lost is only made again from the old repo.
	if err := hashes.flush(); err != nil { fmt.Fprintf( os.Stderr , "[restic] hashes of a merge were not kept: %v\n" , err ) }
}

func ( hashes *mergeHashes ) get( content restic.IDs ) ( hash contentHash , known bool , err error ) {
	if len( content ) == 1 {
		hash , known = contentHash( content[ 0 ] ) , true
		return
	}
	key := contentKey( content )
	text := ""
	err = hashes.store.Read( func( tx *db.Tx ) error { return tx.Get( db.BucketMergeHashes , key[ : ] , &text ) } )
	if errors.Is( err , db.ErrNotFound ) {
		err = nil
		return
	}
	if err != nil { return }
	raw , hex_err := hex.DecodeString( text )
	if hex_err != nil || len( raw ) != len( hash ) { return }
	hash , known = contentHash( raw ) , true
	return
}

func ( hashes *mergeHashes ) isChecked( old restic.IDs , now restic.IDs ) ( is_checked bool , err error ) {
	pair := contentPair( old , now )
	hashes.mutex.Lock()
	is_checked = hashes.checked[ pair ]
	hashes.mutex.Unlock()
	if is_checked { return }
	err = hashes.store.Read( func( tx *db.Tx ) error { return tx.Get( db.BucketMergeChecked , pair[ : ] , &is_checked ) } )
	if errors.Is( err , db.ErrNotFound ) { err = nil }
	return
}

func ( hashes *mergeHashes ) setChecked( old restic.IDs , now restic.IDs ) ( err error ) {
	hashes.mutex.Lock()
	hashes.checked[ contentPair( old , now ) ] = true
	is_full := len( hashes.checked ) >= hashesBatch
	hashes.mutex.Unlock()
	if is_full { err = hashes.flush() }
	return
}

func ( hashes *mergeHashes ) flush() ( err error ) {
	hashes.mutex.Lock()
	waiting , checked := slices.Clone( hashes.waiting ) , hashes.checked
	hashes.waiting , hashes.checked = nil , map[ contentHash ]bool{}
	hashes.mutex.Unlock()
	if len( waiting ) == 0 && len( checked ) == 0 { return }
	err = hashes.store.Write( func( tx *db.Tx ) ( err error ) {
		for _ , one := range waiting {
			if err = tx.Put( db.BucketMergeHashes , one.key[ : ] , hex.EncodeToString( one.hash[ : ] ) ); err != nil { return }
		}
		for pair := range checked {
			if err = tx.Put( db.BucketMergeChecked , pair[ : ] , true ); err != nil { return }
		}
		return
	})
	return
}

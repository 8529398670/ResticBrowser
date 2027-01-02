package restic

import (
	bytes "bytes"
	context "context"
	sha256 "crypto/sha256"
	json "encoding/json"
	fmt "fmt"
	strings "strings"

	names "resticbrowser/server/names"
	repository "resticbrowser/third_party/restic/repository"
	restic "resticbrowser/third_party/restic/restic"
)

// mergeCheck compares a new snapshot with the old one it was made from.
type mergeCheck struct {
	old      *repository.Repository
	now      *repository.Repository
	live     *MergeLive
	hashes   *mergeHashes
	left_out map[ string ]bool
	// every_byte has the contents read back too.
	every_byte bool
}

// nodeFacts is all that is known of a file or folder but what is in it.
func nodeFacts( node *restic.Node ) ( facts []byte , err error ) {
	own := *node
	own.Content , own.Subtree = nil , nil
	facts , err = json.Marshal( &own )
	return
}

// folder compares one folder. path is in raw bytes.
func ( check *mergeCheck ) folder( path string , old_id restic.ID , now_id restic.ID ) ( err error ) {
	if check.live.IsStopping() { return errMergeStopped }
	old , err := restic.LoadTree( context.Background() , check.old , old_id )
	if err != nil { return }
	now , err := restic.LoadTree( context.Background() , check.now , now_id )
	if err != nil { return }
	// A name can be there twice: the blended snapshots of this app's older
	// versions list some files twice. Each is compared with its own copy.
	left := make( map[ string ][]*restic.Node , len( now.Nodes ) )
	for _ , node := range now.Nodes { left[ node.Name ] = append( left[ node.Name ] , node ) }
	for _ , before := range old.Nodes {
		at := strings.TrimRight( path , "/" ) + "/" + before.Name
		shown := names.ToText( at )
		is_left_out := check.left_out[ shown ]
		is_folder := before.Type == restic.NodeTypeDir
		if is_left_out && is_folder == false { continue }
		copies := left[ before.Name ]
		if len( copies ) == 0 { return fmt.Errorf( "%s is not in the copy" , shown ) }
		after := copies[ 0 ]
		left[ before.Name ] = copies[ 1: ]
		wanted , facts_err := nodeFacts( before )
		if facts_err != nil { return facts_err }
		found , facts_err := nodeFacts( after )
		if facts_err != nil { return facts_err }
		if bytes.Equal( wanted , found ) == false { return fmt.Errorf( "%s has other dates, size or rights in the copy" , shown ) }
		switch {
		case before.Subtree != nil && after.Subtree != nil:
			if is_left_out { continue }
			if err = check.folder( at , *before.Subtree , *after.Subtree ); err != nil { return }
		case is_folder: return fmt.Errorf( "%s has no contents in the copy" , shown )
		case before.Type == restic.NodeTypeFile && check.every_byte:
			check.live.reads( shown )
			if err = check.file( shown , before , after ); err != nil { return }
		}
	}
	for _ , node := range now.Nodes {
		if len( left[ node.Name ] ) > 0 { return fmt.Errorf( "%s is only in the copy" , names.ToText( strings.TrimRight( path , "/" ) + "/" + node.Name ) ) }
	}
	return
}

func ( check *mergeCheck ) file( shown string , before *restic.Node , after *restic.Node ) ( err error ) {
	is_checked , err := check.hashes.isChecked( before.Content , after.Content )
	if err != nil || is_checked { return }
	wanted , known , err := check.hashes.get( before.Content )
	if err != nil { return }
	if known == false {
		if wanted , err = check.hash( check.old , before , false ); err != nil { return }
	}
	found , err := check.hash( check.now , after , true )
	if err != nil { return }
	if found != wanted { return fmt.Errorf( "%s has other contents in the copy" , shown ) }
	err = check.hashes.setChecked( before.Content , after.Content )
	return
}

func ( check *mergeCheck ) hash( opened *repository.Repository , node *restic.Node , counts bool ) ( sum contentHash , err error ) {
	hash := sha256.New()
	var buffer []byte
	for _ , id := range node.Content {
		if check.live.IsStopping() {
			err = errMergeStopped
			return
		}
		if buffer , err = opened.LoadBlob( context.Background() , restic.DataBlob , id , buffer ); err != nil { return }
		hash.Write( buffer )
		if counts { check.live.didRead( uint64( len( buffer ) ) ) }
	}
	hash.Sum( sum[ :0 ] )
	return
}

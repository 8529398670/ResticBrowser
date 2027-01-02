package restic

import (
	context "context"
	sha256 "crypto/sha256"
	errors "errors"
	fmt "fmt"
	hash "hash"
	io "io"
	path "path"
	strings "strings"
	sync "sync"
	atomic "sync/atomic"

	archive "resticbrowser/server/archive"
	models "resticbrowser/server/models"
	names "resticbrowser/server/names"
	crypto "resticbrowser/third_party/restic/crypto"
	repository "resticbrowser/third_party/restic/repository"
	restic "resticbrowser/third_party/restic/restic"
)

// mostDamaged is how many damaged files are told of. More would not help anyone.
const mostDamaged = 1000

// mergeStep is what the parts of one step share.
type mergeStep struct {
	repo   *repository.Repository
	live   *MergeLive
	hashes *mergeHashes
	// left_out is the paths to go on without.
	left_out map[ string ]bool
	// is_whole says the walk came to the snapshot's end.
	is_whole atomic.Bool

	mutex   sync.Mutex
	damaged []models.Damaged
}

// damage notes a file that did not read. at is its path in raw bytes.
func ( step *mergeStep ) damage( at string , err error ) {
	step.mutex.Lock()
	defer step.mutex.Unlock()
	if len( step.damaged ) >= mostDamaged { return }
	step.damaged = append( step.damaged , models.Damaged{ Path: names.ToText( at ) , Problem: damageText( err ) } )
}

// damageText is one line for the owner.
func damageText( err error ) ( text string ) {
	whole := err.Error()
	// What does not decrypt, or has another hash, was changed after it was written.
	if errors.Is( err , crypto.ErrUnauthenticated ) || strings.Contains( whole , "ciphertext verification failed" ) || strings.Contains( whole , "invalid hash" ) || strings.Contains( whole , "invalid data" ) {
		text = "its data in the old repo is damaged"
		return
	}
	for _ , line := range strings.Split( whole , "\n" ) {
		if text = strings.TrimSpace( line ); text != "" { return }
	}
	return
}

func ( step *mergeStep ) isLeftOut( at string ) ( left_out bool ) {
	left_out = len( step.left_out ) > 0 && step.left_out[ names.ToText( at ) ]
	return
}

// takeDamaged is what did not read.
func ( step *mergeStep ) takeDamaged() ( damaged []models.Damaged ) {
	step.mutex.Lock()
	defer step.mutex.Unlock()
	damaged , step.damaged = step.damaged , nil
	return
}

// treeAt is the tree at strip, given as text, and the folder itself unless that
// is the top.
func treeAt( opened *repository.Repository , tree restic.ID , strip string ) ( found restic.ID , node *restic.Node , err error ) {
	found = tree
	for _ , name := range strings.Split( names.ToOS( strip ) , "/" ) {
		if name == "" { continue }
		listing , load_err := restic.LoadTree( context.Background() , opened , found )
		if load_err != nil {
			err = load_err
			return
		}
		node = nil
		for _ , one := range listing.Nodes {
			if one.Name == name {
				node = one
				break
			}
		}
		if node == nil {
			err = fmt.Errorf( "%s is not in the snapshot" , strip )
			return
		}
		if node.Subtree == nil {
			// A file has no folder to go into. Only the last part can be one.
			found = restic.ID{}
			continue
		}
		found = *node.Subtree
	}
	if node != nil && node.Subtree == nil { found = tree }
	return
}

// mergeSource is one snapshot of an old repo, as something to back up.
type mergeSource struct {
	step *mergeStep
	// put is where its contents go, in raw bytes.
	put string
	// left is how many bytes of files are still to come: it ends after about so many.
	left  uint64
	first *archive.Entry
	// next is a folder to go into.
	next  *mergeFolder
	stack []*mergeFolder
}

type mergeFolder struct {
	path  string
	tree  restic.ID
	nodes []*restic.Node
}

// newMergeSource takes the contents of the folder tree. node is the folder
// itself, or nil for the top.
func newMergeSource( step *mergeStep , tree restic.ID , node *restic.Node , put string , limit uint64 ) ( source *mergeSource ) {
	source = &mergeSource{ step: step , put: put , left: limit }
	if node != nil && put != "/" {
		own := *node
		own.Subtree , own.Name = nil , path.Base( put )
		source.first = &archive.Entry{ Path: put , Node: &own }
	}
	if step.isLeftOut( put ) == false { source.next = &mergeFolder{ path: put , tree: tree } }
	return
}

func ( source *mergeSource ) Next() ( entry *archive.Entry , err error ) {
	if source.first != nil {
		entry , source.first = source.first , nil
		return
	}
	step := source.step
	for {
		if source.left == 0 || step.live.IsStopping() { return }
		if folder := source.next; folder != nil {
			source.next = nil
			listing , load_err := restic.LoadTree( context.Background() , step.repo , folder.tree )
			if load_err != nil {
				step.damage( folder.path , load_err )
				err = load_err
				return
			}
			folder.nodes = listing.Nodes
			source.stack = append( source.stack , folder )
		}
		if len( source.stack ) == 0 {
			step.is_whole.Store( true )
			return
		}
		folder := source.stack[ len( source.stack ) - 1 ]
		if len( folder.nodes ) == 0 {
			source.stack = source.stack[ :len( source.stack ) - 1 ]
			continue
		}
		old := folder.nodes[ 0 ]
		folder.nodes = folder.nodes[ 1: ]
		at := strings.TrimRight( folder.path , "/" ) + "/" + old.Name
		is_left_out := step.isLeftOut( at )
		node := *old
		node.Subtree = nil
		one := &archive.Entry{ Path: at , Node: &node }
		switch {
		case old.Type == restic.NodeTypeDir:
			if old.Subtree != nil && is_left_out == false { source.next = &mergeFolder{ path: at , tree: *old.Subtree } }
		case is_left_out: continue
		case old.Type == restic.NodeTypeFile:
			source.left -= min( source.left , max( old.Size , 1 ) )
			node.Content = nil
			one.Open = func() ( from io.ReadCloser , err error ) {
				from , err = openMergeFile( step , at , old )
				return
			}
		}
		entry = one
		return
	}
}

// mergeReading is a file of an old repo.
type mergeReading struct {
	step    *mergeStep
	path    string
	content restic.IDs
	at      int
	piece   []byte
	buffer  []byte
	// hash is of all that was read, for the check later on.
	hash hash.Hash
}

func openMergeFile( step *mergeStep , at string , node *restic.Node ) ( from io.ReadCloser , err error ) {
	for _ , id := range node.Content {
		if _ , known := step.repo.LookupBlobSize( restic.DataBlob , id ); known == false {
			err = fmt.Errorf( "the old repo has no piece %s of it" , id.Str() )
			step.damage( at , err )
			return
		}
	}
	step.live.reads( names.ToText( at ) )
	reading := &mergeReading{ step: step , path: at , content: node.Content }
	if needsHash( node.Content ) { reading.hash = sha256.New() }
	from = reading
	return
}

func ( reading *mergeReading ) Read( into []byte ) ( count int , err error ) {
	if len( into ) == 0 { return }
	for len( reading.piece ) == 0 {
		if reading.step.live.IsStopping() {
			err = errMergeStopped
			return
		}
		if reading.at == len( reading.content ) {
			if reading.hash != nil {
				reading.step.hashes.add( reading.content , contentHash( reading.hash.Sum( nil ) ) )
				reading.hash = nil
			}
			err = io.EOF
			return
		}
		piece , load_err := reading.step.repo.LoadBlob( context.Background() , restic.DataBlob , reading.content[ reading.at ] , reading.buffer )
		if load_err != nil {
			reading.step.damage( reading.path , load_err )
			err = load_err
			return
		}
		reading.piece , reading.buffer = piece , piece
		reading.at++
		reading.step.live.didRead( uint64( len( piece ) ) )
		if reading.hash != nil { reading.hash.Write( piece ) }
	}
	count = copy( into , reading.piece )
	reading.piece = reading.piece[ count: ]
	return
}

func ( reading *mergeReading ) Close() ( err error ) { return }

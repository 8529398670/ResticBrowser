// Package archive makes snapshots out of whatever can list files and read
// them: a snapshot of another repo, or a folder on a remote. restic's own
// archiver only takes a file system.
//
// A source can end before all of its files were walked. The snapshot then
// holds what came so far, and the next try takes it as a parent and does not
// read those files again.
package archive

import (
	context "context"
	json "encoding/json"
	errors "errors"
	io "io"
	runtime "runtime"
	sort "sort"
	strings "strings"
	atomic "sync/atomic"
	time "time"

	os "os"

	chunker "github.com/restic/chunker"
	errgroup "golang.org/x/sync/errgroup"
	repository "resticbrowser/third_party/restic/repository"
	restic "resticbrowser/third_party/restic/restic"
)

// Entry is a file, link or folder of a source. A folder comes before what is in it.
type Entry struct {
	// Path is where it gets in the snapshot, in raw bytes, beginning with /.
	Path string
	// Node has everything but the content, and for a folder everything but the
	// subtree. Its name is the last part of Path.
	Node *restic.Node
	// Open reads a file. Nil for anything else.
	Open func() ( io.ReadCloser , error )
}

// Source is walked by one goroutine. What Entry.Open gives is read by others.
type Source interface {
	// Next is the next entry, or nil at the end. After an error it is asked
	// again: one folder that does not read is no reason to leave out the rest.
	Next() ( entry *Entry , err error )
}

// Options are what a snapshot is made with.
type Options struct {
	// Parents are snapshots whose unchanged files are not read again. The
	// first is named as the parent. One that does not load is left out.
	Parents []string
	// Paths are what the snapshot says it has, in raw bytes.
	Paths []string
}

// Made is what came of it.
type Made struct {
	// Snapshot is as it was saved, with its id.
	Snapshot *Snapshot
	// Errors is how many files and folders are missing because they did not read.
	Errors uint64
	// AddedFiles is how many bytes of files the repo did not have yet.
	AddedFiles uint64
}

// node on its way to the folder it is in.
type coming struct {
	node *restic.Node
	// ready is closed when node is done. Nil for one that is.
	ready chan struct{}
	// failed is set before ready is closed: it is left out.
	failed bool
}

// step is what the walk tells the one that puts folders together.
type step struct {
	// open begins a folder.
	open *restic.Node
	// known says how the folder compares to the parents' one.
	known match
	// close ends the folder begun last.
	close bool
	// add is a file in the folder begun last.
	add *coming
}

type match int

const (
	notFound match = iota
	notMatched
	matched
)

type maker struct {
	repo    *repository.Repository
	pol     chunker.Pol
	buffers chan []byte
	// blobs limits how many pieces are packed at a time.
	blobs *errgroup.Group

	errors      atomic.Uint64
	added_files atomic.Uint64
	packed      atomic.Uint64
	data_blobs  atomic.Uint64
	tree_blobs  atomic.Uint64
	added_trees atomic.Uint64
}

// Write runs work while packs can be saved to repo, and then writes the packs
// and the index that are still open. When work fails, they are not written.
// Nothing else may write to repo meanwhile.
func Write( ctx context.Context , repo *repository.Repository , work func( ctx context.Context ) error ) ( err error ) {
	group , inner := errgroup.WithContext( ctx )
	repo.StartPackUploader( inner , group )
	group.Go( func() error {
		if work_err := work( inner ); work_err != nil { return work_err }
		return repo.Flush( inner )
	})
	err = group.Wait()
	return
}

// Make walks source and saves a snapshot of it. like has the facts of the
// snapshot: time, host, tags and so on. repo has its index loaded, and is of no
// use after an error.
//
// A file that does not read is left out and counted. An error is one of the
// repo that is written to.
func Make( ctx context.Context , repo *repository.Repository , source Source , like Snapshot , options Options ) ( made *Made , err error ) {
	began := time.Now()
	made_of := like
	made_of.Paths = append( []string{} , options.Paths... )
	made_of.Parent , made_of.Parents = nil , nil
	parents := newParents( ctx , repo , options.Parents )
	if len( parents.ids ) > 0 {
		made_of.Parent = &parents.ids[ 0 ]
		made_of.Parents = parents.ids
	}

	workers := max( 2 , runtime.GOMAXPROCS( 0 ) )
	work := &maker{ repo: repo , pol: repo.Config().ChunkerPolynomial , buffers: make( chan []byte , workers * 2 ) }
	summary := &restic.SnapshotSummary{ BackupStart: began }
	var tree restic.ID
	err = Write( ctx , repo , func( ctx context.Context ) ( err error ) {
		// Three groups, ended one after the other: who reads, who packs, and the
		// one that puts folders together while they work.
		packing , packing_ctx := errgroup.WithContext( ctx )
		packing.SetLimit( workers )
		work.blobs = packing
		reading , reading_ctx := errgroup.WithContext( packing_ctx )
		steps := make( chan step , workers * 4 )
		files := make( chan func() error )
		reading.Go( func() error {
			defer close( steps )
			defer close( files )
			return work.walk( reading_ctx , source , parents , steps , files )
		})
		for range workers {
			reading.Go( func() error {
				for file := range files {
					if file_err := file(); file_err != nil { return file_err }
				}
				return nil
			})
		}
		reading.Go( func() ( err error ) {
			tree , err = work.assemble( reading_ctx , steps , parents.top() , summary )
			return
		})
		read_err := reading.Wait()
		pack_err := packing.Wait()
		// The one that failed first is the reason; the other only heard of it.
		err = read_err
		if pack_err != nil && ( err == nil || errors.Is( err , context.Canceled ) ) { err = pack_err }
		return
	})
	if err != nil { return }

	summary.BackupEnd = time.Now()
	summary.DataBlobs , summary.TreeBlobs = int( work.data_blobs.Load() ) , int( work.tree_blobs.Load() )
	summary.DataAdded = work.added_files.Load() + work.added_trees.Load()
	summary.DataAddedPacked = work.packed.Load()
	made_of.Tree , made_of.Summary = tree , summary
	if err = made_of.Save( ctx , repo ); err != nil { return }
	made = &Made{ Snapshot: &made_of , Errors: work.errors.Load() , AddedFiles: work.added_files.Load() }
	return
}

// walk goes through the source, and has the files read that no parent has.
func ( work *maker ) walk( ctx context.Context , source Source , parents *parents , steps chan<- step , files chan<- func() error ) ( err error ) {
	send := func( one step ) error {
		select {
		case steps <- one: return nil
		case <-ctx.Done(): return context.Cause( ctx )
		}
	}
	// The folders that are open, one name each.
	open := []string{}
	leave := func( depth int ) ( err error ) {
		for len( open ) > depth {
			open = open[ :len( open ) - 1 ]
			parents.leave()
			if err = send( step{ close: true } ); err != nil { return }
		}
		return
	}
	enter := func( name string , node *restic.Node ) ( err error ) {
		known := parents.enter( node , name )
		open = append( open , name )
		err = send( step{ open: node , known: known } )
		return
	}
	for {
		entry , next_err := source.Next()
		if next_err != nil {
			work.errors.Add( 1 )
			if ctx.Err() != nil { return context.Cause( ctx ) }
			continue
		}
		if entry == nil { break }
		parts := split( entry.Path )
		if len( parts ) == 0 { continue }
		folder := parts
		is_folder := entry.Node.Type == restic.NodeTypeDir
		if is_folder == false { folder = parts[ :len( parts ) - 1 ] }
		same := 0
		for same < len( open ) && same < len( folder ) && open[ same ] == folder[ same ] { same++ }
		if err = leave( same ); err != nil { return }
		for at := same; at < len( folder ); at++ {
			// One that the source did not tell of can still be gone into.
			node := &restic.Node{ Name: folder[ at ] , Type: restic.NodeTypeDir , Mode: os.ModeDir | 0o755 }
			if is_folder && at == len( folder ) - 1 {
				own := *entry.Node
				own.Name , own.Subtree = folder[ at ] , nil
				node = &own
			}
			if err = enter( folder[ at ] , node ); err != nil { return }
		}
		if is_folder { continue }

		node := *entry.Node
		node.Name = parts[ len( parts ) - 1 ]
		content , known := parents.find( &node )
		if known == matched {
			for _ , id := range content {
				// It is in no pack any more: read the file again.
				if _ , has := work.repo.LookupBlobSize( restic.DataBlob , id ); has == false {
					known = notFound
					break
				}
			}
		}
		one := &coming{ node: &node }
		if known == matched {
			node.Content = content
		} else if node.Type == restic.NodeTypeFile {
			one.ready = make( chan struct{} )
		}
		if err = send( step{ add: one , known: known } ); err != nil { return }
		if one.ready == nil { continue }
		select {
		case files <- func() error { return work.file( ctx , entry , one ) }:
		case <-ctx.Done(): return context.Cause( ctx )
		}
	}
	err = leave( 0 )
	return
}

// split is the names of a path, without what is none.
func split( path string ) ( parts []string ) {
	for _ , part := range strings.Split( path , "/" ) {
		if part != "" && part != "." { parts = append( parts , part ) }
	}
	return
}


// reader keeps the chunker from taking a file that was cut off for one that
// ended: it treats io.ErrUnexpectedEOF, which is what a broken connection
// gives, as the end.
type reader struct {
	from   io.Reader
	failed error
}

type cutOff struct {
	reason error
}

func ( err *cutOff ) Error() ( text string ) {
	text = "reading: " + err.reason.Error()
	return
}

func ( one *reader ) Read( into []byte ) ( count int , err error ) {
	if one.failed != nil {
		err = one.failed
		return
	}
	count , err = one.from.Read( into )
	if err != nil {
		if err != io.EOF { err = &cutOff{ reason: err } }
		one.failed = err
	}
	return
}

// file reads a file and has its pieces packed. An error is one of the repo.
func ( work *maker ) file( ctx context.Context , entry *Entry , one *coming ) ( err error ) {
	defer close( one.ready )
	// Until all of it is there. A panic in a source counts as well.
	one.failed = true
	leave_out := func() { work.errors.Add( 1 ) }
	if entry.Open == nil {
		leave_out()
		return
	}
	from , open_err := entry.Open()
	if open_err != nil {
		leave_out()
		return
	}
	defer from.Close()
	cut := chunker.New( &reader{ from: from } , work.pol )
	content := []*restic.ID{}
	pieces := []chan struct{}{}
	size := uint64( 0 )
	var read_err error
	for {
		var piece chunker.Chunk
		buffer := work.buffer()
		piece , read_err = cut.Next( buffer )
		if read_err != nil {
			work.give_back( buffer )
			break
		}
		if ctx.Err() != nil {
			work.give_back( buffer )
			err = context.Cause( ctx )
			break
		}
		size += uint64( len( piece.Data ) )
		id , done := new( restic.ID ) , make( chan struct{} )
		content , pieces = append( content , id ) , append( pieces , done )
		work.blobs.Go( func() error {
			defer close( done )
			defer work.give_back( piece.Data )
			own , known , packed , save_err := work.repo.SaveBlob( ctx , restic.DataBlob , piece.Data , restic.ID{} , false )
			if save_err != nil { return save_err }
			*id = own
			if known == false {
				work.data_blobs.Add( 1 )
				work.added_files.Add( uint64( len( piece.Data ) ) )
				work.packed.Add( uint64( packed ) )
			}
			return nil
		})
	}
	for _ , done := range pieces { <-done }
	if err != nil { return }
	if errors.Is( read_err , io.EOF ) == false {
		leave_out()
		return
	}
	// A piece that was not saved ends all of it, through the group.
	if ctx.Err() != nil {
		err = context.Cause( ctx )
		return
	}
	// What was read, and not what the source said before: it can have grown.
	one.node.Size = size
	one.node.Content = make( restic.IDs , len( content ) )
	for at , id := range content { one.node.Content[ at ] = *id }
	one.failed = false
	return
}

func ( work *maker ) buffer() ( buffer []byte ) {
	select {
	case buffer = <-work.buffers:
	default: buffer = make( []byte , chunker.MaxSize )
	}
	return
}

func ( work *maker ) give_back( buffer []byte ) {
	select {
	case work.buffers <- buffer[ :cap( buffer ) ]:
	default:
	}
}

// assemble puts the folders together in the order of the walk, and answers the
// top one.
func ( work *maker ) assemble( ctx context.Context , steps <-chan step , top *restic.ID , summary *restic.SnapshotSummary ) ( tree restic.ID , err error ) {
	type level struct {
		folder *restic.Node
		known  match
		had    *restic.ID
		nodes  []*coming
	}
	save := func( one *level ) ( id restic.ID , err error ) {
		nodes := make( []*restic.Node , 0 , len( one.nodes ) )
		for _ , each := range one.nodes {
			if each.ready != nil {
				select {
				case <-each.ready:
				case <-ctx.Done():
					err = context.Cause( ctx )
					return
				}
			}
			if each.failed { continue }
			nodes = append( nodes , each.node )
			if each.node.Type == restic.NodeTypeDir { continue }
			summary.TotalFilesProcessed++
			if each.node.Type == restic.NodeTypeFile { summary.TotalBytesProcessed += each.node.Size }
		}
		id , err = work.saveTree( ctx , nodes )
		if err != nil { return }
		switch {
		case one.known == matched && one.had != nil && *one.had == id: summary.DirsUnmodified++
		case one.known == notFound: summary.DirsNew++
		default: summary.DirsChanged++
		}
		return
	}
	first := &level{ had: top }
	if top != nil { first.known = matched }
	levels := []*level{ first }
	for {
		var one step
		var more bool
		select {
		case one , more = <-steps:
		case <-ctx.Done():
			err = context.Cause( ctx )
			return
		}
		if more == false { break }
		last := levels[ len( levels ) - 1 ]
		switch {
		case one.open != nil:
			levels = append( levels , &level{ folder: one.open , known: one.known , had: one.open.Subtree } )
			one.open.Subtree = nil
		case one.close:
			id , save_err := save( last )
			if save_err != nil {
				err = save_err
				return
			}
			levels = levels[ :len( levels ) - 1 ]
			last.folder.Subtree = &id
			above := levels[ len( levels ) - 1 ]
			above.nodes = append( above.nodes , &coming{ node: last.folder } )
		default:
			switch one.known {
			case matched: summary.FilesUnmodified++
			case notMatched: summary.FilesChanged++
			default: summary.FilesNew++
			}
			last.nodes = append( last.nodes , one.add )
		}
	}
	// The walk may have ended because it failed.
	if ctx.Err() != nil {
		err = context.Cause( ctx )
		return
	}
	tree , err = save( first )
	return
}

// saveTree writes a folder listing, sorted the way restic has it.
func ( work *maker ) saveTree( ctx context.Context , nodes []*restic.Node ) ( id restic.ID , err error ) {
	content , err := Listing( nodes )
	if err != nil { return }
	id , known , packed , err := work.repo.SaveBlob( ctx , restic.TreeBlob , content , restic.ID{} , false )
	if err != nil || known { return }
	work.tree_blobs.Add( 1 )
	work.added_trees.Add( uint64( len( content ) ) )
	work.packed.Add( uint64( packed ) )
	return
}

// Listing is a folder listing as restic stores it. It sorts nodes.
func Listing( nodes []*restic.Node ) ( content []byte , err error ) {
	sort.SliceStable( nodes , func( i int , j int ) bool { return nodes[ i ].Name < nodes[ j ].Name } )
	if nodes == nil { nodes = []*restic.Node{} }
	content , err = json.Marshal( &restic.Tree{ Nodes: nodes } )
	if err != nil { return }
	content = append( content , '\n' )
	return
}

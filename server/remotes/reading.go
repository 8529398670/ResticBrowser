package remotes

import (
	context "context"
	io "io"
	os "os"
	fmt "fmt"
	sync "sync"
	atomic "sync/atomic"
	time "time"
)

const (
	// AnswerPatience is for one answer. A folder with very many files takes a while to list.
	AnswerPatience = 5 * time.Minute
	// SendPatience is for a file to be on the remote. A slow connection sends the
	// largest pack for a while, and rclone itself gives up on one that stands still.
	SendPatience = 2 * time.Hour
	// ReadPatience is how long a file can stand still while it is read.
	ReadPatience = 3 * time.Minute
)

// timedOut is a wait that ran out.
type timedOut struct {
	text string
}

func ( err *timedOut ) Error() ( text string ) {
	text = err.text
	return
}

func ( err *timedOut ) Timeout() ( is bool ) {
	is = true
	return
}

func ( err *timedOut ) Is( target error ) ( is bool ) {
	is = target == os.ErrDeadlineExceeded
	return
}

// isTooSlow says less than 1 KB a second came, over more than five minutes of
// waiting. A server that sends a byte now and then would hold up all that waits
// for it.
func isTooSlow( got uint64 , waited time.Duration ) ( slow bool ) {
	slow = waited > 300 * time.Second && got < uint64( waited / time.Second ) << 10
	return
}

// Reading is a file on its way here. It ends with an error if it was cut off,
// or if the other side stands still for ReadPatience.
type Reading struct {
	body     io.ReadCloser
	cancel   context.CancelFunc
	patience time.Duration
	got      uint64
	// waited is how long it was waited for in all.
	waited  time.Duration
	stalled atomic.Bool
	ended   sync.Once
}

// NewReading reads the body of an answer. Closing it ends the request too.
func NewReading( body io.ReadCloser , cancel context.CancelFunc , patience time.Duration ) ( reading *Reading ) {
	reading = &Reading{ body: body , cancel: cancel , patience: patience }
	return
}

func ( reading *Reading ) Read( into []byte ) ( read int , err error ) {
	if len( into ) == 0 { return }
	since := time.Now()
	timer := time.AfterFunc( reading.patience , func() {
		reading.stalled.Store( true )
		reading.cancel()
	})
	read , err = reading.body.Read( into )
	timer.Stop()
	reading.waited += time.Since( since )
	if isTooSlow( reading.got , reading.waited ) {
		read , err = 0 , &timedOut{ "the remote sends too slowly" }
		return
	}
	if err != nil && err != io.EOF {
		if reading.stalled.Load() {
			err = &timedOut{ "the remote stopped sending" }
		} else {
			err = fmt.Errorf( "the file was cut off: %s" , withoutURL( err ) )
		}
		read = 0
		return
	}
	reading.got += uint64( read )
	return
}

// Close ends the request and frees what it holds.
func ( reading *Reading ) Close() ( err error ) {
	reading.ended.Do( func() {
		reading.cancel()
		err = reading.body.Close()
	})
	return
}

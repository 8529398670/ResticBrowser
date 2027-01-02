// Package clients is what is known of the linked computers right now: who is
// asking for work, what they were asked and have not answered, and how their
// backups go. What has to outlast a restart is in models.
package clients

import (
	rand "crypto/rand"
	sha256 "crypto/sha256"
	base64 "encoding/base64"
	hex "encoding/hex"
	io "io"
	os "os"
	reflect "reflect"
	slices "slices"
	sync "sync"
	time "time"

	refusal "resticbrowser/server/refusal"
	wire "resticbrowser/server/wire"
)

// Topic is told to pages when a computer, a backup or a run changed.
const Topic = "clients"

const (
	// patience is how long an answer with nothing new in it is held back.
	// Proxies end a request that takes much longer.
	patience = 25 * time.Second
	// onlineFor is how long one that is quiet still counts: a client asks again
	// at once, so one that was quiet this long is gone.
	onlineFor    = 45 * time.Second
	lookPatience = 20 * time.Second
	// runPatience is when a run nobody spoke of is over: the computer sleeps or
	// is off.
	runPatience = 30 * time.Minute
)

type asked struct {
	look   wire.Look
	answer *wire.Listing
}

type live struct {
	// seen grows with every change the client should hear of.
	seen    uint64
	heard   time.Time
	waiting int
	about   *wire.About
	looks   []*asked
	cancel  []string
}

func ( one *live ) isOnline() ( online bool ) {
	online = one.waiting > 0 || ( one.heard.IsZero() == false && time.Since( one.heard ) < onlineFor )
	return
}

type liveRun struct {
	progress wire.Progress
	heard    time.Time
}

type knownHash struct {
	changed time.Time
	size    int64
	hash    string
}

// News is what the next answer to a client says, besides its tasks.
type News struct {
	Seen   uint64
	Looks  []wire.Look
	Cancel []string
}

// Hub has the linked computers that are there now.
type Hub struct {
	mutex sync.Mutex
	// changed is closed and replaced with every change, for those who wait.
	changed   chan struct{}
	clients   map[ string ]*live
	runs      map[ string ]*liveRun
	hashes    map[ string ]knownHash
	is_closed bool
}

func NewHub() ( hub *Hub ) {
	hub = &Hub{ changed: make( chan struct{} ) , clients: map[ string ]*live{} , runs: map[ string ]*liveRun{} , hashes: map[ string ]knownHash{} }
	return
}

// The methods below without a lock of their own are for while it is held.

func ( hub *Hub ) client( id string ) ( one *live ) {
	one = hub.clients[ id ]
	if one == nil {
		// Never what it was before a restart.
		one = &live{ seen: uint64( time.Now().UnixMilli() ) }
		hub.clients[ id ] = one
	}
	return
}

func ( hub *Hub ) tellAll() {
	close( hub.changed )
	hub.changed = make( chan struct{} )
}

// waitWhile waits for as long as is_so holds, and no longer than limit.
func ( hub *Hub ) waitWhile( limit time.Duration , is_so func() bool ) {
	timer := time.NewTimer( limit )
	defer timer.Stop()
	for hub.is_closed == false && is_so() {
		changed := hub.changed
		hub.mutex.Unlock()
		is_late := false
		select {
		case <-changed:
		case <-timer.C: is_late = true
		}
		hub.mutex.Lock()
		if is_late { return }
	}
}

func ( hub *Hub ) run( id string ) ( run *liveRun ) {
	run = hub.runs[ id ]
	if run == nil {
		run = &liveRun{ heard: time.Now() }
		hub.runs[ id ] = run
	}
	return
}

// Wake has a client ask again: there is something new for it.
func ( hub *Hub ) Wake( client string ) {
	hub.mutex.Lock()
	defer hub.mutex.Unlock()
	hub.client( client ).seen++
	hub.tellAll()
}

// Hears keeps what a client says of itself. It answers whether that is news.
func ( hub *Hub ) Hears( client string , about wire.About ) ( is_news bool ) {
	hub.mutex.Lock()
	defer hub.mutex.Unlock()
	one := hub.client( client )
	is_news = one.isOnline() == false || one.about == nil || sameAbout( *one.about , about ) == false
	one.heard , one.about = time.Now() , &about
	return
}

// sameAbout takes a list that is not there and an empty one for the same.
func sameAbout( a wire.About , b wire.About ) ( same bool ) {
	for _ , one := range []*wire.About{ &a , &b } {
		if len( one.SshHosts ) == 0 { one.SshHosts = nil }
		if len( one.Drives ) == 0 { one.Drives = nil }
		if len( one.Tasks ) == 0 { one.Tasks = nil }
	}
	same = reflect.DeepEqual( a , b )
	return
}

// Wait waits until there is something the client has not seen.
func ( hub *Hub ) Wait( client string , seen uint64 ) ( news News ) {
	hub.mutex.Lock()
	defer hub.mutex.Unlock()
	hub.client( client ).waiting++
	hub.waitWhile( patience , func() bool {
		one := hub.clients[ client ]
		return one != nil && one.seen == seen
	})
	// It was unlinked meanwhile.
	one := hub.clients[ client ]
	if one == nil { return }
	if one.waiting > 0 { one.waiting-- }
	one.heard = time.Now()
	news = News{ Seen: one.seen , Cancel: slices.Clone( one.cancel ) }
	for _ , question := range one.looks {
		if question.answer == nil { news.Looks = append( news.Looks , question.look ) }
	}
	return
}

func ( hub *Hub ) IsOnline( client string ) ( online bool ) {
	hub.mutex.Lock()
	defer hub.mutex.Unlock()
	one := hub.clients[ client ]
	online = one != nil && one.isOnline()
	return
}

// About is what it said of itself since the last restart, or nil.
func ( hub *Hub ) About( client string ) ( about *wire.About ) {
	hub.mutex.Lock()
	defer hub.mutex.Unlock()
	if one := hub.clients[ client ]; one != nil { about = one.about }
	return
}

// Look asks a computer what is in one of its folders.
func ( hub *Hub ) Look( client string , path string ) ( listing wire.Listing , err error ) {
	raw := make( []byte , 9 )
	if _ , err = rand.Read( raw ); err != nil { return }
	question := &asked{ look: wire.Look{ ID: base64.RawURLEncoding.EncodeToString( raw ) , Path: path } }
	hub.mutex.Lock()
	defer hub.mutex.Unlock()
	one := hub.clients[ client ]
	if one == nil || one.isOnline() == false {
		err = refusal.Unavailable( "this computer is not connected" )
		return
	}
	one.looks = append( one.looks , question )
	one.seen++
	hub.tellAll()
	// Unlinked meanwhile, nobody will answer.
	hub.waitWhile( lookPatience , func() bool { return question.answer == nil && hub.clients[ client ] == one } )
	one.looks = slices.DeleteFunc( one.looks , func( other *asked ) bool { return other == question } )
	if question.answer == nil {
		err = refusal.Unavailable( "this computer did not answer in time" )
		return
	}
	listing = *question.answer
	return
}

// Answer is what a computer says to a look.
func ( hub *Hub ) Answer( client string , id string , listing wire.Listing ) {
	hub.mutex.Lock()
	defer hub.mutex.Unlock()
	for _ , question := range hub.client( client ).looks {
		if question.look.ID == id { question.answer = &listing }
	}
	hub.tellAll()
}

// Cancel asks a computer to end a run.
func ( hub *Hub ) Cancel( client string , run string ) {
	hub.mutex.Lock()
	defer hub.mutex.Unlock()
	one := hub.client( client )
	if slices.Contains( one.cancel , run ) == false { one.cancel = append( one.cancel , run ) }
	one.seen++
	hub.tellAll()
}

// HearsRun says a run is alive. progress is how it goes, if that was said.
func ( hub *Hub ) HearsRun( id string , progress *wire.Progress ) {
	hub.mutex.Lock()
	defer hub.mutex.Unlock()
	run := hub.run( id )
	run.heard = time.Now()
	if progress != nil { run.progress = *progress }
}

// Progress is how a run goes, or nil when nothing was heard of it.
func ( hub *Hub ) Progress( id string ) ( progress *wire.Progress ) {
	hub.mutex.Lock()
	defer hub.mutex.Unlock()
	if run := hub.runs[ id ]; run != nil {
		own := run.progress
		progress = &own
	}
	return
}

func ( hub *Hub ) isSilent( id string ) ( silent bool ) {
	hub.mutex.Lock()
	defer hub.mutex.Unlock()
	// One from before a restart gets as long as any other.
	silent = time.Since( hub.run( id ).heard ) > runPatience
	return
}

func ( hub *Hub ) forgetRun( client string , id string ) {
	hub.mutex.Lock()
	defer hub.mutex.Unlock()
	delete( hub.runs , id )
	one := hub.client( client )
	one.cancel = slices.DeleteFunc( slices.Clone( one.cancel ) , func( known string ) bool { return known == id } )
}

// Forget is for a computer that was unlinked.
func ( hub *Hub ) Forget( client string ) {
	hub.mutex.Lock()
	defer hub.mutex.Unlock()
	delete( hub.clients , client )
	hub.tellAll()
}

// Close lets everyone go who waits, for the server to stop.
func ( hub *Hub ) Close() {
	hub.mutex.Lock()
	defer hub.mutex.Unlock()
	hub.is_closed = true
	hub.tellAll()
}

// HashOf is the SHA-256 of a file clients download, or empty when it is not
// there.
func ( hub *Hub ) HashOf( path string ) ( hash string ) {
	file , err := os.Open( path )
	if err != nil { return }
	defer file.Close()
	facts , err := file.Stat()
	if err != nil || facts.Mode().IsRegular() == false { return }
	hub.mutex.Lock()
	known , ok := hub.hashes[ path ]
	hub.mutex.Unlock()
	if ok && known.changed.Equal( facts.ModTime() ) && known.size == facts.Size() {
		hash = known.hash
		return
	}
	sum := sha256.New()
	if _ , err = io.Copy( sum , file ); err != nil { return }
	hash = hex.EncodeToString( sum.Sum( nil ) )
	hub.mutex.Lock()
	defer hub.mutex.Unlock()
	hub.hashes[ path ] = knownHash{ changed: facts.ModTime() , size: facts.Size() , hash: hash }
	return
}

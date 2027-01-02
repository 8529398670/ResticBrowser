package restic

import (
	errors "errors"
	fmt "fmt"
	strings "strings"
	atomic "sync/atomic"
	time "time"

	index "resticbrowser/server/index"
	refusal "resticbrowser/server/refusal"
	repo "resticbrowser/server/repo"
)

// Refresh brings one repo's index up to date. outcome is nil when a scan of it
// is already running.
func ( library *Library ) Refresh( own *Repo , changed func() ) ( outcome *index.Outcome , err error ) {
	if own.Index == nil {
		err = errors.New( own.Problem() )
		return
	}
	if own.turn.TryLock() == false { return }
	defer own.turn.Unlock()
	own.folders_read.Store( 0 )
	own.scanning.Store( true )
	changed()
	done , err := scan( own , changed )
	own.scanning.Store( false )
	own.setProblem( &own.problem , err )
	changed()
	if err == nil { outcome = &done }
	return
}

func scan( own *Repo , changed func() ) ( outcome index.Outcome , err error ) {
	defer func() {
		if reason := recover(); reason != nil { err = fmt.Errorf( "the scan ended in a panic: %v" , reason ) }
	}()
	files , err := own.here()
	if err != nil { return }
	opened , err := repo.Open( files , own.Password() )
	if err != nil { return }
	defer opened.Close()
	outcome , err = index.Refresh( own.Index , opened , &index.Watch{ Stop: &own.stop , Progress: func( read uint64 ) {
		own.folders_read.Store( read )
		changed()
	}})
	return
}

// RefreshAll brings every index up to date, one after the other.
func ( library *Library ) RefreshAll( changed func() ) ( done string , err error ) {
	library.Drives()
	done , err = library.refreshSome( func( *Repo ) bool { return true } , changed )
	return
}

func ( library *Library ) refreshSome( wanted func( own *Repo ) bool , changed func() ) ( done string , err error ) {
	notes , problems := []string{} , []string{}
	for _ , own := range library.Repos() {
		if wanted( own ) == false { continue }
		// A drive that is not in its slot is nothing out of the ordinary.
		if library.stop.Load() || ( own.IsAdded() && own.IsConnected() == false ) { continue }
		outcome , scan_err := library.Refresh( own , changed )
		switch {
		case scan_err != nil: problems = append( problems , fmt.Sprintf( "%s: %v" , own.Entry.Name , scan_err ) )
		case outcome == nil: notes = append( notes , own.Entry.Name + ": a scan is already running" )
		case *outcome != ( index.Outcome{} ): notes = append( notes , fmt.Sprintf( "%s: %d snapshots added, %d removed" , own.Entry.Name , outcome.Added , outcome.Removed ) )
		}
	}
	done , err = summed( notes , problems )
	return
}

// NewestMap is the newest map of a repo, or nil. One that is not connected and
// has no known fingerprint goes by its name.
func ( library *Library ) NewestMap( own *Repo ) ( kept *Kept ) {
	if fingerprint , ok := own.Fingerprint(); ok {
		kept = library.Maps.Newest( own.Entry.Name , fingerprint )
		return
	}
	for _ , one := range library.Maps.List() {
		if one.Repo == own.Entry.Name {
			kept = &one
			return
		}
	}
	return
}

// MakeMap makes a map of a repo, or answers nil when the last one is still right.
func ( library *Library ) MakeMap( own *Repo , keep int64 , changed func() ) ( made *Kept , err error ) {
	if own.map_turn.TryLock() == false {
		err = refusal.Conflict( "a map of this repo is being made now" )
		return
	}
	defer own.map_turn.Unlock()
	own.mapping.Store( true )
	changed()
	if keep < 0 { keep = 1 }
	made , err = makeMap( library.Maps , own , int( keep ) , &own.stop )
	own.mapping.Store( false )
	own.setProblem( &own.map_problem , err )
	changed()
	return
}

func makeMap( maps *Maps , own *Repo , keep int , stop *atomic.Bool ) ( made *Kept , err error ) {
	files , err := own.here()
	if err != nil { return }
	made , err = maps.Make( own.Entry.Name , files , own.Password() , keep , stop )
	return
}

// MakeDueMaps makes a map of every connected repo whose last one is hours old.
func ( library *Library ) MakeDueMaps( hours int64 , keep int64 , changed func() ) ( done string , err error ) {
	if hours <= 0 {
		done = "off"
		return
	}
	notes , problems := []string{} , []string{}
	for _ , own := range library.Repos() {
		// That of a linked server is made there.
		if library.stop.Load() || own.IsConnected() == false || own.IsLinked() { continue }
		if fingerprint , ok := own.Fingerprint(); ok {
			last := library.Maps.Newest( own.Entry.Name , fingerprint )
			// A little early, so an hourly look does not skip a day.
			if last != nil && int64( time.Since( last.MadeAt ) / time.Second ) < hours * 3600 - 300 { continue }
		}
		made , map_err := library.MakeMap( own , keep , changed )
		switch {
		case map_err != nil: problems = append( problems , fmt.Sprintf( "%s: %v" , own.Entry.Name , map_err ) )
		case made != nil: notes = append( notes , fmt.Sprintf( "%s: %.1f MB" , own.Entry.Name , float64( made.Bytes ) / 1_000_000 ) )
		}
	}
	done , err = summed( notes , problems )
	return
}

func summed( notes []string , problems []string ) ( done string , err error ) {
	switch {
	case len( problems ) > 0: err = errors.New( strings.Join( problems , "; " ) )
	case len( notes ) == 0: done = "nothing new"
	default: done = strings.Join( notes , "; " )
	}
	return
}

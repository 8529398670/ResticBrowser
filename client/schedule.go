package main

import (
	time "time"

	wire "resticbrowser/server/wire"
)

// againAfter is how long a run that went wrong waits to be tried again.
const againAfter int64 = 60 * 60

// offsetAt is the seconds the zone is ahead of UTC at an instant.
func offsetAt( zone *time.Location , instant int64 ) ( offset int64 ) {
	_ , seconds := time.Unix( instant , 0 ).In( zone ).Zone()
	offset = int64( seconds )
	return
}

// instantOf is when a date and a time of day are by the clock of the zone. Of a
// time that comes twice it is the first, and of one that never comes, the time
// that many minutes later.
func instantOf( zone *time.Location , year int , month time.Month , day int , hours int , minutes int ) ( instant int64 ) {
	wall := time.Date( year , month , day , hours , minutes , 0 , 0 , time.UTC ).Unix()
	before , after := offsetAt( zone , wall - 86400 ) , offsetAt( zone , wall + 86400 )
	found := false
	for _ , offset := range []int64{ before , after } {
		if offsetAt( zone , wall - offset ) != offset { continue }
		if found == false || wall - offset < instant { instant = wall - offset }
		found = true
	}
	if found == false { instant = wall - before }
	return
}

// Next is when a task should run next, by the clock of the zone: now or
// earlier when it is due. ok is false when it does not run by itself.
func Next( task *wire.Task , now int64 , zone *time.Location ) ( next int64 , ok bool ) {
	if task.Wanted { return now , true }
	if task.At == nil { return }
	hours , minutes , good := wire.Clock( *task.At )
	if good == false { return }
	year , month , day := time.Unix( now , 0 ).In( zone ).Date()
	times := make( []int64 , 0 , 3 )
	for shift := -1; shift <= 1; shift++ {
		times = append( times , instantOf( zone , year , month , day + shift , hours , minutes ) )
	}
	var last , coming int64
	hasLast , hasComing := false , false
	for at := len( times ) - 1; at >= 0; at-- {
		if times[ at ] <= now { last , hasLast = times[ at ] , true ; break }
	}
	for _ , at := range times {
		if at > now { coming , hasComing = at , true ; break }
	}
	if hasLast == false || hasComing == false { return }
	done := last <= task.MadeAt || ( task.LastSuccess != nil && *task.LastSuccess >= last )
	ok = true
	switch {
	case done:
		next = coming
	case task.LastStart != nil && *task.LastStart >= last:
		next = min( *task.LastStart + againAfter , coming )
	default:
		next = last
	}
	return
}

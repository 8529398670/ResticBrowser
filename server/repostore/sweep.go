package repostore

import (
	os "os"
	strings "strings"
	time "time"
)

// Sweep removes what uploads left behind when this program was ended in the
// middle of them: files aside that are more than a day old.
func Sweep( repo string ) {
	folders := []string{ join( repo , "snapshots" ) , join( repo , "index" ) , join( repo , "locks" ) }
	for _ , entry := range below( join( repo , "data" ) ) { folders = append( folders , join( repo , "data" , entry.Name() ) ) }
	for _ , folder := range folders {
		for _ , entry := range below( folder ) {
			id , _ , found := strings.Cut( entry.Name() , unfinished )
			if found == false || IsID( id ) == false { continue }
			facts , err := entry.Info()
			if err != nil { continue }
			// One changed in the future is not old.
			if time.Since( facts.ModTime() ) > unfinishedKept { _ = os.Remove( join( folder , entry.Name() ) ) }
		}
	}
}

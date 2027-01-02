// Package repostore is the only code that writes to a repo. It adds files a
// linked computer's restic sends, and never changes or removes one, but for the
// lock files the same run made. A file counts only once all of it is on the
// drive and it has the hash it is named by.
//
// A move makes a whole copy of a repo with it, and is the only one to delete: a
// copy that is not the repo, or not any more. Taking a snapshot off the list is
// left to restic, which locks the repo for it.
package repostore

import (
	refusal "resticbrowser/server/refusal"
	time "time"
)

const (
	// MostBytes is restic's largest pack, 128 MiB, and it can go a little over.
	MostBytes uint64 = 144 << 20
	// Headroom is left free on the drive: a full one could not even take a lock file.
	Headroom uint64 = 5 << 30
	// piece is how much is read and written at a time.
	piece = 256 << 10
	// unfinished is what an upload is called until it is whole. No reader of a
	// repo takes it for one of its files.
	unfinished = "-tmp-rb"
	// unfinishedKept is how long an upload that was left behind stays.
	unfinishedKept = 24 * time.Hour
)

// tooBig is a 413, which has the code of a bad request.
func tooBig( message string ) ( err error ) {
	err = &refusal.Refusal{ Status: 413 , Code: "invalid" , Message: message }
	return
}

// Added is what adding a file did.
type Added struct {
	// Known says the repo had this very file: a sender that heard no answer sends again.
	Known bool
	// Size is the size of a file that is new. Zero when it is Known.
	Size uint64
}

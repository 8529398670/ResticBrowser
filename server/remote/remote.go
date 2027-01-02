// Package remote is what a call to a remote answers, for the code that makes
// the calls (server/remotes) and the code that keeps repos there (server/repo).
package remote

import (
	errors "errors"
	time "time"
)

// Entry is what is in a folder of a remote.
type Entry struct {
	Name     string
	IsFolder bool
	// Size is not known for some, such as Google Docs.
	Size     *uint64
	Modified *time.Time
	// ID is what the remote itself knows it by. Two of one name have the same path.
	ID *string
}

// File is a file below a folder that was walked. Path counts from that folder.
type File struct {
	Path string
	Size uint64
}

// Failed is an answer of a remote that is not the one asked for.
type Failed struct {
	Message string
	// IsMissing says what was asked for is not there, though the remote answers.
	IsMissing bool
}

func ( failed *Failed ) Error() ( text string ) {
	text = failed.Message
	return
}

// AsFailed is the Failed in err, or nil.
func AsFailed( err error ) ( failed *Failed ) {
	if errors.As( err , &failed ) == false { failed = nil }
	return
}

// IsMissing says what was asked for is not there, though the remote answers.
func IsMissing( err error ) ( is_missing bool ) {
	failed := AsFailed( err )
	is_missing = failed != nil && failed.IsMissing
	return
}

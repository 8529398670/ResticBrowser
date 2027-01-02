package models

import (
	bytes "bytes"
	json "encoding/json"
	errors "errors"
	testing "testing"

	db "resticbrowser/server/db"
	refusal "resticbrowser/server/refusal"
)

// statusOf is the status of the refusal that err is, or 0.
func statusOf( err error ) ( status int ) {
	var refused *refusal.Refusal
	if errors.As( err , &refused ) { status = refused.Status }
	return
}

// mustRefuse fails unless err is a refusal with this status.
func mustRefuse( t *testing.T , err error , status int ) {
	t.Helper()
	if got := statusOf( err ); got != status { t.Errorf( "status %d, want %d (%v)" , got , status , err ) }
}

// roundTrip decodes a sample written the way serde writes it, into record (a
// pointer), and encodes it back: the same text.
func roundTrip( t *testing.T , sample string , record any ) {
	t.Helper()
	var compact bytes.Buffer
	if err := json.Compact( &compact , []byte( sample ) ); err != nil { t.Fatal( err ) }
	if err := json.Unmarshal( compact.Bytes() , record ); err != nil { t.Fatal( err ) }
	got , err := json.Marshal( record )
	if err != nil { t.Fatal( err ) }
	if string( got ) != compact.String() { t.Errorf( "\nwant %s\n got %s" , compact.String() , got ) }
}

// defaults decodes {} into record, which is what serde( default ) gives for
// an old record, and encodes it: every field written, lists as lists.
func defaults( t *testing.T , want string , record any ) {
	t.Helper()
	if err := json.Unmarshal( []byte( "{}" ) , record ); err != nil { t.Fatal( err ) }
	got , err := json.Marshal( record )
	if err != nil { t.Fatal( err ) }
	if string( got ) != want { t.Errorf( "\nwant %s\n got %s" , want , got ) }
}

// inWrite runs work in a write transaction and fails the test on its error.
func inWrite( t *testing.T , store *db.Store , work func( tx *db.Tx ) error ) {
	t.Helper()
	if err := store.Write( work ); err != nil { t.Fatal( err ) }
}

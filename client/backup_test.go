package main

import (
	strings "strings"
	sync "sync"
	testing "testing"

	wire "resticbrowser/server/wire"
)

func hear( lines ...string ) ( said *heard ) {
	said = &heard{}
	for _ , line := range lines { said.Line( line ) }
	return
}

func TestTheSummarySaysHowItWent( t *testing.T ) {
	done := hear(
		`{"message_type":"status","percent_done":0.5,"total_files":4,"files_done":2,"total_bytes":100,"bytes_done":50}` ,
		`{"message_type":"summary","files_new":1,"files_changed":2,"data_added":90,"data_added_packed":40,"total_files_processed":4,"total_bytes_processed":100,"snapshot_id":"ab"}` ,
	).Ended( 0 )
	if done.State != wire.Done { t.Errorf( "state %v" , done.State ) }
	if done.FilesNew != 1 || done.FilesChanged != 2 || done.BytesAdded != 40 || done.BytesDone != 100 { t.Errorf( "got %+v" , done ) }
	if done.Snapshot != "ab" { t.Errorf( "snapshot %q" , done.Snapshot ) }
}

func TestTheStatusIsTakenWhileItGoes( t *testing.T ) {
	going := hear( `{"message_type":"status","total_files":4,"files_done":2,"total_bytes":100,"bytes_done":50}` )
	if going.progress.FilesDone != 2 || going.progress.FilesTotal != 4 || going.progress.BytesDone != 50 || going.progress.BytesTotal != 100 || going.progress.State != wire.Running { t.Errorf( "got %+v" , going.progress ) }
	// A whole number is a whole number and a fraction is not.
	fraction := hear( `{"message_type":"status","files_done":2.5,"total_files":1e3,"bytes_done":-1}` )
	if fraction.progress.FilesDone != 0 || fraction.progress.FilesTotal != 0 || fraction.progress.BytesDone != 0 { t.Errorf( "got %+v" , fraction.progress ) }
	unpacked := hear( `{"message_type":"summary","data_added":90}` )
	if unpacked.progress.BytesAdded != 90 { t.Errorf( "got %d" , unpacked.progress.BytesAdded ) }
}

func TestFilesThatCouldNotBeReadMakeItPartial( t *testing.T ) {
	failure := `{"message_type":"error","error":{"message":"open /x: denied"},"during":"archival","item":"/x"}`
	partial := hear( failure , failure ).Ended( 3 )
	if partial.State != wire.Partial { t.Errorf( "state %v" , partial.State ) }
	if strings.HasPrefix( partial.Problem , "2 files or folders could not be read, the first: open /x: denied." ) == false { t.Errorf( "problem %q" , partial.Problem ) }
	plain := hear( `{"message_type":"error","error":"just text"}` , `{"message_type":"error"}` ).Ended( 3 )
	if strings.HasPrefix( plain.Problem , "2 files or folders could not be read, the first: just text." ) == false { t.Errorf( "problem %q" , plain.Problem ) }
	if hear( `{"message_type":"error"}` ).Ended( 1 ).Problem != "1 files or folders could not be read, the first: a file could not be read." { t.Error( "no message" ) }
}

func TestAFailureSaysWhatResticSaid( t *testing.T ) {
	said := `{"message_type":"exit_error","code":12,"message":"Fatal: wrong password or no key found"}`
	if got := hear( said ).Ended( 12 ).Problem; got != "Fatal: wrong password or no key found" { t.Errorf( "got %q" , got ) }
	if got := hear( "Fatal: no" ).Ended( 1 ).Problem; got != "Fatal: no" { t.Errorf( "got %q" , got ) }
	if got := hear().Ended( -1 ).Problem; strings.Contains( got , "a signal" ) == false { t.Errorf( "got %q" , got ) }
	if got := hear().Ended( 7 ); got.Problem != "restic ended with code 7" || got.State != wire.Failed { t.Errorf( "got %+v" , got ) }
	if got := hear( strings.Repeat( "é" , 600 ) ).Ended( 1 ).Problem; len( []rune( got ) ) != 500 { t.Errorf( "%d characters" , len( []rune( got ) ) ) }
}

func TestLinesAreTakenWhereverTheyAreCut( t *testing.T ) {
	said := &heard{}
	lines := &listener{ lock: &sync.Mutex{} , said: said }
	lines.Write( []byte( `{"message_type":"status","files_d` ) )
	lines.Write( []byte( "one\":3}\nFatal: " ) )
	lines.Write( []byte( "cut" ) )
	lines.flush()
	if said.progress.FilesDone != 3 || said.complaint != "Fatal: cut" { t.Errorf( "got %+v %q" , said.progress , said.complaint ) }
}

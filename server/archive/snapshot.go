package archive

import (
	context "context"
	json "encoding/json"
	fmt "fmt"
	time "time"

	errgroup "golang.org/x/sync/errgroup"
	repository "resticbrowser/third_party/restic/repository"
	restic "resticbrowser/third_party/restic/restic"
)

// Program is what a snapshot says it was made by.
const Program = "restic-browser"

// Snapshot is a snapshot file with the fields of other programs too: restic's
// own type would drop a description as it is saved again.
type Snapshot struct {
	Time           time.Time     `json:"time"`
	ProgramVersion string        `json:"program_version,omitempty"`
	Parent         *restic.ID    `json:"parent,omitempty"`
	Parents        []restic.ID   `json:"parents,omitempty"`
	Tree           restic.ID     `json:"tree"`
	Label          string        `json:"label,omitempty"`
	Paths          []string      `json:"paths"`
	Hostname       string        `json:"hostname,omitempty"`
	Username       string        `json:"username,omitempty"`
	UID            uint32        `json:"uid,omitempty"`
	GID            uint32        `json:"gid,omitempty"`
	Excludes       []string      `json:"excludes,omitempty"`
	Tags           []string      `json:"tags,omitempty"`
	Original       *restic.ID    `json:"original,omitempty"`
	Delete         json.RawMessage `json:"delete,omitempty"`
	Summary        *restic.SnapshotSummary `json:"summary,omitempty"`
	Description    *string       `json:"description,omitempty"`
	// ID is the name of its file.
	ID restic.ID `json:"-"`
}

// First is the snapshot this one is a copy of, as restic has it: the first of
// them all.
func ( one *Snapshot ) First() ( id restic.ID ) {
	id = one.ID
	if one.Original != nil { id = *one.Original }
	return
}

// Load reads one snapshot.
func Load( ctx context.Context , repo *repository.Repository , id restic.ID ) ( one *Snapshot , err error ) {
	content , err := repo.LoadUnpacked( ctx , restic.SnapshotFile , id )
	if err != nil { return }
	read := &Snapshot{ ID: id }
	if err = json.Unmarshal( content , read ); err != nil {
		err = fmt.Errorf( "the snapshot %s does not read: %w" , id.Str() , err )
		return
	}
	if read.Paths == nil { read.Paths = []string{} }
	one = read
	return
}

// LoadAll reads every snapshot, in no order.
func LoadAll( ctx context.Context , repo *repository.Repository ) ( all []*Snapshot , err error ) {
	ids := []restic.ID{}
	err = repo.List( ctx , restic.SnapshotFile , func( id restic.ID , _ int64 ) error {
		ids = append( ids , id )
		return nil
	})
	if err != nil { return }
	read := make( []*Snapshot , len( ids ) )
	group , inner := errgroup.WithContext( ctx )
	// On a remote each one is a request of its own.
	group.SetLimit( 8 )
	for at , id := range ids {
		group.Go( func() ( err error ) {
			read[ at ] , err = Load( inner , repo , id )
			return
		})
	}
	if err = group.Wait(); err != nil { return }
	all = read
	return
}

// Save writes it as a new file, and sets ID to its name.
func ( one *Snapshot ) Save( ctx context.Context , repo *repository.Repository ) ( err error ) {
	if one.Paths == nil { one.Paths = []string{} }
	content , err := json.Marshal( one )
	if err != nil { return }
	one.ID , err = repo.SaveUnpacked( ctx , restic.WriteableSnapshotFile , content )
	return
}

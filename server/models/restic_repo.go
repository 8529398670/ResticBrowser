package models

import (
	json "encoding/json"
	sort "sort"
	time "time"

	db "resticbrowser/server/db"
	places "resticbrowser/server/places"
	refusal "resticbrowser/server/refusal"
)

// The restic repos the owner added on the Repos screen. The ones listed in
// config.yaml are not here.

// resticRepoPurpose is the subkey that seals a repo's password.
const resticRepoPurpose = "restic-repos"

// SavedRepo is a repo the owner added. Its key is its name in lower case.
type SavedRepo struct {
	Name string `json:"name"`
	// Remote is the remote it is on. Empty for a drive in a slot.
	Remote string `json:"remote"`
	// Path is where it was last, below the slots folder: 1/backups/photos. On a
	// remote, the folder there.
	Path string `json:"path"`
	// Fingerprint is the hash of the repo's config file, which no other repo shares.
	Fingerprint  string `json:"fingerprint"`
	View         string `json:"view"`
	MissingFiles string `json:"missing_files"`
	// Password is sealed.
	Password string `json:"password"`
	// AcceptsBackups says linked computers may add snapshots to it.
	AcceptsBackups bool `json:"accepts_backups"`
	// Drive is the one it was on last, to say which one is missing.
	Drive places.Drive `json:"drive"`
	// Kept are copies that moves left behind. They have its fingerprint and are not it.
	Kept      []places.Place `json:"kept"`
	CreatedAt *time.Time     `json:"created_at"`
}

// MarshalJSON writes the kept copies as a list, never null.
func ( repo SavedRepo ) MarshalJSON() ( raw []byte , err error ) {
	type plain SavedRepo
	repo.Kept = nonNil( repo.Kept )
	raw , err = json.Marshal( plain( repo ) )
	return
}

// OpenedRepo is a saved repo with its password opened.
type OpenedRepo struct {
	Repo     *SavedRepo
	Password string
}

// resticRepoKey is the key of a name: names that differ only in case are one
// name, as for the entries of config.yaml.
func resticRepoKey( name string ) ( key []byte ) {
	key = []byte( lowerKey( name ) )
	return
}

// ListResticRepos is every saved repo with its password, in the order they
// were added.
func ListResticRepos( tx *db.Tx ) ( all []*OpenedRepo , err error ) {
	repos , err := listRecords[ SavedRepo ]( tx , db.BucketResticRepos )
	if err != nil { return }
	all = []*OpenedRepo{}
	for _ , repo := range repos {
		password , open_err := openField( tx , resticRepoPurpose , repo.Password )
		if open_err != nil {
			all , err = nil , open_err
			return
		}
		all = append( all , &OpenedRepo{ Repo: repo , Password: password } )
	}
	sort.SliceStable( all , func( i int , j int ) bool {
		if order := compareTimes( all[ i ].Repo.CreatedAt , all[ j ].Repo.CreatedAt ); order != 0 { return order < 0 }
		return all[ i ].Repo.Name < all[ j ].Repo.Name
	})
	return
}

// SaveResticRepo stores a repo with its password sealed.
func SaveResticRepo( tx *db.Tx , repo *SavedRepo , password string ) ( err error ) {
	sealed , err := sealField( tx , resticRepoPurpose , password )
	if err != nil { return }
	saved := *repo
	saved.Password = sealed
	err = tx.Put( db.BucketResticRepos , resticRepoKey( repo.Name ) , &saved )
	return
}

func SetResticRepoPassword( tx *db.Tx , name string , password string ) ( err error ) {
	sealed , err := sealField( tx , resticRepoPurpose , password )
	if err != nil { return }
	changed , err := updateRecord[ SavedRepo ]( tx , db.BucketResticRepos , resticRepoKey( name ) , func( repo *SavedRepo ) error {
		repo.Password = sealed
		return nil
	})
	if err == nil && changed == nil { err = refusal.NotFound( "no such repo" ) }
	return
}

func SetResticRepoAcceptsBackups( tx *db.Tx , name string , accepts bool ) ( err error ) {
	changed , err := updateRecord[ SavedRepo ]( tx , db.BucketResticRepos , resticRepoKey( name ) , func( repo *SavedRepo ) error {
		repo.AcceptsBackups = accepts
		return nil
	})
	if err == nil && changed == nil { err = refusal.NotFound( "no such repo" ) }
	return
}

// SetResticRepoPlace writes down where a repo is now. A repo that is not there is left alone.
func SetResticRepoPlace( tx *db.Tx , name string , place *places.Place ) ( err error ) {
	_ , err = updateRecord[ SavedRepo ]( tx , db.BucketResticRepos , resticRepoKey( name ) , func( repo *SavedRepo ) error {
		repo.Remote = place.Remote
		repo.Path = place.Path
		repo.Drive = place.Drive
		return nil
	})
	return
}

// ChangeResticRepoKept changes the copies that are known not to be the repo.
func ChangeResticRepoKept( tx *db.Tx , name string , change func( kept *[]places.Place ) ) ( err error ) {
	_ , err = updateRecord[ SavedRepo ]( tx , db.BucketResticRepos , resticRepoKey( name ) , func( repo *SavedRepo ) error {
		change( &repo.Kept )
		return nil
	})
	return
}

// CheckResticRepoRemoteFree refuses while a repo, or a copy a move left, is on this remote.
func CheckResticRepoRemoteFree( tx *db.Tx , remote string ) ( err error ) {
	one , err := findRecord[ SavedRepo ]( tx , db.BucketResticRepos , func( one *SavedRepo ) bool {
		if one.Remote == remote { return true }
		for _ , copy := range one.Kept {
			if copy.Remote == remote { return true }
		}
		return false
	})
	if err == nil && one != nil { err = refusal.Conflict( "the repo %s or a copy of it is on %s" , one.Name , remote ) }
	return
}

func RemoveResticRepo( tx *db.Tx , name string ) ( err error ) {
	err = tx.Delete( db.BucketResticRepos , resticRepoKey( name ) )
	return
}

package models

import (
	sort "sort"
	time "time"

	db "resticbrowser/server/db"
	refusal "resticbrowser/server/refusal"
)

// The remotes the owner added in the app, each as a section of an rclone
// config. The ones in the server's own rclone config are not here.

// remotePurpose is the subkey that seals a remote's section.
const remotePurpose = "remotes"

// MostRemotes is how many remotes can be added.
const MostRemotes = 50

// SavedRemote is a remote the owner added. Its key is its name in lower case.
type SavedRemote struct {
	Name string `json:"name"`
	// Section of the config, with its secrets. Sealed.
	Section string `json:"section"`
	// Root is the folder on it that everything is below. Empty is all of it.
	Root      string     `json:"root"`
	CreatedAt *time.Time `json:"created_at"`
}

// ListRemotes is every remote with its section opened, in the order they were added.
func ListRemotes( tx *db.Tx ) ( all []*SavedRemote , err error ) {
	remotes , err := listRecords[ SavedRemote ]( tx , db.BucketRemotes )
	if err != nil { return }
	all = []*SavedRemote{}
	for _ , one := range remotes {
		section , open_err := openField( tx , remotePurpose , one.Section )
		if open_err != nil {
			all , err = nil , open_err
			return
		}
		opened := *one
		opened.Section = section
		all = append( all , &opened )
	}
	sort.SliceStable( all , func( i int , j int ) bool {
		if order := compareTimes( all[ i ].CreatedAt , all[ j ].CreatedAt ); order != 0 { return order < 0 }
		return all[ i ].Name < all[ j ].Name
	})
	return
}

// SaveRemote adds one, or changes the one of this name when is_new is not set.
func SaveRemote( tx *db.Tx , name string , section string , root string , is_new bool ) ( err error ) {
	key := []byte( lowerKey( name ) )
	known , err := getRecord[ SavedRemote ]( tx , db.BucketRemotes , key )
	if err != nil { return }
	if is_new && known != nil {
		err = conflictField( "name" , "there is a remote of this name already" )
		return
	}
	if is_new {
		all , list_err := listRecords[ SavedRemote ]( tx , db.BucketRemotes )
		if list_err != nil {
			err = list_err
			return
		}
		if len( all ) >= MostRemotes {
			err = refusal.Conflict( "at most %d remotes can be added" , MostRemotes )
			return
		}
	}
	if is_new == false && known == nil {
		err = refusal.NotFound( "no such remote" )
		return
	}
	var created_at *time.Time
	if known != nil { created_at = known.CreatedAt }
	if created_at == nil { created_at = timePointer( nowUTC() ) }
	sealed , err := sealField( tx , remotePurpose , section )
	if err != nil { return }
	err = tx.Put( db.BucketRemotes , key , &SavedRemote{ Name: name , Section: sealed , Root: root , CreatedAt: created_at } )
	return
}

func RemoveRemote( tx *db.Tx , name string ) ( err error ) {
	key := []byte( lowerKey( name ) )
	known , err := getRecord[ SavedRemote ]( tx , db.BucketRemotes , key )
	if err != nil { return }
	if known == nil {
		err = refusal.NotFound( "no such remote" )
		return
	}
	err = tx.Delete( db.BucketRemotes , key )
	return
}

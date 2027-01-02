package models

import (
	json "encoding/json"
	slices "slices"
	strings "strings"

	db "resticbrowser/server/db"
	encryption "resticbrowser/server/encryption"
	refusal "resticbrowser/server/refusal"
	reposettings "resticbrowser/server/reposettings"
)

// How an account likes to look at the repos. What it never chose is empty,
// and the page then uses what restic.repos says.

const (
	mostViewRepos   = 200
	longestViewName = 64
	// noViewColumns is what columns has when every column is off, as an empty list is the usual ones.
	noViewColumns = "none"
	// viewSettingsPart is the name of the part of an account's data.
	viewSettingsPart = "view_settings"
)

// viewColumns are the columns of the tree and the list that can be switched off.
var viewColumns = []string{ "snapshots" , "versions" , "size" , "created" , "modified" , "first_seen" , "last_seen" , "repos" }

// ViewSettings is how an account looks at the repos. Its key is the account's id.
type ViewSettings struct {
	// Repos are the ones shown, by name. Empty means all of them.
	Repos []string `json:"repos"`
	// Layout is "" , "separate" to show one top folder for each repo, or
	// "merged" for one tree of them all.
	Layout string `json:"layout"`
	// View is "" or one of reposettings.Views.
	View string `json:"view"`
	// Paths is "" , "backup" to start at the folder that was backed up, or
	// "full" to start at the top of the disk.
	Paths string `json:"paths"`
	// Missing is what to do with files that are not in the latest snapshot:
	// "" or one of reposettings.Missing.
	Missing string `json:"missing"`
	// Style is how the files are laid out: "" , "tree" to open folders in
	// place, "list" or "icons" to show one folder at a time.
	Style string `json:"style"`
	// Columns are the ones shown beside the name: snapshots, versions, size,
	// created, modified, first_seen, last_seen and repos, or only none. Empty
	// means the usual ones.
	Columns []string `json:"columns"`
}

// MarshalJSON writes the lists as lists, never null.
func ( settings ViewSettings ) MarshalJSON() ( raw []byte , err error ) {
	type plain ViewSettings
	settings.Repos = nonNil( settings.Repos )
	settings.Columns = nonNil( settings.Columns )
	raw , err = json.Marshal( plain( settings ) )
	return
}

// readViewSettings reads what another account's settings were written as. A
// field that is there must be of its own type and not null, and all but style
// and columns must be there, or the settings are not read.
func readViewSettings( raw json.RawMessage ) ( settings ViewSettings , ok bool ) {
	fields := map[ string ]json.RawMessage{}
	if json.Unmarshal( raw , &fields ) != nil { return }
	for _ , name := range []string{ "repos" , "layout" , "view" , "paths" , "missing" } {
		if _ , present := fields[ name ]; present == false { return }
	}
	for _ , name := range []string{ "repos" , "layout" , "view" , "paths" , "missing" , "style" , "columns" } {
		if string( fields[ name ] ) == "null" { return }
	}
	ok = json.Unmarshal( raw , &settings ) == nil
	return
}

func checkViewWord( field string , value string , words []string ) ( err error ) {
	if value == "" || slices.Contains( words , value ) { return }
	err = refusal.InvalidField( field , "%s must be one of %s" , field , strings.Join( words , ", " ) )
	return
}

func checkViewSettings( settings *ViewSettings ) ( err error ) {
	if err = checkViewWord( "layout" , settings.Layout , []string{ "separate" , "merged" } ); err != nil { return }
	if err = checkViewWord( "view" , settings.View , reposettings.Views ); err != nil { return }
	if err = checkViewWord( "paths" , settings.Paths , []string{ "backup" , "full" } ); err != nil { return }
	if err = checkViewWord( "missing" , settings.Missing , reposettings.Missing ); err != nil { return }
	if err = checkViewWord( "style" , settings.Style , []string{ "tree" , "list" , "icons" } ); err != nil { return }
	only_none := len( settings.Columns ) == 1 && settings.Columns[ 0 ] == noViewColumns
	fine := true
	for at , name := range settings.Columns {
		if slices.Contains( viewColumns , name ) == false || slices.Contains( settings.Columns[ :at ] , name ) { fine = false }
	}
	if only_none == false && fine == false {
		err = refusal.InvalidField( "columns" , "columns must be different ones of %s, or only %s" , strings.Join( viewColumns , ", " ) , noViewColumns )
		return
	}
	if len( settings.Repos ) > mostViewRepos {
		err = refusal.InvalidField( "repos" , "too many repos, or a name is too long" )
		return
	}
	for _ , name := range settings.Repos {
		if len( name ) > longestViewName {
			err = refusal.InvalidField( "repos" , "too many repos, or a name is too long" )
			return
		}
	}
	return
}

// GetViewSettings is an account's settings, empty when it never chose.
func GetViewSettings( tx *db.Tx , user_id uint64 ) ( settings ViewSettings , err error ) {
	found , err := getRecord[ ViewSettings ]( tx , db.BucketViewSettings , encryption.Uint64ToBytes( user_id ) )
	settings = ViewSettings{ Repos: []string{} , Columns: []string{} }
	if err == nil && found != nil { settings = *found }
	return
}

// SetViewSettings checks and keeps an account's settings.
func SetViewSettings( tx *db.Tx , user_id uint64 , settings *ViewSettings ) ( err error ) {
	if err = checkViewSettings( settings ); err != nil { return }
	user , err := getRecord[ User ]( tx , db.BucketUsers , encryption.Uint64ToBytes( user_id ) )
	if err != nil { return }
	if user == nil {
		err = refusal.NotFound( "no such user" )
		return
	}
	err = tx.Put( db.BucketViewSettings , encryption.Uint64ToBytes( user_id ) , settings )
	return
}

// init adds the part that says how these follow an account that is copied,
// moved or closed. It comes after the template's own.
func init() {
	RegisterUserData( UserData{
		Name: viewSettingsPart,
		Copy: copyViewSettings,
		NotMirrored: "each account keeps its own settings",
		Export: exportViewSettings,
		Import: importViewSettings,
		Left: leftViewSettings,
	})
}

// giveViewSettings gives settings only to an account with none of its own.
func giveViewSettings( tx *db.Tx , target *User , settings json.RawMessage , dry_run bool ) ( report PartReport , err error ) {
	if settings == nil { return }
	have , err := getRecord[ ViewSettings ]( tx , db.BucketViewSettings , encryption.Uint64ToBytes( target.ID ) )
	if err != nil { return }
	if have != nil {
		report.Skipped++
		return
	}
	read , ok := readViewSettings( settings )
	if ok == false {
		report.Skipped++
		return
	}
	if err = checkViewSettings( &read ); err != nil { return }
	if dry_run == false {
		if err = tx.Put( db.BucketViewSettings , encryption.Uint64ToBytes( target.ID ) , &read ); err != nil { return }
	}
	report.Copied++
	return
}

func copyViewSettings( tx *db.Tx , from *User , to *User , ids *IDMap , options CopyOptions ) ( report PartReport , err error ) {
	settings , err := getRecord[ ViewSettings ]( tx , db.BucketViewSettings , encryption.Uint64ToBytes( from.ID ) )
	if err != nil || settings == nil { return }
	raw , err := json.Marshal( settings )
	if err != nil { return }
	report , err = giveViewSettings( tx , to , raw , options.DryRun )
	return
}

func exportViewSettings( tx *db.Tx , user *User , out *PartWriter ) ( err error ) {
	settings , err := getRecord[ ViewSettings ]( tx , db.BucketViewSettings , encryption.Uint64ToBytes( user.ID ) )
	if err != nil || settings == nil { return }
	err = out.Write( settings )
	return
}

// importViewSettings reads the bundle's one line: the part has one record.
func importViewSettings( tx *db.Tx , user *User , in *PartReader , ids *IDMap , options CopyOptions ) ( report PartReport , err error ) {
	var line json.RawMessage
	if in.Next( &line ) == false { return }
	report , err = giveViewSettings( tx , user , line , options.DryRun )
	return
}

// leftViewSettings removes an account's settings when it moved away.
func leftViewSettings( tx *db.Tx , user *User ) ( err error ) {
	err = tx.Delete( db.BucketViewSettings , encryption.Uint64ToBytes( user.ID ) )
	return
}

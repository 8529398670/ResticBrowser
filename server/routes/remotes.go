package routes

import (
	errors "errors"
	fmt "fmt"
	fs "io/fs"
	os "os"
	sort "sort"
	strconv "strconv"
	strings "strings"
	syscall "syscall"
	unicode "unicode"

	fiber "github.com/gofiber/fiber/v3"

	apidoc "resticbrowser/server/apidoc"
	db "resticbrowser/server/db"
	logs "resticbrowser/server/logs"
	models "resticbrowser/server/models"
	refusals "resticbrowser/server/refusal"
	remote "resticbrowser/server/remote"
	remotes "resticbrowser/server/remotes"
	restic "resticbrowser/server/restic"
)

// The Remotes screen: folders on other computers and in clouds, reached with
// rclone. No answer here has a secret in it.

// remotesMostFolders is how many folders one answer names at most.
const remotesMostFolders = 1000

type remoteRow struct {
	Name    string `json:"name"`
	Kind    string `json:"kind" jsonschema_description:"Such as Samba or Google Drive."`
	Address string `json:"address" jsonschema_description:"Its server or bucket, when its settings name one."`
	Folder  string `json:"folder" jsonschema_description:"The folder on it that everything is below."`
	Added   bool   `json:"added" jsonschema_description:"Added in this app. The others are in the server's own rclone config."`
	Samba   bool   `json:"samba" jsonschema_description:"Its settings can be changed in the form for Samba shares."`
	User    string `json:"user" jsonschema_description:"Of a Samba share that was added here."`
	Domain  string `json:"domain"`
	Problem string `json:"problem" jsonschema_description:"Why it cannot be used. Empty when it can."`
}

type listRemotesReply struct {
	Remotes      []remoteRow `json:"remotes"`
	ServerConfig string      `json:"server_config" jsonschema_description:"Where the server's own rclone config is looked for: docker.rclone_dir. Empty when it is not."`
	Problem      string      `json:"problem" jsonschema_description:"What is wrong with that config as a whole."`
}

// listRemotes is the remotes: those in the server's rclone config, and those added here.
//
// @route("GET /api/owner/remotes", summary="The remotes",
//     tag="Backups", role=OWNER,
//     description="The remotes: those in the server's rclone config, and those added here.",
// )
func ( handlers *Handlers ) listRemotes( c fiber.Ctx , in *apidoc.None ) ( reply *listRemotesReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	all , problem , err := library.Remotes.All()
	if err != nil { return }
	reply = &listRemotesReply{ Remotes: []remoteRow{} , ServerConfig: handlers.cfg().Docker.RcloneDir , Problem: problem }
	for _ , one := range all {
		row := remoteRow{ Name: one.Name , Kind: one.Kind , Address: one.Address , Folder: one.Root , Added: one.IsAdded , Problem: one.Problem }
		if one.IsAdded {
			if own , added_err := library.Remotes.Added( one.Name ); added_err == nil && own.Get( "type" ) == "smb" {
				row.Samba , row.User , row.Domain = true , own.Get( "user" ) , own.Get( "domain" )
			}
		}
		reply.Remotes = append( reply.Remotes , row )
	}
	return
}

type saveSambaRequest struct {
	Name     string  `json:"name" jsonschema:"minLength=1,maxLength=60" jsonschema_description:"What the remote is called here." error:"name must be 1 to 60 characters"`
	Server   string  `json:"server" jsonschema:"minLength=1,maxLength=250" jsonschema_description:"The name or address of the computer with the share." error:"server must be 1 to 250 characters"`
	Folder   string  `json:"folder,omitempty" jsonschema:"maxLength=1000,default=" jsonschema_description:"The share, and a folder on it if wanted: photos/2024. Empty shows every share." error:"folder must be at most 1000 characters"`
	User     string  `json:"user,omitempty" jsonschema:"maxLength=200,default=" jsonschema_description:"Empty for a guest." error:"user must be at most 200 characters"`
	Password *string `json:"password,omitempty" jsonschema:"maxLength=1000" jsonschema_description:"Kept encrypted, and never shown again. Left out of a change, it stays as it is." error:"password must be at most 1000 characters"`
	Domain   string  `json:"domain,omitempty" jsonschema:"maxLength=200,default=" error:"domain must be at most 200 characters"`
	Replace  bool    `json:"replace,omitempty" jsonschema:"default=false" jsonschema_description:"Change the one of this name, which was added here before."`
}

// isSambaHost says a character may be in the name or address of a computer.
func isSambaHost( each rune ) ( is_host bool ) {
	is_host = unicode.IsLetter( each ) || unicode.IsNumber( each ) || strings.ContainsRune( ".-_:%" , each )
	return
}

// saveSamba adds a Samba share, or changes one.
//
// @route("POST /api/owner/remotes/samba", summary="Add a Samba share",
//     tag="Backups", role=OWNER, errors=(404,409,503),
//     description="Add a Samba share, also called an SMB or Windows share, or change one.",
// )
func ( handlers *Handlers ) saveSamba( c fiber.Ctx , in *saveSambaRequest ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	rclone := library.Remotes
	name := strings.TrimSpace( in.Name )
	if remotes.IsName( name ) == false {
		err = refusals.InvalidField( "name" , "name may have letters, digits, spaces and _ - . + @, and starts with a letter or digit" )
		return
	}
	server := strings.TrimSpace( in.Server )
	for strings.HasPrefix( server , "smb:" ) { server = strings.TrimPrefix( server , "smb:" ) }
	server = strings.Trim( server , "/\\" )
	if server == "" || strings.IndexFunc( server , func( each rune ) bool { return isSambaHost( each ) == false } ) >= 0 {
		err = refusals.InvalidField( "server" , "server is the name or address of a computer, without a folder" )
		return
	}
	folder , clean_err := remotes.Clean( strings.ReplaceAll( in.Folder , "\\" , "/" ) )
	if clean_err != nil {
		err = refusals.InvalidField( "folder" , "that is no folder of a share" )
		return
	}
	var before *remotes.Section
	if in.Replace {
		found , added_err := rclone.Added( name )
		if added_err != nil {
			err = added_err
			return
		}
		before = &found
	}
	password := ""
	switch {
	case in.Password != nil && *in.Password != "":
		if password , err = rclone.Obscure( *in.Password ); err != nil { return }
	case before != nil && before.Get( "pass" ) != "" && before.Address() != server:
		// Another server must not get to see the password of this one.
		err = refusals.InvalidField( "password" , "enter the password again, as the server is another one" )
		return
	case before != nil:
		password = before.Get( "pass" )
	}
	section := remotes.Samba( name , server , strings.TrimSpace( in.User ) , password , strings.TrimSpace( in.Domain ) )
	if err = rclone.Save( []remotes.Section{ section } , folder , in.Replace == false ); err != nil { return }
	message := "remote added"
	if in.Replace { message = "remote changed" }
	handlers.audit( c , logs.KindAdmin , message , fiber.Map{ "remote": name , "server": server } )
	handlers.changed( restic.ImportsTopic )
	reply = &okReply{ Ok: true }
	return
}

type pasteRemotesRequest struct {
	Config  string `json:"config" jsonschema:"minLength=1,maxLength=100000" jsonschema_description:"One or more sections of an rclone.conf, each beginning with a name such as [photos]. It is kept encrypted, and never shown again." error:"config must be 1 to 100000 characters"`
	Replace bool   `json:"replace,omitempty" jsonschema:"default=false" jsonschema_description:"Change the ones of these names, which were added here before."`
}

// pasteRemotes adds remotes from the text of an rclone config.
//
// @route("POST /api/owner/remotes/paste", summary="Add remotes from an rclone config",
//     tag="Backups", role=OWNER, errors=(404,409),
//     description="Add remotes from the text of an rclone config. Settings that run programs or read files on the "
//         "server are refused.",
// )
func ( handlers *Handlers ) pasteRemotes( c fiber.Ctx , in *pasteRemotesRequest ) ( reply *okReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	sections , problem := remotes.ReadConfig( in.Config )
	if problem != "" {
		err = refusals.InvalidField( "config" , "%s" , problem )
		return
	}
	if len( sections ) == 0 {
		err = refusals.InvalidField( "config" , "there is no remote in it: one begins with its name, such as [photos]" )
		return
	}
	if err = library.Remotes.Save( sections , "" , in.Replace == false ); err != nil { return }
	names := []string{}
	for _ , one := range sections { names = append( names , one.Name ) }
	message := "remotes added"
	if in.Replace { message = "remotes changed" }
	handlers.audit( c , logs.KindAdmin , message , fiber.Map{ "remotes": names } )
	handlers.changed( restic.ImportsTopic )
	reply = &okReply{ Ok: true }
	return
}

type remoteNamePath struct {
	Name string `json:"name" path:"name"`
}

// removeRemote forgets a remote that was added here.
//
// @route("POST /api/owner/remotes/{name}/delete", summary="Remove a remote",
//     tag="Backups", role=OWNER, errors=(404,409),
//     description="Forget a remote that was added here. Nothing on it is touched.",
// )
func ( handlers *Handlers ) removeRemote( c fiber.Ctx , in *remoteNamePath ) ( reply *okReply , err error ) {
	if _ , err = handlers.library( c ); err != nil { return }
	err = handlers.control().Write( func( tx *db.Tx ) ( err error ) {
		if err = models.CheckImportRemoteFree( tx , in.Name ); err != nil { return }
		if err = models.CheckResticRepoRemoteFree( tx , in.Name ); err != nil { return }
		if err = models.CheckMoveRemoteFree( tx , in.Name ); err != nil { return }
		if err = models.CheckCloneRemoteFree( tx , in.Name ); err != nil { return }
		err = models.RemoveRemote( tx , in.Name )
		return
	})
	if err != nil { return }
	handlers.audit( c , logs.KindAdmin , "remote removed" , fiber.Map{ "remote": in.Name } )
	handlers.changed( restic.ImportsTopic )
	reply = &okReply{ Ok: true }
	return
}

type checkRemoteReply struct {
	Ok         bool    `json:"ok" jsonschema_description:"Its folder opened."`
	Problem    string  `json:"problem" jsonschema_description:"Why not."`
	TotalBytes *uint64 `json:"total_bytes" jsonschema_description:"Not every remote says how large it is."`
	FreeBytes  *uint64 `json:"free_bytes"`
}

// checkRemote connects to a remote, and asks how much room it has.
//
// @route("POST /api/owner/remotes/{name}/check", summary="Test a remote",
//     tag="Backups", role=OWNER, errors=(404,409,503),
//     description="Connect to a remote, and ask how much room it has.",
// )
func ( handlers *Handlers ) checkRemote( c fiber.Ctx , in *remoteNamePath ) ( reply *checkRemoteReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	if _ , list_err := library.Remotes.List( in.Name , "" ); list_err != nil {
		failed := remote.AsFailed( list_err )
		if failed == nil {
			err = list_err
			return
		}
		reply = &checkRemoteReply{ Ok: false , Problem: failed.Message }
		return
	}
	total , free , space_err := library.Remotes.Space( in.Name , "" )
	if space_err != nil { total , free = nil , nil }
	reply = &checkRemoteReply{ Ok: true , TotalBytes: total , FreeBytes: free }
	return
}

type listSourceFoldersRequest struct {
	Remote string `json:"remote,omitempty" query:"remote" jsonschema:"default=" jsonschema_description:"The remote to look on. Empty for the drives in the slots."`
	Path   string `json:"path,omitempty" query:"path" jsonschema:"maxLength=4000,default=" jsonschema_description:"The folder to look in. On a drive it begins with the slot: 1/Photos." error:"path is too long"`
}

type listSourceFoldersReply struct {
	Folders []string `json:"folders"`
	Files   uint64   `json:"files" jsonschema_description:"How many files are in it, not counting those in its folders."`
	Cut     bool     `json:"cut" jsonschema_description:"There are more folders than these."`
	Problem string   `json:"problem" jsonschema_description:"Why it does not open."`
}

// fileErrorText is what the system said of a file or folder that did not open,
// as Rust's std::io::Error words it. Not ok when err is no such error.
func fileErrorText( err error ) ( text string , ok bool ) {
	var path_err *fs.PathError
	var link_err *os.LinkError
	var call_err *os.SyscallError
	var number syscall.Errno
	if errors.As( err , &path_err ) == false && errors.As( err , &link_err ) == false && errors.As( err , &call_err ) == false && errors.As( err , &number ) == false { return }
	ok = true
	if errors.As( err , &number ) && number.Error() != "" {
		words := number.Error()
		text = strings.ToUpper( words[ :1 ] ) + words[ 1: ] + fmt.Sprintf( " (os error %d)" , int( number ) )
		return
	}
	text = err.Error()
	return
}

// listSourceFolders is what is in a folder that can be imported.
//
// @route("GET /api/owner/import-folders", summary="Folders that can be imported",
//     tag="Backups", role=OWNER, errors=(404,409,503),
//     description="What is in a folder that can be imported: on a remote, or on a drive in a slot.",
// )
func ( handlers *Handlers ) listSourceFolders( c fiber.Ctx , in *listSourceFoldersRequest ) ( reply *listSourceFoldersReply , err error ) {
	library , err := handlers.library( c )
	if err != nil { return }
	source , err := library.SourceAt( in.Remote , in.Path )
	if err != nil { return }
	folders , files := []string{} , uint64( 0 )
	var list_err error
	if source != nil {
		var items []restic.ImportItem
		if items , list_err = source.List( "" ); list_err == nil {
			for _ , item := range items {
				switch item.Kind {
				case restic.ImportFile:
					files++
				case restic.ImportFolder:
					folders = append( folders , item.Name )
				}
			}
		}
	} else {
		for _ , slot := range library.Drives().Slots { folders = append( folders , strconv.FormatUint( uint64( slot.Number ) , 10 ) ) }
	}
	if list_err != nil {
		problem := ""
		if failed := remote.AsFailed( list_err ); failed != nil {
			problem = failed.Message
		} else if text , is_file := fileErrorText( list_err ); is_file {
			problem = text
		} else {
			err = list_err
			return
		}
		reply = &listSourceFoldersReply{ Folders: []string{} , Problem: problem }
		return
	}
	if in.Path != "" || in.Remote != "" {
		sort.SliceStable( folders , func( one int , other int ) bool { return strings.ToLower( folders[ one ] ) < strings.ToLower( folders[ other ] ) } )
	}
	cut := len( folders ) > remotesMostFolders
	if cut { folders = folders[ :remotesMostFolders ] }
	reply = &listSourceFoldersReply{ Folders: folders , Files: files , Cut: cut }
	return
}

package remotes

import (
	sort "sort"
	strconv "strconv"
	strings "strings"
	unicode "unicode"
	utf8 "unicode/utf8"
)

// Reading rclone's config, and letting through only what is known to be
// harmless. Such a file can name programs to run and files to read, and it can
// come from a text box. So a remote is taken apart, each setting is looked at,
// and rclone gets a file written anew from what passed.

// Drive is the name of the kind of remote that can have two files of one name.
const Drive = "Google Drive"

type kindName struct {
	id   string
	name string
}

// kinds are the kinds of remotes that can be used, with their names.
var kinds = []kindName{
	{ "azureblob" , "Azure Blob Storage" },
	{ "azurefiles" , "Azure Files" },
	{ "b2" , "Backblaze B2" },
	{ "box" , "Box" },
	{ "drive" , Drive },
	{ "dropbox" , "Dropbox" },
	{ "filescom" , "Files.com" },
	{ "ftp" , "FTP" },
	{ "google cloud storage" , "Google Cloud Storage" },
	{ "google photos" , "Google Photos" },
	{ "hidrive" , "HiDrive" },
	{ "http" , "Web server" },
	{ "iclouddrive" , "iCloud Drive" },
	{ "internetarchive" , "Internet Archive" },
	{ "jottacloud" , "Jottacloud" },
	{ "koofr" , "Koofr" },
	{ "mailru" , "Mail.ru Cloud" },
	{ "mega" , "Mega" },
	{ "onedrive" , "OneDrive" },
	{ "opendrive" , "OpenDrive" },
	{ "pcloud" , "pCloud" },
	{ "pikpak" , "PikPak" },
	{ "protondrive" , "Proton Drive" },
	{ "putio" , "Put.io" },
	{ "quatrix" , "Quatrix" },
	{ "s3" , "S3" },
	{ "seafile" , "Seafile" },
	{ "sftp" , "SFTP" },
	{ "sharefile" , "ShareFile" },
	{ "smb" , "Samba" },
	{ "storj" , "Storj" },
	{ "swift" , "OpenStack Swift" },
	{ "webdav" , "WebDAV" },
	{ "yandex" , "Yandex Disk" },
	{ "zoho" , "Zoho WorkDrive" },
}

// wrappers only change how another remote is seen: the one in `remote`.
var wrappers = []kindName{ { "alias" , "Alias" } , { "chunker" , "Chunker" } , { "crypt" , "Crypt" } }

// renewedOnce are the kinds whose sign-in works once, and rclone then writes
// down the next. With a file that is only read, that would lock the owner of
// the file out.
var renewedOnce = []string{ "box" , "jottacloud" }

// unsafeKeys are settings that run a program, or read a file or the environment here.
var unsafeKeys = []string{
	"auth_redirect" , "client_certificate_path" , "config_profile" , "env_auth" , "kerberos_ccache",
	"profile" , "ssh" , "unix_socket" , "use_msi",
}

// Section is one remote of an rclone config.
type Section struct {
	Name     string
	Settings map[ string ]string
}

// Get is a setting, or empty when there is none.
func ( section *Section ) Get( key string ) ( value string ) {
	value = section.Settings[ key ]
	return
}

// Kind is what the remote is, in words. Empty when it cannot be used.
func ( section *Section ) Kind() ( kind string ) {
	id := section.Get( "type" )
	for _ , each := range kinds {
		if each.id == id { kind = each.name ; return }
	}
	for _ , each := range wrappers {
		if each.id == id { kind = each.name ; return }
	}
	return
}

// Address is where it is, as far as its settings say. Never a secret.
func ( section *Section ) Address() ( address string ) {
	for _ , key := range []string{ "host" , "url" , "endpoint" , "remote" } {
		if value := section.Get( key ) ; value != "" { address = value ; break }
	}
	// A web address can have a password in it.
	scheme , rest , has_scheme := strings.Cut( address , "://" )
	switch {
	case has_scheme:
		if at := strings.LastIndex( rest , "@" ) ; at >= 0 { rest = rest[ at + 1 : ] }
		address = scheme + "://" + rest
	case address != "" && address == section.Get( "host" ) && section.Get( "port" ) != "":
		address = address + ":" + section.Get( "port" )
	}
	return
}

// Write is the section as rclone's config file has it.
func ( section *Section ) Write() ( text string ) {
	var lines strings.Builder
	for _ , key := range section.keys() {
		lines.WriteString( key + " = " + section.Settings[ key ] + "\n" )
	}
	text = "[" + section.Name + "]\n" + lines.String() + "\n"
	return
}

// keys are the settings' names in order, as a sorted map has them.
func ( section *Section ) keys() ( keys []string ) {
	keys = make( []string , 0 , len( section.Settings ) )
	for key := range section.Settings { keys = append( keys , key ) }
	sort.Strings( keys )
	return
}

// Equal says the two have the same name and settings.
func ( section *Section ) Equal( other *Section ) ( same bool ) {
	if section.Name != other.Name || len( section.Settings ) != len( other.Settings ) { return }
	for key , value := range section.Settings {
		if found , ok := other.Settings[ key ] ; ok == false || found != value { return }
	}
	same = true
	return
}

// inner is the remote it only changes the look of. Nil when it is no wrapper.
func ( section *Section ) inner() ( name *string ) {
	is_wrapper := false
	for _ , each := range wrappers {
		if each.id == section.Get( "type" ) { is_wrapper = true }
	}
	if is_wrapper == false { return }
	found := ""
	if before , _ , ok := strings.Cut( section.Get( "remote" ) , ":" ) ; ok { found = before }
	name = &found
	return
}

// Problem is why it cannot be used, looked at by itself. Empty when it can.
func ( section *Section ) Problem( is_read_only bool ) ( problem string ) {
	kind := section.Get( "type" )
	if section.Kind() == "" {
		if kind == "" { problem = "it has no type" } else { problem = "remotes of type " + kind + " cannot be used here" }
		return
	}
	if is_read_only {
		for _ , each := range renewedOnce {
			if each == kind {
				problem = "its sign-in is renewed at every use, which this app cannot write back to the server's file: add it here with a sign-in of its own"
				return
			}
		}
	}
	for _ , key := range section.keys() {
		value := section.Settings[ key ]
		is_off := value == "" || value == "false"
		runs := strings.Contains( key , "command" ) || strings.HasSuffix( key , "_file" )
		for _ , each := range unsafeKeys {
			if each == key { runs = true }
		}
		if runs && is_off == false {
			problem = "it uses " + key + ", which reads files or runs programs on the server"
			return
		}
		if isPlain( value ) == false {
			problem = "the value of " + key + " is written in a way that is not read here"
			return
		}
	}
	return
}

// isPlain says rclone's reader of the file takes the value as text: it takes
// quotes, `%(name)s` and a mark at the end of a line for more than text.
func isPlain( value string ) ( plain bool ) {
	if strings.HasPrefix( value , "\"" ) || strings.HasPrefix( value , "`" ) || strings.HasPrefix( value , "'" ) { return }
	if strings.HasSuffix( value , "\\" ) || strings.Contains( value , "%(" ) { return }
	for _ , char := range value {
		if unicode.IsControl( char ) { return }
	}
	plain = true
	return
}

// isAlphanumeric is Rust's char::is_alphanumeric.
func isAlphanumeric( char rune ) ( is bool ) {
	is = unicode.IsLetter( char ) || unicode.IsNumber( char ) || unicode.Is( unicode.Other_Alphabetic , char )
	return
}

// IsName says it is a name that is never taken for something else where
// rclone reads one.
func IsName( name string ) ( is bool ) {
	count := utf8.RuneCountInString( name )
	if count < 1 || count > 60 { return }
	for _ , char := range name {
		if isAlphanumeric( char ) == false && strings.ContainsRune( " _-.+@" , char ) == false { return }
	}
	first , _ := utf8.DecodeRuneInString( name )
	is = isAlphanumeric( first ) && strings.HasSuffix( name , " " ) == false && name != "DEFAULT"
	return
}

// ReadConfig is the remotes in a config file. An error says what is wrong with
// it as a whole.
func ReadConfig( text string ) ( all []Section , problem string ) {
	all = []Section{}
	wrong := func( at int , what string ) string { return "line " + strconv.Itoa( at + 1 ) + ": " + what }
	lines := strings.Split( text , "\n" )
	// Rust's lines() has no empty last line.
	if len( lines ) > 0 && lines[ len( lines ) - 1 ] == "" { lines = lines[ : len( lines ) - 1 ] }
	for at , line := range lines {
		line = strings.TrimSpace( strings.TrimSuffix( line , "\r" ) )
		if strings.HasPrefix( line , "RCLONE_ENCRYPT" ) {
			return nil , "the rclone config is locked with a password, so it cannot be read here"
		}
		if line == "" || line[ 0 ] == '#' || line[ 0 ] == ';' { continue }
		if strings.HasPrefix( line , "[" ) && strings.HasSuffix( line , "]" ) {
			name := strings.TrimSpace( line[ 1 : len( line ) - 1 ] )
			if IsName( name ) == false { return nil , wrong( at , "that is no name for a remote" ) }
			for _ , one := range all {
				if one.Name == name { return nil , wrong( at , "there are two remotes of this name" ) }
			}
			all = append( all , Section{ Name: name , Settings: map[ string ]string{} } )
			continue
		}
		cut := strings.IndexAny( line , "=:" )
		if cut < 0 { return nil , wrong( at , "that is no setting" ) }
		key , value := strings.TrimSpace( line[ : cut ] ) , strings.TrimSpace( line[ cut + 1 : ] )
		if key == "" { return nil , wrong( at , "that is no setting of a remote" ) }
		for index := 0; index < len( key ); index++ {
			each := key[ index ]
			if ( each >= 'a' && each <= 'z' || each >= '0' && each <= '9' || each == '_' ) == false {
				return nil , wrong( at , "that is no setting of a remote" )
			}
		}
		if len( all ) == 0 { return nil , wrong( at , "a remote begins with its name, such as [photos]" ) }
		last := &all[ len( all ) - 1 ]
		if _ , there := last.Settings[ key ] ; there { return nil , wrong( at , "this setting is there twice" ) }
		last.Settings[ key ] = value
	}
	return
}

// Placed is a section with a flag about where it came from. For Problems it
// says the file the remote came from is only read; elsewhere, that it is the
// server's own.
type Placed struct {
	Section Section
	Flag    bool
}

// Problems is what is wrong with each of these remotes, by name. The ones that
// are not in it can be used. The flag of each says so of the file a remote came
// from, if that is only read.
func Problems( all []Placed ) ( wrong map[ string ]string ) {
	wrong = map[ string ]string{}
	for _ , one := range all {
		if problem := one.Section.Problem( one.Flag ) ; problem != "" { wrong[ one.Section.Name ] = problem }
	}
	// A wrapper is as good as what it wraps, however deep.
	good := map[ string ]bool{}
	for index := range all {
		one := &all[ index ].Section
		_ , is_wrong := wrong[ one.Name ]
		if one.inner() == nil && is_wrong == false { good[ one.Name ] = true }
	}
	for {
		more := []string{}
		for index := range all {
			one := &all[ index ].Section
			_ , is_wrong := wrong[ one.Name ]
			if good[ one.Name ] || is_wrong { continue }
			if inner := one.inner() ; inner != nil && good[ *inner ] { more = append( more , one.Name ) }
		}
		if len( more ) == 0 { break }
		for _ , name := range more { good[ name ] = true }
	}
	for _ , one := range all {
		if good[ one.Section.Name ] { continue }
		if _ , is_wrong := wrong[ one.Section.Name ] ; is_wrong == false {
			wrong[ one.Section.Name ] = "the remote it wraps is not there or cannot be used"
		}
	}
	return
}

// Samba is the section of a Samba share. The host can have a port: `nas:4450`.
func Samba( name string , host string , user string , obscured string , domain string ) ( section Section ) {
	port := ""
	// More than one : is an address of IPv6.
	if at := strings.LastIndex( host , ":" ) ; at >= 0 && strings.Contains( host[ : at ] , ":" ) == false {
		host , port = host[ : at ] , host[ at + 1 : ]
	}
	section = Section{ Name: name , Settings: map[ string ]string{} }
	for _ , pair := range [][2]string{ { "type" , "smb" } , { "host" , host } , { "port" , port } , { "user" , user } , { "pass" , obscured } , { "domain" , domain } } {
		if pair[ 1 ] != "" { section.Settings[ pair[ 0 ] ] = pair[ 1 ] }
	}
	return
}

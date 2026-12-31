//! Reads rclone's config, and lets through only what is known to be harmless.
//!
//! Such a file can name programs to run and files to read, and it can come from
//! a text box. So a remote is taken apart, each setting is looked at, and
//! rclone gets a file written anew from what passed.

use std::collections::{ BTreeMap , BTreeSet };

pub const DRIVE: &str = "Google Drive";

/// The kinds of remotes that can be used, with their names.
const KINDS: &[ ( &str , &str ) ] = &[
	( "azureblob" , "Azure Blob Storage" ),
	( "azurefiles" , "Azure Files" ),
	( "b2" , "Backblaze B2" ),
	( "box" , "Box" ),
	( "drive" , DRIVE ),
	( "dropbox" , "Dropbox" ),
	( "filescom" , "Files.com" ),
	( "ftp" , "FTP" ),
	( "google cloud storage" , "Google Cloud Storage" ),
	( "google photos" , "Google Photos" ),
	( "hidrive" , "HiDrive" ),
	( "http" , "Web server" ),
	( "iclouddrive" , "iCloud Drive" ),
	( "internetarchive" , "Internet Archive" ),
	( "jottacloud" , "Jottacloud" ),
	( "koofr" , "Koofr" ),
	( "mailru" , "Mail.ru Cloud" ),
	( "mega" , "Mega" ),
	( "onedrive" , "OneDrive" ),
	( "opendrive" , "OpenDrive" ),
	( "pcloud" , "pCloud" ),
	( "pikpak" , "PikPak" ),
	( "protondrive" , "Proton Drive" ),
	( "putio" , "Put.io" ),
	( "quatrix" , "Quatrix" ),
	( "s3" , "S3" ),
	( "seafile" , "Seafile" ),
	( "sftp" , "SFTP" ),
	( "sharefile" , "ShareFile" ),
	( "smb" , "Samba" ),
	( "storj" , "Storj" ),
	( "swift" , "OpenStack Swift" ),
	( "webdav" , "WebDAV" ),
	( "yandex" , "Yandex Disk" ),
	( "zoho" , "Zoho WorkDrive" ),
];
/// These only change how another remote is seen: the one in `remote`.
const WRAPPERS: &[ ( &str , &str ) ] = &[ ( "alias" , "Alias" ) , ( "chunker" , "Chunker" ) , ( "crypt" , "Crypt" ) ];
/// Each sign-in of theirs works once, and rclone then writes down the next. With
/// a file that is only read, that would lock the owner of the file out.
const RENEWED_ONCE: &[ &str ] = &[ "box" , "jottacloud" ];
/// Settings that run a program, or read a file or the environment here.
const UNSAFE_KEYS: &[ &str ] = &[
	"auth_redirect" , "client_certificate_path" , "config_profile" , "env_auth" , "kerberos_ccache",
	"profile" , "ssh" , "unix_socket" , "use_msi",
];

#[derive( Debug , Clone , Default , PartialEq , Eq )]
pub struct Section {
	pub name: String,
	pub settings: BTreeMap<String , String>,
}

impl Section {
	pub fn get( &self , key: &str ) -> &str {
		self.settings.get( key ).map_or( "" , String::as_str )
	}

	/// What the remote is, in words.
	pub fn kind( &self ) -> &'static str {
		let kind = self.get( "type" );
		KINDS.iter().chain( WRAPPERS ).find( |( id , _ )| *id == kind ).map_or( "" , |( _ , name )| name )
	}

	/// Where it is, as far as its settings say. Never a secret.
	pub fn address( &self ) -> String {
		let named = [ "host" , "url" , "endpoint" , "remote" ].map( |key| self.get( key ) );
		let address = named.into_iter().find( |value| !value.is_empty() ).unwrap_or_default();
		// A web address can have a password in it.
		match address.split_once( "://" ) {
			Some( ( scheme , rest ) ) => format!( "{scheme}://{}" , rest.rsplit_once( '@' ).map_or( rest , |( _ , host )| host ) ),
			None if !address.is_empty() && address == self.get( "host" ) && !self.get( "port" ).is_empty() => format!( "{address}:{}" , self.get( "port" ) ),
			None => address.to_string(),
		}
	}

	pub fn write( &self ) -> String {
		let lines = self.settings.iter().map( |( key , value )| format!( "{key} = {value}\n" ) );
		format!( "[{}]\n{}\n" , self.name , lines.collect::<String>() )
	}

	/// The remote it only changes the look of.
	fn inner( &self ) -> Option<&str> {
		let is_wrapper = WRAPPERS.iter().any( |( id , _ )| *id == self.get( "type" ) );
		is_wrapper.then( || self.get( "remote" ).split_once( ':' ).map_or( "" , |( name , _ )| name ) )
	}

	/// Why it cannot be used, looked at by itself.
	pub fn problem( &self , is_read_only: bool ) -> Option<String> {
		let kind = self.get( "type" );
		if self.kind().is_empty() {
			return Some( if kind.is_empty() { "it has no type".into() } else { format!( "remotes of type {kind} cannot be used here" ) } );
		}
		if is_read_only && RENEWED_ONCE.contains( &kind ) {
			return Some( "its sign-in is renewed at every use, which this app cannot write back to the server's file: add it here with a sign-in of its own".into() );
		}
		for ( key , value ) in &self.settings {
			let is_off = value.is_empty() || value == "false";
			let runs = key.contains( "command" ) || key.ends_with( "_file" ) || UNSAFE_KEYS.contains( &key.as_str() );
			if runs && !is_off {
				return Some( format!( "it uses {key}, which reads files or runs programs on the server" ) );
			}
			if !is_plain( value ) {
				return Some( format!( "the value of {key} is written in a way that is not read here" ) );
			}
		}
		None
	}
}

/// rclone's reader of the file takes quotes, `%(name)s` and a mark at the end of
/// a line for more than text.
fn is_plain( value: &str ) -> bool {
	!value.starts_with( [ '"' , '`' , '\'' ] ) && !value.ends_with( '\\' ) && !value.contains( "%(" ) && !value.contains( char::is_control )
}

/// A name that is never taken for something else where rclone reads one.
pub fn is_name( name: &str ) -> bool {
	let is_fine = |each: char| each.is_alphanumeric() || " _-.+@".contains( each );
	( 1..=60 ).contains( &name.chars().count() )
		&& name.chars().all( is_fine )
		&& name.starts_with( char::is_alphanumeric )
		&& !name.ends_with( ' ' )
		&& name != "DEFAULT"
}

/// The remotes in a config file. An error says what is wrong with it as a whole.
pub fn read( text: &str ) -> Result<Vec<Section> , String> {
	let mut all: Vec<Section> = Vec::new();
	for ( at , line ) in text.lines().enumerate() {
		let line = line.trim();
		if line.starts_with( "RCLONE_ENCRYPT" ) {
			return Err( "the rclone config is locked with a password, so it cannot be read here".into() );
		}
		if line.is_empty() || line.starts_with( [ '#' , ';' ] ) {
			continue;
		}
		let wrong = |what: &str| format!( "line {}: {what}" , at + 1 );
		if let Some( name ) = line.strip_prefix( '[' ).and_then( |rest| rest.strip_suffix( ']' ) ) {
			let name = name.trim();
			if !is_name( name ) {
				return Err( wrong( "that is no name for a remote" ) );
			}
			if all.iter().any( |one| one.name == name ) {
				return Err( wrong( "there are two remotes of this name" ) );
			}
			all.push( Section { name: name.to_string() , settings: BTreeMap::new() } );
			continue;
		}
		let ( key , value ) = line.split_once( [ '=' , ':' ] ).ok_or_else( || wrong( "that is no setting" ) )?;
		let ( key , value ) = ( key.trim() , value.trim() );
		if key.is_empty() || !key.bytes().all( |byte| byte.is_ascii_lowercase() || byte.is_ascii_digit() || byte == b'_' ) {
			return Err( wrong( "that is no setting of a remote" ) );
		}
		let section = all.last_mut().ok_or_else( || wrong( "a remote begins with its name, such as [photos]" ) )?;
		if section.settings.insert( key.to_string() , value.to_string() ).is_some() {
			return Err( wrong( "this setting is there twice" ) );
		}
	}
	Ok( all )
}

/// What is wrong with each of these remotes, by name. The ones that are not in
/// it can be used. `is_read_only` says so of the file a remote came from.
pub fn problems( all: &[ ( Section , bool ) ] ) -> BTreeMap<String , String> {
	let mut wrong: BTreeMap<String , String> = BTreeMap::new();
	for ( one , is_read_only ) in all {
		if let Some( problem ) = one.problem( *is_read_only ) {
			wrong.insert( one.name.clone() , problem );
		}
	}
	// A wrapper is as good as what it wraps, however deep.
	let mut good: BTreeSet<&str> =
		all.iter().filter( |( one , _ )| one.inner().is_none() && !wrong.contains_key( &one.name ) ).map( |( one , _ )| one.name.as_str() ).collect();
	loop {
		let more: Vec<&str> = all
			.iter()
			.filter( |( one , _ )| !good.contains( one.name.as_str() ) && !wrong.contains_key( &one.name ) )
			.filter( |( one , _ )| one.inner().is_some_and( |inner| good.contains( inner ) ) )
			.map( |( one , _ )| one.name.as_str() )
			.collect();
		if more.is_empty() {
			break;
		}
		good.extend( more );
	}
	for ( one , _ ) in all {
		if !good.contains( one.name.as_str() ) {
			wrong.entry( one.name.clone() ).or_insert_with( || "the remote it wraps is not there or cannot be used".into() );
		}
	}
	wrong
}

#[cfg( test )]
mod tests {
	use super::*;

	fn problem_of( text: &str ) -> Option<String> {
		let all: Vec<( Section , bool )> = read( text ).unwrap().into_iter().map( |one| ( one , false ) ).collect();
		problems( &all ).remove( &all[ 0 ].0.name )
	}

	#[test]
	fn a_config_is_read_and_written() {
		let text = "# mine\n[gdrive]\ntype = drive\nscope=drive\ntoken = {\"access_token\":\"a=b:c\"}\nteam_drive = \n\n[nas]\ntype = smb\nhost = 10.0.0.2\n";
		let all = read( text ).unwrap();
		assert_eq!( all.len() , 2 );
		assert_eq!( all[ 0 ].get( "token" ) , "{\"access_token\":\"a=b:c\"}" );
		assert_eq!( ( all[ 1 ].kind() , all[ 1 ].address().as_str() ) , ( "Samba" , "10.0.0.2" ) );
		let again: String = all.iter().map( Section::write ).collect();
		assert_eq!( read( &again ).unwrap() , all );
		assert_eq!( problem_of( text ) , None );
		assert!( read( "# Encrypted rclone configuration File\n\nRCLONE_ENCRYPT_V0:\nabc" ).is_err() );
		for text in [ "type = smb" , "[a]\nb" , "[a:b]" , "[-a]" , "[a]\n[a]" , "[a]\nA.b = 1" , "[a]\nglobal.x = 1" , "[a]\nx = 1\nx = 2" , "[DEFAULT]" ] {
			assert!( read( text ).is_err() , "{text}" );
		}
	}

	#[test]
	fn what_runs_programs_or_reads_files_is_refused() {
		for text in [
			"[a]\ntype = local",
			"[a]\ntype = memory",
			"[a]\ntype = union\nupstreams = /etc",
			"[a]\nhost = b",
			"[a]\ntype = sftp\nssh = touch x",
			"[a]\ntype = sftp\nssh : touch x = y",
			"[a]\ntype = sftp\nserver_command = x",
			"[a]\ntype = sftp\nkey_file = ~/.ssh/id",
			"[a]\ntype = webdav\nbearer_token_command = x",
			"[a]\ntype = drive\nservice_account_file = /etc/x",
			"[a]\ntype = s3\nenv_auth = true",
			"[a]\ntype = alias\nremote = /etc",
			"[a]\ntype = alias\nremote = :local:/etc",
			"[a]\ntype = alias\nremote = b:x",
			"[a]\ntype = crypt\nremote = b,type=local:x\n[b]\ntype = smb",
			"[a]\ntype = crypt\nremote = a:x",
			"[a]\ntype = crypt\nremote = b:x\n[b]\ntype = local",
			"[a]\ntype = smb\nhost = \"x",
			"[a]\ntype = smb\nhost = %(pass)s",
			"[a]\ntype = smb\nhost = x\\",
		] {
			assert!( problem_of( text ).is_some() , "{text}" );
		}
		for text in [
			"[a]\ntype = s3\nenv_auth = false\nendpoint = x",
			"[a]\ntype = crypt\nremote = b:x\npassword = y\n[b]\ntype = alias\nremote = c:\n[c]\ntype = smb",
			"[a]\ntype = dropbox\nshared_files = true",
		] {
			assert_eq!( problem_of( text ) , None , "{text}" );
		}
		let owned = read( "[a]\ntype = box" ).unwrap().remove( 0 );
		assert!( owned.problem( true ).is_some() && owned.problem( false ).is_none() );
	}

	#[test]
	fn an_address_shows_no_password() {
		let one = read( "[a]\ntype = webdav\nurl = https://me:secret@cloud.test/dav" ).unwrap().remove( 0 );
		assert_eq!( one.address() , "https://cloud.test/dav" );
	}
}

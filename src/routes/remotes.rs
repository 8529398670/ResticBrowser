//! The Remotes screen: folders on other computers and in clouds, reached with
//! rclone. No answer here has a secret in it.

use macros::{ route , schema };
use serde_json::json;

use super::restic::library;
use crate::errors::{ Result , invalid_field };
use crate::http::Ctx;
use crate::logs::Kind;
use crate::models::{ clones , imports , moves , remotes as saved , restic_repos };
use crate::remotes::{ self , Failed , config };
use crate::restic::importing::{ Kind as What , TOPIC };

/// How many folders one answer names at most.
const MOST_FOLDERS: usize = 1000;

#[schema]
pub struct RemoteRow {
	pub name: String,
	/// Such as Samba or Google Drive.
	pub kind: String,
	/// Its server or bucket, when its settings name one.
	pub address: String,
	/// The folder on it that everything is below.
	pub folder: String,
	/// Added in this app. The others are in the server's own rclone config.
	pub added: bool,
	/// Its settings can be changed in the form for Samba shares.
	pub samba: bool,
	/// Of a Samba share that was added here.
	pub user: String,
	pub domain: String,
	/// Why it cannot be used. Empty when it can.
	pub problem: String,
}

#[schema]
pub struct ListRemotesOut {
	pub remotes: Vec<RemoteRow>,
	/// Where the server's own rclone config is looked for: docker.rclone_dir. Empty when it is not.
	pub server_config: String,
	/// What is wrong with that config as a whole.
	pub problem: String,
}

/// The remotes: those in the server's rclone config, and those added here.
#[route(
	"GET /api/owner/remotes",
	summary = "The remotes",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
)]
fn list_remotes( c: &Ctx ) -> Result<ListRemotesOut> {
	let remotes = &library( c )?.remotes;
	let ( all , problem ) = remotes.all()?;
	let rows = all.into_iter().map( |one| {
		let own = one.is_added.then( || remotes.added( &one.name ).ok() ).flatten().filter( |own| own.get( "type" ) == "smb" );
		let of = |key: &str| own.as_ref().map( |own| own.get( key ).to_string() ).unwrap_or_default();
		RemoteRow {
			samba: own.is_some(),
			user: of( "user" ),
			domain: of( "domain" ),
			name: one.name,
			kind: one.kind,
			address: one.address,
			folder: one.root,
			added: one.is_added,
			problem: one.problem,
		}
	});
	Ok( ListRemotesOut { remotes: rows.collect() , server_config: c.app.config().docker.rclone_dir.clone() , problem } )
}

#[schema]
pub struct RemoteChangedOut {
	pub ok: bool,
}

fn changed( c: &Ctx ) -> Result<RemoteChangedOut> {
	c.app.changes.publish_everywhere( TOPIC );
	Ok( RemoteChangedOut { ok: true } )
}

#[schema]
pub struct SaveSambaIn {
	/// What the remote is called here.
	#[field( min_length = 1 , max_length = 60 , error = "name must be 1 to 60 characters" )]
	pub name: String,
	/// The name or address of the computer with the share.
	#[field( min_length = 1 , max_length = 250 , error = "server must be 1 to 250 characters" )]
	pub server: String,
	/// The share, and a folder on it if wanted: photos/2024. Empty shows every share.
	#[field( default = "" , max_length = 1000 , error = "folder must be at most 1000 characters" )]
	pub folder: String,
	/// Empty for a guest.
	#[field( default = "" , max_length = 200 , error = "user must be at most 200 characters" )]
	pub user: String,
	/// Kept encrypted, and never shown again. Left out of a change, it stays as it is.
	#[field( omit , max_length = 1000 , error = "password must be at most 1000 characters" )]
	pub password: Option<String>,
	#[field( default = "" , max_length = 200 , error = "domain must be at most 200 characters" )]
	pub domain: String,
	/// Change the one of this name, which was added here before.
	#[field( default = false )]
	pub replace: bool,
}

/// Add a Samba share, also called an SMB or Windows share, or change one.
#[route(
	"POST /api/owner/remotes/samba",
	summary = "Add a Samba share",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 , 503 ],
)]
fn save_samba( c: &Ctx , input: SaveSambaIn ) -> Result<RemoteChangedOut> {
	let remotes = &library( c )?.remotes;
	let name = input.name.trim();
	if !config::is_name( name ) {
		return Err( invalid_field( "name" , "name may have letters, digits, spaces and _ - . + @, and starts with a letter or digit" ).into() );
	}
	let server = input.server.trim().trim_start_matches( "smb:" ).trim_matches( [ '/' , '\\' ] );
	let is_host = |each: char| each.is_alphanumeric() || ".-_:%".contains( each );
	if server.is_empty() || !server.chars().all( is_host ) {
		return Err( invalid_field( "server" , "server is the name or address of a computer, without a folder" ).into() );
	}
	let folder = remotes::clean( &input.folder.replace( '\\' , "/" ) ).map_err( |_| invalid_field( "folder" , "that is no folder of a share" ) )?;
	let before = if input.replace { Some( remotes.added( name )? ) } else { None };
	let password = match ( input.password.as_deref().filter( |text| !text.is_empty() ) , &before ) {
		( Some( password ) , _ ) => remotes.obscure( password )?,
		// Another server must not get to see the password of this one.
		( None , Some( before ) ) if !before.get( "pass" ).is_empty() && before.address() != server => {
			return Err( invalid_field( "password" , "enter the password again, as the server is another one" ).into() );
		}
		( None , Some( before ) ) => before.get( "pass" ).to_string(),
		( None , None ) => String::new(),
	};
	let section = remotes::samba( name , server , input.user.trim() , &password , input.domain.trim() );
	remotes.save( &[ section ] , &folder , !input.replace )?;
	c.audit( Kind::Admin , if input.replace { "remote changed" } else { "remote added" } , json!( { "remote": name , "server": server } ) );
	changed( c )
}

#[schema]
pub struct PasteRemotesIn {
	/// One or more sections of an rclone.conf, each beginning with a name such as [photos]. It is kept
	/// encrypted, and never shown again.
	#[field( min_length = 1 , max_length = 100000 , error = "config must be 1 to 100000 characters" )]
	pub config: String,
	/// Change the ones of these names, which were added here before.
	#[field( default = false )]
	pub replace: bool,
}

/// Add remotes from the text of an rclone config. Settings that run programs or read files on the
/// server are refused.
#[route(
	"POST /api/owner/remotes/paste",
	summary = "Add remotes from an rclone config",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 ],
)]
fn paste_remotes( c: &Ctx , input: PasteRemotesIn ) -> Result<RemoteChangedOut> {
	let sections = config::read( &input.config ).map_err( |problem| invalid_field( "config" , problem ) )?;
	if sections.is_empty() {
		return Err( invalid_field( "config" , "there is no remote in it: one begins with its name, such as [photos]" ).into() );
	}
	library( c )?.remotes.save( &sections , "" , !input.replace )?;
	let names: Vec<&str> = sections.iter().map( |one| one.name.as_str() ).collect();
	c.audit( Kind::Admin , if input.replace { "remotes changed" } else { "remotes added" } , json!( { "remotes": names } ) );
	changed( c )
}

#[schema]
pub struct RemoteIn {
	#[field( path )]
	pub name: String,
}

/// Forget a remote that was added here. Nothing on it is touched.
#[route(
	"POST /api/owner/remotes/{name}/delete",
	summary = "Remove a remote",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 ],
)]
fn remove_remote( c: &Ctx , input: RemoteIn ) -> Result<RemoteChangedOut> {
	c.app.instances.control().store.write( |tx| {
		imports::check_remote_free( tx , &input.name )?;
		restic_repos::check_remote_free( tx , &input.name )?;
		moves::check_remote_free( tx , &input.name )?;
		clones::check_remote_free( tx , &input.name )?;
		saved::remove( tx , &input.name )
	})?;
	c.audit( Kind::Admin , "remote removed" , json!( { "remote": input.name } ) );
	changed( c )
}

#[schema]
pub struct CheckRemoteOut {
	/// Its folder opened.
	pub ok: bool,
	/// Why not.
	pub problem: String,
	/// Not every remote says how large it is.
	pub total_bytes: Option<u64>,
	pub free_bytes: Option<u64>,
}

/// Connect to a remote, and ask how much room it has.
#[route(
	"POST /api/owner/remotes/{name}/check",
	summary = "Test a remote",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 , 503 ],
)]
fn check_remote( c: &Ctx , input: RemoteIn ) -> Result<CheckRemoteOut> {
	let remotes = &library( c )?.remotes;
	if let Err( err ) = remotes.list( &input.name , "" ) {
		let failed = err.downcast::<Failed>()?;
		return Ok( CheckRemoteOut { ok: false , problem: failed.message , total_bytes: None , free_bytes: None } );
	}
	let ( total_bytes , free_bytes ) = remotes.space( &input.name , "" ).unwrap_or_default();
	Ok( CheckRemoteOut { ok: true , problem: String::new() , total_bytes , free_bytes } )
}

#[schema]
pub struct ListSourceFoldersIn {
	/// The remote to look on. Empty for the drives in the slots.
	#[field( query , default = "" )]
	pub remote: String,
	/// The folder to look in. On a drive it begins with the slot: 1/Photos.
	#[field( query , default = "" , max_length = 4000 , error = "path is too long" )]
	pub path: String,
}

#[schema]
pub struct ListSourceFoldersOut {
	pub folders: Vec<String>,
	/// How many files are in it, not counting those in its folders.
	pub files: u64,
	/// There are more folders than these.
	pub cut: bool,
	/// Why it does not open.
	pub problem: String,
}

/// What is in a folder that can be imported: on a remote, or on a drive in a slot.
#[route(
	"GET /api/owner/import-folders",
	summary = "Folders that can be imported",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 , 503 ],
)]
fn list_source_folders( c: &Ctx , input: ListSourceFoldersIn ) -> Result<ListSourceFoldersOut> {
	let library = library( c )?;
	let listed = match library.source_at( &input.remote , &input.path )? {
		Some( source ) => source.list( "" ).map( |items| {
			let files = items.iter().filter( |item| item.kind == What::File ).count() as u64;
			( items.into_iter().filter( |item| item.kind == What::Folder ).map( |item| item.name ).collect::<Vec<_>>() , files )
		}),
		None => Ok( ( library.drives().slots.iter().map( |slot| slot.number.to_string() ).collect() , 0 ) ),
	};
	let ( mut folders , files ) = match listed {
		Ok( listed ) => listed,
		Err( err ) => {
			let problem = match err.downcast::<Failed>() {
				Ok( failed ) => failed.message,
				Err( err ) => err.downcast::<std::io::Error>()?.to_string(),
			};
			return Ok( ListSourceFoldersOut { folders: Vec::new() , files: 0 , cut: false , problem } );
		}
	};
	if !input.path.is_empty() || !input.remote.is_empty() {
		folders.sort_by_key( |name| name.to_lowercase() );
	}
	let cut = folders.len() > MOST_FOLDERS;
	folders.truncate( MOST_FOLDERS );
	Ok( ListSourceFoldersOut { folders , files , cut , problem: String::new() } )
}

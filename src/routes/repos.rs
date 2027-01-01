//! Repos on the Repos screen: adding the ones on the drives in the slots,
//! making a new one, and reconstruction maps.

use std::sync::Arc;

use axum::http::header;
use macros::{ route , schema };
use serde_json::json;

use super::paging::Page;
use super::restic::library;
use crate::backup::pipe;
use crate::encryption;
use crate::disk;
use crate::errors::{ Result , conflict , unavailable };
use crate::http::{ Ctx , Response };
use crate::logs::Kind;
use crate::models::clones;
use crate::models::files::content_disposition;
use crate::restic::bays::{ Bay , BayDrive };
use crate::restic::library::{ FreshRepo , Library , NewRepo , Repo };
use crate::restic::map::{ self , Kept };
use crate::restic::places::{ self , Drive , Place };
use crate::restic::slots;
use crate::time::Time;

/// Reads a repo's snapshots on a thread of its own. How it went shows in the
/// list of repos.
pub( super ) fn scan( c: &Ctx , repo: Arc<Repo> ) {
	let app = c.app.clone();
	std::thread::spawn( move || {
		let _ = app.restic.refresh( &repo , &|| app.repos_changed() );
	});
}

/// Where something is on the server. Empty is not known.
#[schema]
pub struct Location {
	/// Null for a repo listed in config.yaml, and for a remote.
	pub slot: Option<u32>,
	/// The remote it is on, or the name of the linked server. Empty for a drive.
	pub remote: String,
	/// The ID of the linked server it is on. Empty when it is not on one.
	pub server: String,
	/// The whole path on the server. On a remote, its name and the folder there: nas:backups/photos.
	pub path: String,
	/// The partition, such as /dev/sdb2.
	pub device: String,
	/// The name the drive was given.
	pub label: String,
	pub model: String,
	/// usb, nvme, sata, sd, virtual, remote or server.
	pub connection: String,
	pub filesystem: String,
	pub total_bytes: Option<u64>,
	pub free_bytes: Option<u64>,
}

impl Location {
	pub fn new( slot: Option<u32> , path: String , drive: Drive , folder: Option<&std::path::Path> ) -> Location {
		let space = folder.and_then( disk::space );
		Location {
			slot,
			remote: String::new(),
			server: String::new(),
			path,
			device: drive.device,
			label: drive.label,
			model: drive.model,
			connection: drive.connection,
			filesystem: drive.filesystem,
			total_bytes: space.map( |space| space.total_bytes ),
			free_bytes: space.map( |space| space.free_bytes ),
		}
	}

	/// On a remote, with its size and free space as far as they are known.
	fn far( remote: &str , folder: &str , ( total , free ): ( Option<u64> , Option<u64> ) ) -> Location {
		let drive = Drive { label: remote.to_string() , connection: "remote".into() , ..Drive::default() };
		let at = Location::new( None , format!( "{remote}:{folder}" ) , drive , None );
		Location { remote: remote.to_string() , total_bytes: total , free_bytes: free , ..at }
	}

	/// A place something is to go to, or was.
	pub fn at( library: &Library , place: &Place ) -> Location {
		if !place.remote.is_empty() {
			return Location::far( &place.remote , &place.path , ( None , None ) );
		}
		let slot = place.path.split( '/' ).next().and_then( |slot| slot.parse().ok() );
		Location::new( slot , library.on_host( &place.path ) , place.drive.clone() , None )
	}

	/// Where a repo is, or was last.
	pub fn of( library: &Library , repo: &Repo ) -> Location {
		if let Some( far ) = repo.far() {
			let at = Location::far( &far.remote_name() , &far.folder , far.space() );
			return match far.remote.strip_prefix( crate::links::PREFIX ) {
				Some( server ) => Location { server: server.to_string() , connection: "server".into() , ..at },
				None => at,
			};
		}
		let ( slot , path ) = library.place_of( repo );
		Location::new( slot , path , repo.drive() , repo.folder().as_ref().and_then( |files| files.folder() ) )
	}
}

#[schema]
pub struct DriveSlot {
	pub number: u32,
	pub location: Location,
	/// The drive is mounted so that this app could write to it. It only does for repos that accept
	/// backups, but read-only is safer.
	pub writable: bool,
	/// A new repo can be made on it.
	pub takes_repos: bool,
	pub free_bytes: Option<u64>,
}

#[schema]
pub struct DriveRepo {
	pub slot: u32,
	/// Below the slots folder, such as 1/backups/photos.
	pub path: String,
	/// The whole path on the server.
	pub full_path: String,
	/// What it takes on the drive. Null while it was not counted yet.
	pub stored_bytes: Option<u64>,
	/// The name it was added under, if it was.
	pub added_as: Option<String>,
	/// It is not that repo, but the copy a move left at its old place.
	pub old_copy: bool,
	/// It is a clone that is kept up to date (GET /api/owner/clones).
	pub is_clone: bool,
}

#[schema]
pub struct ListDrivesOut {
	/// docker.slots_dir is set.
	pub enabled: bool,
	/// How many slots there are, the empty ones included.
	pub count: u32,
	/// The slots with something in them.
	pub slots: Vec<DriveSlot>,
	pub repos: Vec<DriveRepo>,
	/// There were too many folders to look in all of them.
	pub cut: bool,
	/// The bays of the drive enclosure, when restic.bays lists them.
	pub bays: Vec<BayRow>,
}

/// One bay of a drive enclosure.
#[schema]
pub struct BayRow {
	pub number: u32,
	/// offline, empty, not_mounted, not_answering or ok.
	pub status: String,
	/// Megabits a second.
	pub usb_speed: Option<u64>,
	pub drive: Option<BayDriveRow>,
	/// Its name on the server now, such as sdb.
	pub device: String,
	/// The name the bay always has, such as /dev/bay/1. Empty without a udev rule for it.
	pub fixed_device: String,
	/// gpt or dos. Empty is no partition table.
	pub table: String,
	/// Bytes in a sector, as computers see it.
	pub sector_bytes: Option<u64>,
	/// Bytes in a sector, as the drive has it.
	pub own_sector_bytes: Option<u64>,
	pub parts: Vec<BayPartRow>,
	/// Turns a minute.
	pub rpm: Option<u64>,
	/// server or desktop. Empty is not known.
	pub kind: String,
	/// CMR or SMR. Empty is not known.
	pub recording: String,
	/// The slots its drive is in.
	pub slots: Vec<u32>,
	/// The last drive that was in it.
	pub last_drive: Option<BayDriveRow>,
	pub last_seen: Option<Time>,
}

/// A partition of a drive in a bay, or the whole drive when it has none.
#[schema]
pub struct BayPartRow {
	pub device: String,
	pub label: String,
	pub bytes: u64,
	pub filesystem: String,
	/// The slots it is in.
	pub slots: Vec<u32>,
}

#[schema]
pub struct BayDriveRow {
	pub model: String,
	pub serial: String,
	pub bytes: u64,
}

impl BayDriveRow {
	fn of( drive: BayDrive ) -> BayDriveRow {
		BayDriveRow { model: drive.model , serial: drive.serial , bytes: drive.bytes }
	}
}

fn bay_row( bay: Bay ) -> BayRow {
	let ( last_drive , last_seen ) = bay.last_seen.map( |last| ( BayDriveRow::of( last.drive ) , last.at ) ).unzip();
	BayRow {
		number: bay.number,
		status: bay.status.name().into(),
		usb_speed: bay.usb_speed,
		drive: bay.drive.map( BayDriveRow::of ),
		device: bay.device,
		fixed_device: bay.fixed_device,
		table: bay.table,
		sector_bytes: bay.sectors.map( |( seen , _ )| seen ),
		own_sector_bytes: bay.sectors.map( |( _ , own )| own ),
		parts: bay
			.parts
			.into_iter()
			.map( |part| BayPartRow { device: part.device , label: part.label , bytes: part.bytes , filesystem: part.filesystem , slots: part.slots } )
			.collect(),
		rpm: bay.rpm,
		kind: bay.kind.into(),
		recording: bay.recording.into(),
		slots: bay.slots,
		last_drive,
		last_seen,
	}
}

/// The drives in the slots, and the restic repos found on them.
#[route(
	"GET /api/owner/drives",
	summary = "Drives and the repos on them",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
)]
fn list_drives( c: &Ctx ) -> Result<ListDrivesOut> {
	let library = library( c )?;
	let drives = library.drives();
	let clones = c.app.instances.control().store.read( clones::list )?;
	let is_clone = |path: &str| library.slots().map( |slots| Place::at( slots , path ) ).is_some_and( |place| clones.iter().any( |one| one.to.is( &place ) ) );
	let known = library.repos();
	let added = |fingerprint: &str| {
		let mut added = known.iter().filter( |repo| repo.is_added() );
		added.find( |repo| repo.fingerprint().as_deref() == Some( fingerprint ) )
	};
	Ok( ListDrivesOut {
		enabled: library.has_slots(),
		count: slots::COUNT,
		slots: drives
			.slots
			.iter()
			.map( |slot| DriveSlot {
				number: slot.number,
				location: {
					let folder = library.slots().map( |slots| slots.join( slot.number.to_string() ) );
					let drive = folder.as_deref().and_then( places::drive_of ).unwrap_or_default();
					Location::new( Some( slot.number ) , library.on_host( &slot.number.to_string() ) , drive , folder.as_deref() )
				},
				writable: slot.writable,
				takes_repos: slot.takes_repos,
				free_bytes: slot.free_bytes,
			})
			.collect(),
		repos: drives
			.repos
			.into_iter()
			.map( |found| {
				let own = added( &found.fingerprint );
				DriveRepo {
					slot: found.slot,
					added_as: own.map( |repo| repo.entry.name.clone() ),
					stored_bytes: library.sizes.of( &found.folder ),
					is_clone: is_clone( &found.path ),
					old_copy: own.is_some_and( |repo| repo.is_kept_copy( &found.folder ) ),
					full_path: library.on_host( &found.path ),
					path: found.path,
				}
			})
			.collect(),
		cut: drives.cut,
		bays: library.bays.look( library.slots() ).into_iter().map( bay_row ).collect(),
	})
}

#[schema]
pub struct RepoChangedOut {
	pub ok: bool,
}

#[schema]
pub struct AddRepoIn {
	/// 1 to 40 letters, digits, - or _. No other repo may have it.
	#[field( max_length = 40 , error = "name must be 1 to 40 letters, digits, - or _, starting with a letter or digit" )]
	pub name: String,
	/// The remote it is on. Empty for a drive in a slot.
	#[field( default = "" )]
	pub remote: String,
	/// As GET /api/owner/drives gave it. On a remote, the repo's folder there.
	#[field( max_length = 4000 , error = "path is too long" )]
	pub path: String,
	/// The repo's password. It is tried first, and kept encrypted.
	#[field( max_length = 1000 , error = "password must be at most 1000 characters" )]
	pub password: String,
	/// The view shown until someone picks another.
	#[field( one_of = [ "merged" , "moved" , "newest" , "point" ] , default = "merged" )]
	pub view: String,
	#[field( one_of = [ "grey" , "hidden" ] , default = "grey" )]
	pub missing_files: String,
}

/// Add a restic repo that is on a drive in a slot, and start reading it.
#[route(
	"POST /api/owner/repos",
	summary = "Add a repo",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	status = 201,
	errors = [ 404 , 409 ],
)]
fn add_repo( c: &Ctx , input: AddRepoIn ) -> Result<RepoChangedOut> {
	let repo = library( c )?.add( &NewRepo {
		name: &input.name,
		remote: &input.remote,
		path: &input.path,
		password: &input.password,
		view: &input.view,
		missing_files: &input.missing_files,
	})?;
	c.audit( Kind::Admin , "repo added" , json!( { "repo": input.name , "path": input.path } ) );
	c.app.repos_changed();
	scan( c , repo );
	Ok( RepoChangedOut { ok: true } )
}

#[schema]
pub struct CreateRepoIn {
	/// 1 to 40 letters, digits, - or _. No other repo may have it. Its folder gets this name too.
	#[field( max_length = 40 , error = "name must be 1 to 40 letters, digits, - or _, starting with a letter or digit" )]
	pub name: String,
	/// The remote to make it on. Empty for a drive in a slot.
	#[field( default = "" )]
	pub remote: String,
	/// The slot of the drive to make it on, if it is not on a remote. The drive has to be mounted
	/// writable.
	#[field( minimum = 1 , maximum = 10 , default = 1 , error = "slot must be 1 to 10" )]
	pub slot: u32,
	/// The folder on the drive or remote to put it in, such as backups. Empty for the top of the drive.
	#[field( max_length = 400 , error = "folder is too long" , default = "" )]
	pub folder: String,
	/// The repo's password. Empty makes one.
	#[field( max_length = 1000 , error = "password must be at most 1000 characters" , default = "" )]
	pub password: String,
}

#[schema]
pub struct CreateRepoOut {
	/// Without it nobody can ever read the repo again. This is the only time it is shown.
	pub password: String,
}

/// Make a new, empty restic repo on a drive in a slot, for linked computers to back up to.
#[route(
	"POST /api/owner/repos/create",
	summary = "Make a new repo",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	status = 201,
	errors = [ 409 , 503 ],
)]
fn create_repo( c: &Ctx , input: CreateRepoIn ) -> Result<CreateRepoOut> {
	let password =
		if input.password.is_empty() { encryption::random_token::<24>() } else { input.password.clone() };
	let fresh =
		FreshRepo { name: &input.name , remote: &input.remote , slot: input.slot , folder: &input.folder , password: &password , accepts_backups: true };
	let repo = library( c )?.create( &fresh )?;
	c.audit( Kind::Admin , "repo made" , json!( { "repo": input.name , "path": repo.entry.path } ) );
	c.app.repos_changed();
	scan( c , repo );
	Ok( CreateRepoOut { password } )
}

#[schema]
pub struct AcceptBackupsIn {
	#[field( path )]
	pub name: String,
	pub accepts: bool,
}

/// Let linked computers add snapshots to an added repo, or no longer. They can never change or
/// remove what is in it.
#[route(
	"POST /api/owner/repos/{name}/accepts-backups",
	summary = "Let computers back up to a repo",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 , 503 ],
)]
fn accept_backups( c: &Ctx , input: AcceptBackupsIn ) -> Result<RepoChangedOut> {
	library( c )?.set_accepts_backups( &input.name , input.accepts )?;
	let what = if input.accepts { "repo accepts backups" } else { "repo no longer accepts backups" };
	c.audit( Kind::Admin , what , json!( { "repo": input.name } ) );
	c.app.repos_changed();
	Ok( RepoChangedOut { ok: true } )
}

#[schema]
pub struct SetRepoPasswordIn {
	#[field( path )]
	pub name: String,
	/// It is tried first, so the drive has to be connected.
	#[field( max_length = 1000 , error = "password must be at most 1000 characters" )]
	pub password: String,
}

/// Change the password this app opens an added repo with. The repo's own password stays as it is.
#[route(
	"POST /api/owner/repos/{name}/password",
	summary = "Change a repo's saved password",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 , 503 ],
)]
fn set_repo_password( c: &Ctx , input: SetRepoPasswordIn ) -> Result<RepoChangedOut> {
	let repo = library( c )?.set_password( &input.name , &input.password )?;
	c.audit( Kind::Admin , "repo password changed" , json!( { "repo": input.name } ) );
	scan( c , repo );
	Ok( RepoChangedOut { ok: true } )
}

#[schema]
pub struct RemoveRepoIn {
	#[field( path )]
	pub name: String,
}

/// Remove an added repo from this app, with its saved password and its index. Its maps stay, and the
/// repo itself is not touched.
#[route(
	"POST /api/owner/repos/{name}/delete",
	summary = "Remove a repo from this app",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 ],
)]
fn remove_repo( c: &Ctx , input: RemoveRepoIn ) -> Result<RepoChangedOut> {
	library( c )?.remove( &input.name )?;
	c.audit( Kind::Admin , "repo removed" , json!( { "repo": input.name } ) );
	c.app.repos_changed();
	Ok( RepoChangedOut { ok: true } )
}

/// A reconstruction map: the repo without the contents of its files.
#[schema]
pub struct MapRow {
	pub id: String,
	pub repo: String,
	pub made_at: Time,
	pub bytes: u64,
	pub files: u64,
	pub snapshots: u64,
}

impl From<Kept> for MapRow {
	fn from( kept: Kept ) -> MapRow {
		MapRow {
			id: kept.id,
			repo: kept.repo,
			made_at: kept.made_at,
			bytes: kept.facts.bytes,
			files: kept.facts.files,
			snapshots: kept.facts.snapshots,
		}
	}
}

#[schema]
pub struct ListMapsIn {
	#[field( flatten )]
	pub page: Page,
}

#[schema]
pub struct ListMapsOut {
	pub maps: Vec<MapRow>,
	pub next: Option<u64>,
	pub total: u64,
}

/// The reconstruction maps, newest first, those of removed repos included. A map is everything in a
/// repo but the contents of the files, still encrypted with the repo's password.
#[route(
	"GET /api/maps",
	summary = "The reconstruction maps",
	tag = "Backups",
	role = ADMIN,
	mcp = "list_repo_maps",
)]
fn list_maps( c: &Ctx , input: ListMapsIn ) -> Result<ListMapsOut> {
	let cut = input.page.cut( library( c )?.maps.list() );
	let maps = cut.rows.into_iter().map( MapRow::from ).collect();
	Ok( ListMapsOut { maps , next: cut.next , total: cut.total } )
}

#[schema]
pub struct MakeMapIn {
	pub repo: String,
}

#[schema]
pub struct MakeMapOut {
	pub ok: bool,
}

/// Make a reconstruction map of a repo now. It runs in the background; list_repos shows when it is
/// done. No new one is made when the repo has not changed since the last.
#[route(
	"POST /api/maps",
	summary = "Make a reconstruction map",
	tag = "Backups",
	role = ADMIN,
	status = 202,
	errors = [ 404 , 409 , 503 ],
	mcp = "make_repo_map",
)]
fn make_map( c: &Ctx , input: MakeMapIn ) -> Result<MakeMapOut> {
	let repo = library( c )?.get( &input.repo )?;
	if !repo.is_connected() {
		return Err( unavailable( "the drive with this repo is not connected" ).into() );
	}
	if repo.is_mapping() {
		return Err( conflict( "a map of this repo is being made now" ).into() );
	}
	c.audit( Kind::Admin , "reconstruction map asked for" , json!( { "repo": input.repo } ) );
	let app = c.app.clone();
	std::thread::spawn( move || {
		let keep = app.config().restic.maps_keep;
		let _ = app.restic.make_map( &repo , keep , &|| app.repos_changed() );
	});
	Ok( MakeMapOut { ok: true } )
}

#[schema]
pub struct DownloadMapIn {
	/// As GET /api/maps gave it.
	#[field( query )]
	pub id: String,
}

fn map_file( kept: &Kept ) -> String {
	format!( "{}-{}.map.tar" , kept.repo , kept.made_at.stamp() )
}

/// A reconstruction map as a tar. Unpacked, it is a folder restic can list the files of.
#[route(
	"GET /api/maps/download",
	summary = "Download a reconstruction map",
	tag = "Backups",
	role = ADMIN,
	reply_type = "application/x-tar",
	reply_description = "The map, always as an attachment",
	errors = [ 404 ],
	mcp = "repo_map_download_url",
	call = map_address,
	mcp_title = "Where to download a reconstruction map",
	mcp_description = "The address of one reconstruction map as a tar. GET it over HTTP with the same Authorization: Bearer header this MCP connection uses; the bytes do not come through MCP.",
)]
fn download_map( c: &Ctx , input: DownloadMapIn ) -> Result<Response> {
	let ( kept , folder ) = library( c )?.maps.find( &input.id )?;
	let kind = "application/x-tar";
	let response = if c.method == "HEAD" {
		Response::new( 200 ).header( header::CONTENT_TYPE , kind )
	} else {
		c.audit( Kind::Admin , "downloaded a reconstruction map" , json!( { "map": kept.id } ) );
		Response::reader( kind , pipe::produce( move |sink| map::pack( &folder , sink ) ) )
	};
	Ok( response
		.header( header::CONTENT_DISPOSITION , content_disposition( &map_file( &kept ) ) )
		.header( header::CACHE_CONTROL , "private, no-store" )
		.header( header::VARY , "Cookie, Authorization" ) )
}

fn map_address( c: &Ctx , input: DownloadMapIn ) -> Result<serde_json::Value> {
	let ( kept , _ ) = library( c )?.maps.find( &input.id )?;
	let mut query = url::form_urlencoded::Serializer::new( String::new() );
	query.append_pair( "id" , &kept.id );
	let url = format!( "{}/api/maps/download?{}" , c.base_url() , query.finish() );
	Ok( json!( { "file": map_file( &kept ) , "bytes": kept.facts.bytes , "url": url } ) )
}

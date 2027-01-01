//! What the repos hold. Nothing here writes to a repo.

use std::io::Read;
use std::sync::Arc;

use axum::http::{ HeaderName , header };
use macros::{ route , schema };
use serde_json::json;

use super::paging::{ Page , SortKey , sort_rows };
use super::repos::{ Location , MapRow };
use crate::errors::{ Result , code , conflict , forbidden , invalid_field , not_found , refuse , unavailable };
use crate::http::{ Ctx , Response };
use crate::index::query::{ self , Ask , Copy , Difference , Paths , Row , Source , VersionRow , View };
use crate::index::{ Index , Kind as Is , latest };
use crate::jobs::{ RunError , builtin };
use crate::logs::Kind;
use crate::models::files::content_disposition;
use crate::models::view_settings::{ self , ViewSettings };
use crate::restic::library::{ Library , Repo };
use crate::restic::runner::{ Archive , Dump , Wanted };
use crate::security::guards::hidden;
use crate::time::Time;

/// How much of a text file a preview shows.
const TEXT_SHOWN: usize = 1 << 20;

/// The repos, for a caller who may see them: an account of the first instance,
/// or of one `restic.instances` lists. Someone looking through a view link sees
/// an account's screen, not everything that was ever backed up.
pub( super ) fn library( c: &Ctx ) -> Result<&Library> {
	if c.actor()?.is_viewing() {
		return Err( forbidden( code::VIEW_ONLY , "a view link does not show backups" ).into() );
	}
	let scope = c.scope()?;
	let config = c.config();
	let is_allowed = if config.restic.instances.is_empty() {
		c.app.instances.list().first().is_some_and( |first| first.iid == scope.id )
	} else {
		config.restic.instances.contains( &scope.id )
	};
	if scope.is_control() || !is_allowed {
		return Err( hidden().into() );
	}
	Ok( &c.app.restic )
}

fn index( repo: &Repo ) -> Result<&Arc<Index>> {
	repo.index.as_ref().ok_or_else( || unavailable( "this repo's index could not be opened" ).into() )
}

/// The named repos, or all of them.
fn sources( c: &Ctx , names: Option<&str> ) -> Result<Vec<Source>> {
	let library = library( c )?;
	let names: Vec<&str> =
		names.unwrap_or_default().split( ',' ).map( str::trim ).filter( |name| !name.is_empty() ).collect();
	let mut found = Vec::new();
	for repo in library.repos().iter() {
		if names.is_empty() || names.contains( &repo.entry.name.as_str() ) {
			// One index that does not open does not hide the other repos.
			match index( repo ) {
				Ok( index ) => found.push( Source { name: repo.entry.name.clone() , index: index.clone() } ),
				Err( err ) if !names.is_empty() => return Err( err ),
				Err( _ ) => {}
			}
		}
	}
	for name in names {
		library.get( name )?;
	}
	Ok( found )
}

/// `/` first, no `/` last, and nothing that is not a name between.
fn clean_path( path: Option<&str> ) -> Result<String> {
	let path = path.unwrap_or( "/" );
	let trimmed = path.trim_end_matches( '/' );
	let is_sound = path.starts_with( '/' )
		&& !path.contains( '\0' )
		&& trimmed.split( '/' ).skip( 1 ).all( |name| !matches!( name , "" | "." | ".." ) );
	if !is_sound {
		return Err( invalid_field( "path" , "path must start with / and be a whole path" ).into() );
	}
	Ok( if trimmed.is_empty() { "/".into() } else { trimmed.into() } )
}

fn ask( view: &str , paths: &str , at: Option<&str> , missing: &str ) -> Result<Ask> {
	let view = match view {
		"moved" => View::Moved,
		"newest" => View::Newest,
		"point" => View::Point,
		_ => View::Merged,
	};
	let at = match at.filter( |at| !at.is_empty() ) {
		Some( text ) => {
			Time::parse( text ).ok_or_else( || invalid_field( "at" , "at must be a time" ) )?.unix_millis()
		}
		None => i64::MAX,
	};
	Ok( Ask { view , paths: paths_of( paths ) , at , hide_missing: missing == "hidden" } )
}

fn paths_of( paths: &str ) -> Paths {
	if paths == "full" { Paths::Full } else { Paths::Backup }
}

#[schema]
pub struct RepoRow {
	pub name: String,
	/// The drive with the repo is there now. What was read before still shows when it is not, but
	/// nothing can be downloaded.
	pub connected: bool,
	pub scanning: bool,
	/// Folders the running scan has read so far.
	pub folders_read: u64,
	/// Why the last scan did not work.
	pub problem: Option<String>,
	pub snapshots: u64,
	/// Different file paths, in all snapshots together.
	pub files: u64,
	pub folders: u64,
	/// When the last scan that found something ended.
	pub scanned_at: Option<Time>,
	pub scan_seconds: u64,
	pub latest_snapshot: Option<Time>,
	/// The view shown until someone picks another.
	pub view: String,
	/// grey or hidden, until someone picks the other.
	pub missing_files: String,
	/// Added on the Repos screen, where it can be changed. The others are listed in config.yaml.
	pub added: bool,
	/// A reconstruction map of it is being made.
	pub mapping: bool,
	/// Why the last map was not made.
	pub map_problem: Option<String>,
	/// The newest reconstruction map.
	pub map: Option<MapRow>,
	/// Its drive is mounted so that this app could write to it.
	pub writable: bool,
	/// Linked computers may add snapshots to it.
	pub accepts_backups: bool,
	/// Where it is, or was last when it is not connected. Only admins are told.
	pub location: Option<Location>,
}

#[schema]
pub struct ListReposOut {
	pub repos: Vec<RepoRow>,
}

/// The restic repos, what is known of each, and how its scan is doing.
#[route( "GET /api/repos" , summary = "The restic repos" , tag = "Backups" , mcp = "list_repos" )]
fn list_repos( c: &Ctx ) -> Result<ListReposOut> {
	let library = library( c )?;
	let is_admin = c.actor()?.role.is_admin();
	let mut repos = Vec::new();
	for repo in library.repos().iter() {
		let ( mut snapshots , mut totals ) = ( Vec::new() , crate::index::Totals::default() );
		if let Some( index ) = &repo.index {
			( snapshots , totals ) = index.store.read( |tx| Ok( ( index.snapshots( tx )? , index.totals( tx )? ) ) )?;
		}
		snapshots.retain( |snapshot| snapshot.ready );
		repos.push( RepoRow {
			name: repo.entry.name.clone(),
			connected: repo.is_connected(),
			scanning: repo.is_scanning(),
			folders_read: repo.folders_read(),
			// For a remote: why it does not answer.
			problem: repo.problem().or_else( || repo.far().map( |far| far.problem() ).filter( |problem| !problem.is_empty() ) ),
			snapshots: snapshots.len() as u64,
			files: totals.files,
			folders: totals.folders,
			scanned_at: ( totals.scanned_at > 0 ).then( || query::time_of( totals.scanned_at * 1000 ) ),
			scan_seconds: totals.scan_seconds,
			latest_snapshot: snapshots.iter().map( |snapshot| snapshot.time ).max().map( query::time_of ),
			view: repo.entry.view.clone(),
			missing_files: repo.entry.missing_files.clone(),
			added: repo.is_added(),
			mapping: repo.is_mapping(),
			map_problem: repo.map_problem(),
			map: library.newest_map( repo ).map( MapRow::from ),
			writable: repo.is_writable(),
			accepts_backups: repo.accepts_backups(),
			location: is_admin.then( || Location::of( library , repo ) ),
		});
	}
	Ok( ListReposOut { repos } )
}

#[schema]
pub struct RefreshReposOut {
	pub ok: bool,
}

/// Look for new and forgotten snapshots now. It runs in the background; list_repos shows how far it
/// is.
#[route(
	"POST /api/refresh",
	summary = "Look for new snapshots",
	tag = "Backups",
	role = ADMIN,
	status = 202,
	errors = [ 409 ],
	mcp = "refresh_repos",
)]
fn refresh_repos( c: &Ctx ) -> Result<RefreshReposOut> {
	library( c )?;
	match c.app.jobs.run_now( builtin::REPOS ) {
		Ok( () ) => {}
		Err( RunError::Unknown ) => return Err( not_found( "not found" ).into() ),
		Err( RunError::Running ) => return Err( conflict( "a scan is already running" ).into() ),
	}
	c.audit( Kind::Admin , "looked for new snapshots" , json!( {} ) );
	Ok( RefreshReposOut { ok: true } )
}

#[schema]
pub struct SnapshotRow {
	pub repo: String,
	pub id: String,
	pub time: Time,
	pub host: String,
	pub user: String,
	pub tags: Vec<String>,
	/// The folders that were backed up, as restic recorded them.
	pub paths: Vec<String>,
	/// Where those folders are in the snapshot. Not the same as paths when restic was run on a
	/// relative path.
	pub tops: Vec<String>,
	/// No later snapshot has the same host and folders.
	pub latest: bool,
}

#[schema]
pub struct ListSnapshotsIn {
	/// Repo names with commas between them. Default all.
	#[field( query )]
	pub repos: Option<String>,
	#[field( flatten )]
	pub page: Page,
}

#[schema]
pub struct ListSnapshotsOut {
	pub snapshots: Vec<SnapshotRow>,
	pub next: Option<u64>,
	pub total: u64,
}

/// Every snapshot of the repos, newest first.
#[route( "GET /api/snapshots" , summary = "The snapshots" , tag = "Backups" , mcp = "list_snapshots" )]
fn list_snapshots( c: &Ctx , input: ListSnapshotsIn ) -> Result<ListSnapshotsOut> {
	let mut rows = Vec::new();
	for source in sources( c , input.repos.as_deref() )? {
		let snapshots = source.index.store.read( |tx| source.index.snapshots( tx ) )?;
		let current = latest( &snapshots , i64::MAX );
		rows.extend( snapshots.into_iter().filter( |snapshot| snapshot.ready ).map( |snapshot| SnapshotRow {
			repo: source.name.clone(),
			id: snapshot.id,
			time: query::time_of( snapshot.time ),
			host: snapshot.host,
			user: snapshot.user,
			tags: snapshot.tags,
			paths: snapshot.paths,
			tops: snapshot.tops.unwrap_or_default(),
			latest: current.contains( &snapshot.number ),
		}));
	}
	rows.sort_by( |a , b| ( b.time , &b.id ).cmp( &( a.time , &a.id ) ) );
	let cut = input.page.cut( rows );
	Ok( ListSnapshotsOut { snapshots: cut.rows , next: cut.next , total: cut.total } )
}

/// How the tree is looked at.
#[schema]
pub struct Look {
	/// Repo names with commas between them; more than one are shown as one tree. Default all.
	#[field( query )]
	pub repos: Option<String>,
	/// merged is every file that was in any snapshot, moved the same with moved files joined to
	/// where they are now, newest the newest version of everything, and point how it was at a time.
	#[field( query , one_of = [ "merged" , "moved" , "newest" , "point" ] , default = "merged" )]
	pub view: String,
	/// backup starts at the folder that was backed up, full at the top of the disk.
	#[field( query , one_of = [ "backup" , "full" ] , default = "backup" )]
	pub paths: String,
	/// For the view point: the moment to show, such as 2025-01-31T12:00:00Z.
	#[field( query )]
	pub at: Option<String>,
	/// Whether files that are not in the latest snapshot are left out (hidden) or marked (grey).
	#[field( query , one_of = [ "grey" , "hidden" ] , default = "grey" )]
	pub missing: String,
}

impl Look {
	fn ask( &self ) -> Result<Ask> {
		ask( &self.view , &self.paths , self.at.as_deref() , &self.missing )
	}
}

#[schema]
pub struct ListFolderIn {
	#[field( flatten )]
	pub look: Look,
	/// The folder to open. Default the top.
	#[field( query )]
	pub path: Option<String>,
	#[field( query , one_of = [ "name" , "size" , "created" , "modified" , "snapshots" , "versions" , "last_seen" ] , default = "name" )]
	pub sort: String,
	#[field( query , one_of = [ "asc" , "desc" ] , default = "asc" )]
	pub dir: String,
	#[field( flatten )]
	pub page: Page,
}

#[schema]
pub struct ListFolderOut {
	pub rows: Vec<Row>,
	pub next: Option<u64>,
	pub total: u64,
}

/// What a folder holds, looked at through all snapshots at once. Folders come first.
#[route( "GET /api/tree" , summary = "Open a folder" , tag = "Backups" , mcp = "list_backup_folder" )]
fn list_folder( c: &Ctx , input: ListFolderIn ) -> Result<ListFolderOut> {
	let sources = sources( c , input.look.repos.as_deref() )?;
	let path = clean_path( input.path.as_deref() )?;
	let mut rows = query::tree( &sources , &input.look.ask()? , &path )?;
	sort_rows( &mut rows , None , |row| SortKey::text( &row.name ) );
	if input.sort != "name" || input.dir == "desc" {
		sort_rows( &mut rows , Some( &input.dir ) , |row| match input.sort.as_str() {
			"size" => SortKey::Number( row.size as f64 ),
			"created" => SortKey::time( row.created ),
			"modified" => SortKey::time( row.modified ),
			"snapshots" => SortKey::Number( row.snapshots as f64 ),
			"versions" => SortKey::Number( row.versions as f64 ),
			"last_seen" => SortKey::time( Some( row.last_seen ) ),
			_ => SortKey::text( &row.name ),
		});
	}
	rows.sort_by_key( |row| row.kind != "folder" );
	let cut = input.page.cut( rows );
	Ok( ListFolderOut { rows: cut.rows , next: cut.next , total: cut.total } )
}

#[schema]
pub struct SearchBackupsIn {
	#[field( flatten )]
	pub look: Look,
	/// Every word has to be in the name. A word with a / in it is looked for in the whole path.
	#[field( query , max_length = 300 , error = "q must be at most 300 characters" )]
	pub q: String,
	#[field( flatten )]
	pub page: Page,
}

#[schema]
pub struct SearchBackupsOut {
	pub rows: Vec<Row>,
	pub next: Option<u64>,
	pub total: u64,
	/// There are more matches than the search looks for: use a longer word.
	pub more: bool,
}

/// Find files and folders by name, in all snapshots at once.
#[route( "GET /api/search" , summary = "Find files by name" , tag = "Backups" , mcp = "search_backups" )]
fn search_backups( c: &Ctx , input: SearchBackupsIn ) -> Result<SearchBackupsOut> {
	let sources = sources( c , input.look.repos.as_deref() )?;
	let ( rows , more ) = query::search( &sources , &input.look.ask()? , &input.q )?;
	let cut = input.page.cut( rows );
	Ok( SearchBackupsOut { rows: cut.rows , next: cut.next , total: cut.total , more } )
}

#[schema]
pub struct ListVersionsIn {
	#[field( flatten )]
	pub look: Look,
	/// The file or folder, as list_backup_folder or search_backups gave it.
	#[field( query )]
	pub path: String,
	/// Set for a folder.
	#[field( query )]
	pub folder: Option<bool>,
}

#[schema]
pub struct ListVersionsOut {
	/// Newest first.
	pub versions: Vec<VersionRow>,
	/// Where the file was before.
	pub moved_from: Vec<String>,
	/// Where the file is now.
	pub moved_to: Option<String>,
}

/// Every version of one file or folder, with the snapshots that hold each.
#[route( "GET /api/versions" , summary = "The versions of a file" , tag = "Backups" , mcp = "list_file_versions" )]
fn list_versions( c: &Ctx , input: ListVersionsIn ) -> Result<ListVersionsOut> {
	let sources = sources( c , input.look.repos.as_deref() )?;
	let path = clean_path( Some( &input.path ) )?;
	let found = query::versions( &sources , &input.look.ask()? , &path , input.folder == Some( true ) )?;
	Ok( ListVersionsOut {
		versions: found.versions,
		moved_from: found.moved_from,
		moved_to: found.moved_to,
	})
}

/// One file or folder in one snapshot.
#[schema]
pub struct Place {
	#[field( query )]
	pub repo: String,
	/// The snapshot's id, or at least the first 8 characters of it.
	#[field( query )]
	pub snapshot: String,
	/// The real path in the snapshot.
	#[field( query )]
	pub path: String,
}

/// Finds a place in the index, so restic is only ever asked for what is there.
fn locate( c: &Ctx , place: &Place ) -> Result<( Arc<Repo> , query::Located )> {
	let repo = library( c )?.get( &place.repo )?;
	let path = clean_path( Some( &place.path ) )?;
	let found = query::locate( index( &repo )? , &place.snapshot , &path )?;
	Ok( ( repo , found ) )
}

fn dump( c: &Ctx , repo: &Repo , found: &query::Located , archive: Option<Archive> ) -> Result<Dump> {
	let folder =
		repo.folder().ok_or_else( || unavailable( "the drive with this repo is not connected" ) )?;
	c.app.restic.runner.dump( &Wanted {
		repo: &folder,
		password: &repo.password(),
		snapshot: &found.snapshot.id,
		path: &found.path,
		archive,
	})
}

#[schema]
pub struct FindCopiesIn {
	#[field( flatten )]
	pub place: Place,
}

#[schema]
pub struct FindCopiesOut {
	pub copies: Vec<Copy>,
}

/// Where else a file's content is, in any repo.
#[route( "GET /api/copies" , summary = "Other copies of a file" , tag = "Backups" , mcp = "find_copies" )]
fn find_copies( c: &Ctx , input: FindCopiesIn ) -> Result<FindCopiesOut> {
	let ( repo , found ) = locate( c , &input.place )?;
	Ok( FindCopiesOut { copies: query::copies( &sources( c , None )? , &found , &repo.entry.name )? } )
}

#[schema]
pub struct DownloadBackupIn {
	#[field( flatten )]
	pub place: Place,
	/// How to pack a folder.
	#[field( query , one_of = [ "zip" , "tar" ] , default = "zip" )]
	pub archive: String,
}

/// The file's bytes as they were in that snapshot, or a folder as an archive.
#[route(
	"GET /api/download",
	summary = "Download a file or a folder",
	tag = "Backups",
	reply_type = "application/octet-stream",
	reply_description = "The file, always as an attachment",
	errors = [ 503 ],
	mcp = "backup_download_url",
	call = download_address,
	mcp_title = "Where to download a file from a backup",
	mcp_description = "The address of one file, or of a folder as an archive, in one snapshot. GET it over HTTP with the same Authorization: Bearer header this MCP connection uses; the bytes do not come through MCP.",
)]
fn download_backup( c: &Ctx , input: DownloadBackupIn ) -> Result<Response> {
	let ( repo , found ) = locate( c , &input.place )?;
	let archive = match ( found.version.kind , input.archive.as_str() ) {
		( Is::Folder , "tar" ) => Some( Archive::Tar ),
		( Is::Folder , _ ) => Some( Archive::Zip ),
		( Is::File , _ ) => None,
		_ => return Err( invalid_field( "path" , "only files and folders can be downloaded" ).into() ),
	};
	let kind = "application/octet-stream";
	let mut response = if c.method == "HEAD" {
		Response::new( 200 ).header( header::CONTENT_TYPE , kind )
	} else {
		let dump = dump( c , &repo , &found , archive )?;
		let detail = json!( {
			"repo": repo.entry.name , "snapshot": found.snapshot.id , "path": found.path,
			"size": found.version.size , "folder": archive.is_some(),
		});
		c.audit( Kind::Ui , "downloaded from a backup" , detail );
		Response::reader( kind , dump )
	};
	let mut name = found.path.rsplit( '/' ).next().unwrap_or( "backup" ).to_string();
	match archive {
		Some( archive ) => name = format!( "{name}.{}" , archive.extension() ),
		None => response = response.header( header::CONTENT_LENGTH , found.version.size.to_string() ),
	}
	Ok( response
		.header( header::CONTENT_DISPOSITION , content_disposition( &name ) )
		.header( header::CACHE_CONTROL , "private, no-store" )
		.header( header::VARY , "Cookie, Authorization" ) )
}

fn download_address( c: &Ctx , input: DownloadBackupIn ) -> Result<serde_json::Value> {
	let ( _ , found ) = locate( c , &input.place )?;
	let mut query = url::form_urlencoded::Serializer::new( String::new() );
	query
		.append_pair( "repo" , &input.place.repo )
		.append_pair( "snapshot" , &found.snapshot.id )
		.append_pair( "path" , &found.path )
		.append_pair( "archive" , &input.archive );
	let url = format!( "{}/api/download?{}" , c.base_url() , query.finish() );
	Ok( json!( { "path": found.path , "size": found.version.size , "url": url } ) )
}

#[schema]
pub struct PreviewBackupIn {
	#[field( flatten )]
	pub place: Place,
}

/// What a preview may be sent as. Everything else is shown as text, or not at
/// all: a backup can hold a web page or an SVG that runs scripts.
fn shown_as( path: &str ) -> Option<&'static str> {
	let ( _ , extension ) = path.rsplit( '/' ).next()?.rsplit_once( '.' )?;
	Some( match extension.to_ascii_lowercase().as_str() {
		"png" => "image/png",
		"jpg" | "jpeg" | "jfif" => "image/jpeg",
		"gif" => "image/gif",
		"webp" => "image/webp",
		"avif" => "image/avif",
		"bmp" => "image/bmp",
		"ico" => "image/x-icon",
		"pdf" => "application/pdf",
		_ => return None,
	})
}

/// A picture, a PDF, or the start of a text file. Answers 415 for a file that is none of these.
#[route(
	"GET /api/preview",
	summary = "Look at a file",
	tag = "Backups",
	reply_type = "application/octet-stream",
	reply_description = "The picture or PDF, or the first MiB of a text",
	errors = [ 413 , 503 ],
	mcp_http = "File bytes: MCP messages are JSON. backup_download_url says where to get them.",
)]
fn preview_backup( c: &Ctx , input: PreviewBackupIn ) -> Result<Response> {
	let ( repo , found ) = locate( c , &input.place )?;
	if found.version.kind != Is::File {
		return Err( refuse( 415 , "only files have a preview" ).into() );
	}
	let kind = shown_as( &found.path );
	let most = u64::try_from( c.config().restic.preview_max_mb ).unwrap_or( 0 ) << 20;
	if kind.is_some() && found.version.size > most {
		return Err( refuse( 413 , "this file is too large to preview" ).into() );
	}
	let response = if c.method == "HEAD" {
		Response::new( 200 ).header( header::CONTENT_TYPE , kind.unwrap_or( "text/plain; charset=utf-8" ) )
	} else if let Some( kind ) = kind {
		Response::reader( kind , dump( c , &repo , &found , None )? )
			.header( header::CONTENT_LENGTH , found.version.size.to_string() )
	} else {
		let mut bytes = Vec::new();
		let mut dump = dump( c , &repo , &found , None )?;
		( &mut dump ).take( TEXT_SHOWN as u64 + 1 ).read_to_end( &mut bytes )?;
		let is_cut = bytes.len() > TEXT_SHOWN;
		bytes.truncate( TEXT_SHOWN );
		let Some( text ) = as_text( bytes , is_cut ) else {
			return Err( refuse( 415 , "this kind of file has no preview" ).into() );
		};
		Response::bytes( 200 , "text/plain; charset=utf-8" , text )
	};
	Ok( response
		.header( header::CONTENT_DISPOSITION , "attachment" )
		.header( header::CONTENT_SECURITY_POLICY , "sandbox; default-src 'none'" )
		.header( header::CACHE_CONTROL , "private, no-store" )
		.header( header::VARY , "Cookie, Authorization" )
		.header( HeaderName::from_static( "x-robots-tag" ) , "noindex" ) )
}

/// The bytes as text, if they are text. A cut can end inside a character.
fn as_text( bytes: Vec<u8> , is_cut: bool ) -> Option<String> {
	if bytes.contains( &0 ) {
		return None;
	}
	match String::from_utf8( bytes ) {
		Ok( text ) => Some( text ),
		Err( err ) => {
			let end = err.utf8_error();
			let ( at , is_inside ) = ( end.valid_up_to() , end.error_len().is_none() );
			let bytes = err.into_bytes();
			if is_inside && is_cut {
				return Some( String::from_utf8_lossy( &bytes[ ..at ] ).into_owned() );
			}
			// Old text files are often Latin-1, where every byte is a letter.
			let odd = bytes.iter().filter( |byte| **byte < 32 && !matches!( byte , 9 | 10 | 12 | 13 | 27 ) ).count();
			( odd == 0 ).then( || bytes.iter().map( |byte| char::from( *byte ) ).collect() )
		}
	}
}

#[schema]
pub struct CompareSnapshotsIn {
	/// The repo of the first snapshot.
	#[field( query )]
	pub repo: String,
	#[field( query )]
	pub snapshot: String,
	/// The repo of the second snapshot. Default the same.
	#[field( query )]
	pub with_repo: Option<String>,
	#[field( query )]
	pub with_snapshot: String,
	/// The folder to compare. Default the top.
	#[field( query )]
	pub path: Option<String>,
	/// As in list_backup_folder. With backup, folders backed up from different places line up by name.
	#[field( query , one_of = [ "backup" , "full" ] , default = "backup" )]
	pub paths: String,
	#[field( flatten )]
	pub page: Page,
}

#[schema]
pub struct CompareSnapshotsOut {
	pub rows: Vec<Difference>,
	pub next: Option<u64>,
	pub total: u64,
}

/// What differs between two snapshots in one folder. A folder is listed as changed when anything
/// below it differs: open it to see what.
#[route( "GET /api/compare" , summary = "Compare two snapshots" , tag = "Backups" , mcp = "compare_snapshots" )]
fn compare_snapshots( c: &Ctx , input: CompareSnapshotsIn ) -> Result<CompareSnapshotsOut> {
	let library = library( c )?;
	let side = |name: &str , id: &str| -> Result<( Source , u32 )> {
		let repo = library.get( name )?;
		let index = index( &repo )?.clone();
		let number = query::snapshot( &index , id )?.number;
		Ok( ( Source { name: name.to_string() , index } , number ) )
	};
	let before = side( &input.repo , &input.snapshot )?;
	let after = side( input.with_repo.as_deref().unwrap_or( &input.repo ) , &input.with_snapshot )?;
	let path = clean_path( input.path.as_deref() )?;
	let mut rows =
		query::differences( ( &before.0 , before.1 ) , ( &after.0 , after.1 ) , paths_of( &input.paths ) , &path )?;
	sort_rows( &mut rows , None , |row| SortKey::text( &row.name ) );
	rows.sort_by_key( |row| row.kind != "folder" );
	let cut = input.page.cut( rows );
	Ok( CompareSnapshotsOut { rows: cut.rows , next: cut.next , total: cut.total } )
}

#[schema]
pub struct DuplicateRow {
	pub repo: String,
	/// The size of one copy.
	pub size: u64,
	pub count: u64,
	/// What the copies after the first take.
	pub waste: u64,
	/// Where they are; at most 50 of them.
	pub paths: Vec<String>,
	/// A snapshot that holds the first of them.
	pub snapshot: Option<String>,
}

#[schema]
pub struct ListDuplicatesIn {
	/// Repo names with commas between them. Default all.
	#[field( query )]
	pub repos: Option<String>,
	#[field( flatten )]
	pub page: Page,
}

#[schema]
pub struct ListDuplicatesOut {
	pub rows: Vec<DuplicateRow>,
	pub next: Option<u64>,
	pub total: u64,
}

/// Files of 1 KiB and more that are in the latest snapshots of a repo more than once, largest waste
/// first. restic itself stores such copies once: the waste is on the computer that was backed up.
#[route( "GET /api/duplicates" , summary = "Files kept twice" , tag = "Backups" , mcp = "list_backup_duplicates" )]
fn list_duplicates( c: &Ctx , input: ListDuplicatesIn ) -> Result<ListDuplicatesOut> {
	let sources = sources( c , input.repos.as_deref() )?;
	let mut rows = Vec::new();
	for source in &sources {
		let found = source.index.store.read( |tx| source.index.duplicates( tx ) )?;
		rows.extend( found.into_iter().map( |group| DuplicateRow {
			repo: source.name.clone(),
			size: group.size,
			count: group.count,
			waste: group.waste(),
			paths: group.paths,
			snapshot: None,
		}));
	}
	rows.sort_by_key( |row| std::cmp::Reverse( row.waste ) );
	let mut cut = input.page.cut( rows );
	for row in &mut cut.rows {
		if let Some( source ) = sources.iter().find( |source| source.name == row.repo ) {
			row.snapshot = query::current_holder( &source.index , &row.paths[ 0 ] )?;
		}
	}
	Ok( ListDuplicatesOut { rows: cut.rows , next: cut.next , total: cut.total } )
}

/// How your account looks at the repos. An empty value was never chosen.
#[route( "GET /api/view-settings" , summary = "Your view settings" , tag = "Backups" , mcp = "get_view_settings" )]
fn get_view_settings( c: &Ctx ) -> Result<ViewSettings> {
	library( c )?;
	let user_id = c.user_id()?;
	c.store()?.read( |tx| view_settings::get( tx , user_id ) )
}

#[schema]
pub struct SetViewSettingsOut {
	pub ok: bool,
}

/// Keep how your account looks at the repos. Replaces the whole set.
#[route(
	"POST /api/view-settings",
	summary = "Change your view settings",
	tag = "Backups",
	mcp = "set_view_settings",
)]
fn set_view_settings( c: &Ctx , input: ViewSettings ) -> Result<SetViewSettingsOut> {
	library( c )?;
	let user_id = c.user_id()?;
	c.store()?.write( |tx| view_settings::set( tx , user_id , &input ) )?;
	Ok( SetViewSettingsOut { ok: true } )
}

#[cfg( test )]
mod tests {
	use super::*;

	#[test]
	fn paths_are_whole_paths() {
		assert_eq!( clean_path( None ).unwrap() , "/" );
		assert_eq!( clean_path( Some( "/a b/c/" ) ).unwrap() , "/a b/c" );
		for bad in [ "" , "a" , "/a/../b" , "/a//b" , "/./a" , "/a\0" ] {
			assert!( clean_path( Some( bad ) ).is_err() , "{bad:?}" );
		}
	}

	#[test]
	fn only_text_is_shown_as_text() {
		assert_eq!( as_text( b"plain".to_vec() , false ).unwrap() , "plain" );
		assert_eq!( as_text( "né".as_bytes()[ ..2 ].to_vec() , true ).unwrap() , "n" );
		assert_eq!( as_text( vec![ b'n' , 0xe9 , b' ' ] , false ).unwrap() , "né " );
		assert!( as_text( vec![ 1 , 0xff , 3 ] , false ).is_none() );
		assert!( as_text( vec![ b'a' , 0 ] , false ).is_none() );
		assert_eq!( shown_as( "/a/b.JPG" ) , Some( "image/jpeg" ) );
		assert_eq!( shown_as( "/a.png/drawing.svg" ) , None );
		assert_eq!( shown_as( "/a/page.html" ) , None );
	}
}

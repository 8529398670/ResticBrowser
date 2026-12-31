//! Importing the files of a remote or a drive into a repo, on the Remotes
//! screen.

use std::sync::atomic::Ordering;

use macros::{ route , schema };
use serde_json::json;

use super::clients::{ check_excludes , check_time };
use super::repos::Location;
use super::restic::library;
use crate::errors::{ Result , invalid_field };
use crate::http::Ctx;
use crate::jobs::builtin;
use crate::logs::Kind;
use crate::models::imports::{ self , Import };
use crate::models::merges::State;
use crate::restic::importing::{ SAME_NAME , TOPIC , Wanted , patterns };
use crate::restic::junk;
use crate::restic::library::Library;
use crate::time::Time;

/// Has the job take it up at once. If it is just ending its last run, it does
/// at its next.
fn start( c: &Ctx ) {
	let _ = c.app.jobs.run_now( builtin::IMPORTS );
	c.app.changes.publish_everywhere( TOPIC );
}

pub(super) fn check_zone( zone: &str ) -> Result<()> {
	match jiff::tz::TimeZone::get( zone ) {
		Ok( _ ) => Ok( () ),
		Err( _ ) => Err( invalid_field( "zone" , "zone must be a time zone such as Europe/Berlin" ).into() ),
	}
}

#[schema]
pub struct AddImportIn {
	#[field( min_length = 1 , max_length = 60 , error = "name must be 1 to 60 characters" )]
	pub name: String,
	/// The remote to import from. Empty for a drive in a slot.
	#[field( default = "" )]
	pub remote: String,
	/// The folder to import, with everything below it. On a drive it begins with the slot: 1/Photos.
	#[field( default = "" , max_length = 4000 , error = "folder is too long" )]
	pub folder: String,
	/// An added repo on a drive that is mounted writable.
	pub repo: String,
	/// The folder the files get in the repo, such as /gdrive/Photos.
	#[field( max_length = 1000 , error = "put must be at most 1000 characters" )]
	pub put: String,
	/// Patterns of files to leave out, as restic's --exclude takes them.
	#[field( default = [] )]
	pub excludes: Vec<String>,
	/// Groups of the usual junk to leave out, from GET /api/owner/junk. Left out, it is the usual ones.
	#[field( omit )]
	pub skip: Option<Vec<String>>,
	/// Google Drive can have files with the same name in one folder. All but one get a new name in the
	/// repo, such as Essay (2).docx. Without this they are left out.
	#[field( default = true )]
	pub rename: bool,
	/// HH:MM to import every day. Left out, it runs once.
	#[field( omit )]
	pub at: Option<String>,
	/// The time zone of that time, such as Europe/Berlin.
	#[field( default = "UTC" )]
	pub zone: String,
}

#[schema]
pub struct ImportStartedOut {
	pub id: String,
}

/// Import a folder into a repo as a snapshot, now and, if wanted, every day. Files go straight from
/// there into the repo. Those that did not change since the last time are not read again.
#[route(
	"POST /api/owner/imports",
	summary = "Import a folder into a repo",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	status = 202,
	errors = [ 404 , 409 , 503 ],
)]
fn add_import( c: &Ctx , input: AddImportIn ) -> Result<ImportStartedOut> {
	input.at.as_deref().map_or( Ok( () ) , check_time )?;
	check_zone( &input.zone )?;
	check_excludes( &input.excludes )?;
	let one = library( c )?.add_import( Wanted {
		name: input.name.trim(),
		remote: &input.remote,
		folder: &input.folder,
		repo: &input.repo,
		put: &input.put,
		excludes: input.excludes,
		skip: input.skip.unwrap_or_else( junk::usual ),
		rename: input.rename,
		at: input.at,
		zone: &input.zone,
	})?;
	c.audit( Kind::Admin , "import added" , json!( { "import": one.name , "remote": one.remote , "folder": input.folder , "repo": one.repo } ) );
	start( c );
	Ok( ImportStartedOut { id: one.id } )
}

#[schema]
pub struct ImportIdIn {
	#[field( path )]
	pub id: String,
}

#[schema]
pub struct ImportChangedOut {
	pub ok: bool,
}

#[schema]
pub struct ChangeImportIn {
	#[field( path )]
	pub id: String,
	#[field( omit , min_length = 1 , max_length = 60 , error = "name must be 1 to 60 characters" )]
	pub name: Option<String>,
	/// HH:MM, or empty for one that runs only when asked.
	#[field( omit )]
	pub at: Option<String>,
	#[field( omit )]
	pub zone: Option<String>,
	#[field( omit )]
	pub paused: Option<bool>,
	/// For its next run.
	#[field( omit )]
	pub excludes: Option<Vec<String>>,
	/// Groups of the usual junk to leave out from its next run on.
	#[field( omit )]
	pub skip: Option<Vec<String>>,
	/// Give files with the same name in one folder new names from its next run on.
	#[field( omit )]
	pub rename: Option<bool>,
}

/// Change an import. What is left out stays as it is.
#[route(
	"POST /api/owner/imports/{id}",
	summary = "Change an import",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 ],
)]
fn change_import( c: &Ctx , input: ChangeImportIn ) -> Result<ImportChangedOut> {
	input.at.as_deref().filter( |at| !at.is_empty() ).map_or( Ok( () ) , check_time )?;
	input.zone.as_deref().map_or( Ok( () ) , check_zone )?;
	if let Some( excludes ) = &input.excludes {
		check_excludes( excludes )?;
		patterns( excludes )?;
	}
	input.skip.as_deref().map_or( Ok( () ) , junk::check )?;
	let one = c.app.instances.control().store.write( |tx| imports::change( tx , &input.id , |one| {
		if let Some( name ) = &input.name {
			one.name = name.trim().to_string();
		}
		if let Some( at ) = &input.at {
			one.at = Some( at.clone() ).filter( |at| !at.is_empty() );
		}
		if let Some( zone ) = &input.zone {
			one.zone.clone_from( zone );
		}
		if let Some( paused ) = input.paused {
			one.paused = paused;
		}
		if let Some( excludes ) = &input.excludes {
			one.excludes.clone_from( excludes );
		}
		if let Some( skip ) = &input.skip {
			one.skip.clone_from( skip );
		}
		if let Some( rename ) = input.rename {
			one.rename = rename;
		}
		Ok( () )
	}))?;
	c.audit( Kind::Admin , "import changed" , json!( { "import": one.name , "paused": one.paused } ) );
	c.app.changes.publish_everywhere( TOPIC );
	Ok( ImportChangedOut { ok: true } )
}

/// Run an import now. A stopped or failed one goes on from where it was.
#[route(
	"POST /api/owner/imports/{id}/run",
	summary = "Run an import now",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 ],
)]
fn run_import( c: &Ctx , input: ImportIdIn ) -> Result<ImportChangedOut> {
	let one = library( c )?.start_import( &input.id )?;
	c.audit( Kind::Admin , "import started" , json!( { "import": one.name } ) );
	start( c );
	Ok( ImportChangedOut { ok: true } )
}

/// Stop an import. What it wrote to the repo stays, and it can go on from there.
#[route(
	"POST /api/owner/imports/{id}/stop",
	summary = "Stop an import",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 ],
)]
fn stop_import( c: &Ctx , input: ImportIdIn ) -> Result<ImportChangedOut> {
	library( c )?.stop_import( &input.id )?;
	c.audit( Kind::Admin , "import stopped" , json!( { "import": input.id } ) );
	c.app.changes.publish_everywhere( TOPIC );
	Ok( ImportChangedOut { ok: true } )
}

/// Take an import off the list. The snapshots it made stay in the repo.
#[route(
	"POST /api/owner/imports/{id}/delete",
	summary = "Remove an import",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 ],
)]
fn delete_import( c: &Ctx , input: ImportIdIn ) -> Result<ImportChangedOut> {
	library( c )?.remove_import( &input.id )?;
	c.audit( Kind::Admin , "import removed" , json!( { "import": input.id } ) );
	c.app.changes.publish_everywhere( TOPIC );
	Ok( ImportChangedOut { ok: true } )
}

#[schema]
pub struct SkippedFile {
	pub path: String,
	pub problem: String,
}

#[schema]
pub struct ImportRow {
	pub id: String,
	pub name: String,
	/// Empty for a drive.
	pub remote: String,
	/// The folder on the remote.
	pub folder: String,
	/// The folder on a drive. Null for a remote.
	pub from: Option<Location>,
	pub repo: String,
	pub put: String,
	pub excludes: Vec<String>,
	/// The groups of junk it leaves out.
	pub skip: Vec<String>,
	/// Files with the same name in one folder get new names in the repo.
	pub rename: bool,
	pub at: Option<String>,
	pub zone: String,
	pub paused: bool,
	/// running, waiting, stopped, failed or done.
	pub state: String,
	/// It works now. One that runs and is not live waits for another import.
	pub live: bool,
	/// It was asked to stop and is about to.
	pub stopping: bool,
	/// Why it waits or failed.
	pub problem: String,
	pub retry_at: Option<Time>,
	/// The file it reads now.
	pub file: String,
	/// What this run looked at and read. A file that did not change is not read.
	pub folders: u64,
	pub files: u64,
	pub bytes: u64,
	/// What of it the repo did not have yet, compressed.
	pub written: u64,
	pub bytes_per_second: Option<u64>,
	/// How far it is through all there is, with the files that did not change.
	pub done_files: u64,
	pub done_bytes: u64,
	/// All there is. Null until it is counted, and when it does not run.
	pub total_files: Option<u64>,
	pub total_bytes: Option<u64>,
	/// Files that did not read: the first 200, and how many there were.
	pub skipped: Vec<SkippedFile>,
	pub skipped_count: u64,
	/// Some were left out for their name, and would not be with rename.
	pub can_rename: bool,
	/// How many files or folders got a new name in the last run.
	pub renamed: u64,
	/// The newest snapshot it made.
	pub snapshot: String,
	/// The last run found nothing new, so it made no snapshot.
	pub unchanged: bool,
	pub started_at: Option<Time>,
	pub ended_at: Option<Time>,
	pub last_success: Option<Time>,
	pub next_at: Option<Time>,
}

#[schema]
pub struct ListImportsOut {
	pub imports: Vec<ImportRow>,
}

fn import_row( library: &Library , one: Import ) -> ImportRow {
	let live = library.imports.live( &one.id );
	let live = live.as_deref();
	let from = one.remote.is_empty().then( || {
		Location::at( library , &one.place )
	});
	let so_far = |read: fn( &crate::restic::importing::Live ) -> &std::sync::atomic::AtomicU64| {
		live.map_or( 0 , |live| read( live ).load( Ordering::Relaxed ) )
	};
	let has_same = !one.rename && one.skipped.iter().any( |file| file.problem == SAME_NAME );
	let total = live.and_then( |live| live.total() );
	ImportRow {
		can_rename: has_same && library.remotes.tells_apart( &one.remote ),
		done_files: so_far( |live| &live.done_files ),
		done_bytes: so_far( |live| &live.done_bytes ),
		total_files: total.map( |( files , _ )| files ),
		total_bytes: total.map( |( _ , bytes )| bytes ),
		next_at: if one.state == State::Running { None } else { one.next() },
		from,
		state: one.state.name().into(),
		live: live.is_some(),
		stopping: live.is_some_and( |live| live.is_stopping() ),
		file: live.map( |live| live.file() ).unwrap_or_default(),
		folders: so_far( |live| &live.folders ),
		files: one.files + so_far( |live| &live.files ),
		bytes: one.bytes + so_far( |live| &live.bytes ),
		written: one.written + so_far( |live| &live.written ),
		bytes_per_second: live.and_then( |live| live.speed() ),
		skipped: one.skipped.into_iter().map( |file| SkippedFile { path: file.path , problem: file.problem } ).collect(),
		skipped_count: one.skipped_count,
		id: one.id,
		name: one.name,
		remote: one.remote,
		folder: one.folder,
		repo: one.repo,
		put: one.put,
		excludes: one.excludes,
		skip: one.skip,
		rename: one.rename,
		renamed: one.renamed,
		at: one.at,
		zone: one.zone,
		paused: one.paused,
		problem: one.problem,
		retry_at: one.retry_at,
		snapshot: one.snapshot,
		unchanged: one.unchanged,
		started_at: one.started_at,
		ended_at: one.ended_at,
		last_success: one.last_success,
	}
}

/// The imports, and how far each is.
#[route(
	"GET /api/owner/imports",
	summary = "The imports",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
)]
fn list_imports( c: &Ctx ) -> Result<ListImportsOut> {
	let library = library( c )?;
	let all = c.app.instances.control().store.read( imports::list )?;
	Ok( ListImportsOut { imports: all.into_iter().map( |one| import_row( library , one ) ).collect() } )
}

#[schema]
pub struct JunkGroup {
	pub id: String,
	/// Picked for a new backup or import.
	pub usual: bool,
	/// What it leaves out, as restic's --exclude takes it.
	pub patterns: Vec<String>,
}

#[schema]
pub struct ListJunkOut {
	pub groups: Vec<JunkGroup>,
}

/// The groups of files that systems, apps and tools leave behind, which a backup or an import can
/// leave out.
#[route(
	"GET /api/owner/junk",
	summary = "The usual junk to leave out",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
)]
fn list_junk( _c: &Ctx ) -> Result<ListJunkOut> {
	let groups = junk::GROUPS.iter().map( |group| JunkGroup {
		id: group.id.to_string(),
		usual: group.usual,
		patterns: junk::of( &[ group.id.to_string() ] ),
	});
	Ok( ListJunkOut { groups: groups.collect() } )
}

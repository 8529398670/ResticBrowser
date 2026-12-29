//! Clones of repos that are kept on another drive or remote, on the Copy
//! screen.

use std::sync::atomic::Ordering;

use macros::{ route , schema };
use serde_json::json;

use super::clients::check_time;
use super::imports::check_zone;
use super::repos::Location;
use super::restic::library;
use crate::errors::Result;
use crate::http::Ctx;
use crate::jobs::builtin;
use crate::logs::Kind;
use crate::models::clones::{ self , RepoClone };
use crate::models::merges::State;
use crate::restic::cloning::{ TOPIC , Wanted };
use crate::restic::library::Library;
use crate::time::Time;

/// Has the job take it up at once. If it is just ending its last run, it does
/// at its next.
fn start( c: &Ctx ) {
	let _ = c.app.jobs.run_now( builtin::CLONES );
	c.app.changes.publish_everywhere( TOPIC );
}

#[schema]
pub struct AddCloneIn {
	/// An added repo.
	pub repo: String,
	/// The remote to clone it to. Empty for a drive in a slot.
	#[field( default = "" )]
	pub remote: String,
	/// The slot of the drive to clone it to, if not to a remote. The drive has to be mounted writable.
	#[field( minimum = 1 , maximum = 10 , default = 1 , error = "slot must be 1 to 10" )]
	pub slot: u32,
	/// The whole folder on that drive or remote, such as backups/photos. It must not be there yet.
	#[field( min_length = 1 , max_length = 500 , error = "folder must be 1 to 500 characters" )]
	pub folder: String,
	/// HH:MM to bring the clone up to date every day. Left out, it is cloned once.
	#[field( omit )]
	pub at: Option<String>,
	/// The time zone of that time, such as Europe/Berlin.
	#[field( default = "UTC" )]
	pub zone: String,
}

#[schema]
pub struct CloneStartedOut {
	pub id: String,
}

/// Keep a clone of a repo on another drive or on a remote, made now and, if wanted, brought up to date
/// every day. The first run reads every file back. Later ones send only what is new. Nothing is ever
/// removed from the clone.
#[route(
	"POST /api/owner/clones",
	summary = "Clone a repo",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	status = 202,
	errors = [ 404 , 409 , 413 , 503 ],
)]
fn add_clone( c: &Ctx , input: AddCloneIn ) -> Result<CloneStartedOut> {
	input.at.as_deref().map_or( Ok( () ) , check_time )?;
	check_zone( &input.zone )?;
	let one = library( c )?.add_clone( Wanted {
		repo: &input.repo,
		remote: &input.remote,
		slot: input.slot,
		folder: &input.folder,
		at: input.at,
		zone: &input.zone,
	})?;
	c.audit( Kind::Admin , "repo clone added" , json!( { "repo": one.repo , "remote": one.to.remote , "to": one.to.path , "at": one.at } ) );
	c.app.repos_changed();
	start( c );
	Ok( CloneStartedOut { id: one.id } )
}

#[schema]
pub struct CloneIdIn {
	#[field( path )]
	pub id: String,
}

#[schema]
pub struct CloneChangedOut {
	pub ok: bool,
}

#[schema]
pub struct ChangeCloneIn {
	#[field( path )]
	pub id: String,
	/// HH:MM, or empty for one that is brought up to date only when asked.
	#[field( omit )]
	pub at: Option<String>,
	#[field( omit )]
	pub zone: Option<String>,
	#[field( omit )]
	pub paused: Option<bool>,
}

/// Change when a clone is brought up to date. What is left out stays as it is.
#[route(
	"POST /api/owner/clones/{id}",
	summary = "Change a clone",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 ],
)]
fn change_clone( c: &Ctx , input: ChangeCloneIn ) -> Result<CloneChangedOut> {
	input.at.as_deref().filter( |at| !at.is_empty() ).map_or( Ok( () ) , check_time )?;
	input.zone.as_deref().map_or( Ok( () ) , check_zone )?;
	let one = c.app.instances.control().store.write( |tx| clones::change( tx , &input.id , |one| {
		if let Some( at ) = &input.at {
			one.at = Some( at.clone() ).filter( |at| !at.is_empty() );
		}
		if let Some( zone ) = &input.zone {
			one.zone.clone_from( zone );
		}
		if let Some( paused ) = input.paused {
			one.paused = paused;
		}
		Ok( () )
	}))?;
	c.audit( Kind::Admin , "repo clone changed" , json!( { "repo": one.repo , "at": one.at , "paused": one.paused } ) );
	c.app.changes.publish_everywhere( TOPIC );
	Ok( CloneChangedOut { ok: true } )
}

/// Bring a clone up to date now. A stopped or failed one goes on from where it was.
#[route(
	"POST /api/owner/clones/{id}/run",
	summary = "Bring a clone up to date",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 ],
)]
fn run_clone( c: &Ctx , input: CloneIdIn ) -> Result<CloneChangedOut> {
	let one = library( c )?.start_clone( &input.id )?;
	c.audit( Kind::Admin , "repo clone started" , json!( { "repo": one.repo } ) );
	start( c );
	Ok( CloneChangedOut { ok: true } )
}

/// Stop cloning. What was sent stays, and it can go on from there.
#[route(
	"POST /api/owner/clones/{id}/stop",
	summary = "Stop a clone",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 ],
)]
fn stop_clone( c: &Ctx , input: CloneIdIn ) -> Result<CloneChangedOut> {
	library( c )?.stop_clone( &input.id )?;
	c.audit( Kind::Admin , "repo clone stopped" , json!( { "clone": input.id } ) );
	c.app.changes.publish_everywhere( TOPIC );
	Ok( CloneChangedOut { ok: true } )
}

#[schema]
pub struct DeleteCloneIn {
	#[field( path )]
	pub id: String,
	/// Delete its files too: only restic's own, and only when the repo has every one of them. A clone
	/// that never was whole is always deleted.
	#[field( default = false )]
	pub delete_files: bool,
}

/// No longer keep a clone. Its files stay as an old copy of the repo, unless they are to be deleted.
#[route(
	"POST /api/owner/clones/{id}/delete",
	summary = "Remove a clone",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 ],
)]
fn delete_clone( c: &Ctx , input: DeleteCloneIn ) -> Result<CloneChangedOut> {
	let deletes = library( c )?.remove_clone( &input.id , input.delete_files )?;
	c.audit( Kind::Admin , "repo clone removed" , json!( { "clone": input.id , "deletes_files": deletes } ) );
	c.app.changes.publish_everywhere( TOPIC );
	if deletes {
		super::moves::start( c );
	}
	Ok( CloneChangedOut { ok: true } )
}

#[schema]
pub struct CloneRow {
	pub id: String,
	pub repo: String,
	pub to: Location,
	pub at: Option<String>,
	pub zone: String,
	pub paused: bool,
	/// running, waiting, stopped, failed or done.
	pub state: String,
	/// What it does while it runs: copying or checking. Null while another clone goes first.
	pub phase: Option<String>,
	/// It was asked to stop and is about to.
	pub stopping: bool,
	/// Why it waits or failed.
	pub problem: String,
	pub retry_at: Option<Time>,
	/// All of the repo was there once, and was read back.
	pub whole: bool,
	/// How large the repo was at the last look.
	pub bytes: u64,
	/// What this run, or the last one, sent.
	pub sent_files: u64,
	pub sent_bytes: u64,
	/// Of this phase.
	pub total_bytes: u64,
	pub done_bytes: u64,
	pub bytes_per_second: Option<u64>,
	pub seconds_left: Option<u64>,
	pub started_at: Option<Time>,
	pub ended_at: Option<Time>,
	/// The clone has all the repo had then.
	pub last_success: Option<Time>,
	pub next_at: Option<Time>,
}

/// A clone a move or a removed clone left on a remote. Those on drives are with the drives.
#[schema]
pub struct OldCopyRow {
	pub repo: String,
	pub remote: String,
	pub folder: String,
}

#[schema]
pub struct ListClonesOut {
	pub clones: Vec<CloneRow>,
	pub old_on_remotes: Vec<OldCopyRow>,
}

fn clone_row( library: &Library , one: RepoClone ) -> CloneRow {
	let live = library.clones.live( &one.id );
	let live = live.as_deref();
	let ( done , total ) = live.map_or( ( 0 , 0 ) , |live| ( live.done.load( Ordering::Relaxed ) , live.total.load( Ordering::Relaxed ) ) );
	let speed = live.and_then( |live| live.speed() ).filter( |speed| *speed > 0 && total > 0 );
	CloneRow {
		next_at: if one.state == State::Running { None } else { one.next() },
		to: Location::at( library , &one.to ),
		state: one.state.name().into(),
		phase: live.map( |live| live.phase().name().into() ),
		stopping: live.is_some_and( |live| live.is_stopping() ),
		total_bytes: total,
		done_bytes: done.min( total ),
		bytes_per_second: speed,
		seconds_left: speed.map( |speed| total.saturating_sub( done ) / speed ),
		id: one.id,
		repo: one.repo,
		at: one.at,
		zone: one.zone,
		paused: one.paused,
		problem: one.problem,
		retry_at: one.retry_at,
		whole: one.is_whole,
		bytes: one.bytes,
		sent_files: one.sent_files,
		sent_bytes: one.sent_bytes,
		started_at: one.started_at,
		ended_at: one.ended_at,
		last_success: one.last_success,
	}
}

/// The clones of repos, and how far each is.
#[route(
	"GET /api/owner/clones",
	summary = "The clones of repos",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
)]
fn list_clones( c: &Ctx ) -> Result<ListClonesOut> {
	let library = library( c )?;
	let all = c.app.instances.control().store.read( clones::list )?;
	let mut old_on_remotes = Vec::new();
	for repo in library.repos().iter() {
		for place in repo.kept().into_iter().filter( |place| !place.remote.is_empty() && !all.iter().any( |one| one.to.is( place ) ) ) {
			old_on_remotes.push( OldCopyRow { repo: repo.entry.name.clone() , remote: place.remote , folder: place.path } );
		}
	}
	Ok( ListClonesOut { clones: all.into_iter().map( |one| clone_row( library , one ) ).collect() , old_on_remotes } )
}

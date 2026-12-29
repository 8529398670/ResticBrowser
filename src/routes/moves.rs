//! Moving a repo to another drive or folder, on the Repos screen.

use std::sync::atomic::Ordering;

use macros::{ route , schema };
use serde_json::json;

use super::repos::Location;
use super::restic::library;
use crate::errors::Result;
use crate::http::Ctx;
use crate::jobs::builtin;
use crate::logs::Kind;
use crate::models::moves::{ self , Move , Step };
use crate::restic::library::Library;
use crate::restic::moving::{ TOPIC , Wanted };
use crate::restic::places::Place;
use crate::time::Time;

/// Has the job take it up at once. If it is just ending its last run, it does
/// at its next.
pub(super) fn start( c: &Ctx ) {
	let _ = c.app.jobs.run_now( builtin::MOVES );
	c.app.changes.publish_everywhere( TOPIC );
}

#[schema]
pub struct MoveRepoIn {
	#[field( path )]
	pub name: String,
	/// The remote to move it to. Empty for a drive in a slot.
	#[field( default = "" )]
	pub remote: String,
	/// The slot of the drive to move it to, if not to a remote. The drive has to be mounted writable.
	#[field( minimum = 1 , maximum = 10 , default = 1 , error = "slot must be 1 to 10" )]
	pub slot: u32,
	/// The whole folder on that drive or remote, such as backups/photos. It must not be there yet.
	#[field( min_length = 1 , max_length = 500 , error = "folder must be 1 to 500 characters" )]
	pub folder: String,
	/// Leave the old copy where it is. By default it is deleted once every file of the new one was read
	/// back.
	#[field( default = false )]
	pub keep_old: bool,
}

#[schema]
pub struct MoveStartedOut {
	pub id: String,
}

/// Move an added repo to another drive or folder. Every file is copied and read back from the new
/// place before the app uses that, and before anything is deleted. Moves run one after the other, and
/// go on after a restart.
#[route(
	"POST /api/owner/repos/{name}/move",
	summary = "Move a repo",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	status = 202,
	errors = [ 404 , 409 , 413 , 503 ],
)]
fn move_repo( c: &Ctx , input: MoveRepoIn ) -> Result<MoveStartedOut> {
	let wanted = Wanted { repo: &input.name , remote: &input.remote , slot: input.slot , folder: &input.folder , keep_old: input.keep_old };
	let one = library( c )?.move_repo( &wanted )?;
	let detail = json!( { "repo": one.repo , "from": one.from.path , "remote": one.to.remote , "to": one.to.path , "keep_old": one.keep_old } );
	c.audit( Kind::Admin , "repo move started" , detail );
	start( c );
	Ok( MoveStartedOut { id: one.id } )
}

#[schema]
pub struct DeleteOldCopyIn {
	#[field( path )]
	pub name: String,
	/// The remote it is on. Empty for a drive in a slot.
	#[field( default = "" )]
	pub remote: String,
	/// As GET /api/owner/drives gave it, or the folder on the remote.
	#[field( max_length = 4000 , error = "path is too long" )]
	pub path: String,
}

/// Delete the copy a move left at the old place. Only restic's own files go, and only when the repo
/// has every one of them.
#[route(
	"POST /api/owner/repos/{name}/old-copy/delete",
	summary = "Delete an old copy of a repo",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	status = 202,
	errors = [ 404 , 409 ],
)]
fn delete_old_copy( c: &Ctx , input: DeleteOldCopyIn ) -> Result<MoveStartedOut> {
	let one = library( c )?.delete_kept( &input.name , &input.remote , &input.path )?;
	c.audit( Kind::Admin , "old copy of a repo deleted" , json!( { "repo": one.repo , "path": input.path } ) );
	start( c );
	Ok( MoveStartedOut { id: one.id } )
}

#[schema]
pub struct MoveIdIn {
	#[field( path )]
	pub id: String,
}

#[schema]
pub struct MoveChangedOut {
	pub ok: bool,
}

/// Stop a move. What it copied stays, and it can go on from there. The repo is used where it was.
#[route(
	"POST /api/owner/moves/{id}/stop",
	summary = "Stop a move",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 ],
)]
fn stop_move( c: &Ctx , input: MoveIdIn ) -> Result<MoveChangedOut> {
	library( c )?.stop_move( &input.id )?;
	c.audit( Kind::Admin , "repo move stopped" , json!( { "move": input.id } ) );
	c.app.changes.publish_everywhere( TOPIC );
	Ok( MoveChangedOut { ok: true } )
}

/// Have a stopped or failed move go on from where it was.
#[route(
	"POST /api/owner/moves/{id}/continue",
	summary = "Continue a move",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 ],
)]
fn continue_move( c: &Ctx , input: MoveIdIn ) -> Result<MoveChangedOut> {
	library( c )?.continue_move( &input.id )?;
	c.audit( Kind::Admin , "repo move continued" , json!( { "move": input.id } ) );
	start( c );
	Ok( MoveChangedOut { ok: true } )
}

/// Take a move off the list. An unfinished new copy is deleted; the repo stays where it is.
#[route(
	"POST /api/owner/moves/{id}/delete",
	summary = "Remove a move from the list",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 ],
)]
fn delete_move( c: &Ctx , input: MoveIdIn ) -> Result<MoveChangedOut> {
	let undoes = library( c )?.forget_move( &input.id )?;
	c.audit( Kind::Admin , "repo move removed" , json!( { "move": input.id , "deletes_unfinished_copy": undoes } ) );
	start( c );
	Ok( MoveChangedOut { ok: true } )
}

#[schema]
pub struct MoveRow {
	pub id: String,
	pub repo: String,
	/// running, waiting, stopped, failed or done.
	pub state: String,
	/// move; delete, when only an old copy goes; or undo, when an unfinished new copy goes.
	pub kind: String,
	/// What it does while it runs: copying, checking, waiting (for a backup to the repo to end),
	/// switching or deleting. Null while another move goes first.
	pub phase: Option<String>,
	/// It was asked to stop and is about to.
	pub stopping: bool,
	/// Why it waits or failed.
	pub problem: String,
	/// Null when the folder was renamed, which leaves nothing at the old place.
	pub from: Option<Location>,
	pub to: Option<Location>,
	pub keep_old: bool,
	/// The repo is at its new place.
	pub moved: bool,
	/// Files in the old folder that are not restic's, and stayed.
	pub files_left: u64,
	/// How large the repo is.
	pub bytes: u64,
	/// Of this phase.
	pub total_bytes: u64,
	pub done_bytes: u64,
	pub bytes_per_second: Option<u64>,
	pub seconds_left: Option<u64>,
	pub started_at: Option<Time>,
	pub ended_at: Option<Time>,
}

#[schema]
pub struct ListMovesOut {
	pub moves: Vec<MoveRow>,
}

fn location( library: &Library , place: &Place ) -> Option<Location> {
	if place.path.is_empty() {
		return None;
	}
	Some( Location::at( library , place ) )
}

fn move_row( library: &Library , one: Move ) -> MoveRow {
	let live = library.moves.live( &one.id );
	let live = live.as_deref();
	let ( done , total ) = live.map_or( ( 0 , 0 ) , |live| ( live.done.load( Ordering::Relaxed ) , live.total.load( Ordering::Relaxed ) ) );
	let speed = live.and_then( |live| live.speed() ).filter( |speed| *speed > 0 && total > 0 );
	let is_deletion = one.to.path.is_empty();
	MoveRow {
		state: one.state.name().into(),
		kind: match one.step {
			Step::Undoing => "undo",
			_ if is_deletion => "delete",
			_ => "move",
		}
		.into(),
		phase: live.map( |live| live.phase().name().into() ),
		stopping: live.is_some_and( |live| live.is_stopping() ),
		problem: one.problem.clone(),
		from: location( library , &one.from ),
		to: location( library , &one.to ),
		keep_old: one.keep_old,
		moved: !is_deletion && ( one.step == Step::Deleting || one.state == crate::models::merges::State::Done ),
		files_left: one.left,
		bytes: one.bytes,
		total_bytes: total,
		done_bytes: done.min( total ),
		bytes_per_second: speed,
		seconds_left: speed.map( |speed| total.saturating_sub( done ) / speed ),
		started_at: one.started_at,
		ended_at: one.ended_at,
		id: one.id,
		repo: one.repo,
	}
}

/// The moves of repos, newest first, and how far each is.
#[route(
	"GET /api/owner/moves",
	summary = "The moves of repos",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
)]
fn list_moves( c: &Ctx ) -> Result<ListMovesOut> {
	let library = library( c )?;
	let all = c.app.instances.control().store.read( moves::list )?;
	Ok( ListMovesOut { moves: all.into_iter().map( |one| move_row( library , one ) ).collect() } )
}

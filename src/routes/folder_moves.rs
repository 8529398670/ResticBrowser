//! Moving a folder to another place inside its repo, from the Browse screen.

use std::sync::atomic::Ordering;

use macros::{ route , schema };
use serde_json::json;

use super::restic::library;
use crate::errors::Result;
use crate::http::Ctx;
use crate::jobs::builtin;
use crate::logs::Kind;
use crate::models::folder_moves::{ self , FolderMove };
use crate::restic::library::Library;
use crate::restic::rearrange::TOPIC;
use crate::time::Time;

/// Has the job take it up at once. If it is just ending its last run, it does
/// at its next.
fn start( c: &Ctx ) {
	let _ = c.app.jobs.run_now( builtin::FOLDER_MOVES );
	c.app.changes.publish_everywhere( TOPIC );
}

#[schema]
pub struct MoveFolderIn {
	#[field( path )]
	pub name: String,
	/// The folder's whole path in the repo, such as /Misc/Notes. GET /api/tree with paths=full gives it.
	#[field( min_length = 1 , max_length = 4000 , error = "from must be 1 to 4000 characters" )]
	pub from: String,
	/// The whole path it gets, with its name: /School/Notes. Folders on the way are made.
	#[field( min_length = 1 , max_length = 4000 , error = "to must be 1 to 4000 characters" )]
	pub to: String,
}

#[schema]
pub struct ComesBackRow {
	/// backup (of a linked computer), import or copy.
	pub kind: String,
	pub name: String,
}

#[schema]
pub struct PreviewFolderMoveOut {
	/// How many snapshots have the folder. Each gets one that takes its place.
	pub snapshots: u64,
	/// How many of them have something at the new place already, which it is joined with.
	pub joined: u64,
	/// What the newest state of the folder holds.
	pub files: u64,
	pub bytes: u64,
	/// Paths that two different files would have. With any, the move cannot be done. At most 100.
	pub clashes: Vec<String>,
	/// What saves to the old place, so the folder is there again after its next run.
	pub comes_back: Vec<ComesBackRow>,
	/// Imports that go to the new place from then on.
	pub follows: Vec<String>,
	/// Clones of the repo. They keep the old snapshots beside the new ones.
	pub clones: u64,
}

/// What moving a folder inside its repo would do. Nothing is changed.
#[route(
	"POST /api/owner/repos/{name}/folders/preview",
	summary = "Preview a move of a folder",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 , 503 ],
)]
fn preview_folder_move( c: &Ctx , input: MoveFolderIn ) -> Result<PreviewFolderMoveOut> {
	let found = library( c )?.preview_folder_move( &input.name , &input.from , &input.to )?;
	Ok( PreviewFolderMoveOut {
		snapshots: found.snapshots as u64,
		joined: found.joined as u64,
		files: found.files,
		bytes: found.bytes,
		clashes: found.clashes,
		comes_back: found.comes_back.into_iter().map( |one| ComesBackRow { kind: one.kind.into() , name: one.name } ).collect(),
		follows: found.follows,
		clones: found.clones as u64,
	})
}

#[schema]
pub struct FolderMoveStartedOut {
	pub id: String,
}

/// Move a folder to another place inside its repo, in every snapshot that has it. Each of those is
/// replaced by one with the same date, computer and tags, after all new ones were compared with the
/// old. No file contents are read or written. The old snapshots can be put back on the Clean up screen
/// until the repo is pruned.
#[route(
	"POST /api/owner/repos/{name}/folders/move",
	summary = "Move a folder inside a repo",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	status = 202,
	errors = [ 404 , 409 , 503 ],
)]
fn move_folder( c: &Ctx , input: MoveFolderIn ) -> Result<FolderMoveStartedOut> {
	let one = library( c )?.move_folder( &input.name , &input.from , &input.to )?;
	c.audit( Kind::Admin , "folder move started" , json!( { "repo": one.repo , "from": one.from , "to": one.to } ) );
	start( c );
	Ok( FolderMoveStartedOut { id: one.id } )
}

#[schema]
pub struct FolderMoveIdIn {
	#[field( path )]
	pub id: String,
}

#[schema]
pub struct FolderMoveChangedOut {
	pub ok: bool,
}

/// Stop a move of a folder. New snapshots that it made stay beside the old ones until it goes on.
#[route(
	"POST /api/owner/folder-moves/{id}/stop",
	summary = "Stop a move of a folder",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 ],
)]
fn stop_folder_move( c: &Ctx , input: FolderMoveIdIn ) -> Result<FolderMoveChangedOut> {
	library( c )?.stop_folder_move( &input.id )?;
	c.audit( Kind::Admin , "folder move stopped" , json!( { "move": input.id } ) );
	c.app.changes.publish_everywhere( TOPIC );
	Ok( FolderMoveChangedOut { ok: true } )
}

/// Have a stopped or failed move of a folder go on. Snapshots that came since are moved too.
#[route(
	"POST /api/owner/folder-moves/{id}/continue",
	summary = "Continue a move of a folder",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 ],
)]
fn continue_folder_move( c: &Ctx , input: FolderMoveIdIn ) -> Result<FolderMoveChangedOut> {
	library( c )?.continue_folder_move( &input.id )?;
	c.audit( Kind::Admin , "folder move continued" , json!( { "move": input.id } ) );
	start( c );
	Ok( FolderMoveChangedOut { ok: true } )
}

/// Take a move of a folder off the list. The snapshots stay as they are.
#[route(
	"POST /api/owner/folder-moves/{id}/delete",
	summary = "Remove a move of a folder from the list",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 ],
)]
fn delete_folder_move( c: &Ctx , input: FolderMoveIdIn ) -> Result<FolderMoveChangedOut> {
	c.app.instances.control().store.write( |tx| folder_moves::remove( tx , &input.id ) )?;
	c.audit( Kind::Admin , "folder move removed" , json!( { "move": input.id } ) );
	c.app.changes.publish_everywhere( TOPIC );
	Ok( FolderMoveChangedOut { ok: true } )
}

#[schema]
pub struct FolderMoveRow {
	pub id: String,
	pub repo: String,
	pub from: String,
	pub to: String,
	/// running, waiting, stopped, failed or done.
	pub state: String,
	/// What it does while it runs: reading, writing, checking or replacing. Null while another goes first.
	pub phase: Option<String>,
	/// It was asked to stop and is about to.
	pub stopping: bool,
	/// Why it waits or failed.
	pub problem: String,
	/// Paths that two different files would have.
	pub clashes: Vec<String>,
	/// How many snapshots have the folder.
	pub snapshots: u64,
	/// Some new snapshots were made, and it is not done.
	pub unfinished: bool,
	/// Snapshots, of this phase.
	pub total: u64,
	pub done: u64,
	pub started_at: Option<Time>,
	pub ended_at: Option<Time>,
}

#[schema]
pub struct ListFolderMovesOut {
	pub moves: Vec<FolderMoveRow>,
}

fn row( library: &Library , one: FolderMove ) -> FolderMoveRow {
	let live = library.rearranges.live( &one.id );
	let live = live.as_deref();
	let total = live.map_or( 0 , |live| live.total.load( Ordering::Relaxed ) );
	FolderMoveRow {
		state: one.state.name().into(),
		phase: live.map( |live| live.phase().into() ),
		stopping: live.is_some_and( |live| live.is_stopping() ),
		problem: one.problem,
		clashes: one.clashes,
		unfinished: one.state != crate::models::merges::State::Done && one.snapshots.iter().any( |pair| !pair.new.is_empty() ),
		snapshots: one.snapshots.len() as u64,
		total,
		done: live.map_or( 0 , |live| live.done.load( Ordering::Relaxed ) ).min( total ),
		started_at: one.started_at,
		ended_at: one.ended_at,
		id: one.id,
		repo: one.repo,
		from: one.from,
		to: one.to,
	}
}

/// The moves of folders inside repos, newest first, and how far each is.
#[route(
	"GET /api/owner/folder-moves",
	summary = "The moves of folders",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
)]
fn list_folder_moves( c: &Ctx ) -> Result<ListFolderMovesOut> {
	let library = library( c )?;
	let all = c.app.instances.control().store.read( folder_moves::list )?;
	Ok( ListFolderMovesOut { moves: all.into_iter().map( |one| row( library , one ) ).collect() } )
}

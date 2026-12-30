//! Taking snapshots off a repo's list, on the Clean up screen, and putting them
//! back.

use macros::{ route , schema };
use serde_json::json;

use super::restic::library;
use crate::errors::Result;
use crate::http::Ctx;
use crate::index::query::time_of;
use crate::jobs::builtin;
use crate::logs::Kind;
use crate::models::removed_snapshots::RemovedSnapshot;
use crate::restic::cleanup::{ Because , problem };
use crate::restic::library::TOPIC;
use crate::time::Time;

/// Has the indexes follow at once. If a scan is just running, its next one does.
fn follow( c: &Ctx ) {
	let _ = c.app.jobs.run_now( builtin::REPOS );
	c.app.changes.publish_everywhere( TOPIC );
}

#[schema]
pub struct CleanupRepo {
	pub name: String,
	/// Why nothing can be removed from it now: in_config, remote, not_connected, read_only or in_use.
	/// Null when it can.
	pub problem: Option<String>,
}

#[schema]
pub struct LeftoverRow {
	pub repo: String,
	pub snapshot: String,
	pub time: Time,
	pub host: String,
	pub paths: Vec<String>,
	pub tags: Vec<String>,
	/// The snapshot of the same computer, date and folders that has everything this one has.
	pub keep: String,
	/// How many files that one has and this one does not.
	pub missing_files: u64,
}

#[schema]
pub struct RemovedRow {
	pub id: String,
	pub repo: String,
	pub snapshot: String,
	pub time: Time,
	pub host: String,
	pub paths: Vec<String>,
	pub tags: Vec<String>,
	pub removed_at: Option<Time>,
}

#[schema]
pub struct GetCleanupOut {
	pub repos: Vec<CleanupRepo>,
	pub leftovers: Vec<LeftoverRow>,
	pub removed: Vec<RemovedRow>,
}

/// The snapshots that another one makes needless, as when a backup was run again for the files it could
/// not read, and those that were removed and can be put back.
#[route(
	"GET /api/owner/cleanup",
	summary = "Snapshots to clean up",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
)]
fn get_cleanup( c: &Ctx ) -> Result<GetCleanupOut> {
	let library = library( c )?;
	let ( mut repos , mut leftovers ) = ( Vec::new() , Vec::new() );
	for repo in library.repos().iter() {
		let name = &repo.entry.name;
		repos.push( CleanupRepo { name: name.clone() , problem: problem( repo ).map( str::to_string ) } );
		// One repo that does not open does not hide the others.
		for one in library.leftovers( repo ).unwrap_or_default() {
			leftovers.push( LeftoverRow {
				repo: name.clone(),
				snapshot: one.snapshot.id,
				time: time_of( one.snapshot.time ),
				host: one.snapshot.host,
				paths: one.snapshot.paths,
				tags: one.snapshot.tags,
				keep: one.keep.id,
				missing_files: one.missing,
			});
		}
	}
	let removed = library.removed_snapshots()?.into_iter().map( |( repo , one )| removed_row( &repo.entry.name , one ) ).collect();
	Ok( GetCleanupOut { repos , leftovers , removed } )
}

fn removed_row( repo: &str , one: RemovedSnapshot ) -> RemovedRow {
	RemovedRow {
		id: one.id,
		repo: repo.to_string(),
		snapshot: one.snapshot,
		time: time_of( one.time ),
		host: one.host,
		paths: one.paths,
		tags: one.tags,
		removed_at: one.removed_at,
	}
}

#[schema]
pub struct OnlyInSnapshotIn {
	#[field( query )]
	pub repo: String,
	/// The whole id of a snapshot.
	#[field( query )]
	pub snapshot: String,
}

#[schema]
pub struct OnlyInSnapshotOut {
	/// How many files no other snapshot of the repo has, at any path.
	pub files: u64,
	pub bytes: u64,
	/// The paths of some of them.
	pub some: Vec<String>,
}

/// What would be in no snapshot of its repo any more if this one was removed.
#[route(
	"GET /api/owner/cleanup/only",
	summary = "What only one snapshot has",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 503 ],
)]
fn only_in_snapshot( c: &Ctx , input: OnlyInSnapshotIn ) -> Result<OnlyInSnapshotOut> {
	let only = library( c )?.only_in( &input.repo , &input.snapshot )?;
	Ok( OnlyInSnapshotOut { files: only.files , bytes: only.bytes , some: only.some } )
}

#[schema]
pub struct RemoveSnapshotIn {
	pub repo: String,
	/// The whole id of the snapshot to remove.
	pub snapshot: String,
	/// The snapshot that has everything it has. restic compares the two first, and nothing is removed
	/// if that is not so. Empty to remove it whatever others have.
	#[field( default = "" )]
	pub keep: String,
	/// Without `keep`: how many files that no other snapshot has may go, as GET /api/owner/cleanup/only
	/// gave it. With more than that, nothing is removed.
	#[field( default = 0 )]
	pub lost_files: u64,
}

#[schema]
pub struct RemoveSnapshotOut {
	/// What puts it back.
	pub id: String,
}

/// Take a snapshot off a repo's list. No file contents are deleted, so this frees no space, and the
/// snapshot can be put back until somebody prunes the repo with restic.
#[route(
	"POST /api/owner/cleanup/remove",
	summary = "Remove a snapshot",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 , 503 ],
)]
fn remove_snapshot( c: &Ctx , input: RemoveSnapshotIn ) -> Result<RemoveSnapshotOut> {
	let because = if input.keep.is_empty() { Because::Accepted( input.lost_files ) } else { Because::Kept( &input.keep ) };
	let one = library( c )?.remove_snapshot( &input.repo , &input.snapshot , because )?;
	let detail = json!( { "repo": input.repo , "snapshot": input.snapshot , "kept": input.keep , "paths": one.paths } );
	c.audit( Kind::Admin , "snapshot removed" , detail );
	follow( c );
	Ok( RemoveSnapshotOut { id: one.id } )
}

#[schema]
pub struct PutSnapshotBackIn {
	#[field( path )]
	pub id: String,
}

#[schema]
pub struct PutSnapshotBackOut {
	pub ok: bool,
}

/// Put a removed snapshot back, with its old id. It is refused when the repo no longer has all of its
/// files.
#[route(
	"POST /api/owner/cleanup/removed/{id}/put-back",
	summary = "Put a snapshot back",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 , 503 ],
)]
fn put_snapshot_back( c: &Ctx , input: PutSnapshotBackIn ) -> Result<PutSnapshotBackOut> {
	let ( repo , one ) = library( c )?.put_back( &input.id )?;
	c.audit( Kind::Admin , "snapshot put back" , json!( { "repo": repo , "snapshot": one.snapshot } ) );
	follow( c );
	Ok( PutSnapshotBackOut { ok: true } )
}

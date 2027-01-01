//! Restic jobs that run on the host beside this app, and how much room the
//! backups take. Only to look at.

use std::collections::HashMap;

use macros::{ route , schema };

use super::restic::library;
use crate::errors::Result;
use crate::http::Ctx;
use crate::index::Snapshot;
use crate::restic::outside_jobs::{ self , Job , Step };
use crate::time::Time;

#[schema]
pub struct ResticJobStep {
	pub id: String,
	pub title: String,
	/// pending, running, interrupted, failed or done.
	pub status: String,
	/// Null while restic is still working it out.
	pub percent: Option<f64>,
	pub started: Option<Time>,
	pub ended: Option<Time>,
	/// When it is likely to be done.
	pub finish: Option<Time>,
	/// Which snapshot it is at, when it goes through several.
	pub part: Option<u64>,
	pub parts: Option<u64>,
	pub count_done: Option<u64>,
	pub count_total: Option<u64>,
	/// What is counted, such as files.
	pub count_of: String,
	pub bytes_done: Option<u64>,
	pub bytes_total: Option<u64>,
	/// How many files could not be read so far.
	pub errors: u64,
	/// What went wrong in a step that is done all the same.
	pub warning: Option<String>,
	/// How many files a backup went through.
	pub files: Option<u64>,
	pub bytes_read: Option<u64>,
	pub bytes_added: Option<u64>,
	/// What did not have to be stored, as the repo had it already or it was compressed.
	pub bytes_saved: Option<u64>,
}

#[schema]
pub struct ResticJob {
	pub name: String,
	pub title: String,
	/// running, waiting, stopped, failed, silent or done. A silent one should be running, but no longer
	/// tells how it goes.
	pub status: String,
	pub message: Option<String>,
	pub updated: Time,
	pub steps: Vec<ResticJobStep>,
}

#[schema]
pub struct RepoStored {
	pub name: String,
	pub backups: u64,
	/// The size of the files in all backups together.
	pub held_bytes: u64,
	/// What the repo takes on its drive. Null while it was not counted, and for a remote.
	pub stored_bytes: Option<u64>,
}

#[schema]
pub struct ListResticJobsOut {
	/// docker.restic_jobs_dir is set.
	pub enabled: bool,
	pub jobs: Vec<ResticJob>,
	pub repos: Vec<RepoStored>,
}

/// The restic jobs that run on the server beside this app, and what each repo holds.
#[route(
	"GET /api/owner/restic-jobs",
	summary = "Restic jobs on the server",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
)]
fn list_restic_jobs( c: &Ctx ) -> Result<ListResticJobsOut> {
	let library = library( c )?;
	let root = outside_jobs::root( &c.app.config() );
	let now = Time::now().unix_millis() as f64 / 1000.0;
	let jobs = root.as_deref().map( outside_jobs::list ).unwrap_or_default();
	let mut repos = Vec::new();
	for repo in library.repos().iter() {
		let snapshots = match &repo.index {
			Some( index ) => index.store.read( |tx| index.snapshots( tx ) )?,
			None => Vec::new(),
		};
		let ( backups , held_bytes ) = held( &snapshots );
		let folder = repo.last_folder();
		repos.push( RepoStored {
			name: repo.entry.name.clone(),
			backups,
			held_bytes,
			stored_bytes: folder.as_ref().and_then( |files| files.folder() ).and_then( |folder| library.sizes.of( folder ) ),
		});
	}
	repos.sort_by_key( |repo| repo.name.to_lowercase() );
	Ok( ListResticJobsOut { enabled: root.is_some() , jobs: jobs.into_iter().map( |job| shown( job , now ) ).collect() , repos } )
}

/// How many backups there are, and the size of their files. A backup that ran
/// again leaves a second snapshot with the same date and folders: it is one.
fn held( snapshots: &[ Snapshot ] ) -> ( u64 , u64 ) {
	let mut sizes: HashMap<( i64 , &str , &[ String ] ) , u64> = HashMap::new();
	for snapshot in snapshots {
		let size = sizes.entry( ( snapshot.time.div_euclid( 1000 ) , &snapshot.host , &snapshot.paths ) ).or_default();
		*size = ( *size ).max( snapshot.size.unwrap_or( 0 ) );
	}
	( sizes.len() as u64 , sizes.values().sum() )
}

fn time( seconds: f64 ) -> Time {
	crate::index::query::time_of( ( seconds * 1000.0 ) as i64 )
}

fn shown( job: Job , now: f64 ) -> ResticJob {
	let is_live = job.is_live( now );
	let is_running = is_live && job.status == "running";
	ResticJob {
		status: if is_live { job.status } else { "silent".into() },
		name: job.name,
		title: job.title,
		message: job.message,
		updated: time( job.updated ),
		steps: job.steps.into_iter().map( |step| shown_step( step , is_running ) ).collect(),
	}
}

fn shown_step( step: Step , is_running: bool ) -> ResticJobStep {
	let ( count_done , count_total , count_of ) = match step.count {
		Some( ( done , total , of ) ) => ( Some( done ) , Some( total ) , of ),
		None => ( None , None , String::new() ),
	};
	let summary = step.summary.as_ref();
	// With unchanged files in it, the sums are not of the same files.
	let saved = summary.filter( |sum| sum.files_unmodified == 0 ).and_then( |sum| sum.total_bytes_processed.checked_sub( sum.data_added_packed? ) );
	ResticJobStep {
		id: step.id,
		title: step.title,
		status: if step.status == "running" && !is_running { "interrupted".into() } else { step.status },
		percent: step.percent.filter( |percent| percent.is_finite() ).map( |percent| percent.clamp( 0.0 , 100.0 ) ),
		started: step.started.map( time ),
		ended: step.ended.map( time ),
		finish: step.finish.map( time ),
		part: step.part.map( |part| part.0 ),
		parts: step.part.map( |part| part.1 ),
		count_done,
		count_total,
		count_of,
		bytes_done: step.bytes.map( |bytes| bytes.0 ),
		bytes_total: step.bytes.map( |bytes| bytes.1 ),
		errors: step.errors.unwrap_or( 0 ),
		warning: step.warning,
		files: summary.map( |sum| sum.total_files_processed ),
		bytes_read: summary.map( |sum| sum.total_bytes_processed ),
		bytes_added: summary.map( |sum| sum.data_added_packed.unwrap_or( sum.data_added ) ),
		bytes_saved: saved.filter( |saved| *saved > 0 ),
	}
}

#[cfg( test )]
mod tests {
	use super::*;

	#[test]
	fn a_backup_that_ran_twice_is_one() {
		let snapshot = |time: i64 , size: Option<u64>| Snapshot { time , size , host: "a".into() , paths: vec![ "/x".into() ] , ..Snapshot::default() };
		let all = [ snapshot( 1000 , Some( 5 ) ) , snapshot( 1900 , Some( 7 ) ) , snapshot( 2000 , None ) ];
		assert_eq!( held( &all ) , ( 2 , 7 ) );
	}

	#[test]
	fn a_job_that_went_silent_is_not_running() {
		let job = || Job { status: "running".into() , updated: 100.0 , steps: vec![ Step { status: "running".into() , ..Step::default() } ] , ..Job::default() };
		let live = shown( job() , 110.0 );
		assert_eq!( ( live.status.as_str() , live.steps[ 0 ].status.as_str() ) , ( "running" , "running" ) );
		let silent = shown( job() , 200.0 );
		assert_eq!( ( silent.status.as_str() , silent.steps[ 0 ].status.as_str() ) , ( "silent" , "interrupted" ) );
	}
}

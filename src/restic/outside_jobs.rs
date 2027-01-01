//! Restic jobs that run on the host beside this app (companion/jobs), to show
//! how they are doing. Their files are only read.

use std::collections::{ BTreeMap , HashMap };
use std::fs;
use std::path::{ Path , PathBuf };

use serde::Deserialize;
use serde::de::DeserializeOwned;

use crate::config::{ Config , IN_CONTAINER };

/// Where docker/run.sh mounts the two folders of `docker.restic_jobs_dir`.
const CONTAINER_JOBS: &str = "/run/restic-jobs";
/// The files are small. A larger one is not ours.
const LIMIT: u64 = 4 << 20;
/// A running job writes its state every 2 seconds.
const SILENT: f64 = 30.0;

#[derive( Debug , Clone , Default , Deserialize )]
#[serde( default )]
pub struct Job {
	pub name: String,
	pub title: String,
	/// running, waiting, stopped, failed or done.
	pub status: String,
	pub message: Option<String>,
	/// Seconds since 1970, as all times here.
	pub updated: f64,
	pub steps: Vec<Step>,
}

#[derive( Debug , Clone , Default , Deserialize )]
#[serde( default )]
pub struct Step {
	pub id: String,
	pub title: String,
	/// pending, running, failed or done.
	pub status: String,
	pub percent: Option<f64>,
	pub started: Option<f64>,
	pub ended: Option<f64>,
	/// When it is likely to be done.
	pub finish: Option<f64>,
	pub part: Option<( u64 , u64 )>,
	pub count: Option<( u64 , u64 , String )>,
	pub bytes: Option<( u64 , u64 )>,
	pub errors: Option<u64>,
	pub warning: Option<String>,
	pub summary: Option<Summary>,
}

#[derive( Debug , Clone , Default , Deserialize )]
#[serde( default )]
pub struct Summary {
	pub files_unmodified: u64,
	pub total_files_processed: u64,
	pub total_bytes_processed: u64,
	pub data_added: u64,
	pub data_added_packed: Option<u64>,
}

impl Job {
	/// Its program still tells how it goes.
	pub fn is_live( &self , now: f64 ) -> bool {
		!matches!( self.status.as_str() , "running" | "waiting" ) || now - self.updated < SILENT
	}

	/// Running, then stopped and failed, then waiting, then done.
	fn rank( &self ) -> u8 {
		match self.status.as_str() {
			"running" => 0,
			"waiting" => 2,
			"done" => 3,
			_ => 1,
		}
	}
}

/// Only what the order needs. What a job runs is never read out of here.
#[derive( Default , Deserialize )]
#[serde( default )]
struct Definition {
	steps: Vec<DefinedStep>,
}

#[derive( Default , Deserialize )]
#[serde( default )]
struct DefinedStep {
	needs: Vec<Need>,
}

#[derive( Default , Deserialize )]
#[serde( default )]
struct Need {
	job: Option<String>,
}

/// `docker.restic_jobs_dir` as this process sees it.
pub fn root( config: &Config ) -> Option<PathBuf> {
	let named = config.docker.restic_jobs_dir.as_str();
	if named.is_empty() {
		return None;
	}
	match named.strip_prefix( "~/" ) {
		_ if IN_CONTAINER => Some( CONTAINER_JOBS.into() ),
		Some( rest ) => Some( std::env::home_dir()?.join( rest ) ),
		None => Some( named.into() ),
	}
}

fn read_all<T: DeserializeOwned>( folder: &Path ) -> BTreeMap<String , T> {
	let files = fs::read_dir( folder ).into_iter().flatten().flatten().map( |file| file.path() );
	files
		.filter( |file| file.extension().is_some_and( |kind| kind == "json" ) )
		.filter( |file| fs::metadata( file ).is_ok_and( |facts| facts.is_file() && facts.len() <= LIMIT ) )
		.filter_map( |file| {
			let name = file.file_stem()?.to_str()?.to_string();
			Some( ( name , serde_json::from_slice( &fs::read( &file ).ok()? ).ok()? ) )
		})
		.collect()
}

/// Every job, in the order to show them.
pub fn list( root: &Path ) -> Vec<Job> {
	let needs: HashMap<String , Vec<String>> = read_all::<Definition>( &root.join( "defs" ) )
		.into_iter()
		.map( |( name , one )| ( name , one.steps.into_iter().flat_map( |step| step.needs ).filter_map( |need| need.job ).collect() ) )
		.collect();
	let mut jobs: Vec<Job> = read_all::<Job>( &root.join( "state" ) )
		.into_iter()
		.map( |( name , mut job )| {
			job.message = job.message.map( |message| without_passwords( &message ) ).filter( |message| !message.is_empty() );
			Job { name , ..job }
		})
		.collect();
	// Not by the last change alone: waiting jobs all change every 2 seconds.
	jobs.sort_by( |a , b| {
		let done = |job: &Job| if job.status == "done" { -job.updated } else { 0.0 };
		let place = |job: &Job| if job.status == "done" { 0 } else { queue_place( &needs , &job.name , &mut Vec::new() ) };
		a.rank().cmp( &b.rank() )
			.then_with( || place( a ).cmp( &place( b ) ) )
			.then_with( || done( a ).total_cmp( &done( b ) ) )
			.then_with( || a.name.cmp( &b.name ) )
	});
	jobs
}

/// How many jobs have to finish before this one.
fn queue_place( needs: &HashMap<String , Vec<String>> , name: &str , seen: &mut Vec<String> ) -> usize {
	if seen.iter().any( |one| one == name ) {
		return 0;
	}
	seen.push( name.to_string() );
	let place = needs.get( name ).into_iter().flatten().map( |before| 1 + queue_place( needs , before , seen ) ).max().unwrap_or( 0 );
	seen.pop();
	place
}

/// What restic says of a failure can name the password file.
fn without_passwords( message: &str ) -> String {
	message.lines().filter( |line| !line.to_lowercase().contains( "pass" ) ).collect::<Vec<_>>().join( "\n" ).trim().to_string()
}

#[cfg( test )]
mod tests {
	use serde_json::json;

	use super::*;

	#[test]
	fn jobs_come_in_the_order_they_run() {
		let folder = tempfile::tempdir().unwrap();
		let root = folder.path();
		for name in [ "defs" , "state" ] {
			fs::create_dir( root.join( name ) ).unwrap();
		}
		let put = |name: &str , status: &str , updated: f64 , needs: &[ &str ]| {
			let needs: Vec<_> = needs.iter().map( |job| json!( { "job": job , "say": "Waiting" } ) ).chain( [ json!( { "path": "/mnt/x" , "say": "Drive" } ) ] ).collect();
			let defined = json!( { "title": name , "steps": [ { "id": "a" , "needs": needs , "cmd": [ "restic" , "--password-file" , "/secret/key" ] } ] } );
			let state = json!( {
				"name": name , "title": name , "status": status , "updated": updated , "message": "Fatal: no\nresolving password failed: /secret/key",
				"steps": [ { "id": "a" , "title": "A" , "status": "running" , "count": [ 1 , 2 , "files" ] , "bytes": [ 3 , 4 ] , "part": [ 1 , 5 ] , "percent": 12.5 , "last_line": "x" } ],
			} );
			fs::write( root.join( format!( "defs/{name}.json" ) ) , defined.to_string() ).unwrap();
			fs::write( root.join( format!( "state/{name}.json" ) ) , state.to_string() ).unwrap();
		};
		put( "old" , "done" , 10.0 , &[] );
		put( "new" , "done" , 20.0 , &[] );
		put( "a-last" , "waiting" , 50.0 , &[ "b-next" ] );
		put( "b-next" , "waiting" , 50.0 , &[ "now" ] );
		put( "broken" , "failed" , 5.0 , &[] );
		put( "now" , "running" , 50.0 , &[] );
		fs::write( root.join( "state/half.json" ) , "{" ).unwrap();
		fs::write( root.join( "state/now.log" ) , "" ).unwrap();
		let jobs = list( root );
		let names: Vec<&str> = jobs.iter().map( |job| job.name.as_str() ).collect();
		assert_eq!( names , [ "now" , "broken" , "b-next" , "a-last" , "new" , "old" ] );
		assert_eq!( jobs[ 0 ].message.as_deref() , Some( "Fatal: no" ) );
		assert!( !format!( "{jobs:?}" ).contains( "secret" ) );
		assert_eq!( jobs[ 0 ].steps[ 0 ].count , Some( ( 1 , 2 , "files".into() ) ) );
		assert!( jobs[ 0 ].is_live( 60.0 ) && !jobs[ 0 ].is_live( 90.0 ) && jobs[ 5 ].is_live( 1e9 ) );
	}

	#[test]
	fn jobs_that_wait_for_each_other_have_an_end() {
		let needs = HashMap::from( [ ( "a".to_string() , vec![ "b".to_string() ] ) , ( "b".to_string() , vec![ "a".to_string() ] ) ] );
		assert_eq!( queue_place( &needs , "a" , &mut Vec::new() ) , 2 );
	}
}

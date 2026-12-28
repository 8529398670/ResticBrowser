//! One backup, from asking the server for a run to telling it how that ended.

use std::io::{ BufRead , BufReader , Write };
use std::path::Path;
use std::process::{ Child , Stdio };
use std::sync::{ Arc , Mutex };
use std::time::{ Duration , Instant };

use anyhow::{ Context , Result };
use serde_json::Value;
use wire::{ Progress , Start , Started , State , Task };

use crate::drives::{ JUNK , PRIVACY };
use crate::link::Link;
use crate::place::Place;
use crate::proxy::Proxy;
use crate::ssh::quiet;

const REPORT_EVERY: Duration = Duration::from_secs( 3 );
/// The server gives a run up after half an hour without a word.
const TELL_FOR: Duration = Duration::from_secs( 30 * 60 );

/// What the output of restic has said so far.
#[derive( Default )]
struct Heard {
	progress: Progress,
	errors: u64,
	first_error: String,
	/// The last thing it said that was no JSON, or that it ended with.
	complaint: String,
}

impl Heard {
	fn line( &mut self , line: &str ) {
		let Ok( said ) = serde_json::from_str::<Value>( line ) else {
			if !line.trim().is_empty() {
				self.complaint = line.trim().chars().take( 500 ).collect();
			}
			return;
		};
		let number = |name: &str| said[ name ].as_u64().unwrap_or( 0 );
		let progress = &mut self.progress;
		match said[ "message_type" ].as_str().unwrap_or_default() {
			"status" => {
				progress.files_done = number( "files_done" );
				progress.files_total = number( "total_files" );
				progress.bytes_done = number( "bytes_done" );
				progress.bytes_total = number( "total_bytes" );
			}
			"summary" => {
				progress.files_new = number( "files_new" );
				progress.files_changed = number( "files_changed" );
				progress.bytes_added = said[ "data_added_packed" ].as_u64().unwrap_or_else( || number( "data_added" ) );
				progress.files_total = number( "total_files_processed" );
				progress.files_done = progress.files_total;
				progress.bytes_total = number( "total_bytes_processed" );
				progress.bytes_done = progress.bytes_total;
				progress.snapshot = said[ "snapshot_id" ].as_str().unwrap_or_default().to_string();
			}
			"error" => {
				self.errors += 1;
				if self.first_error.is_empty() {
					let message = said[ "error" ][ "message" ].as_str().or_else( || said[ "error" ].as_str() );
					self.first_error = message.unwrap_or( "a file could not be read" ).chars().take( 300 ).collect();
				}
			}
			"exit_error" => self.complaint = said[ "message" ].as_str().unwrap_or_default().chars().take( 500 ).collect(),
			_ => {}
		}
	}

	/// What to say in the end, from the code restic ended with.
	fn ended( mut self , code: Option<i32> ) -> Progress {
		let is_denied = cfg!( target_os = "macos" ) && self.first_error.contains( "operation not permitted" );
		let hint = if is_denied { format!( " {PRIVACY}" ) } else { String::new() };
		let unread = format!( "{} files or folders could not be read, the first: {}.{hint}" , self.errors , self.first_error );
		( self.progress.state , self.progress.problem ) = match code {
			Some( 0 ) => ( State::Done , String::new() ),
			Some( 3 ) => ( State::Partial , unread ),
			_ if !self.complaint.is_empty() => ( State::Failed , self.complaint ),
			_ if self.errors > 0 => ( State::Failed , unread ),
			code => ( State::Failed , format!( "restic ended with {}" , code.map_or( "a signal".into() , |code| format!( "code {code}" ) ) ) ),
		};
		self.progress
	}
}

/// Ends restic when what runs it goes away.
struct Ends( Child );

impl Drop for Ends {
	fn drop( &mut self ) {
		let _ = self.0.kill();
		let _ = self.0.wait();
	}
}

/// Backs one folder up. An error means the server never let it begin.
/// `is_cancelled` is asked all along, with the run's id.
pub fn run(
	link: &Arc<Link>,
	place: &Place,
	task: &Task,
	folder: &Path,
	is_cancelled: impl Fn( &str ) -> bool,
) -> Result<Progress> {
	let started: Started = link.ask( "/api/client/runs" , &Start { task: task.id.clone() } )?;
	let progress = back_up( link , place , task , folder , &started , &is_cancelled ).unwrap_or_else( |err| Progress {
		state: State::Failed,
		problem: format!( "{err:#}" ),
		..Progress::default()
	});
	tell( link , &started.run , &progress );
	Ok( progress )
}

/// Says how it ended until the server has heard it.
fn tell( link: &Link , run: &str , progress: &Progress ) {
	let ( since , mut wait ) = ( Instant::now() , Duration::from_secs( 1 ) );
	while since.elapsed() < TELL_FOR {
		match link.post( &format!( "/api/client/runs/{run}/progress" ) , progress ) {
			Ok( _ ) => return,
			Err( fault ) if fault.status().is_some_and( |status| status < 500 && status != 429 ) => return,
			Err( _ ) => std::thread::sleep( wait ),
		}
		wait = ( wait * 2 ).min( Duration::from_secs( 60 ) );
	}
}

fn back_up(
	link: &Arc<Link>,
	place: &Place,
	task: &Task,
	folder: &Path,
	started: &Started,
	is_cancelled: &dyn Fn( &str ) -> bool,
) -> Result<Progress> {
	let proxy = Proxy::start( link.clone() , started.run.clone() )?;
	let mut command = quiet( place.restic() );
	command
		.args( [ "--json" , "--repo" , &format!( "rest:http://127.0.0.1:{}/" , proxy.port ) ] )
		.arg( "--cache-dir" )
		.arg( place.cache() )
		.args( [ "backup" , "--skip-if-unchanged" , "--host" , &started.host ] )
		// Its last snapshot is found by the task's tag, wherever the drive was.
		.args( [ "--group-by" , "host,tags" , "--tag" , &started.tags.join( "," ) ] )
		.args( JUNK.iter().map( |name| format!( "--iexclude={name}" ) ) )
		.args( task.excludes.iter().map( |pattern| format!( "--exclude={pattern}" ) ) )
		.arg( "--" )
		.arg( folder )
		.envs( proxy.environment() )
		.env( "RESTIC_PROGRESS_FPS" , "0.5" );
	// Nothing set for a restic of her own may change what this one does.
	for name in [ "RESTIC_REPOSITORY" , "RESTIC_REPOSITORY_FILE" , "RESTIC_PASSWORD" , "RESTIC_PASSWORD_FILE" , "RESTIC_PASSWORD_COMMAND" , "RESTIC_KEY_HINT" , "RESTIC_FEATURES" , "HTTP_PROXY" , "http_proxy" ] {
		command.env_remove( name );
	}
	let mut child = command
		.stdin( Stdio::piped() )
		.stdout( Stdio::piped() )
		.stderr( Stdio::piped() )
		.spawn()
		.context( "restic did not start" )?;
	if let Some( mut input ) = child.stdin.take() {
		// Not in its arguments or its environment, where others can look.
		let _ = writeln!( input , "{}" , started.password );
	}
	let heard = Arc::new( Mutex::new( Heard::default() ) );
	let output = child.stdout.take().map( |output| listen( output , heard.clone() ) );
	let errors = child.stderr.take().map( |errors| listen( errors , heard.clone() ) );
	let mut child = Ends( child );
	let _awake = stay_awake( child.0.id() );

	let ( mut told , address ) = ( Instant::now() , format!( "/api/client/runs/{}/progress" , started.run ) );
	let status = loop {
		if let Some( status ) = child.0.try_wait()? {
			break status;
		}
		if is_cancelled( &started.run ) {
			let progress = lock( &heard ).progress.clone();
			return Ok( Progress { state: State::Cancelled , ..progress } );
		}
		if let Some( reason ) = proxy.over() {
			let progress = lock( &heard ).progress.clone();
			return Ok( Progress { state: State::Failed , problem: reason , ..progress } );
		}
		if told.elapsed() > REPORT_EVERY {
			let progress = lock( &heard ).progress.clone();
			let _ = link.post( &address , &progress );
			told = Instant::now();
		}
		std::thread::sleep( Duration::from_millis( 200 ) );
	};
	for thread in [ output , errors ].into_iter().flatten() {
		let _ = thread.join();
	}
	let heard = std::mem::take( &mut *lock( &heard ) );
	let progress = heard.ended( status.code() );
	// What the server said is a better reason than what restic made of it.
	Ok( match proxy.over() {
		Some( reason ) if progress.state == State::Failed => Progress { problem: reason , ..progress },
		_ => progress,
	})
}

fn lock( heard: &Mutex<Heard> ) -> std::sync::MutexGuard<'_ , Heard> {
	heard.lock().unwrap_or_else( |err| err.into_inner() )
}

fn listen( from: impl std::io::Read + Send + 'static , heard: Arc<Mutex<Heard>> ) -> std::thread::JoinHandle<()> {
	std::thread::spawn( move || {
		let mut from = BufReader::new( from );
		let mut line = Vec::new();
		while from.read_until( b'\n' , &mut line ).is_ok_and( |read| read > 0 ) {
			lock( &heard ).line( &String::from_utf8_lossy( &line ) );
			line.clear();
		}
	})
}

/// A Mac that nobody touches would sleep in the middle of it.
fn stay_awake( restic: u32 ) -> Option<Ends> {
	if !cfg!( target_os = "macos" ) {
		return None;
	}
	let mut command = quiet( "/usr/bin/caffeinate" );
	command.args( [ "-i" , "-w" , &restic.to_string() ] );
	command.stdin( Stdio::null() ).stdout( Stdio::null() ).stderr( Stdio::null() ).spawn().ok().map( Ends )
}

#[cfg( test )]
mod tests {
	use super::*;

	fn heard( lines: &[ &str ] ) -> Heard {
		let mut heard = Heard::default();
		lines.iter().for_each( |line| heard.line( line ) );
		heard
	}

	#[test]
	fn the_summary_says_how_it_went() {
		let done = heard( &[
			r#"{"message_type":"status","percent_done":0.5,"total_files":4,"files_done":2,"total_bytes":100,"bytes_done":50}"#,
			r#"{"message_type":"summary","files_new":1,"files_changed":2,"data_added":90,"data_added_packed":40,"total_files_processed":4,"total_bytes_processed":100,"snapshot_id":"ab"}"#,
		] )
		.ended( Some( 0 ) );
		assert_eq!( done.state , State::Done );
		assert_eq!( ( done.files_new , done.files_changed , done.bytes_added , done.bytes_done ) , ( 1 , 2 , 40 , 100 ) );
		assert_eq!( done.snapshot , "ab" );
	}

	#[test]
	fn files_that_could_not_be_read_make_it_partial() {
		let error = r#"{"message_type":"error","error":{"message":"open /x: denied"},"during":"archival","item":"/x"}"#;
		let partial = heard( &[ error , error ] ).ended( Some( 3 ) );
		assert_eq!( partial.state , State::Partial );
		assert!( partial.problem.starts_with( "2 files or folders could not be read, the first: open /x: denied." ) );
	}

	#[test]
	fn a_failure_says_what_restic_said() {
		let said = r#"{"message_type":"exit_error","code":12,"message":"Fatal: wrong password or no key found"}"#;
		assert_eq!( heard( &[ said ] ).ended( Some( 12 ) ).problem , "Fatal: wrong password or no key found" );
		assert_eq!( heard( &[ "Fatal: no" ] ).ended( Some( 1 ) ).problem , "Fatal: no" );
		assert!( heard( &[] ).ended( None ).problem.contains( "a signal" ) );
	}
}

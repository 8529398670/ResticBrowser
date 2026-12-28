//! What runs all the time: one thread asks the server for work, and the main
//! one does it, a backup at a time.

use std::collections::{ HashMap , HashSet };
use std::sync::{ Arc , Condvar , Mutex , MutexGuard };
use std::time::{ Duration , Instant };

use anyhow::{ Result , bail };
use jiff::Timestamp;
use jiff::tz::TimeZone;
use serde::{ Deserialize , Serialize };
use wire::{ About , Drive , Orders , Poll , Standing , Task , Via };

use crate::drives::{ self , Drives };
use crate::link::{ Fault , Link , keep_tunnel };
use crate::place::{ Place , SYSTEM , Settings };
use crate::{ autostart , backup , install , schedule , ssh , update };

/// How soon a due backup, or a drive that is there again, is noticed.
const LOOK_EVERY: Duration = Duration::from_secs( 5 );
/// How soon a host that did not work is tried again.
const TUNNEL_AGAIN: Duration = Duration::from_secs( 5 * 60 );
/// Polls that may fail through a tunnel before HTTPS is tried.
const TUNNEL_FAILS: u32 = 2;
/// How long a task waits after it ran or could not start.
const HOLD: Duration = Duration::from_secs( 60 );
const UPDATE_AGAIN: Duration = Duration::from_secs( 60 * 60 );
const LONGEST_WAIT: Duration = Duration::from_secs( 60 );
const UNLINKED_WAIT: Duration = Duration::from_secs( 10 * 60 );

/// What `restic-client status` shows.
#[derive( Default , Serialize , Deserialize )]
#[serde( default )]
pub struct Status {
	pub at: i64,
	pub via: Via,
	/// Why the server was not reached.
	pub problem: String,
	pub ssh_problem: String,
	pub running: String,
	pub tasks: Vec<Task>,
	pub standing: Vec<Standing>,
}

#[derive( Default )]
struct State {
	tasks: Vec<Task>,
	drives: Vec<Drive>,
	/// Polls begun. The answer to one from before a backup ended does not know
	/// of that backup.
	polls: u64,
	trusted_from: u64,
	cancel: Vec<String>,
	program: String,
	restic: String,
	running: String,
	is_unlinked: bool,
}

struct Shared {
	place: Place,
	link: Arc<Link>,
	state: Mutex<State>,
	changed: Condvar,
}

impl Shared {
	fn lock( &self ) -> MutexGuard<'_ , State> {
		self.state.lock().unwrap_or_else( |err| err.into_inner() )
	}
}

pub fn serve( place: Place ) -> Result<()> {
	let settings = place.settings()?;
	// The copy an update replaces needs a moment to go.
	let started = Instant::now();
	let _lock = loop {
		if let Some( lock ) = place.lock()? {
			break lock;
		}
		if started.elapsed() > Duration::from_secs( 10 ) {
			bail!( "restic-client is running already" );
		}
		std::thread::sleep( Duration::from_millis( 200 ) );
	};
	place.log( "started" );
	let shared = Arc::new( Shared {
		link: Arc::new( Link::new( &settings ) ),
		place,
		state: Mutex::default(),
		changed: Condvar::new(),
	});
	let asks = shared.clone();
	std::thread::spawn( move || {
		ask( &asks , settings );
	});
	work( &shared )
}

/// How each task stands, by the clock of this computer.
fn standing( tasks: &[ Task ] , drives: &[ Drive ] , now: i64 ) -> Vec<Standing> {
	let zone = TimeZone::system();
	tasks
		.iter()
		.map( |task| {
			let next = schedule::next( task , now , &zone );
			let missing = next.is_some_and( |next| next <= now ) && drives::find( task , drives ).is_err();
			Standing { task: task.id.clone() , next , missing }
		})
		.collect()
}

fn ask( shared: &Arc<Shared> , mut settings: Settings ) {
	let mut known = Drives::default();
	let ( mut seen , mut wait ) = ( 0 , Duration::from_secs( 1 ) );
	let mut ssh_problem = String::new();
	let mut tried: Option<( String , Instant )> = None;
	let mut failed = 0;
	let answering: Arc<Mutex<HashSet<String>>> = Arc::default();
	let hostname = install::hostname();
	loop {
		let is_due = tried.as_ref().is_none_or( |( host , at )| *host != settings.ssh_host || at.elapsed() > TUNNEL_AGAIN );
		let was_ssh = shared.link.via() == Via::Ssh;
		// One that just broke is made again at once.
		if is_due || ( ssh_problem.is_empty() && !was_ssh && !settings.ssh_host.is_empty() ) {
			tried = Some( ( settings.ssh_host.clone() , Instant::now() ) );
			let result = keep_tunnel( &shared.link , &shared.place , &settings.ssh_host , settings.port );
			let problem = result.err().unwrap_or_default();
			if problem != ssh_problem && !problem.is_empty() {
				shared.place.log( &problem );
			}
			ssh_problem = problem;
		}
		let drives = known.list();
		let ( tasks , number ) = {
			let mut state = shared.lock();
			state.drives = drives.clone();
			state.polls += 1;
			( state.tasks.clone() , state.polls )
		};
		shared.changed.notify_all();
		let now = Timestamp::now().as_second();
		let about = About {
			hostname: hostname.clone(),
			system: SYSTEM.into(),
			via: shared.link.via(),
			ssh_hosts: ssh::hosts( &shared.place.home ),
			ssh_problem: ssh_problem.clone(),
			home: shared.place.home.display().to_string(),
			tasks: standing( &tasks , &drives , now ),
			drives,
		};
		let answer: Result<Orders , Fault> = shared.link.ask( "/api/client/poll" , &Poll { seen , about: about.clone() } );
		let status = Status {
			at: now,
			via: about.via,
			problem: answer.as_ref().err().map( Fault::to_string ).unwrap_or_default(),
			ssh_problem: ssh_problem.clone(),
			running: shared.lock().running.clone(),
			tasks: answer.as_ref().map_or( tasks , |orders| orders.tasks.clone() ),
			standing: about.tasks,
		};
		if let Ok( text ) = serde_json::to_vec_pretty( &status ) {
			let _ = shared.place.write( &shared.place.status() , &text );
		}
		let orders = match answer {
			Ok( orders ) => orders,
			Err( fault ) => {
				let is_unlinked = fault.status() == Some( 401 );
				failed += 1;
				// ssh can be fine and what it leads to gone, as when the server's
				// port changed. The new one only comes with an answer.
				if about.via == Via::Ssh && !is_unlinked && failed >= TUNNEL_FAILS {
					ssh_problem = format!( "ssh {} works, but the server does not answer through it" , settings.ssh_host );
					shared.place.log( &ssh_problem );
					shared.link.close_tunnel();
					tried = Some( ( settings.ssh_host.clone() , Instant::now() ) );
					failed = 0;
				}
				let mut state = shared.lock();
				if is_unlinked && !state.is_unlinked {
					shared.place.log( "the server does not know this computer any more" );
				}
				state.is_unlinked = is_unlinked;
				if is_unlinked {
					state.tasks.clear();
				}
				drop( state );
				shared.changed.notify_all();
				std::thread::sleep( if is_unlinked { UNLINKED_WAIT } else { wait } );
				wait = ( wait * 2 ).min( LONGEST_WAIT );
				continue;
			}
		};
		wait = Duration::from_secs( 1 );
		failed = 0;
		seen = orders.seen;
		// By this computer's clock, which may be another one.
		let ahead = Timestamp::now().as_second() - orders.now;
		if ( &orders.ssh_host , orders.port ) != ( &settings.ssh_host , settings.port ) {
			settings.ssh_host = orders.ssh_host.clone();
			settings.port = orders.port;
			tried = None;
			if let Err( err ) = shared.place.save( &settings ) {
				shared.place.log( &format!( "{err:#}" ) );
			}
		}
		for look in orders.looks {
			if !answering.lock().unwrap_or_else( |err| err.into_inner() ).insert( look.id.clone() ) {
				continue;
			}
			let ( link , answering ) = ( shared.link.clone() , answering.clone() );
			std::thread::spawn( move || {
				let _ = link.post( &format!( "/api/client/looks/{}" , look.id ) , &drives::look( &look.path ) );
				answering.lock().unwrap_or_else( |err| err.into_inner() ).remove( &look.id );
			});
		}
		let mut state = shared.lock();
		state.is_unlinked = false;
		state.cancel = orders.cancel;
		state.program = orders.program;
		state.restic = orders.restic;
		if number >= state.trusted_from {
			state.tasks = orders.tasks.into_iter().map( |task| by_own_clock( task , ahead ) ).collect();
		} else {
			// Has the server answer the next one at once.
			seen = 0;
		}
		drop( state );
		shared.changed.notify_all();
	}
}

fn by_own_clock( task: Task , ahead: i64 ) -> Task {
	Task {
		made_at: task.made_at + ahead,
		last_start: task.last_start.map( |at| at + ahead ),
		last_success: task.last_success.map( |at| at + ahead ),
		..task
	}
}

/// The task to run now, and where its folder is.
fn due(
	state: &State,
	held: &HashMap<String , Instant>,
	rested: &HashMap<String , Instant>,
) -> Option<( Task , std::path::PathBuf )> {
	let ( now , zone ) = ( Timestamp::now().as_second() , TimeZone::system() );
	let is_in = |map: &HashMap<String , Instant> , task: &Task| map.get( &task.id ).is_some_and( |until| *until > Instant::now() );
	// One somebody asks for does not have to rest.
	let mut ready: Vec<( i64 , &Task )> = state
		.tasks
		.iter()
		.filter( |task| !is_in( held , task ) && ( task.wanted || !is_in( rested , task ) ) )
		.filter_map( |task| Some( ( schedule::next( task , now , &zone )? , task ) ) )
		.filter( |( at , _ )| *at <= now )
		.collect();
	ready.sort_by_key( |( at , task )| ( !task.wanted , *at ) );
	ready.into_iter().find_map( |( _ , task )| Some( ( task.clone() , drives::find( task , &state.drives ).ok()? ) ) )
}

fn work( shared: &Shared ) -> Result<()> {
	let own = update::hash_of( &std::env::current_exe()? ).unwrap_or_default();
	let is_installed = std::env::current_exe()?.canonicalize().ok() == shared.place.program().canonicalize().ok();
	let mut held: HashMap<String , Instant> = HashMap::new();
	let mut rested: HashMap<String , Instant> = HashMap::new();
	let mut update_from = Instant::now();
	loop {
		let state = shared.lock();
		let ( state , _ ) = shared.changed.wait_timeout( state , LOOK_EVERY ).unwrap_or_else( |err| err.into_inner() );
		let ( program , restic , found ) = ( state.program.clone() , state.restic.clone() , due( &state , &held , &rested ) );
		drop( state );
		if is_installed && update_from <= Instant::now() {
			match update::program( &shared.link , &shared.place , &own , &program ) {
				Ok( true ) => return autostart::again( &shared.place ),
				Ok( false ) => {}
				Err( err ) => {
					shared.place.log( &format!( "no update: {err:#}" ) );
					update_from = Instant::now() + UPDATE_AGAIN;
				}
			}
		}
		let Some( ( task , _ ) ) = found else { continue };
		// What is mounted can have changed since the last look, so it is looked at
		// again, with nothing remembered.
		let Ok( folder ) = drives::find( &task , &Drives::default().list() ) else { continue };
		if let Err( err ) = update::restic( &shared.link , &shared.place , &restic ) {
			shared.place.log( &format!( "no restic: {err:#}" ) );
			held.insert( task.id , Instant::now() + HOLD );
			continue;
		}
		shared.place.log( &format!( "backing up {} ({})" , task.name , folder.display() ) );
		shared.lock().running = task.name.clone();
		let is_cancelled = |run: &str| {
			let state = shared.lock();
			state.is_unlinked || state.cancel.iter().any( |known| known == run )
		};
		match backup::run( &shared.link , &shared.place , &task , &folder , is_cancelled ) {
			Ok( done ) => {
				shared.place.log( &format!( "{}: {:?} {}" , task.name , done.state , done.problem ) );
				rested.insert( task.id.clone() , Instant::now() + HOLD );
			}
			Err( err ) => {
				shared.place.log( &format!( "{} did not start: {err:#}" , task.name ) );
				held.insert( task.id.clone() , Instant::now() + HOLD );
			}
		}
		let mut state = shared.lock();
		state.running.clear();
		// Until the server says how things stand now.
		state.tasks.clear();
		state.trusted_from = state.polls + 1;
	}
}

#[cfg( test )]
mod tests {
	use super::*;

	#[test]
	fn a_wrong_clock_does_not_make_a_done_backup_due_again() {
		let now = Timestamp::now().as_second();
		// This clock is ten minutes ahead. The backup of a minute ago has a
		// server time from before it was due.
		let due = Timestamp::from_second( now - 60 ).unwrap().to_zoned_datetime( TimeZone::UTC );
		let task = Task {
			at: Some( due.strftime( "%H:%M" ).to_string() ),
			last_start: Some( now - 640 ),
			last_success: Some( now - 630 ),
			made_at: now - 10 * 24 * 60 * 60,
			..Task::default()
		};
		assert!( schedule::next( &task , now , &TimeZone::UTC ).unwrap() <= now );
		assert!( schedule::next( &by_own_clock( task , 600 ) , now , &TimeZone::UTC ).unwrap() > now );
	}
}

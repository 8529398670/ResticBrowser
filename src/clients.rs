//! What is known of the linked computers right now: who is asking for work,
//! what they were asked and have not answered, and how their backups go. What
//! has to outlast a restart is in `models::clients`.

use std::collections::HashMap;
use std::path::PathBuf;
use std::sync::{ Condvar , Mutex , MutexGuard };
use std::time::{ Duration , Instant , SystemTime };

use wire::{ About , Listing , Look , Progress , State };

use crate::app::App;
use crate::encryption;
use crate::errors::{ Result , unavailable };
use crate::models::clients::{ self , Run };
use crate::restic::store::{ self , Name };

/// Told to pages when a computer, a backup or a run changed.
pub const TOPIC: &str = "clients";
/// How long an answer with nothing new in it is held back. Proxies end a
/// request that takes much longer.
const PATIENCE: Duration = Duration::from_secs( 25 );
/// A client asks again at once, so one that was quiet this long is gone.
const ONLINE: Duration = Duration::from_secs( 45 );
const LOOK_PATIENCE: Duration = Duration::from_secs( 20 );
/// A run nobody spoke of for this long is over: the computer sleeps or is off.
const RUN_PATIENCE: Duration = Duration::from_secs( 30 * 60 );

#[derive( Default )]
struct Live {
	/// Grows with every change the client should hear of.
	seen: u64,
	heard: Option<Instant>,
	waiting: usize,
	about: Option<About>,
	looks: Vec<( Look , Option<Listing> )>,
	cancel: Vec<String>,
}

#[derive( Default )]
struct Inside {
	clients: HashMap<String , Live>,
	/// By run: how it goes, and when it was last heard of.
	runs: HashMap<String , ( Progress , Instant )>,
	hashes: HashMap<PathBuf , ( SystemTime , u64 , String )>,
	is_closed: bool,
}

/// What the next answer to a client says, besides its tasks.
#[derive( Default )]
pub struct News {
	pub seen: u64,
	pub looks: Vec<Look>,
	pub cancel: Vec<String>,
}

#[derive( Default )]
pub struct Hub {
	inside: Mutex<Inside>,
	changed: Condvar,
}

impl Inside {
	fn client( &mut self , id: &str ) -> &mut Live {
		self.clients.entry( id.to_string() ).or_insert_with( || Live {
			// Never what it was before a restart.
			seen: SystemTime::UNIX_EPOCH.elapsed().map_or( 1 , |passed| passed.as_millis() as u64 ),
			..Live::default()
		})
	}
}

impl Hub {
	fn lock( &self ) -> MutexGuard<'_ , Inside> {
		self.inside.lock().unwrap_or_else( |err| err.into_inner() )
	}

	/// Has a client ask again: there is something new for it.
	pub fn wake( &self , client: &str ) {
		self.lock().client( client ).seen += 1;
		self.changed.notify_all();
	}

	/// Keeps what a client says of itself. Answers whether that is news.
	pub fn hears( &self , client: &str , about: &About ) -> bool {
		let mut inside = self.lock();
		let live = inside.client( client );
		let was_online = is_online( live );
		live.heard = Some( Instant::now() );
		let is_new = live.about.as_ref() != Some( about );
		live.about = Some( about.clone() );
		is_new || !was_online
	}

	/// Waits until there is something the client has not seen.
	pub fn wait( &self , client: &str , seen: u64 ) -> News {
		let mut inside = self.lock();
		inside.client( client ).waiting += 1;
		let ( mut inside , _ ) = self
			.changed
			.wait_timeout_while( inside , PATIENCE , |inside| {
				!inside.is_closed && inside.clients.get( client ).is_some_and( |live| live.seen == seen )
			})
			.unwrap_or_else( |err| err.into_inner() );
		// It was unlinked meanwhile.
		let Some( live ) = inside.clients.get_mut( client ) else { return News::default() };
		live.waiting = live.waiting.saturating_sub( 1 );
		live.heard = Some( Instant::now() );
		News {
			seen: live.seen,
			looks: live.looks.iter().filter( |( _ , answer )| answer.is_none() ).map( |( look , _ )| look.clone() ).collect(),
			cancel: live.cancel.clone(),
		}
	}

	pub fn is_online( &self , client: &str ) -> bool {
		self.lock().clients.get( client ).is_some_and( is_online )
	}

	/// What it said of itself since the last restart.
	pub fn about( &self , client: &str ) -> Option<About> {
		self.lock().clients.get( client ).and_then( |live| live.about.clone() )
	}

	/// Asks a computer what is in one of its folders.
	pub fn look( &self , client: &str , path: &str ) -> Result<Listing> {
		if !self.is_online( client ) {
			return Err( unavailable( "this computer is not connected" ).into() );
		}
		let look = Look { id: encryption::random_token::<9>() , path: path.to_string() };
		let id = look.id.clone();
		self.lock().client( client ).looks.push( ( look , None ) );
		self.wake( client );
		let is_open = |inside: &mut Inside| {
			!inside.is_closed
				&& inside.client( client ).looks.iter().any( |( look , answer )| look.id == id && answer.is_none() )
		};
		let ( mut inside , _ ) = self
			.changed
			.wait_timeout_while( self.lock() , LOOK_PATIENCE , is_open )
			.unwrap_or_else( |err| err.into_inner() );
		let looks = &mut inside.client( client ).looks;
		let answer = looks.iter().position( |( look , _ )| look.id == id ).and_then( |at| looks.remove( at ).1 );
		answer.ok_or_else( || unavailable( "this computer did not answer in time" ).into() )
	}

	pub fn answer( &self , client: &str , id: &str , listing: Listing ) {
		let mut inside = self.lock();
		if let Some( ( _ , answer ) ) = inside.client( client ).looks.iter_mut().find( |( look , _ )| look.id == id ) {
			*answer = Some( listing );
		}
		drop( inside );
		self.changed.notify_all();
	}

	/// Asks a computer to end a run.
	pub fn cancel( &self , client: &str , run: &str ) {
		let mut inside = self.lock();
		let cancel = &mut inside.client( client ).cancel;
		if !cancel.iter().any( |known| known == run ) {
			cancel.push( run.to_string() );
		}
		drop( inside );
		self.wake( client );
	}

	/// A run is alive. `progress` is how it goes, if that was said.
	pub fn hears_run( &self , run: &str , progress: Option<Progress> ) {
		let mut inside = self.lock();
		let known = inside.runs.entry( run.to_string() ).or_insert_with( || ( Progress::default() , Instant::now() ) );
		known.1 = Instant::now();
		if let Some( progress ) = progress {
			known.0 = progress;
		}
	}

	pub fn progress( &self , run: &str ) -> Option<Progress> {
		self.lock().runs.get( run ).map( |( progress , _ )| progress.clone() )
	}

	fn is_silent( &self , run: &str ) -> bool {
		// One from before a restart gets as long as any other.
		let mut inside = self.lock();
		let ( _ , heard ) =
			inside.runs.entry( run.to_string() ).or_insert_with( || ( Progress::default() , Instant::now() ) );
		heard.elapsed() > RUN_PATIENCE
	}

	fn forget_run( &self , client: &str , run: &str ) {
		let mut inside = self.lock();
		inside.runs.remove( run );
		inside.client( client ).cancel.retain( |known| known != run );
	}

	pub fn forget( &self , client: &str ) {
		self.lock().clients.remove( client );
		self.changed.notify_all();
	}

	/// Lets everyone go who waits, for the server to stop.
	pub fn close( &self ) {
		self.lock().is_closed = true;
		self.changed.notify_all();
	}

	/// The SHA-256 of a file clients download, or empty when it is not there.
	pub fn hash_of( &self , file: PathBuf ) -> String {
		let Ok( facts ) = file.metadata() else { return String::new() };
		let changed = facts.modified().unwrap_or( SystemTime::UNIX_EPOCH );
		if let Some( ( at , size , hash ) ) = self.lock().hashes.get( &file )
			&& ( *at , *size ) == ( changed , facts.len() )
		{
			return hash.clone();
		}
		let Ok( bytes ) = std::fs::read( &file ) else { return String::new() };
		let hash = encryption::sha256_hex( &bytes );
		self.lock().hashes.insert( file , ( changed , facts.len() , hash.clone() ) );
		hash
	}
}

fn is_online( live: &Live ) -> bool {
	live.waiting > 0 || live.heard.is_some_and( |at| at.elapsed() < ONLINE )
}

/// Writes down how a run ended, and has its new snapshot show in Browse.
pub fn finish( app: &App , id: &str , progress: Progress ) -> Result<()> {
	finish_then( app , id , progress , || {} )
}

/// [`finish`], calling `ended` once it is written down: reading the snapshot
/// can take minutes.
pub fn finish_then( app: &App , id: &str , progress: Progress , ended: impl FnOnce() ) -> Result<()> {
	let state = progress.state;
	let run = app.instances.control().store.write( |tx| clients::end_run( tx , id , progress ) )?;
	clear( app , &run );
	ended();
	if matches!( state , State::Done | State::Partial )
		&& let Ok( repo ) = app.restic.get( &run.repo )
	{
		let _ = app.restic.refresh( &repo , &|| app.repos_changed() );
	}
	Ok( () )
}

/// Removes the locks a run left, and forgets it.
pub fn clear( app: &App , run: &Run ) {
	if let Some( folder ) = app.restic.get( &run.repo ).ok().and_then( |repo| repo.folder_to_add_to().ok() ) {
		for name in run.locks.iter().filter_map( |id| Name::new( "locks" , id ).ok() ) {
			if let Err( err ) = store::remove_lock( &folder , &name ) {
				eprintln!( "[clients] a lock in {} was not removed: {err:#}" , run.repo );
			}
		}
	}
	app.clients.forget_run( &run.client , &run.id );
	// It says at once when its next backup is.
	app.clients.wake( &run.client );
	app.clients_changed();
}

/// Ends the runs of computers that went away in the middle of them.
pub fn end_silent_runs( app: &App ) -> Result<String> {
	let mut ended = 0;
	for run in app.instances.control().store.read( clients::open_runs )? {
		if !app.clients.is_silent( &run.id ) {
			continue;
		}
		let progress = Progress {
			state: State::Failed,
			problem: "the computer went away before it was done".into(),
			..app.clients.progress( &run.id ).unwrap_or_default()
		};
		finish( app , &run.id , progress )?;
		ended += 1;
	}
	Ok( if ended == 0 { "nothing new".into() } else { format!( "{ended} runs ended" ) } )
}

#[cfg( test )]
mod tests {
	use std::sync::Arc;

	use super::*;

	#[test]
	fn a_client_that_waits_hears_of_a_change_at_once() {
		let hub = Arc::new( Hub::default() );
		let first = hub.wait( "a" , 0 );
		let other = hub.clone();
		let waits = std::thread::spawn( move || {
			let started = Instant::now();
			( other.wait( "a" , first.seen ) , started.elapsed() )
		});
		while !hub.lock().client( "a" ).waiting.eq( &1 ) {
			std::thread::sleep( Duration::from_millis( 5 ) );
		}
		hub.cancel( "a" , "run" );
		let ( news , took ) = waits.join().unwrap();
		assert_eq!( news.cancel , [ "run" ] );
		assert!( took < PATIENCE / 2 );
	}

	#[test]
	fn a_look_is_answered_by_the_computer_it_was_for() {
		let hub = Arc::new( Hub::default() );
		assert!( hub.look( "a" , "/" ).is_err() );
		hub.hears( "a" , &About::default() );
		let other = hub.clone();
		let looks = std::thread::spawn( move || other.look( "a" , "/home" ).unwrap() );
		let look = loop {
			if let Some( look ) = hub.wait( "a" , 0 ).looks.pop() {
				break look;
			}
		};
		assert_eq!( look.path , "/home" );
		hub.answer( "b" , &look.id , Listing { problem: "not mine".into() , ..Listing::default() } );
		hub.answer( "a" , &look.id , Listing { folders: vec![ "her".into() ] , ..Listing::default() } );
		assert_eq!( looks.join().unwrap().folders , [ "her" ] );
		assert!( hub.wait( "a" , 0 ).looks.is_empty() );
	}

	#[test]
	fn a_client_unlinked_while_it_waits_is_let_go() {
		let hub = Arc::new( Hub::default() );
		let seen = hub.wait( "a" , 0 ).seen;
		let other = hub.clone();
		let waits = std::thread::spawn( move || {
			let started = Instant::now();
			other.wait( "a" , seen );
			started.elapsed()
		});
		while !hub.lock().client( "a" ).waiting.eq( &1 ) {
			std::thread::sleep( Duration::from_millis( 5 ) );
		}
		hub.forget( "a" );
		assert!( waits.join().unwrap() < PATIENCE / 2 );
	}

	#[test]
	fn closing_lets_everyone_go() {
		let hub = Arc::new( Hub::default() );
		let seen = hub.wait( "a" , 0 ).seen;
		hub.close();
		let started = Instant::now();
		hub.wait( "a" , seen );
		assert!( started.elapsed() < PATIENCE / 2 );
	}
}

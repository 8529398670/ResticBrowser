//! Keeps copies of repos on another drive or on a remote. A run only adds
//! files, what a file needs always before it, so the copy is a sound repo at
//! every moment once it was whole. Nothing is removed from it: what is pruned
//! from the repo stays there.
//!
//! The first run reads every file back. Later ones read back what they sent.

use std::collections::HashMap;
use std::sync::atomic::Ordering;
use std::sync::{ Arc , Mutex , MutexGuard };

use anyhow::bail;

use super::files::Files;
use super::library::{ self , Library , Repo };
use super::moving::{ Live , Phase , check_copy , check_room , config , label };
use super::places::Place;
use crate::errors::{ Result , as_refusal , conflict , invalid_field , unavailable };
use crate::models::copies::{ self , Copy };
use crate::models::merges::State;
use crate::models::moves::{ self , Move , Step };
use crate::models::restic_repos;
use crate::time::Time;

/// Told to pages when a copy changed or went on.
pub const TOPIC: &str = "copies";
/// A remote that does not answer is not asked again before.
const RETRY_MINUTES: i64 = 10;
/// How many damaged files are named.
const MOST_DAMAGED: usize = 20;

fn lock<T>( mutex: &Mutex<T> ) -> MutexGuard<'_ , T> {
	mutex.lock().unwrap_or_else( |err| err.into_inner() )
}

/// The running copy, if one is.
#[derive( Default )]
pub struct Copier {
	running: Mutex<Option<Arc<Live>>>,
}

impl Copier {
	pub fn live( &self , id: &str ) -> Option<Arc<Live>> {
		lock( &self.running ).clone().filter( |live| live.id == id )
	}

	/// This program ends. The copy goes on at its next start.
	pub fn stop( &self ) {
		if let Some( live ) = &*lock( &self.running ) {
			live.stop( false );
		}
	}
}

/// Something it needs is not there now. `soon` is for what this app notices by
/// itself, such as a drive.
#[derive( Debug , thiserror::Error )]
#[error( "{problem}" )]
struct Away {
	problem: String,
	soon: bool,
}

fn soon( problem: impl Into<String> ) -> Away {
	Away { problem: problem.into() , soon: true }
}

/// What the owner says of a new copy.
pub struct Wanted<'a> {
	pub repo: &'a str,
	/// Empty for a drive in a slot.
	pub remote: &'a str,
	pub slot: u32,
	/// The whole folder: `backups/photos`.
	pub folder: &'a str,
	pub at: Option<String>,
	pub zone: &'a str,
}

impl Library {
	pub fn add_copy( &self , wanted: Wanted ) -> Result<Copy> {
		let repo = self.get_added( wanted.repo )?;
		let source = repo.folder().ok_or_else( || unavailable( "the drive with this repo is not connected" ) )?;
		let ( above , name ) = library::whole_folder( wanted.folder )?;
		let ( to , target ) = self.new_place( wanted.remote , wanted.slot , &above , name )?;
		if self.repos().iter().filter_map( |repo| repo.folder() ).any( |own| own.overlaps( &target ) ) {
			return Err( invalid_field( "folder" , "that folder is inside a repo" ).into() );
		}
		let bytes = source.all()?.iter().map( |( _ , size )| size ).sum();
		check_room( &target , bytes )?;
		let one = Copy {
			repo: repo.entry.name.clone(),
			to: to.clone(),
			at: wanted.at,
			zone: wanted.zone.to_string(),
			bytes,
			..Copy::default()
		};
		// It has the repo's fingerprint, and must never be taken for it.
		let mut kept: Vec<Place> = repo.kept();
		kept.retain( |copy| !copy.is( &to ) );
		kept.push( to );
		let one = self.store.write( |tx| {
			moves::check_free( tx , &repo.entry.name )?;
			restic_repos::change_kept( tx , &repo.entry.name , |own| own.clone_from( &kept ) )?;
			copies::add( tx , one )
		})?;
		repo.set_kept( kept );
		Ok( one )
	}

	/// Has a copy brought up to date now. A stopped or failed one goes on.
	pub fn start_copy( &self , id: &str ) -> Result<Copy> {
		self.store.write( |tx| copies::change( tx , id , |one| {
			if one.state == State::Running {
				return Err( conflict( "the copy runs already" ).into() );
			}
			one.begin();
			Ok( () )
		}))
	}

	/// Has a copy stop: at once when it only waits, or soon when it runs.
	pub fn stop_copy( &self , id: &str ) -> Result<()> {
		let running = lock( &self.copies.running );
		if let Some( live ) = running.as_ref().filter( |live| live.id == id ) {
			live.stop( true );
			return Ok( () );
		}
		self.store.write( |tx| copies::change( tx , id , |one| {
			if !one.state.is_active() {
				return Err( conflict( "the copy is not running" ).into() );
			}
			( one.state , one.problem , one.ended_at ) = ( State::Stopped , String::new() , Some( Time::now() ) );
			Ok( () )
		}))?;
		Ok( () )
	}

	/// No longer keeps a copy. A whole one can stay where it is, as an old copy;
	/// one that never was whole is of no use and always goes. Answers whether
	/// files are deleted, which [`Library::run_moves`] does.
	pub fn remove_copy( &self , id: &str , delete: bool ) -> Result<bool> {
		let one = self.store.read( |tx| copies::get( tx , id ) )?;
		let repo = self.get_added( &one.repo )?;
		let deletes = delete || !one.is_whole;
		let mut kept = repo.kept();
		if !one.is_whole {
			kept.retain( |copy| !copy.is( &one.to ) );
		}
		self.store.write( |tx| {
			let one = copies::remove( tx , id )?;
			restic_repos::change_kept( tx , &one.repo , |own| own.clone_from( &kept ) )?;
			if deletes {
				let gone = Move { repo: one.repo , ..Move::default() };
				let gone = if one.is_whole { Move { step: Step::Deleting , from: one.to , ..gone } } else { Move { step: Step::Undoing , to: one.to , ..gone } };
				moves::add( tx , gone )?;
			}
			Ok( () )
		})?;
		repo.set_kept( kept );
		Ok( deletes )
	}

	/// Brings every copy up to date that is due, one after the other. Answers at
	/// once when they run already.
	pub fn run_copies( &self , changed: Arc<dyn Fn() + Send + Sync> ) -> Result<String> {
		let ( mut seen , mut notes , mut problems ) = ( Vec::new() , Vec::new() , Vec::new() );
		loop {
			let mut running = lock( &self.copies.running );
			if running.is_some() || self.stop.load( Ordering::Relaxed ) {
				break;
			}
			let next = self.store.read( copies::list )?.into_iter().find( |one| one.is_due() && !seen.contains( &one.id ) );
			let Some( one ) = next else { break };
			let mut one = self.store.write( |tx| copies::change( tx , &one.id , |one| {
				if one.state.is_active() { one.state = State::Running } else { one.begin() }
				Ok( () )
			}))?;
			let live = Arc::new( Live::new( &one.id , changed.clone() ) );
			*running = Some( live.clone() );
			drop( running );
			changed();
			seen.push( one.id.clone() );
			let result = self.run_copy( &mut one , &live );
			*lock( &self.copies.running ) = None;
			changed();
			match result {
				Ok( note ) => notes.push( note ),
				Err( err ) => problems.push( format!( "{err:#}" ) ),
			}
		}
		if !problems.is_empty() {
			bail!( problems.join( "; " ) );
		}
		Ok( if notes.is_empty() { "nothing to copy".into() } else { notes.join( "; " ) } )
	}

	fn run_copy( &self , one: &mut Copy , live: &Live ) -> Result<String> {
		// A panic must not leave the repo marked as being copied.
		let result = std::panic::catch_unwind( std::panic::AssertUnwindSafe( || self.bring_up_to_date( one , live ) ) );
		let result = result.unwrap_or_else( |_| Err( anyhow::anyhow!( "the copy ended in a panic" ) ) );
		if let Ok( repo ) = self.get( &one.repo ) {
			repo.copying.store( false , Ordering::SeqCst );
		}
		match result {
			Ok( () ) => ( one.state , one.problem , one.ended_at ) = ( State::Done , String::new() , Some( Time::now() ) ),
			// At the end of this program it stays as it is, to go on at the next start.
			Err( _ ) if live.is_stopping() => {
				if live.is_by_owner() {
					( one.state , one.problem , one.ended_at ) = ( State::Stopped , String::new() , Some( Time::now() ) );
				}
			}
			Err( err ) => match self.why_away( one , &err ) {
				Some( away ) => {
					( one.state , one.problem ) = ( State::Waiting , away.problem );
					one.retry_at = ( !away.soon ).then( || Time::now().plus_minutes( RETRY_MINUTES ) );
				}
				None => ( one.state , one.problem , one.ended_at ) = ( State::Failed , format!( "{err:#}" ) , Some( Time::now() ) ),
			},
		}
		self.save_copy( one )?;
		if one.state == State::Failed {
			bail!( "copying {}: {}" , one.repo , one.problem );
		}
		Ok( format!( "{}: {}" , one.repo , one.state.name() ) )
	}

	/// Set when it ended for something that is not there now, and that it can
	/// wait for.
	fn why_away( &self , one: &Copy , err: &anyhow::Error ) -> Option<Away> {
		if let Some( away ) = err.downcast_ref::<Away>() {
			return Some( Away { problem: away.problem.clone() , soon: away.soon } );
		}
		let repo = self.get( &one.repo ).ok()?;
		let is_far = !one.to.remote.is_empty() || repo.far().is_some();
		if is_far && as_refusal( err ).is_some_and( |refusal| refusal.status == 503 ) {
			return Some( Away { problem: format!( "{err:#}" ) , soon: false } );
		}
		// With a drive gone, whatever was being read or written failed.
		if !repo.is_connected() {
			return Some( soon( format!( "the drive with {} is not connected" , one.repo ) ) );
		}
		self.folder_of( &one.to ).is_none().then( || soon( "the drive for the copy is not connected" ) )
	}

	/// Writes down what a run changes, and leaves what the owner may have changed
	/// meanwhile.
	fn save_copy( &self , one: &Copy ) -> Result<()> {
		self.store.write( |tx| copies::change( tx , &one.id , |saved| {
			let owned = saved.clone();
			*saved = Copy { at: owned.at , zone: owned.zone , paused: owned.paused , ..one.clone() };
			Ok( () )
		}))?;
		Ok( () )
	}

	fn bring_up_to_date( &self , one: &mut Copy , live: &Live ) -> Result<()> {
		( one.problem , one.retry_at ) = ( String::new() , None );
		self.drives();
		let repo = self.get_added( &one.repo )?;
		// In this order, as a move looks at the two in the other.
		repo.copying.store( true , Ordering::SeqCst );
		let go_on = |repo: &Repo| -> Result<()> {
			live.go_on()?;
			if repo.is_closing() {
				return Err( soon( format!( "{} is on its way to another place" , repo.entry.name ) ).into() );
			}
			Ok( () )
		};
		go_on( &repo )?;
		let source = repo.folder().ok_or_else( || soon( format!( "the drive with {} is not connected" , one.repo ) ) )?;
		let target = self.folder_of( &one.to ).ok_or_else( || soon( "the drive for the copy is not connected" ) )?;
		target.look()?;
		if target.overlaps( &source ) {
			bail!( "that is where the repo is now" );
		}
		let own = target.fingerprint();
		if own.is_some() && own != repo.fingerprint() {
			bail!( "there is another repo in the folder of the copy" );
		}
		if one.is_whole && own.is_none() {
			bail!( "the copy is not there any more: remove it here, and make a new one" );
		}
		target.check_writable()?;

		live.enter( Phase::Copying , 0 , 0 );
		let all = source.all()?;
		one.bytes = all.iter().map( |( _ , size )| size ).sum();
		let there: HashMap<String , u64> = target.all()?.iter().map( |( name , size )| ( label( name ) , *size ) ).collect();
		let missing: Vec<_> = all.iter().filter( |( name , size )| there.get( &label( name ) ) != Some( size ) ).collect();
		let needed = missing.iter().map( |( _ , size )| size ).sum();
		if needed > 0 {
			check_room( &target , needed )?;
		}
		target.begin_copy()?;
		live.enter( Phase::Copying , 0 , needed );
		let mut damaged = Vec::new();
		for ( name , size ) in missing {
			go_on( &repo )?;
			let Some( content ) = source.whole( name )? else {
				damaged.push( label( name ) );
				continue;
			};
			// One of another length is a leftover of an earlier try.
			if there.contains_key( &label( name ) ) {
				target.remove_from_copy( name )?;
			}
			target.add_to_copy( name , &content )?;
			if ( one.is_whole || !one.checked.is_empty() ) && !target.is_sound( name )? {
				target.remove_from_copy( name )?;
				bail!( "{} does not read back from the copy as it was written" , label( name ) );
			}
			one.sent_files += 1;
			one.sent_bytes += size;
			live.did( *size );
		}
		self.save_copy( one )?;
		if !one.is_whole {
			let mut checked = std::mem::take( &mut one.checked );
			let result = check_copy( live , &source , &target , &mut checked , &mut |checked| {
				one.checked = checked.to_string();
				self.save_copy( one )?;
				go_on( &repo )
			});
			one.checked = checked;
			result?;
			if own.is_none() {
				target.add_config( &source.read_all( &config()? )? )?;
			}
			// Damaged files are missing from it, which is said below.
			if damaged.is_empty() {
				self.runner.check( &Files::clone( &target ) , &repo.password() , live.stopping() )?;
			}
			live.go_on()?;
			one.is_whole = true;
			one.checked.clear();
			self.save_copy( one )?;
		}
		if !damaged.is_empty() {
			let named = damaged.iter().take( MOST_DAMAGED ).cloned().collect::<Vec<_>>().join( ", " );
			bail!( "{} files of the repo are damaged and were not copied; all others were: {named}" , damaged.len() );
		}
		one.last_success = one.started_at;
		Ok( () )
	}
}

#[cfg( test )]
#[path = "copying_tests.rs"]
mod tests;

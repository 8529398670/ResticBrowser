//! Copies of one repo into another that run each day by themselves, and what is
//! new for any copy. The copying itself is that of a merge.

use std::collections::{ HashMap , HashSet };
use std::sync::Arc;

use rustic_core::repofile::SnapshotFile;

use super::files::Files;
use super::library::{ Library , Repo };
use super::reader;
use super::merge::first;
use crate::errors::{ Result , conflict , invalid_field };
use crate::models::merges::{ self , Copied , Kind , Merge , Part , State };
use crate::time::Time;

/// How long a daily copy waits for a repo that is not there.
const RETRY_MINUTES: i64 = 5;

/// Why nothing can be added to this repo now.
pub fn target_problem( repo: &Repo ) -> Option<&'static str> {
	if !repo.is_added() {
		return Some( "in_config" );
	}
	match repo.folder() {
		None => Some( "not_connected" ),
		Some( folder ) if folder.check_writable().is_err() => Some( "read_only" ),
		Some( _ ) => None,
	}
}

/// What is the same in a snapshot and its copies.
type Mark = ( String , i64 , String , String );

fn mark( one: &SnapshotFile ) -> Mark {
	( first( one ).to_hex().to_string() , one.time.timestamp().as_millisecond() , one.hostname.clone() , one.paths.to_string() )
}

/// What a copy has to do to be up to date.
pub struct Plan {
	/// Those it had, without what is gone, and then the new ones, oldest first.
	pub snapshots: Vec<Copied>,
	/// Every snapshot the repo has.
	pub known: Vec<String>,
	/// How many are to be copied that were not there when it last ran.
	pub new: usize,
}

impl Plan {
	fn put_in( self , copy: &mut Merge , from: &str ) {
		copy.parts = vec![ Part { repo: from.to_string() , volume: String::new() , snapshots: self.snapshots } ];
		copy.known = self.known;
	}
}

/// The repo a copy reads.
pub fn source_of( copy: &Merge ) -> String {
	copy.parts.first().map( |part| part.repo.clone() ).unwrap_or_default()
}

fn all_of( repo: &Repo ) -> Result<Vec<SnapshotFile>> {
	let folder = repo.folder().ok_or_else( || conflict( format!( "the drive with {} is not connected" , repo.entry.name ) ) )?;
	let mut all = reader::open( folder , &repo.password() )?.repo.get_all_snapshots()?;
	all.sort_by( |a , b| ( &a.time , a.id ).cmp( &( &b.time , b.id ) ) );
	Ok( all )
}

impl Library {
	/// The two repos of a copy, once both are as they have to be.
	pub fn both( &self , from: &str , into: &str ) -> Result<( Arc<Repo> , Arc<Repo> , Files )> {
		let ( source , target ) = ( self.get( from )? , self.get( into )? );
		// One can be here twice, as when its clone was added too.
		let is_one = source.fingerprint().is_some() && source.fingerprint() == target.fingerprint();
		if from == into || is_one {
			return Err( invalid_field( "into" , "that is the same repo: pick another one to copy into" ).into() );
		}
		if !source.is_connected() {
			return Err( conflict( format!( "the drive with {from} is not connected" ) ).field( "from" ).into() );
		}
		if let Some( problem ) = target_problem( &target ) {
			let why = match problem {
				"in_config" => "is listed in config.yaml, and those are only read",
				"not_connected" => "is on a drive that is not connected",
				_ if target.is_linked() => "cannot be written to: the linked server shares it to read only, or is almost full",
				_ => "cannot be written to: its drive is mounted read-only, or its remote takes nothing now",
			};
			return Err( conflict( format!( "{into} {why}" ) ).field( "into" ).into() );
		}
		let folder = target.folder().ok_or_else( || conflict( format!( "the drive with {into} is not connected" ) ) )?;
		Ok( ( source , target , folder ) )
	}

	/// Looks into both repos for what a copy has not taken yet. A snapshot that the
	/// other repo has already, as when it came from there, is not copied, but is
	/// what the next ones go on from.
	pub fn plan_new( &self , copy: &Merge ) -> Result<Plan> {
		let ( source , target , _ ) = self.both( &source_of( copy ) , &copy.target )?;
		let ( there , own ) = ( all_of( &source )? , all_of( &target )? );
		let ids: HashSet<String> = own.iter().map( |one| one.id.to_hex().to_string() ).collect();
		let marks: HashMap<Mark , String> = own.iter().map( |one| ( mark( one ) , one.id.to_hex().to_string() ) ).collect();
		let known: Vec<String> = there.iter().map( |one| one.id.to_hex().to_string() ).collect();
		let is_there: HashSet<&str> = known.iter().map( String::as_str ).collect();
		let mut snapshots: Vec<Copied> = copy.parts.iter().flat_map( |part| part.snapshots.clone() ).collect();
		// What is gone from the one cannot be read again. What was deleted from the
		// other stays deleted, and nothing can go on from it.
		snapshots.retain( |one| is_there.contains( one.id.as_str() ) && ( one.made.is_empty() || ids.contains( &one.made ) ) );
		let before: HashSet<&str> = copy.known.iter().map( String::as_str ).collect();
		let mut new = 0;
		for ( one , id ) in there.iter().zip( &known ).filter( |( _ , id )| !before.contains( id.as_str() ) ) {
			let made = marks.get( &mark( one ) ).cloned().unwrap_or_default();
			new += usize::from( made.is_empty() );
			snapshots.push( Copied {
				id: id.clone(),
				host: one.hostname.clone(),
				time: one.time.timestamp().as_millisecond(),
				strip: "/".into(),
				put: "/".into(),
				paths: one.paths.iter().map( |path| reader::from_windows( path ) ).collect(),
				checked: !made.is_empty(),
				made,
				..Copied::default()
			});
		}
		Ok( Plan { snapshots , known , new } )
	}

	/// Has a copy that is done send what is new.
	pub fn copy_new( &self , id: &str ) -> Result<usize> {
		let copy = self.store.read( |tx| merges::get_a( tx , Kind::Copy , id ) )?;
		if copy.state != State::Done {
			return Err( conflict( "finish this copy first" ).into() );
		}
		let from = source_of( &copy );
		let plan = self.plan_new( &copy )?;
		let new = plan.new;
		if new == 0 {
			return Err( conflict( format!( "{from} has no new snapshots" ) ).into() );
		}
		self.store.write( |tx| merges::go_on( tx , id , |now| {
			if now.state != State::Done || now.known != copy.known {
				return Err( conflict( "the copy was changed meanwhile" ).into() );
			}
			plan.put_in( now , &from );
			Ok( () )
		}))?;
		Ok( new )
	}

	/// Starts the daily copy that has been due the longest and has something to do.
	/// Answers whether one was started. One runs at a time, so the others wait.
	pub(super) fn start_due_copy( &self ) -> Result<bool> {
		let mut due = self.store.read( merges::list )?;
		if due.iter().any( |one| one.state.is_active() ) {
			return Ok( false );
		}
		due.retain( Merge::is_due );
		due.sort_by_key( |one| ( one.retry_at.is_some() , one.last_start ) );
		for copy in due {
			if self.stop.load( std::sync::atomic::Ordering::Relaxed ) {
				break;
			}
			if self.start_daily( &copy )? {
				return Ok( true );
			}
		}
		Ok( false )
	}

	fn start_daily( &self , copy: &Merge ) -> Result<bool> {
		let from = source_of( copy );
		let plan = self.plan_new( copy );
		let is_due = |now: &Merge| now.is_due() && now.state == copy.state && now.known == copy.known;
		match plan {
			Ok( plan ) => {
				let has_work = plan.snapshots.iter().any( |one| !one.checked );
				self.store.write( |tx| {
					let now = merges::get( tx , &copy.id )?;
					// The owner did something meanwhile.
					if !is_due( &now ) || merges::active( tx )?.is_some() {
						return Ok( false );
					}
					let time = Some( Time::now() );
					if has_work {
						// A move of one of them can be on its way: later, then.
						let started = merges::go_on( tx , &copy.id , |now| {
							plan.put_in( now , &from );
							( now.last_start , now.retry_at ) = ( time , None );
							Ok( () )
						});
						return match started {
							Ok( _ ) => Ok( true ),
							Err( err ) => put_off( tx , &copy.id , &format!( "{err:#}" ) , true ).map( |()| false ),
						};
					}
					merges::change( tx , &copy.id , |now| {
						plan.put_in( now , &from );
						( now.state , now.problem ) = ( State::Done , String::new() );
						( now.last_start , now.retry_at , now.last_success ) = ( time , None , time );
						now.ended_at = now.ended_at.or( time );
						Ok( () )
					})?;
					Ok( false )
				})
			}
			Err( err ) => {
				let is_away = [ &from , &copy.target ].into_iter().any( |name| !self.is_there_now( name ) );
				self.store.write( |tx| {
					if is_due( &merges::get( tx , &copy.id )? ) {
						put_off( tx , &copy.id , &format!( "{err:#}" ) , is_away )?;
					}
					Ok( false )
				})
			}
		}
	}

	/// Whether a repo is there. A remote or a linked server is asked, as it can have
	/// gone since the last look.
	pub(super) fn is_there_now( &self , name: &str ) -> bool {
		let Ok( repo ) = self.get( name ) else { return false };
		if let Some( far ) = repo.far()
			&& far.look().is_err()
		{
			// One failure can be a broken connection.
			let _ = far.look();
		}
		repo.is_connected()
	}
}

/// Notes why a daily copy did not start. It is tried again soon, or on the next day.
fn put_off( tx: &crate::db::Tx , id: &str , problem: &str , soon: bool ) -> Result<()> {
	merges::change( tx , id , |now| {
		( now.state , now.problem ) = ( State::Failed , problem.to_string() );
		now.retry_at = soon.then( || Time::now().plus_minutes( RETRY_MINUTES ) );
		if !soon {
			now.last_start = Some( Time::now() );
		}
		Ok( () )
	})?;
	Ok( () )
}

/// When a daily copy that a repo went away from is tried again.
pub(super) fn retry_at() -> Option<Time> {
	Some( Time::now().plus_minutes( RETRY_MINUTES ) )
}

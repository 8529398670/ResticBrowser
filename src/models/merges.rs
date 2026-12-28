//! Merges of several restic repos into one: what was asked, and how far each
//! has come, so one goes on after a restart. All of it is in `control.db`.

use serde::{ Deserialize , Serialize };

use super::moves;
use crate::db::{ MERGES , Tx };
use crate::encryption;
use crate::errors::{ Result , conflict , not_found };
use crate::time::Time;

#[derive( Debug , Clone , Copy , Default , PartialEq , Eq , Serialize , Deserialize )]
#[serde( rename_all = "lowercase" )]
pub enum State {
	#[default]
	Running,
	/// A drive is not connected. It goes on when the drive is back.
	Waiting,
	Stopped,
	Failed,
	Done,
}

impl State {
	pub fn name( self ) -> &'static str {
		match self {
			State::Running => "running",
			State::Waiting => "waiting",
			State::Stopped => "stopped",
			State::Failed => "failed",
			State::Done => "done",
		}
	}

	/// It goes on without being asked.
	pub fn is_active( self ) -> bool {
		matches!( self , State::Running | State::Waiting )
	}
}

/// Where the files of the old repos go.
#[derive( Debug , Clone , Copy , Default , PartialEq , Eq , Serialize , Deserialize )]
#[serde( rename_all = "lowercase" )]
pub enum Layout {
	/// A folder for each repo, without the old path above its files.
	#[default]
	Clean,
	/// A folder for each repo, with the whole old path in it.
	Full,
	/// The old paths of all repos in one tree.
	Blended,
}

impl Layout {
	pub fn parse( text: &str ) -> Layout {
		match text {
			"full" => Layout::Full,
			"blended" => Layout::Blended,
			_ => Layout::Clean,
		}
	}

	pub fn name( self ) -> &'static str {
		match self {
			Layout::Clean => "clean",
			Layout::Full => "full",
			Layout::Blended => "blended",
		}
	}
}

/// A file of an old repo that could not be read.
#[derive( Debug , Clone , Default , PartialEq , Eq , Serialize , Deserialize )]
#[serde( default )]
pub struct Damaged {
	/// Where it would be in the new repo.
	pub path: String,
	pub problem: String,
}

/// One old snapshot and the new one made from it.
#[derive( Debug , Clone , Default , PartialEq , Serialize , Deserialize )]
#[serde( default )]
pub struct Copied {
	/// The old snapshot.
	pub id: String,
	pub host: String,
	/// Milliseconds since 1970.
	pub time: i64,
	/// The folder of the old snapshot whose contents are taken.
	pub strip: String,
	/// Where they are put.
	pub put: String,
	/// The backed-up folders, as they are named in the new repo.
	pub paths: Vec<String>,
	/// How much is to be read, once it was counted.
	pub counted: bool,
	pub bytes: u64,
	pub files: u64,
	/// A file changed and kept its size and dates, so nothing is taken over
	/// from the snapshot before.
	pub alone: bool,
	/// The last step's snapshot, which is not in the repo, and how far it came.
	pub held: String,
	pub reached: u64,
	pub read: u64,
	/// What of it the new repo did not have yet.
	pub added: u64,
	pub damaged: Vec<Damaged>,
	/// Damaged files the owner goes on without.
	pub left_out: Vec<Damaged>,
	/// The new snapshot.
	pub made: String,
	pub checked: bool,
}

/// One old repo.
#[derive( Debug , Clone , Default , PartialEq , Serialize , Deserialize )]
#[serde( default )]
pub struct Part {
	pub repo: String,
	/// The folder it gets in the new repo. Empty in a blended tree.
	pub volume: String,
	pub snapshots: Vec<Copied>,
}

impl Part {
	pub fn is_done( &self ) -> bool {
		self.snapshots.iter().all( |copied| copied.checked )
	}
}

#[derive( Debug , Clone , Default , PartialEq , Serialize , Deserialize )]
#[serde( default )]
pub struct Merge {
	pub id: String,
	/// The name of the new repo.
	pub target: String,
	pub layout: Layout,
	/// Every file is read back.
	pub check: bool,
	pub state: State,
	pub problem: String,
	pub parts: Vec<Part>,
	/// The snapshot that holds everything.
	pub combined: String,
	/// How much was written to the new repo.
	pub written: u64,
	pub started_at: Option<Time>,
	pub ended_at: Option<Time>,
}

impl Merge {
	/// Refuses while a repo it needs is on its way to another place.
	fn check_none_moves( &self , tx: &Tx ) -> Result<()> {
		let open = self.parts.iter().filter( |part| !part.is_done() ).map( |part| &part.repo );
		std::iter::once( &self.target ).chain( open ).try_for_each( |repo| moves::check_free( tx , repo ) )
	}

	/// The files that could not be read are no longer asked for.
	pub fn leave_out_damaged( &mut self ) {
		for one in self.parts.iter_mut().flat_map( |part| &mut part.snapshots ) {
			one.left_out.append( &mut one.damaged );
		}
	}
}

/// Every merge, newest first.
pub fn list( tx: &Tx ) -> Result<Vec<Merge>> {
	let mut all = tx.list::<Merge>( MERGES )?;
	all.sort_by( |a , b| ( b.started_at , &b.id ).cmp( &( a.started_at , &a.id ) ) );
	Ok( all )
}

pub fn get( tx: &Tx , id: &str ) -> Result<Merge> {
	tx.get( MERGES , id )?.ok_or_else( || not_found( "no such merge" ).into() )
}

/// The merge that runs, or that goes on by itself.
pub fn active( tx: &Tx ) -> Result<Option<Merge>> {
	tx.find::<Merge>( MERGES , |merge| merge.state.is_active() )
}

/// Refuses while a merge runs or waits.
pub fn check_none_active( tx: &Tx ) -> Result<()> {
	match active( tx )? {
		Some( _ ) => Err( conflict( "another merge is running: only one runs at a time" ).into() ),
		None => Ok( () ),
	}
}

pub fn add( tx: &Tx , merge: Merge ) -> Result<Merge> {
	check_none_active( tx )?;
	merge.check_none_moves( tx )?;
	let merge = Merge {
		id: encryption::random_token::<9>(),
		state: State::Running,
		started_at: Some( Time::now() ),
		..merge
	};
	tx.put( MERGES , &merge.id , &merge )?;
	Ok( merge )
}

pub fn save( tx: &Tx , merge: &Merge ) -> Result<()> {
	tx.put( MERGES , &merge.id , merge )
}

/// Changes a merge that is not running and has it go on.
pub fn go_on( tx: &Tx , id: &str , change: impl FnOnce( &mut Merge ) -> Result<()> ) -> Result<Merge> {
	let mut merge = get( tx , id )?;
	check_none_active( tx )?;
	change( &mut merge )?;
	merge.check_none_moves( tx )?;
	merge.state = State::Running;
	merge.problem.clear();
	merge.ended_at = None;
	save( tx , &merge )?;
	Ok( merge )
}

pub fn remove( tx: &Tx , id: &str ) -> Result<()> {
	if get( tx , id )?.state.is_active() {
		return Err( conflict( "stop the merge first" ).into() );
	}
	tx.delete( MERGES , id )?;
	Ok( () )
}

/// Refuses while a merge that is not done needs this repo.
pub fn check_free( tx: &Tx , repo: &str ) -> Result<()> {
	let busy = tx.find::<Merge>( MERGES , |merge| {
		merge.state != State::Done && ( merge.target == repo || merge.parts.iter().any( |part| part.repo == repo ) )
	})?;
	match busy {
		Some( _ ) => Err( conflict( "a merge that is not done needs this repo: finish or remove the merge first" ).into() ),
		None => Ok( () ),
	}
}

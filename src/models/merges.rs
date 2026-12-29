//! Merges of several restic repos into a new one, and copies of the snapshots
//! of one into another: what was asked, and how far each has come, so one goes
//! on after a restart. All of it is in `control.db`.

use serde::{ Deserialize , Serialize };

use super::imports::next_day;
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

/// A record from before there were copies is a merge.
#[derive( Debug , Clone , Copy , Default , PartialEq , Eq , Serialize , Deserialize )]
#[serde( rename_all = "lowercase" )]
pub enum Kind {
	/// Several repos into a new one, and a snapshot that holds everything.
	#[default]
	Merge,
	/// The snapshots of one repo, as they are, into another that is there.
	Copy,
}

impl Kind {
	pub fn name( self ) -> &'static str {
		match self {
			Kind::Merge => "merge",
			Kind::Copy => "copy",
		}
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
	/// The one that was there already is not the same, so no other is looked for.
	pub anew: bool,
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
	pub kind: Kind,
	/// The name of the repo that is written to.
	pub target: String,
	pub layout: Layout,
	/// Every file is read back.
	pub check: bool,
	pub state: State,
	pub problem: String,
	pub parts: Vec<Part>,
	/// Every snapshot a copied repo had when it was last asked for, picked or not.
	/// Any other is new.
	pub known: Vec<String>,
	/// The snapshot that holds everything. A copy has none.
	pub combined: String,
	/// How much was written to the new repo.
	pub written: u64,
	pub started_at: Option<Time>,
	pub ended_at: Option<Time>,
	/// Every day at this time, HH:MM. Only a copy can have one.
	pub at: Option<String>,
	pub zone: String,
	pub paused: bool,
	/// When it last began by itself, or had nothing to do.
	pub last_start: Option<Time>,
	/// A repo was not there: when to look again.
	pub retry_at: Option<Time>,
	/// When everything was last copied.
	pub last_success: Option<Time>,
}

impl Merge {
	/// When it runs next by itself.
	pub fn next( &self ) -> Option<Time> {
		if self.paused || self.state.is_active() {
			return None;
		}
		let at = self.at.as_deref()?;
		self.retry_at.or_else( || next_day( at , &self.zone , self.last_start.max( self.started_at )? ) )
	}

	pub fn is_due( &self ) -> bool {
		self.next().is_some_and( Time::is_past )
	}

	/// It is not done, and other work has to leave its repos alone. A daily copy
	/// that waits for its next try does not hold anything up.
	fn needs_repos( &self ) -> bool {
		self.state.is_active() || ( self.state != State::Done && self.at.is_none() )
	}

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

/// One of this kind. The other kind has its own screen and is not found here.
pub fn get_a( tx: &Tx , kind: Kind , id: &str ) -> Result<Merge> {
	let found = tx.get::<Merge>( MERGES , id )?.filter( |merge| merge.kind == kind );
	found.ok_or_else( || not_found( format!( "no such {}" , kind.name() ) ).into() )
}

/// The merge that runs, or that goes on by itself.
pub fn active( tx: &Tx ) -> Result<Option<Merge>> {
	tx.find::<Merge>( MERGES , |merge| merge.state.is_active() )
}

/// Refuses while a merge runs or waits.
pub fn check_none_active( tx: &Tx ) -> Result<()> {
	match active( tx )? {
		Some( _ ) => Err( conflict( "another merge or copy is running: only one runs at a time" ).into() ),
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

/// Writes down how far a run came. The schedule stays as the owner may have
/// changed it meanwhile.
pub fn save( tx: &Tx , merge: &Merge ) -> Result<()> {
	let own = get( tx , &merge.id )?;
	tx.put( MERGES , &merge.id , &Merge { at: own.at , zone: own.zone , paused: own.paused , ..merge.clone() } )
}

/// Changes one as it is in the database.
pub fn change( tx: &Tx , id: &str , change: impl FnOnce( &mut Merge ) -> Result<()> ) -> Result<Merge> {
	let mut merge = get( tx , id )?;
	change( &mut merge )?;
	tx.put( MERGES , id , &merge )?;
	Ok( merge )
}

/// Adds the way back of a daily copy, which runs once that one is done.
pub fn add_back( tx: &Tx , there: &Merge ) -> Result<Merge> {
	let from = Part { repo: there.target.clone() , ..Part::default() };
	let back = Merge {
		id: encryption::random_token::<9>(),
		kind: Kind::Copy,
		target: there.parts.first().map( |part| part.repo.clone() ).unwrap_or_default(),
		check: there.check,
		state: State::Done,
		parts: vec![ from ],
		started_at: there.started_at,
		at: there.at.clone(),
		zone: there.zone.clone(),
		retry_at: there.started_at,
		..Merge::default()
	};
	tx.put( MERGES , &back.id , &back )?;
	Ok( back )
}

/// No copy from or into this repo runs by itself any more.
pub fn forget_repo( tx: &Tx , repo: &str ) -> Result<()> {
	for mut one in tx.list::<Merge>( MERGES )? {
		if one.at.is_some() && ( one.target == repo || one.parts.iter().any( |part| part.repo == repo ) ) {
			( one.at , one.retry_at ) = ( None , None );
			tx.put( MERGES , &one.id , &one )?;
		}
	}
	Ok( () )
}

/// Changes a merge that is not running and has it go on.
pub fn go_on( tx: &Tx , id: &str , change: impl FnOnce( &mut Merge ) -> Result<()> ) -> Result<Merge> {
	let mut merge = get( tx , id )?;
	check_none_active( tx )?;
	change( &mut merge )?;
	merge.check_none_moves( tx )?;
	merge.state = State::Running;
	merge.problem.clear();
	( merge.ended_at , merge.retry_at ) = ( None , None );
	tx.put( MERGES , id , &merge )?;
	Ok( merge )
}

pub fn remove( tx: &Tx , id: &str ) -> Result<()> {
	let merge = get( tx , id )?;
	if merge.state.is_active() {
		return Err( conflict( format!( "stop the {} first" , merge.kind.name() ) ).into() );
	}
	tx.delete( MERGES , id )?;
	Ok( () )
}

/// Refuses while a merge that is not done needs this repo.
pub fn check_free( tx: &Tx , repo: &str ) -> Result<()> {
	let busy = tx.find::<Merge>( MERGES , |merge| {
		merge.needs_repos() && ( merge.target == repo || merge.parts.iter().any( |part| part.repo == repo ) )
	})?;
	match busy {
		Some( busy ) => {
			let kind = busy.kind.name();
			Err( conflict( format!( "a {kind} that is not done needs this repo: finish or remove the {kind} first" ) ).into() )
		}
		None => Ok( () ),
	}
}

//! Merging repos into a new one, on the Merge screen.

use macros::{ route , schema };
use serde_json::json;

use super::restic::library;
use crate::encryption;
use crate::errors::{ Result , conflict , invalid , invalid_field , refuse };
use crate::http::Ctx;
use crate::jobs::builtin;
use crate::logs::Kind;
use crate::models::merges::{ self , Copied , Damaged , Kind as What , Layout , Merge , Part , State };
use crate::restic::files::Files;
use crate::restic::library::{ FreshRepo , Library , Repo };
use crate::restic::merge::{ Live , Phase , TOPIC , layout };
use crate::db::Tx;
use crate::restic::store::HEADROOM;
use crate::restic::slots;
use crate::time::Time;

/// How much of a volume a preview shows.
const TOPS_SHOWN: usize = 50;
const MOST_REPOS: usize = 50;

/// Has the job take it up at once. If it is just ending its last run, it does
/// at its next.
pub( super ) fn start( c: &Ctx ) {
	let _ = c.app.jobs.run_now( builtin::MERGE );
	c.app.changes.publish_everywhere( TOPIC );
}

// ---------------------------------------------------------------------------
// What a merge and a copy (routes/copies.rs) have in common

/// Those of a kind, newest first, and whether one of the other kind is active.
pub( super ) fn of_kind( tx: &Tx , kind: What ) -> Result<( Vec<Merge> , bool )> {
	let ( own , others ): ( Vec<_> , Vec<_> ) = merges::list( tx )?.into_iter().partition( |one| one.kind == kind );
	Ok( ( own , others.iter().any( |one| one.state.is_active() ) ) )
}

pub( super ) fn stop( c: &Ctx , kind: What , id: &str ) -> Result<MergeChangedOut> {
	let library = library( c )?;
	c.app.instances.control().store.read( |tx| merges::get_a( tx , kind , id ) )?;
	library.stop_merge( id )?;
	c.audit( Kind::Admin , &format!( "{} stopped" , kind.name() ) , json!( { kind.name(): id } ) );
	c.app.changes.publish_everywhere( TOPIC );
	Ok( MergeChangedOut { ok: true } )
}

pub( super ) fn go_on( c: &Ctx , kind: What , input: &ContinueMergeIn ) -> Result<MergeChangedOut> {
	library( c )?;
	c.app.instances.control().store.write( |tx| {
		merges::get_a( tx , kind , &input.id )?;
		merges::go_on( tx , &input.id , |merge| {
			if merge.state == State::Done {
				return Err( conflict( format!( "the {} is done" , kind.name() ) ).into() );
			}
			if input.leave_out_damaged {
				merge.leave_out_damaged();
			}
			Ok( () )
		})
	})?;
	let detail = json!( { kind.name(): input.id , "leave_out_damaged": input.leave_out_damaged } );
	c.audit( Kind::Admin , &format!( "{} continued" , kind.name() ) , detail );
	start( c );
	Ok( MergeChangedOut { ok: true } )
}

pub( super ) fn forget( c: &Ctx , kind: What , id: &str ) -> Result<MergeChangedOut> {
	let library = library( c )?;
	c.app.instances.control().store.write( |tx| {
		merges::get_a( tx , kind , id )?;
		merges::remove( tx , id )
	})?;
	library.forget_merge( id );
	c.audit( Kind::Admin , &format!( "{} removed" , kind.name() ) , json!( { kind.name(): id } ) );
	c.app.changes.publish_everywhere( TOPIC );
	Ok( MergeChangedOut { ok: true } )
}

// ---------------------------------------------------------------------------

#[schema]
pub struct MergeRepoIn {
	pub repo: String,
	/// The folder it gets in the new repo: a name, or up to 4 with / between. Not used in a blended
	/// tree. The repo's name when empty.
	#[field( max_length = 450 , error = "volume is too long" , default = "" )]
	pub volume: String,
}

#[schema]
pub struct MergeTop {
	pub name: String,
	pub folder: bool,
	pub files: u64,
	pub bytes: u64,
}

#[schema]
pub struct MergeVolume {
	pub repo: String,
	/// Its folder in the new repo; empty in a blended tree.
	pub volume: String,
	/// Why it cannot be merged now: unknown, not_connected, no_snapshots or not_read. Not set when it
	/// can.
	pub problem: Option<String>,
	pub snapshots: u64,
	/// How large the repo is on its drive.
	pub bytes: u64,
	/// The old folders whose contents are taken.
	pub taken_from: Vec<String>,
	/// What is right in the volume, some of it.
	pub inside: Vec<MergeTop>,
	/// How much there is that `inside` leaves out.
	pub more: u64,
}

#[schema]
pub struct PreviewMergeIn {
	#[field( one_of = [ "clean" , "full" , "blended" ] , default = "clean" )]
	pub layout: String,
	pub repos: Vec<MergeRepoIn>,
}

#[schema]
pub struct PreviewMergeOut {
	pub volumes: Vec<MergeVolume>,
	/// The most room the new repo can take, with what has to stay free on its drive.
	pub needed_bytes: u64,
	/// Files of a blended tree that differ between repos. The newer one is in the combined snapshot.
	pub clashes: u64,
	/// There were too many files to compare all of them.
	pub clashes_cut: bool,
}

/// One repo that was asked for.
struct Asked {
	repo: String,
	volume: String,
}

fn asked( layout: Layout , repos: &[ MergeRepoIn ] , others: &[ Part ] ) -> Result<Vec<Asked>> {
	if repos.is_empty() || repos.len() > MOST_REPOS {
		return Err( invalid_field( "repos" , format!( "pick 1 to {MOST_REPOS} repos" ) ).into() );
	}
	let mut all: Vec<Asked> = Vec::new();
	for one in repos {
		let volume = match layout {
			Layout::Blended => String::new(),
			_ => layout::volume( if one.volume.trim().is_empty() { &one.repo } else { &one.volume } )?,
		};
		let mut known = all.iter().map( |own| ( &own.repo , &own.volume ) ).chain( others.iter().map( |own| ( &own.repo , &own.volume ) ) );
		if let Some( ( repo , other ) ) = known.find( |( repo , own )| {
			**repo == one.repo || ( layout != Layout::Blended && layout::overlap( own , &volume ) )
		}) {
			let message = if *repo == one.repo {
				format!( "{repo} is in this merge already" )
			} else {
				format!( "the volumes {other} and {volume} are the same or one is inside the other" )
			};
			return Err( invalid_field( "volume" , message ).into() );
		}
		all.push( Asked { repo: one.repo.clone() , volume } );
	}
	Ok( all )
}

/// What of a repo goes where, or why it cannot be merged now.
fn planned( library: &Library , layout: Layout , one: &Asked ) -> Result<std::result::Result<( std::sync::Arc<Repo> , Part ) , &'static str>> {
	let Ok( repo ) = library.get( &one.repo ) else { return Ok( Err( "unknown" ) ) };
	if !repo.is_connected() {
		return Ok( Err( "not_connected" ) );
	}
	let Some( index ) = &repo.index else { return Ok( Err( "not_read" ) ) };
	let snapshots = layout::plan_of( layout , &one.volume , index )?;
	if repo.is_scanning() || repo.is_behind( snapshots.len() ) {
		return Ok( Err( "not_read" ) );
	}
	if snapshots.is_empty() {
		return Ok( Err( "no_snapshots" ) );
	}
	let part = Part { repo: one.repo.clone() , volume: one.volume.clone() , snapshots };
	Ok( Ok( ( repo , part ) ) )
}

fn size_of( library: &Library , repo: &Repo , part: &Part ) -> Result<u64> {
	let folder = repo.folder().ok_or_else( || conflict( "the drive with this repo is not connected" ) )?;
	library.merges.size_of( &folder , part.snapshots.len() )
}

/// What a merge would look like. Nothing is written.
#[route(
	"POST /api/owner/merges/preview",
	summary = "Preview a merge of repos",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
)]
fn preview_merge( c: &Ctx , input: PreviewMergeIn ) -> Result<PreviewMergeOut> {
	let library = library( c )?;
	let layout = Layout::parse( &input.layout );
	let ( mut volumes , mut needed , mut repos ) = ( Vec::new() , 0 , Vec::new() );
	for one in asked( layout , &input.repos , &[] )? {
		let mut row = MergeVolume {
			repo: one.repo.clone(),
			volume: one.volume.clone(),
			problem: None,
			snapshots: 0,
			bytes: 0,
			taken_from: Vec::new(),
			inside: Vec::new(),
			more: 0,
		};
		match planned( library , layout , &one )? {
			Err( problem ) => row.problem = Some( problem.into() ),
			Ok( ( repo , part ) ) => {
				row.bytes = size_of( library , &repo , &part )?;
				row.snapshots = part.snapshots.len() as u64;
				needed += row.bytes;
				for copied in &part.snapshots {
					if !row.taken_from.contains( &copied.strip ) {
						row.taken_from.push( copied.strip.clone() );
					}
				}
				if let Some( index ) = &repo.index {
					let tops = layout::tops( &layout::newest( std::slice::from_ref( &part ) ) , index )?;
					row.more = tops.len().saturating_sub( TOPS_SHOWN ) as u64;
					let shown = tops.into_iter().take( TOPS_SHOWN );
					row.inside = shown
						.map( |top| MergeTop { name: top.name , folder: top.is_folder , files: top.files , bytes: top.bytes } )
						.collect();
				}
				repos.push( repo );
			}
		}
		volumes.push( row );
	}
	let indexes: Vec<_> = repos.iter().filter_map( |repo| repo.index.as_deref() ).collect();
	let ( clashes , clashes_cut ) =
		if layout == Layout::Blended && indexes.len() > 1 { layout::clashes( &indexes )? } else { ( 0 , false ) };
	Ok( PreviewMergeOut { volumes , needed_bytes: needed + HEADROOM , clashes , clashes_cut } )
}

/// The parts of a merge that can start now, and how much room they can take.
fn parts_of( library: &Library , layout: Layout , asked: &[ Asked ] ) -> Result<( Vec<Part> , u64 )> {
	let ( mut parts , mut needed ) = ( Vec::new() , HEADROOM );
	for one in asked {
		match planned( library , layout , one )? {
			Ok( ( repo , part ) ) => {
				needed += size_of( library , &repo , &part )?;
				parts.push( part );
			}
			Err( problem ) => {
				let why = match problem {
					"unknown" => "is not in this app",
					"not_connected" => "is on a drive that is not connected",
					"no_snapshots" => "has no snapshots, so there is nothing to merge",
					_ => "is not read yet: refresh it on the Repos screen, then try again",
				};
				return Err( conflict( format!( "{} {why}" , one.repo ) ).field( "repos" ).into() );
			}
		}
	}
	Ok( ( parts , needed ) )
}

pub( super ) fn check_room( folder: &Files , needed: u64 ) -> Result<()> {
	let free = folder.free_bytes();
	if free.is_some_and( |free| free < needed ) {
		let gigabytes = |bytes: u64| bytes.div_ceil( 1_000_000_000 );
		let message = format!(
			"it may need {} GB and the drive has {} GB free",
			gigabytes( needed ),
			free.unwrap_or( 0 ) / 1_000_000_000
		);
		return Err( refuse( 413 , message ).into() );
	}
	Ok( () )
}

#[schema]
pub struct CreateMergeIn {
	/// The new repo's name: 1 to 40 letters, digits, - or _. Its folder gets this name too.
	#[field( max_length = 40 , error = "name must be 1 to 40 letters, digits, - or _, starting with a letter or digit" )]
	pub name: String,
	/// The slot of the drive to make it on. The drive has to be mounted writable.
	#[field( minimum = 1 , maximum = 10 , error = "slot must be 1 to 10" )]
	pub slot: u32,
	/// The folder on the drive to put it in, such as backups. Empty for the top of the drive.
	#[field( max_length = 400 , error = "folder is too long" , default = "" )]
	pub folder: String,
	/// The new repo's password. Empty makes one.
	#[field( max_length = 1000 , error = "password must be at most 1000 characters" , default = "" )]
	pub password: String,
	/// clean: a folder for each repo, without the old path above its files. full: a folder for each repo,
	/// with the whole old path in it. blended: the old paths of all repos in one tree.
	#[field( one_of = [ "clean" , "full" , "blended" ] , default = "clean" )]
	pub layout: String,
	/// Read every file back at the end and compare it.
	#[field( default = true )]
	pub check: bool,
	pub repos: Vec<MergeRepoIn>,
}

#[schema]
pub struct CreateMergeOut {
	pub id: String,
	/// Of the new repo. Without it nobody can ever read that repo. This is the only time it is shown.
	pub password: String,
}

/// Make a new repo and merge others into it. Every snapshot is copied, and one more holds the newest
/// state of all. The old repos are only read. One merge runs at a time, and it goes on after a restart.
#[route(
	"POST /api/owner/merges",
	summary = "Merge repos into a new one",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	status = 201,
	errors = [ 409 , 413 ],
)]
fn create_merge( c: &Ctx , input: CreateMergeIn ) -> Result<CreateMergeOut> {
	let library = library( c )?;
	let layout = Layout::parse( &input.layout );
	let asked = asked( layout , &input.repos , &[] )?;
	let control = c.app.instances.control().store;
	control.read( merges::check_none_active )?;
	let ( parts , needed ) = parts_of( library , layout , &asked )?;
	let root = library.slots().ok_or_else( || conflict( "docker.slots_dir is not set" ) )?;
	if !slots::look( root ).slots.iter().any( |slot| slot.number == input.slot ) {
		return Err( conflict( "there is no drive in this slot" ).field( "slot" ).into() );
	}
	check_room( &root.join( input.slot.to_string() ).into() , needed )?;
	let password =
		if input.password.is_empty() { encryption::random_token::<24>() } else { input.password.clone() };
	library.create( &FreshRepo {
		remote: "",
		name: &input.name,
		slot: input.slot,
		folder: &input.folder,
		password: &password,
		accepts_backups: false,
	})?;
	c.app.repos_changed();
	let merge = Merge { target: input.name.clone() , layout , check: input.check , parts , ..Merge::default() };
	let merge = control.write( |tx| merges::add( tx , merge ) )?;
	let repos: Vec<&str> = merge.parts.iter().map( |part| part.repo.as_str() ).collect();
	c.audit( Kind::Admin , "merge started" , json!( { "merge": merge.id , "into": merge.target , "repos": repos , "layout": layout.name() } ) );
	start( c );
	Ok( CreateMergeOut { id: merge.id , password } )
}

#[schema]
pub struct MergeIdIn {
	#[field( path )]
	pub id: String,
}

#[schema]
pub struct MergeChangedOut {
	pub ok: bool,
}

/// Stop a merge. What it copied stays, and it can go on from there.
#[route(
	"POST /api/owner/merges/{id}/stop",
	summary = "Stop a merge",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 ],
)]
fn stop_merge( c: &Ctx , input: MergeIdIn ) -> Result<MergeChangedOut> {
	stop( c , What::Merge , &input.id )
}

#[schema]
pub struct ContinueMergeIn {
	#[field( path )]
	pub id: String,
	/// Go on without the files that could not be read. The merge keeps a list of them.
	#[field( default = false )]
	pub leave_out_damaged: bool,
}

/// Have a stopped or failed merge go on from where it was. Files that could not be read are tried
/// again, unless they are to be left out.
#[route(
	"POST /api/owner/merges/{id}/continue",
	summary = "Continue a merge",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 ],
)]
fn continue_merge( c: &Ctx , input: ContinueMergeIn ) -> Result<MergeChangedOut> {
	go_on( c , What::Merge , &input )
}

#[schema]
pub struct AddToMergeIn {
	#[field( path )]
	pub id: String,
	pub repos: Vec<MergeRepoIn>,
}

/// Merge more repos into the new repo of a merge that is done. It gets one more combined snapshot; the
/// one before stays.
#[route(
	"POST /api/owner/merges/{id}/add",
	summary = "Add repos to a merge",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 , 413 ],
)]
fn add_to_merge( c: &Ctx , input: AddToMergeIn ) -> Result<MergeChangedOut> {
	let library = library( c )?;
	let control = c.app.instances.control().store;
	let merge = control.read( |tx| merges::get_a( tx , What::Merge , &input.id ) )?;
	control.read( merges::check_none_active )?;
	let target = library.get( &merge.target )?;
	let folder = target.folder().ok_or_else( || conflict( "the drive with the new repo is not connected" ) )?;
	let asked = asked( merge.layout , &input.repos , &merge.parts )?;
	if asked.iter().any( |one| one.repo == merge.target ) {
		return Err( invalid( "a repo cannot be merged into itself" ).into() );
	}
	let ( parts , needed ) = parts_of( library , merge.layout , &asked )?;
	check_room( &folder , needed )?;
	library.set_accepts_backups( &merge.target , false )?;
	control.write( |tx| {
		merges::go_on( tx , &input.id , |merge| {
			if merge.state != State::Done {
				return Err( conflict( "finish this merge first" ).into() );
			}
			merge.parts.extend( parts );
			merge.combined.clear();
			Ok( () )
		})
	})?;
	let repos: Vec<&str> = asked.iter().map( |one| one.repo.as_str() ).collect();
	c.audit( Kind::Admin , "repos added to a merge" , json!( { "merge": input.id , "repos": repos } ) );
	c.app.repos_changed();
	start( c );
	Ok( MergeChangedOut { ok: true } )
}

/// Remove a merge from the list. The new repo stays with all that is in it, and so do the old ones. One
/// that is not done cannot go on afterwards.
#[route(
	"POST /api/owner/merges/{id}/delete",
	summary = "Remove a merge from the list",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 ],
)]
fn delete_merge( c: &Ctx , input: MergeIdIn ) -> Result<MergeChangedOut> {
	forget( c , What::Merge , &input.id )
}

#[schema]
pub struct MergeFile {
	/// Where it would be in the new repo.
	pub path: String,
	pub problem: String,
}

#[schema]
pub struct MergePartRow {
	pub repo: String,
	pub volume: String,
	/// queued, reading, copying, checking or done.
	pub state: String,
	pub snapshots: u64,
	/// How many of them are in the new repo.
	pub copied: u64,
	/// How many were compared with the old ones.
	pub checked: u64,
	pub files: u64,
	/// How much there is to read, and to read back where that was asked for. 0 until it was counted.
	pub total_bytes: u64,
	pub done_bytes: u64,
	/// Files that could not be read.
	pub damaged: Vec<MergeFile>,
	/// Such files that the merge goes on without.
	pub left_out: Vec<MergeFile>,
}

#[schema]
pub struct MergeRow {
	pub id: String,
	/// The name of the new repo.
	pub into: String,
	pub layout: String,
	pub check: bool,
	/// running, waiting, stopped, failed or done.
	pub state: String,
	/// What it does while it runs: reading, copying, checking, combining or closing.
	pub phase: Option<String>,
	/// It was asked to stop and is about to.
	pub stopping: bool,
	/// Why it waits or failed.
	pub problem: String,
	pub parts: Vec<MergePartRow>,
	pub total_bytes: u64,
	pub done_bytes: u64,
	/// The file it reads now.
	pub file: String,
	/// Folder lists read so far, while it counts.
	pub folders: u64,
	pub bytes_per_second: Option<u64>,
	pub seconds_left: Option<u64>,
	/// How much was written to the new repo.
	pub written_bytes: u64,
	/// How much did not have to be written, as it was there already.
	pub saved_bytes: u64,
	/// The snapshot that holds the newest state of everything, once it is made.
	pub combined: Option<String>,
	pub started_at: Option<Time>,
	pub ended_at: Option<Time>,
}

#[schema]
pub struct ListMergesOut {
	pub merges: Vec<MergeRow>,
	/// A copy of a repo into another runs or waits, so no merge can start.
	pub other_runs: bool,
}

fn files( damaged: impl Iterator<Item = Damaged> ) -> Vec<MergeFile> {
	damaged.map( |file| MergeFile { path: file.path , problem: file.problem } ).collect()
}

/// How far a snapshot is, with what was read of it since the record was saved.
fn progress( one: &Copied , check: bool , just: Option<( Phase , u64 )> ) -> u64 {
	let read_now = |wanted: Phase| just.filter( |( phase , _ )| *phase == wanted ).map_or( 0 , |( _ , bytes )| bytes );
	let copied = if one.made.is_empty() { ( one.read + read_now( Phase::Copying ) ).min( one.bytes ) } else { one.bytes };
	let checked = if one.checked { one.bytes } else { read_now( Phase::Checking ).min( one.bytes ) };
	if check { copied + checked } else { copied }
}

pub( super ) fn part_row( part: &Part , number: usize , check: bool , live: Option<&Live> ) -> MergePartRow {
	let now = live.map( |live| ( live.now() , live.just_read() ) ).filter( |( now , _ )| now.part == number );
	let done = part.snapshots.iter().enumerate().map( |( at , one )| {
		let just = now.as_ref().filter( |( now , _ )| now.snapshot == at ).map( |( now , bytes )| ( now.phase , *bytes ) );
		progress( one , check , just )
	});
	let phase = now.as_ref().map( |( now , _ )| now.phase );
	let total: u64 = part.snapshots.iter().map( |one| one.bytes ).sum();
	let count = |is: &dyn Fn( &Copied ) -> bool| part.snapshots.iter().filter( |one| is( one ) ).count() as u64;
	MergePartRow {
		repo: part.repo.clone(),
		volume: part.volume.clone(),
		state: match phase {
			_ if part.is_done() => "done",
			Some( phase @ ( Phase::Reading | Phase::Copying | Phase::Checking ) ) => phase.name(),
			_ => "queued",
		}
		.into(),
		snapshots: part.snapshots.len() as u64,
		copied: count( &|one| !one.made.is_empty() ),
		checked: count( &|one| one.checked ),
		files: part.snapshots.iter().map( |one| one.files ).sum(),
		total_bytes: if check { total * 2 } else { total },
		done_bytes: done.sum(),
		damaged: files( part.snapshots.iter().flat_map( |one| one.damaged.clone() ) ),
		left_out: files( part.snapshots.iter().flat_map( |one| one.left_out.clone() ) ),
	}
}

pub( super ) fn merge_row( merge: Merge , live: Option<&Live> ) -> MergeRow {
	let parts: Vec<MergePartRow> =
		merge.parts.iter().enumerate().map( |( number , part )| part_row( part , number , merge.check , live ) ).collect();
	let ( total , done ) = parts.iter().fold( ( 0 , 0 ) , |sum , part| ( sum.0 + part.total_bytes , sum.1 + part.done_bytes ) );
	let now = live.map( Live::now );
	let speed = live.and_then( Live::speed );
	let is_moving = now.as_ref().is_some_and( |now| matches!( now.phase , Phase::Copying | Phase::Checking ) );
	let all = || merge.parts.iter().flat_map( |part| &part.snapshots );
	// What a stopped step had read is read again, and is not saved for that.
	let saved = all().map( |one| one.read.min( one.bytes ).saturating_sub( one.added ) ).sum();
	MergeRow {
		into: merge.target.clone(),
		layout: merge.layout.name().into(),
		check: merge.check,
		state: merge.state.name().into(),
		phase: now.as_ref().map( |now| now.phase.name().into() ),
		stopping: live.is_some_and( Live::is_stopping ),
		problem: merge.problem.clone(),
		total_bytes: total,
		done_bytes: done,
		file: now.map( |now| now.file ).unwrap_or_default(),
		folders: live.map_or( 0 , Live::folders ),
		bytes_per_second: speed.filter( |_| is_moving ),
		seconds_left: speed.filter( |speed| is_moving && *speed > 0 ).map( |speed| ( total - done ) / speed ),
		written_bytes: merge.written + live.map_or( 0 , Live::just_written ),
		saved_bytes: saved,
		combined: Some( merge.combined.clone() ).filter( |id| !id.is_empty() ),
		started_at: merge.started_at,
		ended_at: merge.ended_at,
		id: merge.id,
		parts,
	}
}

/// The merges, newest first, and how far each is.
#[route(
	"GET /api/owner/merges",
	summary = "The merges of repos",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
)]
fn list_merges( c: &Ctx ) -> Result<ListMergesOut> {
	let library = library( c )?;
	let ( merges , other_runs ) = c.app.instances.control().store.read( |tx| of_kind( tx , What::Merge ) )?;
	let row = |merge: Merge| {
		let live = library.merges.live( &merge.id );
		merge_row( merge , live.as_deref() )
	};
	Ok( ListMergesOut { merges: merges.into_iter().map( row ).collect() , other_runs } )
}

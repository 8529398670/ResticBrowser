//! Copying the snapshots of a repo into another one that is there already, on
//! the Copy screen. The work is that of a merge (routes/merges.rs).

use macros::{ route , schema };
use serde_json::json;

use super::merges::{ ContinueMergeIn , MergeChangedOut , MergeIdIn , MergeRow , check_room , forget , go_on , merge_row , of_kind , start , stop };
use super::clients::check_time;
use super::imports::check_zone;
use super::restic::library;
use crate::errors::{ Result , conflict , invalid_field };
use crate::http::Ctx;
use crate::logs::Kind;
use crate::models::merges::{ self , Kind as What , Merge , Part };
use crate::restic::copying::{ source_of , target_problem };
use crate::restic::library::{ Library , Repo };
use crate::restic::merge::layout;
use crate::restic::store::HEADROOM;
use crate::time::Time;

const MOST_SNAPSHOTS: usize = 100_000;

/// What of a repo is to be copied, and every snapshot it has.
fn planned( repo: &Repo , picked: &[ String ] ) -> Result<( Part , Vec<String> )> {
	let name = &repo.entry.name;
	let not_read = || conflict( format!( "{name} is not read yet: refresh it on the Repos screen, then try again" ) ).field( "from" );
	let index = repo.index.as_ref().ok_or_else( not_read )?;
	let ( snapshots , known ) = layout::plan_copy( index , picked )?;
	if repo.is_scanning() || repo.is_behind( known.len() ) {
		return Err( not_read().into() );
	}
	if known.is_empty() {
		return Err( conflict( format!( "{name} has no snapshots, so there is nothing to copy" ) ).field( "from" ).into() );
	}
	if picked.iter().any( |id| !known.contains( id ) ) {
		return Err( invalid_field( "snapshots" , format!( "{name} no longer has one of these snapshots" ) ).into() );
	}
	Ok( ( Part { repo: name.clone() , volume: String::new() , snapshots } , known ) )
}

/// The most room it can take: all of the repo.
fn needed( library: &Library , source: &Repo , snapshots: usize ) -> Result<u64> {
	let folder = source.folder().ok_or_else( || conflict( "the drive with this repo is not connected" ) )?;
	Ok( library.merges.size_of( &folder , snapshots )? + HEADROOM )
}

#[schema]
pub struct PreviewCopyIn {
	/// The repo whose snapshots are copied.
	pub from: String,
	/// The repo they are added to.
	pub into: String,
}

#[schema]
pub struct PreviewCopyOut {
	/// How many snapshots there are to copy.
	pub snapshots: u64,
	/// The most room it can take, with what has to stay free on the drive.
	pub needed_bytes: u64,
	/// Not set when the place does not say.
	pub free_bytes: Option<u64>,
}

/// Whether one repo can be copied into another, and the room it can take. Nothing is written.
#[route(
	"POST /api/owner/copies/preview",
	summary = "Preview a copy of a repo into another",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 ],
)]
fn preview_copy( c: &Ctx , input: PreviewCopyIn ) -> Result<PreviewCopyOut> {
	let library = library( c )?;
	let ( source , _ , folder ) = library.both( &input.from , &input.into )?;
	let ( _ , known ) = planned( &source , &[] )?;
	Ok( PreviewCopyOut {
		snapshots: known.len() as u64,
		needed_bytes: needed( library , &source , known.len() )?,
		free_bytes: folder.free_bytes(),
	})
}

#[schema]
pub struct CreateCopyIn {
	/// The repo whose snapshots are copied. It is only read.
	pub from: String,
	/// The repo they are added to. It keeps its password and all that is in it.
	pub into: String,
	/// The whole IDs of the snapshots to copy. Empty for all.
	#[field( default = [] )]
	pub snapshots: Vec<String>,
	/// Read every file back at the end and compare it.
	#[field( default = true )]
	pub check: bool,
	/// Every day at this time too, HH:MM: what is new by then.
	#[field( omit )]
	pub at: Option<String>,
	/// The time zone of that clock, such as Europe/Berlin.
	#[field( default = "UTC" )]
	pub zone: String,
	/// Copy what the other repo has into this one too, each day. It makes a second copy, which begins
	/// when this one is done.
	#[field( default = false )]
	pub both_ways: bool,
}

#[schema]
pub struct CreateCopyOut {
	pub id: String,
}

/// Copy the snapshots of a repo into another repo. Files are cut again for the other repo, so what it
/// has already is not stored twice, and a snapshot that it has is not made twice. One copy or merge runs
/// at a time, and it goes on after a restart.
#[route(
	"POST /api/owner/copies",
	summary = "Copy a repo into another",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	status = 201,
	errors = [ 404 , 409 , 413 ],
)]
fn create_copy( c: &Ctx , input: CreateCopyIn ) -> Result<CreateCopyOut> {
	let library = library( c )?;
	let control = c.app.instances.control().store;
	control.read( merges::check_none_active )?;
	if input.snapshots.len() > MOST_SNAPSHOTS {
		return Err( invalid_field( "snapshots" , format!( "at most {MOST_SNAPSHOTS} snapshots" ) ).into() );
	}
	input.at.as_deref().map_or( Ok( () ) , check_time )?;
	check_zone( &input.zone )?;
	if input.both_ways && input.at.is_none() {
		return Err( invalid_field( "at" , "a copy that goes both ways needs a time of the day" ).into() );
	}
	let ( source , target , folder ) = library.both( &input.from , &input.into )?;
	if input.both_ways {
		// Both can be written to.
		library.both( &input.into , &input.from ).map_err( |err| conflict( format!( "it cannot go both ways: {err:#}" ) ).field( "both_ways" ) )?;
	}
	let ( part , known ) = planned( &source , &input.snapshots )?;
	check_room( &folder , needed( library , &source , known.len() )? )?;
	let count = part.snapshots.len();
	let copy = Merge {
		kind: What::Copy,
		target: target.entry.name.clone(),
		check: input.check,
		parts: vec![ part ],
		known,
		at: input.at,
		zone: input.zone,
		..Merge::default()
	};
	let copy = control.write( |tx| {
		let copy = merges::add( tx , copy )?;
		if input.both_ways {
			merges::add_back( tx , &copy )?;
		}
		Ok( copy )
	})?;
	let detail = json!( { "copy": copy.id , "from": input.from , "into": copy.target , "snapshots": count , "at": copy.at , "both_ways": input.both_ways } );
	c.audit( Kind::Admin , "copy started" , detail );
	start( c );
	Ok( CreateCopyOut { id: copy.id } )
}

/// Copy the snapshots that were made since a copy was last started. Those that were not picked then
/// stay out.
#[route(
	"POST /api/owner/copies/{id}/new",
	summary = "Copy what is new",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 , 413 ],
)]
fn copy_new( c: &Ctx , input: MergeIdIn ) -> Result<MergeChangedOut> {
	let library = library( c )?;
	c.app.instances.control().store.read( merges::check_none_active )?;
	let count = library.copy_new( &input.id )?;
	c.audit( Kind::Admin , "copy of new snapshots started" , json!( { "copy": input.id , "snapshots": count } ) );
	start( c );
	Ok( MergeChangedOut { ok: true } )
}

#[schema]
pub struct ScheduleCopyIn {
	#[field( path )]
	pub id: String,
	/// HH:MM, or empty for a copy that runs only when asked.
	#[field( omit )]
	pub at: Option<String>,
	/// The time zone of that clock, such as Europe/Berlin.
	#[field( omit )]
	pub zone: Option<String>,
	#[field( omit )]
	pub paused: Option<bool>,
}

/// Have a copy send what is new every day, or change when. What is left out stays as it is.
#[route(
	"POST /api/owner/copies/{id}/schedule",
	summary = "Schedule a copy",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 ],
)]
fn schedule_copy( c: &Ctx , input: ScheduleCopyIn ) -> Result<MergeChangedOut> {
	input.at.as_deref().filter( |at| !at.is_empty() ).map_or( Ok( () ) , check_time )?;
	input.zone.as_deref().map_or( Ok( () ) , check_zone )?;
	let copy = c.app.instances.control().store.write( |tx| {
		merges::get_a( tx , What::Copy , &input.id )?;
		merges::change( tx , &input.id , |copy| {
			if let Some( at ) = &input.at {
				let at = Some( at.clone() ).filter( |at| !at.is_empty() );
				if copy.at != at {
					// From now on, and not for the time that went by today.
					( copy.at , copy.retry_at , copy.last_start ) = ( at , None , Some( Time::now() ) );
				}
			}
			if let Some( zone ) = &input.zone {
				copy.zone.clone_from( zone );
			}
			if let Some( paused ) = input.paused {
				copy.paused = paused;
			}
			Ok( () )
		})
	})?;
	c.audit( Kind::Admin , "copy scheduled" , json!( { "copy": input.id , "at": copy.at , "paused": copy.paused } ) );
	start( c );
	Ok( MergeChangedOut { ok: true } )
}

/// Stop a copy. What it copied stays, and it can go on from there.
#[route(
	"POST /api/owner/copies/{id}/stop",
	summary = "Stop a copy",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 ],
)]
fn stop_copy( c: &Ctx , input: MergeIdIn ) -> Result<MergeChangedOut> {
	stop( c , What::Copy , &input.id )
}

/// Have a stopped or failed copy go on from where it was. Files that could not be read are tried again,
/// unless they are to be left out.
#[route(
	"POST /api/owner/copies/{id}/continue",
	summary = "Continue a copy",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 ],
)]
fn continue_copy( c: &Ctx , input: ContinueMergeIn ) -> Result<MergeChangedOut> {
	go_on( c , What::Copy , &input )
}

/// Remove a copy from the list. The snapshots it made stay. One that is not done cannot go on
/// afterwards.
#[route(
	"POST /api/owner/copies/{id}/delete",
	summary = "Remove a copy from the list",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 ],
)]
fn delete_copy( c: &Ctx , input: MergeIdIn ) -> Result<MergeChangedOut> {
	forget( c , What::Copy , &input.id )
}

#[schema]
pub struct CopyRow {
	/// The repo that is copied.
	pub from: String,
	/// How many snapshots it got since, as far as it was read.
	pub new_snapshots: u64,
	/// When it runs each day, HH:MM. Not set when it does not.
	pub at: Option<String>,
	pub zone: String,
	pub paused: bool,
	/// When it runs next by itself. One copy or merge runs at a time, so it can be later.
	pub next_at: Option<Time>,
	/// When it last ran by itself, also when nothing was new.
	pub last_start: Option<Time>,
	/// When everything was last copied.
	pub last_success: Option<Time>,
	/// How far it is. It has one part, and no combined snapshot.
	pub work: MergeRow,
}

#[schema]
pub struct CopyTarget {
	pub repo: String,
	/// Why nothing can be copied into it now: in_config, not_connected or read_only. Not set when it
	/// can.
	pub problem: Option<String>,
}

#[schema]
pub struct ListCopiesOut {
	pub copies: Vec<CopyRow>,
	/// Every repo, and whether it can be copied into.
	pub targets: Vec<CopyTarget>,
	/// A merge runs or waits, so no copy can start.
	pub other_runs: bool,
}

/// The copies of repos into others, newest first, and how far each is.
#[route(
	"GET /api/owner/copies",
	summary = "The copies of repos into others",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
)]
fn list_copies( c: &Ctx ) -> Result<ListCopiesOut> {
	let library = library( c )?;
	let ( all , other_runs ) = c.app.instances.control().store.read( |tx| of_kind( tx , What::Copy ) )?;
	let mut copies = Vec::new();
	for copy in all {
		let from = source_of( &copy );
		let index = library.get( &from ).ok().and_then( |repo| repo.index.clone() );
		let there = index.map( |index| index.store.read( |tx| index.snapshots( tx ) ) ).transpose()?.unwrap_or_default();
		let new = there.iter().filter( |one| one.ready && !copy.known.contains( &one.id ) ).count();
		let live = library.merges.live( &copy.id );
		copies.push( CopyRow {
			from,
			new_snapshots: new as u64,
			at: copy.at.clone(),
			zone: copy.zone.clone(),
			paused: copy.paused,
			next_at: copy.next(),
			last_start: copy.last_start,
			last_success: copy.last_success,
			work: merge_row( copy , live.as_deref() ),
		} );
	}
	let targets = library
		.repos()
		.iter()
		.map( |repo| CopyTarget { repo: repo.entry.name.clone() , problem: target_problem( repo ).map( Into::into ) } )
		.collect();
	Ok( ListCopiesOut { copies , targets , other_runs } )
}

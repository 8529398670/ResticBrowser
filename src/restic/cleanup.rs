//! Takes snapshots off a repo's list, and puts them back. The files a snapshot
//! stands for are never touched: they stay in the repo until its owner prunes
//! it with restic. Until then what is kept of the snapshot is enough to have it
//! again.

use std::collections::HashSet;
use std::sync::Arc;

use rustic_core::{ DataId , TreeId };

use super::files::Files;
use super::library::{ Library , Repo , lock };
use super::reader::{ self , Found , Password };
use super::store::{ Kind , Name };
use crate::errors::{ Result , conflict , not_found , unavailable };
use crate::index::Index;
use crate::index::clean::{ self , Leftover , Only };
use crate::models::removed_snapshots::{ self , RemovedSnapshot };
use crate::models::{ clients , merges , moves };

/// Why a snapshot may go.
pub enum Because<'a> {
	/// This one has everything it has.
	Kept( &'a str ),
	/// The owner knows that this many files are nowhere else in the repo.
	Accepted( u64 ),
}

/// Why nothing can be taken off this repo's list now.
pub fn problem( repo: &Repo ) -> Option<&'static str> {
	if !repo.is_added() {
		return Some( "in_config" );
	}
	if repo.far().is_some() {
		return Some( "remote" );
	}
	let Some( folder ) = repo.folder() else { return Some( "not_connected" ) };
	if folder.check_writable().is_err() {
		return Some( "read_only" );
	}
	match folder.list( Kind::Lock ) {
		Ok( locks ) if locks.is_empty() => None,
		_ => Some( "in_use" ),
	}
}

fn index_of( repo: &Repo ) -> Result<&Arc<Index>> {
	repo.index.as_ref().ok_or_else( || unavailable( "this repo's index could not be opened" ).into() )
}

/// The snapshots the repo has now, whatever the index knows of them.
fn there( folder: &Files ) -> Result<HashSet<String>> {
	Ok( folder.list( Kind::Snapshot )?.into_iter().map( |( id , _ )| id ).collect() )
}

fn name( id: &str ) -> Result<Name> {
	Name::new( "snapshots" , id )
}

impl Library {
	/// The snapshots of a repo that another one makes needless.
	pub fn leftovers( &self , repo: &Repo ) -> Result<Vec<Leftover>> {
		match repo.folder() {
			Some( folder ) => clean::leftovers( index_of( repo )? , &there( &folder )? ),
			None => Ok( Vec::new() ),
		}
	}

	/// What would be in no snapshot of the repo without this one.
	pub fn only_in( &self , repo: &str , id: &str ) -> Result<Only> {
		let repo = self.get( repo )?;
		let folder = repo.folder().ok_or_else( || unavailable( "the drive with this repo is not connected" ) )?;
		clean::only_in( index_of( &repo )? , &there( &folder )? , id )
	}

	/// The repo's folder, once nothing in this app is at work on it.
	fn free_to_clean( &self , repo: &Repo ) -> Result<Files> {
		let own = &repo.entry.name;
		match problem( repo ) {
			None => {}
			Some( "in_config" ) => return Err( conflict( format!( "{own} is listed in config.yaml, and those are only read" ) ).into() ),
			Some( "remote" ) => return Err( conflict( "this works only for repos on a drive in a slot" ).into() ),
			Some( "not_connected" ) => return Err( unavailable( "the drive with this repo is not connected" ).into() ),
			Some( "read_only" ) => return Err( conflict( "this drive is mounted read-only: docker/slots.sh mounts it with --writable" ).into() ),
			Some( _ ) => return Err( conflict( format!( "something else is using {own} now, so nothing was changed: try again when it is done" ) ).into() ),
		}
		let runs = self.store.read( |tx| {
			merges::check_free( tx , own )?;
			moves::check_free( tx , own )?;
			clients::open_runs( tx )
		})?;
		if runs.iter().any( |run| run.repo == *own ) || repo.is_worked_on() {
			return Err( conflict( format!( "a backup, import or clone of {own} runs now, so nothing was changed: try again when it is done" ) ).into() );
		}
		repo.folder().ok_or_else( || unavailable( "the drive with this repo is not connected" ).into() )
	}

	/// Takes a snapshot off a repo's list. It is kept here first, to be put back.
	pub fn remove_snapshot( &self , repo: &str , id: &str , because: Because ) -> Result<RemovedSnapshot> {
		let _turn = lock( &self.cleaning );
		let repo = self.get( repo )?;
		let folder = self.free_to_clean( &repo )?;
		let password = repo.password();
		let there = there( &folder )?;
		if !there.contains( id ) {
			return Err( not_found( "this repo has no such snapshot" ).into() );
		}
		match because {
			Because::Kept( keep ) => {
				if keep == id || !there.contains( keep ) {
					return Err( conflict( "the snapshot that was to be kept is not there, so nothing was removed" ).into() );
				}
				// The index can be behind, so restic itself has the last word.
				if let Some( path ) = self.runner.first_lost( &folder , &password , id , keep )? {
					return Err( conflict( format!( "the snapshot that is kept does not have everything this one has, so nothing was removed: {path}" ) ).into() );
				}
			}
			Because::Accepted( files ) => {
				if clean::only_in( index_of( &repo )? , &there , id )?.files > files {
					return Err( conflict( "more files would be lost than you were shown, so nothing was removed: look again" ).into() );
				}
			}
		}
		let found = reader::open( folder.clone() , &password )?.snapshots()?.into_iter().find( |one| one.id == id );
		let found = found.ok_or_else( || not_found( "this repo has no such snapshot" ) )?;
		self.take_off( &folder , &password , found )
	}

	/// Takes a snapshot off the list once it is sure that it may go. The caller
	/// sees to it that nothing else is at work on the repo.
	pub(super) fn take_off( &self , folder: &Files , password: &Password , found: Found ) -> Result<RemovedSnapshot> {
		let id = found.id.as_str();
		let Some( content ) = folder.whole( &name( id )? )? else { anyhow::bail!( "the snapshot's own file is damaged, so nothing was removed" ) };
		let one = RemovedSnapshot {
			fingerprint: folder.fingerprint().unwrap_or_default(),
			snapshot: id.to_string(),
			content: hex::encode( content ),
			tree: found.tree.to_hex().to_string(),
			time: found.time,
			host: found.host.clone(),
			paths: found.paths.clone(),
			tags: found.tags.clone(),
			..RemovedSnapshot::default()
		};
		let one = self.store.write( |tx| removed_snapshots::add( tx , one ) )?;
		let done = self.runner.forget( folder , password , id );
		if folder.has( "snapshots" , id ) {
			self.store.write( |tx| removed_snapshots::remove( tx , &one.id ) )?;
			done?;
			anyhow::bail!( "restic did not remove the snapshot" );
		}
		// It is gone, whatever restic says of the rest.
		if let Err( err ) = done {
			eprintln!( "[restic] a snapshot was removed, but: {err:#}" );
		}
		Ok( one )
	}

	/// What was removed from the repos of this app and is not back, with the repo
	/// of each.
	pub fn removed_snapshots( &self ) -> Result<Vec<( Arc<Repo> , RemovedSnapshot )>> {
		let repos = self.repos();
		let mut found = Vec::new();
		for one in self.store.read( removed_snapshots::list )? {
			let Some( repo ) = repos.iter().find( |repo| repo.fingerprint().as_ref() == Some( &one.fingerprint ) ) else { continue };
			if !repo.folder().is_some_and( |folder| folder.has( "snapshots" , &one.snapshot ) ) {
				found.push( ( repo.clone() , one ) );
			}
		}
		Ok( found )
	}

	/// Puts a removed snapshot back, if the repo still has all of its files.
	pub fn put_back( &self , id: &str ) -> Result<( String , RemovedSnapshot )> {
		let _turn = lock( &self.cleaning );
		let one = self.store.read( |tx| removed_snapshots::get( tx , id ) )?;
		let repos = self.repos();
		let repo = repos.iter().find( |repo| repo.fingerprint().as_ref() == Some( &one.fingerprint ) );
		let repo = repo.ok_or_else( || conflict( "the repo of this snapshot is not in this app" ) )?;
		let folder = self.free_to_clean( repo )?;
		if !has_all( &folder , repo , &one.tree )? {
			return Err( conflict( "the repo was pruned since, and no longer has all files of this snapshot: it cannot be put back" ).into() );
		}
		let content = hex::decode( &one.content )?;
		let is_free = || match problem( repo ) {
			None => Ok( () ),
			Some( _ ) => Err( conflict( "something else is using this repo now, so nothing was changed: try again when it is done" ).into() ),
		};
		folder.add( &name( &one.snapshot )? , &content[ .. ] , is_free )?;
		self.store.write( |tx| removed_snapshots::remove( tx , &one.id ) )?;
		Ok( ( repo.entry.name.clone() , one ) )
	}
}

/// Whether the repo has every folder and every part of a file below `tree`.
fn has_all( folder: &Files , repo: &Repo , tree: &str ) -> Result<bool> {
	let opened = reader::open( folder.clone() , &repo.password() )?.repo.to_indexed()?;
	let mut waiting: Vec<TreeId> = vec![ tree.parse()? ];
	let mut seen: HashSet<TreeId> = waiting.iter().copied().collect();
	let mut parts: HashSet<DataId> = HashSet::new();
	while let Some( tree ) = waiting.pop() {
		if opened.get_index_entry( &tree ).is_err() {
			return Ok( false );
		}
		for node in opened.get_tree( &tree )?.nodes {
			waiting.extend( node.subtree.filter( |tree| seen.insert( *tree ) ) );
			for part in node.content.into_iter().flatten() {
				if parts.insert( part ) && opened.get_index_entry( &part ).is_err() {
					return Ok( false );
				}
			}
		}
	}
	Ok( true )
}

#[cfg( test )]
#[path = "cleanup_tests.rs"]
mod tests;

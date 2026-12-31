//! What linked servers call. Each reaches the repos that are shared with it and
//! nothing else. It can read them, and add to those that are shared so, but
//! never change or remove what is there.

use std::io::{ self , Read };
use std::sync::Arc;

use axum::http::{ HeaderName , header };
use macros::{ route , schema };
use serde::Serialize;
use serde::de::DeserializeOwned;

use crate::db::Store;
use crate::errors::{ Result , invalid , not_found , refuse , unavailable };
use crate::http::{ Ctx , Response , Sent };
use crate::links::messages::{ Greeting , Join , Opened , PEER_HEADER };
use crate::models::links::{ self , Share };
use crate::restic::files::Files;
use crate::restic::library::Repo;
use crate::restic::reader::Password;
use crate::restic::store::{ self , Added , Kind , Name };

pub( super ) fn message<T: DeserializeOwned>( c: &Ctx ) -> Result<T> {
	serde_json::from_slice( &c.body_bytes()? ).map_err( |_| invalid( "malformed request body" ).into() )
}

pub( super ) fn answer( value: &impl Serialize ) -> Result<Response> {
	Ok( Response::json( 200 , &serde_json::to_value( value )? ).header( header::CACHE_CONTROL , "no-store" ) )
}

fn control( c: &Ctx ) -> Arc<Store> {
	c.app.instances.control().store
}

// ---------------------------------------------------------------------------
// The link

/// Use up the token of a code, sent in X-Restic-Server, and link the server that has it with this one.
#[route(
	"POST /api/peer/link",
	summary = "Link a server",
	tag = "Linked servers",
	access = PUBLIC,
	raw_body = "Join: reach, token",
	reply_type = "application/json",
	errors = [ 401 , 409 ],
)]
fn link( c: &Ctx ) -> Result<Response> {
	let token = c.header( PEER_HEADER ).unwrap_or_default();
	let sent: Join = message( c )?;
	let ( link , own ) = c.app.restic.remotes.links.accept( token , &sent )?;
	c.app.system_note( &format!( "linked the server {} ({})" , link.name , link.id ) );
	c.app.servers_changed();
	answer( &own )
}

/// Say how this server is reached now, and get the same back, with the repos it may use.
#[route(
	"POST /api/peer/greet",
	summary = "Greet a linked server",
	tag = "Linked servers",
	access = PEER,
	raw_body = "Greeting: reach",
	reply_type = "application/json",
)]
fn greet( c: &Ctx ) -> Result<Response> {
	let sent: Greeting = message( c )?;
	let reach = links::checked( &sent.reach )?;
	let peer = c.peer()?.clone();
	if reach.id != peer.id {
		return Err( invalid( "that is another server than the one that was linked" ).into() );
	}
	control( c ).write( |tx| links::heard( tx , &peer.id , &reach ) )?;
	let library = &c.app.restic;
	if let Some( shared ) = sent.shared {
		library.remotes.links.hears( &peer.id , shared );
		c.app.servers_changed();
	}
	answer( &Greeting { reach: library.remotes.links.reach()? , shared: Some( library.offers( &peer.shares ) ) } )
}

/// End the link, as the other server does when its owner unlinks this one.
#[route(
	"POST /api/peer/leave",
	summary = "Unlink from this server",
	tag = "Linked servers",
	access = PEER,
	raw_body = "Empty",
)]
fn leave( c: &Ctx ) -> Result<()> {
	let id = c.peer()?.id.clone();
	let link = c.app.restic.remotes.links.forget( &id )?;
	c.app.system_note( &format!( "the server {} ({id}) unlinked itself" , link.name ) );
	c.app.servers_changed();
	Ok( () )
}

// ---------------------------------------------------------------------------
// Its repos

#[schema]
pub struct PeerRepoIn {
	#[field( path )]
	pub repo: String,
}

/// The share of a repo, and the repo, if that is still the one that was shared.
fn shared( c: &Ctx , name: &str ) -> Result<( Share , Arc<Repo> )> {
	let share = c.peer()?.shares.iter().find( |share| share.repo == name ).cloned();
	let share = share.ok_or_else( || refuse( 403 , format!( "{name} is not shared with this server" ) ) )?;
	let repo = c.app.restic.get( name )?;
	match repo.fingerprint() {
		Some( own ) if own == share.fingerprint => Ok( ( share , repo ) ),
		Some( _ ) => Err( refuse( 410 , format!( "{name} was replaced by another repo: share it again" ) ).into() ),
		None => Err( away() ),
	}
}

fn away() -> anyhow::Error {
	unavailable( "the drive with this repo is not connected" ).into()
}

fn to_read( c: &Ctx , name: &str ) -> Result<Files> {
	shared( c , name )?.1.folder().ok_or_else( away )
}

/// The same while the repo can be added to. Asked anew, as the share can have ended while a file was
/// on its way.
fn to_add_to( c: &Ctx , name: &str ) -> Result<Files> {
	c.identify_peer()?;
	let ( share , repo ) = shared( c , name )?;
	if !share.can_add {
		return Err( refuse( 403 , format!( "{name} is shared to read only" ) ).into() );
	}
	if repo.is_closing() {
		return Err( unavailable( format!( "{name} is being moved, or a folder in it" ) ).into() );
	}
	repo.folder_for_additions()
}

/// Whether a shared repo is there now, and how much room it has.
#[route(
	"GET /api/peer/repos/{repo}",
	summary = "A shared repo",
	tag = "Linked servers",
	access = PEER,
	reply_type = "application/json",
	errors = [ 403 , 404 , 410 ],
)]
fn get_shared( c: &Ctx , input: PeerRepoIn ) -> Result<Response> {
	let ( share , _ ) = shared( c , &input.repo )?;
	answer( &c.app.restic.offers( &[ share ] ).pop().ok_or_else( away )? )
}

/// The password of a shared repo, which the other server keeps sealed.
#[route(
	"POST /api/peer/repos/{repo}/open",
	summary = "The password of a shared repo",
	tag = "Linked servers",
	access = PEER,
	raw_body = "Empty",
	reply_type = "application/json",
	errors = [ 403 , 404 , 410 ],
)]
fn open_shared( c: &Ctx , input: PeerRepoIn ) -> Result<Response> {
	let ( _ , repo ) = shared( c , &input.repo )?;
	let password = match repo.password() {
		Password::Text( text ) => text,
		Password::File( file ) => std::fs::read_to_string( file )?.trim().to_string(),
	};
	c.app.system_note( &format!( "{} got the password of the shared repo {}" , c.peer()?.name , input.repo ) );
	answer( &Opened { password } )
}

fn kind( text: &str ) -> Result<Kind> {
	Kind::parse( text ).ok_or_else( || not_found( "a repo has no such files" ).into() )
}

#[schema]
pub struct ListPeerFilesIn {
	#[field( path )]
	pub repo: String,
	/// keys, snapshots, index, data or locks.
	#[field( path )]
	pub kind: String,
}

/// The names and sizes of the files of one kind in a shared repo.
#[route(
	"GET /api/peer/repos/{repo}/files/{kind}",
	summary = "List files of a shared repo",
	tag = "Linked servers",
	access = PEER,
	reply_type = "application/json",
	errors = [ 403 , 404 , 410 ],
)]
fn list_peer_files( c: &Ctx , input: ListPeerFilesIn ) -> Result<Response> {
	list_files( &to_read( c , &input.repo )? , &input.kind )
}

pub( super ) fn list_files( folder: &Files , of: &str ) -> Result<Response> {
	let files = folder.list( kind( of )? )?;
	answer( &files.into_iter().map( |( name , size )| wire::RepoFile { name , size } ).collect::<Vec<_>>() )
}

#[schema]
pub struct GetPeerFileIn {
	#[field( path )]
	pub repo: String,
	#[field( path )]
	pub kind: String,
	/// The file's hash, or config.
	#[field( path )]
	pub name: String,
	#[field( query , default = 0 )]
	pub offset: u64,
	/// Default the rest of the file.
	#[field( query )]
	pub length: Option<u64>,
}

/// A file of a shared repo, or a part of one. HEAD answers its size in X-File-Size.
#[route(
	"GET /api/peer/repos/{repo}/files/{kind}/{name}",
	summary = "Read a file of a shared repo",
	tag = "Linked servers",
	access = PEER,
	reply_type = "application/octet-stream",
	errors = [ 403 , 404 , 410 ],
)]
fn get_peer_file( c: &Ctx , input: GetPeerFileIn ) -> Result<Response> {
	let folder = to_read( c , &input.repo )?;
	let mut answer = get_file( c , &folder , &Name::new( &input.kind , &input.name )? , input.offset , input.length )?;
	// The request is open until the last of the file is sent.
	answer.keep( c.peer_turn() );
	Ok( answer )
}

pub( super ) fn get_file( c: &Ctx , folder: &Files , name: &Name , offset: u64 , length: Option<u64> ) -> Result<Response> {
	let size = HeaderName::from_static( wire::SIZE_HEADER );
	if c.method == "HEAD" {
		return Ok( Response::new( 200 ).header( size , folder.size( name )?.to_string() ) );
	}
	let part = folder.read( name , offset , length )?;
	let length = part.size.to_string();
	Ok( Response::reader( "application/octet-stream" , part )
		.header( size , length )
		.header( header::CACHE_CONTROL , "private, no-store" ) )
}

#[schema]
pub struct AddPeerFileIn {
	#[field( path )]
	pub repo: String,
	/// snapshots, index or data.
	#[field( path )]
	pub kind: String,
	/// The SHA-256 of the body.
	#[field( path )]
	pub name: String,
}

/// Add a file to a repo that is shared to read and add. The body is the raw bytes. A file that is there
/// already is never replaced.
#[route(
	"POST /api/peer/repos/{repo}/files/{kind}/{name}",
	summary = "Add a file to a shared repo",
	tag = "Linked servers",
	access = PEER,
	stream_body,
	body_type = "application/octet-stream",
	errors = [ 403 , 404 , 409 , 410 , 413 ],
)]
fn add_peer_file( c: &Ctx , input: AddPeerFileIn ) -> Result<()> {
	receive( c , |body| {
		let name = Name::new( &input.kind , &input.name )?;
		// A copy makes no locks, so there are none to look after.
		if name.kind == Kind::Lock {
			return Err( invalid( "a linked server adds no locks" ).into() );
		}
		let _adding = c.app.restic.get( &input.repo )?.adding();
		let folder = to_add_to( c , &input.repo )?;
		let added = folder.add( &name , body , || to_add_to( c , &input.repo ).map( |_| () ) )?;
		if name.kind == Kind::Snapshot && added != Added::Known {
			c.app.restic.remotes.links.touch( &input.repo );
		}
		Ok( () )
	})
}

/// Gives the body of a request to `add`.
pub( super ) fn receive( c: &Ctx , add: impl FnOnce( &mut dyn Read ) -> Result<()> ) -> Result<()> {
	let mut body: Box<dyn Read> = match c.take_body() {
		Sent::Bytes( bytes ) => Box::new( io::Cursor::new( bytes ) ),
		Sent::Reader( reader ) => reader,
	};
	let added = add( &mut body );
	if added.is_err() {
		// Read to its end, or the sender never hears why.
		let _ = io::copy( &mut body.take( store::MOST_BYTES ) , &mut io::sink() );
	}
	added
}

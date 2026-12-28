//! What linked computers call: installing, asking for work, and a backup. A
//! client reaches its own backups and nothing else. It can add to a repo while
//! a run is on, and never changes or removes what is there.

use std::io::{ self , Read };
use std::path::PathBuf;

use axum::http::{ HeaderName , header };
use macros::{ route , schema };
use serde::Serialize;
use serde::de::DeserializeOwned;
use wire::{ About , Listing , Orders , Poll , Progress , Registered , Start , Started , State };

use crate::clients::{ clear , finish };
use crate::config::IN_CONTAINER;
use crate::errors::{ Result , invalid , not_found , refuse , unavailable };
use crate::http::{ Ctx , Response , Sent };
use crate::models::clients::{ self , Run };
use crate::restic::library::Repo;
use crate::restic::reader::Password;
use crate::restic::store::{ self , Added , Kind , Name };

/// Lists of drives, hosts and folders are cut at this many.
const MOST_LISTED: usize = 2000;

/// The body, as the message it has to be.
fn message<T: DeserializeOwned>( c: &Ctx ) -> Result<T> {
	serde_json::from_slice( &c.body_bytes()? ).map_err( |_| invalid( "malformed request body" ).into() )
}

fn answer( value: &impl Serialize ) -> Result<Response> {
	Ok( Response::json( 200 , &serde_json::to_value( value )? ).header( header::CACHE_CONTROL , "no-store" ) )
}

fn control( c: &Ctx ) -> std::sync::Arc<crate::db::Store> {
	c.app.instances.control().store
}

// ---------------------------------------------------------------------------
// Installing

/// The script for the terminal of a Mac or a Linux computer. It holds nothing secret.
#[route(
	"GET /api/client/install.sh",
	summary = "The install script for macOS and Linux",
	tag = "Linked computers",
	access = PUBLIC,
	reply_type = "text/plain",
)]
fn install_sh( _: &Ctx ) -> Result<Response> {
	Ok( script( include_str!( "client_install.sh" ) ) )
}

/// The script for PowerShell on Windows. It holds nothing secret.
#[route(
	"GET /api/client/install.ps1",
	summary = "The install script for Windows",
	tag = "Linked computers",
	access = PUBLIC,
	reply_type = "text/plain",
)]
fn install_ps1( _: &Ctx ) -> Result<Response> {
	Ok( script( include_str!( "client_install.ps1" ) ) )
}

fn script( text: &'static str ) -> Response {
	Response::bytes( 200 , "text/plain; charset=utf-8" , text ).header( header::CACHE_CONTROL , "no-store" )
}

#[schema]
pub struct ProgramIn {
	/// The computer's system: macos-arm64, macos-intel, windows, linux or linux-arm64.
	#[field( path )]
	pub system: String,
	/// client is this app's own program, restic the official restic, compressed with gzip.
	#[field( query , one_of = [ "client" , "restic" ] , default = "client" )]
	pub what: String,
}

fn program( c: &Ctx , system: &str , is_restic: bool ) -> PathBuf {
	let name = if is_restic { wire::restic_file( system ) } else { wire::program_file( system ) };
	c.app.layout.clients_dir().join( name )
}

/// The program for a computer. It takes the token of an install command, which stays good, or of a
/// linked computer, in X-Restic-Client.
#[route(
	"GET /api/client/programs/{system}",
	summary = "Download the client",
	tag = "Linked computers",
	access = PUBLIC,
	reply_type = "application/octet-stream",
	errors = [ 401 , 404 ],
)]
fn download_program( c: &Ctx , input: ProgramIn ) -> Result<Response> {
	let token = c.header( wire::TOKEN_HEADER ).unwrap_or_default();
	control( c ).read( |tx| {
		clients::authenticate( tx , token ).map( |_| () ).or_else( |_| clients::check_install( tx , token ) )
	})?;
	let missing = || not_found( "this server has no client for that system" );
	if !wire::SYSTEMS.contains( &input.system.as_str() ) {
		return Err( missing().into() );
	}
	let file = std::fs::File::open( program( c , &input.system , input.what == "restic" ) ).map_err( |_| missing() )?;
	let size = file.metadata()?.len();
	Ok( Response::reader( "application/octet-stream" , file )
		.header( HeaderName::from_static( wire::SIZE_HEADER ) , size.to_string() )
		.header( header::CACHE_CONTROL , "private, no-store" ) )
}

/// Use up the token of an install command, sent in X-Restic-Client, and get this computer's own.
#[route(
	"POST /api/client/register",
	summary = "Link a computer",
	tag = "Linked computers",
	access = PUBLIC,
	raw_body = "wire::Register: hostname, system, replaces",
	reply_type = "application/json",
	errors = [ 401 ],
)]
fn register( c: &Ctx ) -> Result<Response> {
	let token = c.header( wire::TOKEN_HEADER ).unwrap_or_default();
	let sent: wire::Register = message( c )?;
	let ( client , token ) = control( c ).write( |tx| clients::register( tx , token , &sent ) )?;
	c.app.system_note( &format!( "linked the computer {} ({})" , client.name , client.id ) );
	c.app.clients_changed();
	answer( &Registered { token , name: client.name } )
}

/// Unlink this computer, as its uninstall does. Its backups stay.
#[route(
	"POST /api/client/leave",
	summary = "Unlink this computer",
	tag = "Linked computers",
	access = CLIENT,
	raw_body = "Empty",
)]
fn leave( c: &Ctx ) -> Result<()> {
	let ( id , name ) = { let client = c.client()?; ( client.id.clone() , client.name.clone() ) };
	remove( c , &id )?;
	c.app.system_note( &format!( "the computer {name} ({id}) unlinked itself" ) );
	Ok( () )
}

/// Unlinks a computer and cleans up after its runs.
pub( super ) fn remove( c: &Ctx , id: &str ) -> Result<()> {
	let open = control( c ).write( |tx| clients::remove( tx , id ) )?;
	open.iter().for_each( |run| clear( &c.app , run ) );
	c.app.clients.forget( id );
	c.app.clients_changed();
	Ok( () )
}

// ---------------------------------------------------------------------------
// Asking for work

/// What is worth keeping of what a client said of itself.
fn trimmed( mut about: About ) -> About {
	about.ssh_hosts.truncate( MOST_LISTED );
	about.drives.truncate( 200 );
	about.tasks.truncate( clients::MOST_TASKS );
	about.ssh_problem = about.ssh_problem.chars().take( 500 ).collect();
	about
}

/// The same, without what changes all the time.
fn lasting( about: &About ) -> About {
	let mut about = about.clone();
	about.drives.iter_mut().for_each( |drive| drive.free_bytes = 0 );
	about
}

/// Say how this computer is, and get what it should do. The reply waits up to 25 seconds for
/// something new.
#[route(
	"POST /api/client/poll",
	summary = "Ask for work",
	tag = "Linked computers",
	access = CLIENT,
	raw_body = "wire::Poll: seen, about",
	reply_type = "application/json",
)]
fn poll( c: &Ctx ) -> Result<Response> {
	let sent: Poll = message( c )?;
	let about = trimmed( sent.about );
	let known = c.client()?.clone();
	let store = control( c );
	let is_old = known.last_seen.is_none_or( |at| crate::time::Time::now().seconds_since( at ) > 600 );
	if is_old || lasting( &known.about ) != lasting( &about ) {
		store.write( |tx| {
			clients::change( tx , &known.id , |client| {
				client.about = about.clone();
				client.last_seen = Some( crate::time::Time::now() );
			})
		})?;
	}
	if c.app.clients.hears( &known.id , &about ) {
		c.app.clients_changed();
	}
	let news = c.app.clients.wait( &known.id , sent.seen );
	// It may have been unlinked, or its tasks changed, while this waited.
	c.identify_client()?;
	let client = c.client()?;
	let tasks = store.read( |tx| clients::tasks_of( tx , &client.id ) )?;
	let config = c.config();
	let hash = |is_restic| match wire::SYSTEMS.contains( &about.system.as_str() ) {
		true => c.app.clients.hash_of( program( c , &about.system , is_restic ) ),
		false => String::new(),
	};
	answer( &Orders {
		seen: news.seen,
		now: crate::time::Time::now().unix(),
		ssh_host: client.ssh_host.clone(),
		port: u16::try_from( if IN_CONTAINER { config.docker.host_port } else { config.server.port } ).unwrap_or( 0 ),
		tasks: tasks.iter().filter( |task| !task.paused || task.wanted ).map( order ).collect(),
		looks: news.looks,
		cancel: news.cancel,
		program: hash( false ),
		restic: hash( true ),
	})
}

fn order( task: &clients::Task ) -> wire::Task {
	let unix = |at: Option<crate::time::Time>| at.map( |at| at.unix() );
	wire::Task {
		id: task.id.clone(),
		name: task.name.clone(),
		drive: task.drive.clone(),
		below: task.below.clone(),
		path: task.path.clone(),
		excludes: task.excludes.clone(),
		at: task.at.clone().filter( |_| !task.paused ),
		wanted: task.wanted,
		made_at: unix( task.created_at ).unwrap_or( 0 ),
		last_start: unix( task.last_start ),
		last_success: unix( task.last_success ),
	}
}

#[schema]
pub struct LookIn {
	#[field( path )]
	pub look: String,
}

/// Answer what is in a folder someone is looking at to pick one.
#[route(
	"POST /api/client/looks/{look}",
	summary = "Answer what is in a folder",
	tag = "Linked computers",
	access = CLIENT,
	raw_body = "wire::Listing: folders, cut, problem",
)]
fn answer_look( c: &Ctx , input: LookIn ) -> Result<()> {
	let mut listing: Listing = message( c )?;
	if listing.folders.len() > MOST_LISTED {
		listing.folders.truncate( MOST_LISTED );
		listing.cut = true;
	}
	c.app.clients.answer( &c.client()?.id , &input.look , listing );
	Ok( () )
}

#[derive( Default , serde::Deserialize )]
#[serde( default )]
struct ChosenHost {
	host: String,
}

/// Reach this server through a host of the computer's own ssh config, or over HTTPS with an empty one.
#[route(
	"POST /api/client/ssh",
	summary = "Choose how to reach the server",
	tag = "Linked computers",
	access = CLIENT,
	raw_body = "host",
)]
fn choose_host( c: &Ctx ) -> Result<()> {
	let sent: ChosenHost = message( c )?;
	if sent.host.len() > 255 {
		return Err( invalid( "that is not a host" ).into() );
	}
	let id = c.client()?.id.clone();
	control( c ).write( |tx| clients::change( tx , &id , |client| client.ssh_host = sent.host ) )?;
	c.app.clients.wake( &id );
	c.app.clients_changed();
	Ok( () )
}

#[schema]
pub struct WantTaskIn {
	#[field( path )]
	pub task: String,
}

/// Run one of this computer's own backups now.
#[route(
	"POST /api/client/tasks/{task}/run",
	summary = "Ask for a backup now",
	tag = "Linked computers",
	access = CLIENT,
	raw_body = "Empty",
	errors = [ 404 ],
)]
fn want_task( c: &Ctx , input: WantTaskIn ) -> Result<()> {
	let id = c.client()?.id.clone();
	control( c ).write( |tx| clients::change_task( tx , &id , &input.task , |task| task.wanted = true ) )?;
	c.app.clients.wake( &id );
	c.app.clients_changed();
	Ok( () )
}

// ---------------------------------------------------------------------------
// Runs

/// Start a backup, and get what restic needs for it: the repo's password among it, which the client
/// keeps in memory only.
#[route(
	"POST /api/client/runs",
	summary = "Start a backup",
	tag = "Linked computers",
	access = CLIENT,
	raw_body = "wire::Start: task",
	reply_type = "application/json",
	errors = [ 404 , 409 ],
)]
fn start_run( c: &Ctx ) -> Result<Response> {
	let sent: Start = message( c )?;
	let client = c.client()?.clone();
	let ( task , run , before ) = control( c ).write( |tx| {
		// Looked at in the same turn as a move looks for open runs. The client tries
		// again in a while, and the run does not count as one that went wrong.
		let task = clients::task( tx , &client.id , &sent.task )?;
		if c.app.restic.get( &task.repo ).is_ok_and( |repo| repo.is_closing() ) {
			return Err( unavailable( "the repo is on its way to another drive" ).into() );
		}
		clients::start_run( tx , &client.id , &sent.task )
	})?;
	if let Some( before ) = &before {
		clear( &c.app , before );
	}
	c.app.clients.hears_run( &run.id , None );
	c.app.clients_changed();
	let ready = c.app.restic.get( &task.repo ).and_then( |repo| {
		let folder = repo.folder_to_add_to()?;
		store::sweep( &folder );
		control( c ).write( |tx| {
			clients::change_run( tx , &client.id , &run.id , |run| run.fingerprint = repo.fingerprint() )
		})?;
		password( &repo )
	});
	let password = match ready {
		Ok( password ) => password,
		// It shows on the Clients screen, as any run that went wrong.
		Err( err ) => {
			let problem = crate::errors::as_refusal( &err ).map( |refusal| refusal.message.clone() );
			let progress = Progress {
				state: State::Failed,
				problem: problem.unwrap_or_else( || "the server could not open the repo".into() ),
				..Progress::default()
			};
			finish( &c.app , &run.id , progress )?;
			return Err( err );
		}
	};
	c.app.system_note( &format!( "{} started the backup {} to {}" , client.name , task.name , task.repo ) );
	answer( &Started {
		run: run.id,
		password,
		host: client.name,
		tags: vec![ format!( "client:{}" , client.id ) , format!( "task:{}" , task.id ) ],
	})
}

fn password( repo: &Repo ) -> Result<String> {
	match repo.password() {
		Password::Text( text ) => Ok( text ),
		Password::File( _ ) => Err( anyhow::anyhow!( "a repo of config.yaml does not accept backups" ) ),
	}
}

#[schema]
pub struct RunIn {
	#[field( path )]
	pub run: String,
}

fn open_run( c: &Ctx , run: &str ) -> Result<Run> {
	let run = control( c ).read( |tx| clients::open_run( tx , &c.client()?.id , run ) )?;
	c.app.clients.hears_run( &run.id , None );
	Ok( run )
}

/// Say how a backup is going, or how it ended.
#[route(
	"POST /api/client/runs/{run}/progress",
	summary = "Say how a backup is going",
	tag = "Linked computers",
	access = CLIENT,
	raw_body = "wire::Progress: state, the counts, snapshot, problem",
	errors = [ 410 ],
)]
fn report_run( c: &Ctx , input: RunIn ) -> Result<()> {
	let mut progress: Progress = message( c )?;
	progress.problem = progress.problem.chars().take( 1000 ).collect();
	progress.snapshot.truncate( 64 );
	let run = open_run( c , &input.run )?;
	if !progress.state.has_ended() {
		c.app.clients.hears_run( &run.id , Some( progress ) );
		c.app.clients_changed();
		return Ok( () );
	}
	c.app.system_note( &format!( "a backup of {} to {} ended: {:?}" , c.client()?.name , run.repo , progress.state ) );
	finish_aside( c , run.id , progress )
}

/// Ends the run now, and reads the new snapshot on a thread of its own.
fn finish_aside( c: &Ctx , run: String , progress: Progress ) -> Result<()> {
	let app = c.app.clone();
	let ( sender , ended ) = std::sync::mpsc::channel();
	let work = move || {
		let result = crate::clients::finish_then( &app , &run , progress , || {
			let _ = sender.send( () );
		});
		if let Err( err ) = result {
			eprintln!( "[clients] a run was not ended: {err:#}" );
		}
	};
	std::thread::spawn( work );
	ended.recv().map_err( |_| unavailable( "the run was not ended: try again" ).into() )
}

// ---------------------------------------------------------------------------
// The repo's files

#[schema]
pub struct ListFilesIn {
	#[field( path )]
	pub run: String,
	/// keys, snapshots, index, data or locks.
	#[field( path )]
	pub kind: String,
}

/// The names and sizes of the files of one kind in the repo of a run.
#[route(
	"GET /api/client/runs/{run}/files/{kind}",
	summary = "List files of a repo",
	tag = "Linked computers",
	access = CLIENT,
	reply_type = "application/json",
	errors = [ 404 , 409 , 410 ],
)]
fn list_files( c: &Ctx , input: ListFilesIn ) -> Result<Response> {
	let ( _ , folder ) = place( c , &input.run )?;
	let kind = Kind::parse( &input.kind ).ok_or_else( || not_found( "a repo has no such files" ) )?;
	let files: Vec<wire::RepoFile> =
		store::list( &folder , kind )?.into_iter().map( |( name , size )| wire::RepoFile { name , size } ).collect();
	answer( &files )
}

/// The run, and the folder of its repo while that accepts backups.
fn place( c: &Ctx , run: &str ) -> Result<( Run , PathBuf )> {
	let run = open_run( c , run )?;
	let repo = c.app.restic.get( &run.repo )?;
	if run.fingerprint.is_none() || repo.fingerprint() != run.fingerprint {
		return Err( refuse( 410 , "this backup's repo was replaced by another" ).into() );
	}
	let folder = repo.folder_to_add_to()?;
	Ok( ( run , folder ) )
}

#[schema]
pub struct GetFileIn {
	#[field( path )]
	pub run: String,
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

/// A file of the repo of a run, or a part of one. HEAD answers its size in X-File-Size.
#[route(
	"GET /api/client/runs/{run}/files/{kind}/{name}",
	summary = "Read a file of a repo",
	tag = "Linked computers",
	access = CLIENT,
	reply_type = "application/octet-stream",
	errors = [ 404 , 409 , 410 ],
)]
fn get_file( c: &Ctx , input: GetFileIn ) -> Result<Response> {
	let ( _ , folder ) = place( c , &input.run )?;
	let name = Name::new( &input.kind , &input.name )?;
	let size = HeaderName::from_static( wire::SIZE_HEADER );
	if c.method == "HEAD" {
		return Ok( Response::new( 200 ).header( size , store::size( &folder , &name )?.to_string() ) );
	}
	let part = store::read( &folder , &name , input.offset , input.length )?;
	let length = part.limit().to_string();
	Ok( Response::reader( "application/octet-stream" , part )
		.header( size , length )
		.header( header::CACHE_CONTROL , "private, no-store" ) )
}

#[schema]
pub struct AddFileIn {
	#[field( path )]
	pub run: String,
	/// snapshots, index, data or locks.
	#[field( path )]
	pub kind: String,
	/// The SHA-256 of the body.
	#[field( path )]
	pub name: String,
}

/// Add a file to the repo of a run. The body is the raw bytes. A file that is there already is never
/// replaced.
#[route(
	"POST /api/client/runs/{run}/files/{kind}/{name}",
	summary = "Add a file to a repo",
	tag = "Linked computers",
	access = CLIENT,
	stream_body,
	body_type = "application/octet-stream",
	errors = [ 404 , 409 , 410 , 413 ],
)]
fn add_file( c: &Ctx , input: AddFileIn ) -> Result<()> {
	let mut body: Box<dyn Read> = match c.take_body() {
		Sent::Bytes( bytes ) => Box::new( io::Cursor::new( bytes ) ),
		Sent::Reader( reader ) => reader,
	};
	let added = add( c , &input , &mut body );
	if added.is_err() {
		// Read to its end, or the sender never hears why.
		let _ = io::copy( &mut body.take( store::MOST_BYTES ) , &mut io::sink() );
	}
	added
}

fn add( c: &Ctx , input: &AddFileIn , body: &mut dyn Read ) -> Result<()> {
	let ( run , folder ) = place( c , &input.run )?;
	let name = Name::new( &input.kind , &input.name )?;
	let is_lock = name.kind == Kind::Lock;
	let added = store::add( &folder , &name , body , || {
		// It may have been unlinked or cancelled, or the repo closed, meanwhile.
		place( c , &input.run )?;
		if is_lock {
			// Written down before the lock is there, so none is ever left behind.
			// Naming another's lock does not get here, as the repo has it.
			control( c ).write( |tx| {
				clients::change_run( tx , &run.client , &run.id , |run| {
					if !run.locks.iter().any( |own| own == name.id() ) {
						run.locks.push( name.id().to_string() );
					}
				})
			})?;
		}
		Ok( () )
	})?;
	// The run ended in that very moment, and has removed its locks already.
	if is_lock && added != Added::Known && open_run( c , &run.id ).is_err() {
		store::remove_lock( &folder , &name )?;
		return Err( refuse( 410 , "this backup run is over" ).into() );
	}
	c.app.clients.hears_run( &run.id , None );
	Ok( () )
}

#[schema]
pub struct RemoveLockIn {
	#[field( path )]
	pub run: String,
	#[field( path )]
	pub name: String,
}

/// Remove a lock this run made. Nothing else in a repo can be removed.
#[route(
	"POST /api/client/runs/{run}/locks/{name}/delete",
	summary = "Remove a run's own lock",
	tag = "Linked computers",
	access = CLIENT,
	raw_body = "Empty",
	errors = [ 403 , 404 , 409 , 410 ],
)]
fn remove_lock( c: &Ctx , input: RemoveLockIn ) -> Result<()> {
	let ( run , folder ) = place( c , &input.run )?;
	let name = Name::new( "locks" , &input.name )?;
	if !run.locks.iter().any( |own| own == name.id() ) {
		return Err( refuse( 403 , "this run did not make that lock" ).into() );
	}
	store::remove_lock( &folder , &name )?;
	control( c ).write( |tx| {
		clients::change_run( tx , &run.client , &run.id , |run| run.locks.retain( |own| own != name.id() ) )
	})
}

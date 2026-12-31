//! The Clients screen: linking computers, and what each of them backs up,
//! where to and when.

use macros::{ route , schema };
use serde_json::json;
use wire::State;

use super::restic::library;
use crate::errors::{ Result , conflict , invalid_field };
use crate::http::Ctx;
use crate::logs::Kind;
use crate::models::clients::{ self , Client , Run , Task };
use crate::restic::junk;
use crate::time::Time;

#[schema]
pub struct ClientDrive {
	pub name: String,
	pub path: String,
	pub free_bytes: u64,
	pub total_bytes: u64,
}

#[schema]
pub struct RunRow {
	pub id: String,
	pub started_at: Option<Time>,
	pub ended_at: Option<Time>,
	/// running, done, partial, failed or cancelled. A partial one has a snapshot, but some files
	/// could not be read.
	pub state: String,
	pub files_done: u64,
	pub files_total: u64,
	pub bytes_done: u64,
	pub bytes_total: u64,
	pub files_new: u64,
	pub files_changed: u64,
	/// What the repo grew by.
	pub bytes_added: u64,
	/// Empty when nothing had changed since the last one.
	pub snapshot: String,
	pub problem: String,
}

#[schema]
pub struct TaskRow {
	pub id: String,
	pub name: String,
	pub repo: String,
	pub path: String,
	pub drive_name: String,
	pub excludes: Vec<String>,
	/// The groups of junk it leaves out.
	pub skip: Vec<String>,
	/// HH:MM by the computer's own clock. Null runs only when asked.
	pub at: Option<String>,
	pub paused: bool,
	/// A run was asked for and has not started yet.
	pub wanted: bool,
	/// It is due, and its drive or folder is not there.
	pub missing: bool,
	pub next: Option<Time>,
	pub last_success: Option<Time>,
	pub last_run: Option<RunRow>,
}

#[schema]
pub struct ClientRow {
	pub id: String,
	pub name: String,
	pub hostname: String,
	pub system: String,
	pub online: bool,
	pub last_seen: Option<Time>,
	/// ssh or https.
	pub via: String,
	/// The chosen host of its ssh config. Empty for HTTPS.
	pub ssh_host: String,
	pub ssh_hosts: Vec<String>,
	/// Why the chosen host does not work.
	pub ssh_problem: String,
	pub home: String,
	pub drives: Vec<ClientDrive>,
	pub tasks: Vec<TaskRow>,
}

#[schema]
pub struct ListClientsOut {
	pub clients: Vec<ClientRow>,
	/// The systems this server has a client for.
	pub systems: Vec<String>,
}

fn control( c: &Ctx ) -> Result<std::sync::Arc<crate::db::Store>> {
	// Who may not see the repos has no business with what is copied to them.
	library( c )?;
	Ok( c.app.instances.control().store )
}

fn run_row( c: &Ctx , run: Run ) -> RunRow {
	let live = run.ended_at.is_none().then( || c.app.clients.progress( &run.id ) ).flatten();
	let progress = live.unwrap_or( run.progress );
	let state = match progress.state {
		State::Running => "running",
		State::Done => "done",
		State::Partial => "partial",
		State::Failed => "failed",
		State::Cancelled => "cancelled",
	};
	RunRow {
		id: run.id,
		started_at: run.started_at,
		ended_at: run.ended_at,
		state: state.into(),
		files_done: progress.files_done,
		files_total: progress.files_total,
		bytes_done: progress.bytes_done,
		bytes_total: progress.bytes_total,
		files_new: progress.files_new,
		files_changed: progress.files_changed,
		bytes_added: progress.bytes_added,
		snapshot: progress.snapshot,
		problem: progress.problem,
	}
}

/// The linked computers, and what each backs up.
#[route(
	"GET /api/owner/clients",
	summary = "The linked computers",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
)]
fn list_clients( c: &Ctx ) -> Result<ListClientsOut> {
	let store = control( c )?;
	let ( all , tasks , mut runs ) =
		store.read( |tx| Ok( ( clients::list( tx )? , clients::tasks( tx )? , clients::last_runs( tx )? ) ) )?;
	let folder = c.app.layout.clients_dir();
	let mut rows = Vec::new();
	for client in all {
		let online = c.app.clients.is_online( &client.id );
		let about = c.app.clients.about( &client.id ).unwrap_or( client.about );
		let mut own = Vec::new();
		for task in tasks.iter().filter( |task| task.client == client.id ).cloned() {
			let last = runs.iter().position( |run| run.task == task.id ).map( |at| runs.swap_remove( at ) );
			let standing = about.tasks.iter().find( |standing| standing.task == task.id );
			own.push( TaskRow {
				missing: online && standing.is_some_and( |standing| standing.missing ),
				next: standing.and_then( |standing| standing.next ).filter( |_| !task.paused ).map( Time::from_unix ),
				last_run: last.map( |run| run_row( c , run ) ),
				id: task.id,
				name: task.name,
				repo: task.repo,
				path: task.path,
				drive_name: task.drive_name,
				excludes: task.excludes,
				skip: task.skip,
				at: task.at,
				paused: task.paused,
				wanted: task.wanted,
				last_success: task.last_success,
			});
		}
		rows.push( ClientRow {
			id: client.id,
			name: client.name,
			hostname: about.hostname,
			system: about.system,
			online,
			last_seen: client.last_seen,
			via: if about.via == wire::Via::Ssh { "ssh" } else { "https" }.into(),
			ssh_host: client.ssh_host,
			ssh_hosts: about.ssh_hosts,
			ssh_problem: about.ssh_problem,
			home: about.home,
			drives: about
				.drives
				.into_iter()
				.map( |drive| ClientDrive {
					name: drive.name,
					path: drive.path,
					free_bytes: drive.free_bytes,
					total_bytes: drive.total_bytes,
				})
				.collect(),
			tasks: own,
		});
	}
	let has = |system: &&&str| folder.join( wire::program_file( system ) ).is_file();
	Ok( ListClientsOut {
		clients: rows,
		systems: wire::SYSTEMS.iter().filter( has ).map( |system| system.to_string() ).collect(),
	})
}

#[schema]
pub struct InstallClientIn {
	/// What to call the computer. Empty takes the name it has itself.
	#[field( max_length = 60 , error = "name must be at most 60 characters" , default = "" )]
	pub name: String,
}

#[schema]
pub struct InstallClientOut {
	/// For the install command. It works once.
	pub token: String,
	pub expires_at: Time,
}

/// Make the token of an install command. It links one computer, within 15 minutes.
#[route(
	"POST /api/owner/clients/install",
	summary = "Link a new computer",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	status = 201,
	errors = [ 409 ],
)]
fn install_client( c: &Ctx , input: InstallClientIn ) -> Result<InstallClientOut> {
	let ( token , expires_at ) = control( c )?.write( |tx| clients::make_install( tx , input.name.trim() ) )?;
	c.audit( Kind::Admin , "install command made" , json!( { "name": input.name.trim() } ) );
	Ok( InstallClientOut { token , expires_at } )
}

#[schema]
pub struct ClientChangedOut {
	pub ok: bool,
}

fn changed( c: &Ctx , client: &str ) -> Result<ClientChangedOut> {
	c.app.clients.wake( client );
	c.app.clients_changed();
	Ok( ClientChangedOut { ok: true } )
}

#[schema]
pub struct ChangeClientIn {
	#[field( path )]
	pub id: String,
	/// Left out stays as it is.
	#[field( omit , min_length = 1 , max_length = 60 , error = "name must be 1 to 60 characters" )]
	pub name: Option<String>,
	/// A host of its ssh config to reach this server through, or empty for HTTPS. Left out stays as
	/// it is.
	#[field( omit , max_length = 255 , error = "that is not a host in its ssh config" )]
	pub ssh_host: Option<String>,
}

/// Rename a computer, or choose how it reaches this server.
#[route(
	"POST /api/owner/clients/{id}",
	summary = "Change a linked computer",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 ],
)]
fn change_client( c: &Ctx , input: ChangeClientIn ) -> Result<ClientChangedOut> {
	let store = control( c )?;
	let known = store.read( |tx| clients::get( tx , &input.id ) )?;
	let hosts = c.app.clients.about( &input.id ).unwrap_or( known.about ).ssh_hosts;
	if input.ssh_host.as_ref().is_some_and( |host| !host.is_empty() && !hosts.contains( host ) ) {
		return Err( invalid_field( "ssh_host" , "that is not a host in its ssh config" ).into() );
	}
	let client: Client = store.write( |tx| {
		clients::change( tx , &input.id , |client| {
			if let Some( name ) = &input.name {
				client.name = name.trim().to_string();
			}
			if let Some( host ) = &input.ssh_host {
				client.ssh_host = host.clone();
			}
		})
	})?;
	let detail = json!( { "computer": client.name , "ssh_host": client.ssh_host } );
	c.audit( Kind::Admin , "computer changed" , detail );
	changed( c , &input.id )
}

#[schema]
pub struct RemoveClientIn {
	#[field( path )]
	pub id: String,
}

/// Unlink a computer. It can no longer reach this server. What it backed up stays.
#[route(
	"POST /api/owner/clients/{id}/delete",
	summary = "Unlink a computer",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 ],
)]
fn remove_client( c: &Ctx , input: RemoveClientIn ) -> Result<ClientChangedOut> {
	let client = control( c )?.read( |tx| clients::get( tx , &input.id ) )?;
	super::client::remove( c , &input.id )?;
	c.audit( Kind::Admin , "computer unlinked" , json!( { "computer": client.name } ) );
	Ok( ClientChangedOut { ok: true } )
}

#[schema]
pub struct ListClientFoldersIn {
	#[field( path )]
	pub id: String,
	#[field( query , max_length = 4000 , error = "path is too long" )]
	pub path: String,
}

#[schema]
pub struct ListClientFoldersOut {
	pub folders: Vec<String>,
	/// There are more than these.
	pub cut: bool,
	/// Why the computer could not open the folder.
	pub problem: String,
}

/// The folders in a folder of a linked computer, asked of it now.
#[route(
	"GET /api/owner/clients/{id}/folders",
	summary = "Look in a computer's folder",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 503 ],
)]
fn list_client_folders( c: &Ctx , input: ListClientFoldersIn ) -> Result<ListClientFoldersOut> {
	control( c )?.read( |tx| clients::get( tx , &input.id ) )?;
	let listing = c.app.clients.look( &input.id , &input.path )?;
	Ok( ListClientFoldersOut { folders: listing.folders , cut: listing.cut , problem: listing.problem } )
}

// ---------------------------------------------------------------------------
// Backups

pub(super) fn check_time( at: &str ) -> Result<()> {
	if wire::clock( at ).is_none() {
		return Err( invalid_field( "at" , "at must be a time such as 03:30" ).into() );
	}
	Ok( () )
}

pub(super) fn check_excludes( excludes: &[ String ] ) -> Result<()> {
	let is_sound = |line: &String| {
		!line.trim().is_empty() && line.len() <= 1000 && !line.contains( [ '\n' , '\r' , '\0' ] )
	};
	if excludes.len() > 200 || !excludes.iter().all( is_sound ) {
		return Err( invalid_field( "excludes" , "excludes must be at most 200 patterns, one a line" ).into() );
	}
	Ok( () )
}

fn check_repo( c: &Ctx , name: &str ) -> Result<()> {
	if !library( c )?.get( name )?.accepts_backups() {
		return Err( conflict( format!( "{name} does not accept backups" ) ).field( "repo" ).into() );
	}
	Ok( () )
}

#[schema]
pub struct AddTaskIn {
	#[field( path )]
	pub id: String,
	#[field( min_length = 1 , max_length = 60 , error = "name must be 1 to 60 characters" )]
	pub name: String,
	/// The whole path of the folder on that computer.
	#[field( min_length = 1 , max_length = 4000 , error = "pick a folder" )]
	pub path: String,
	/// A repo that accepts backups. By default a computer has one of its own; computers that share
	/// one store what they have in common once, and each can read all of it.
	pub repo: String,
	/// HH:MM by the computer's own clock, for a daily backup. Left out runs only when asked.
	#[field( omit )]
	pub at: Option<String>,
	/// Patterns of files to leave out, as restic's --exclude takes them.
	#[field( default = [] )]
	pub excludes: Vec<String>,
	/// Groups of the usual junk to leave out, from GET /api/owner/junk. Left out, it is the usual ones.
	#[field( omit )]
	pub skip: Option<Vec<String>>,
}

#[schema]
pub struct AddTaskOut {
	pub task: String,
}

/// Back up a folder of a linked computer. The files on the computer are only read.
#[route(
	"POST /api/owner/clients/{id}/tasks",
	summary = "Add a backup",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	status = 201,
	errors = [ 404 , 409 ],
)]
fn add_task( c: &Ctx , input: AddTaskIn ) -> Result<AddTaskOut> {
	let store = control( c )?;
	input.at.as_deref().map_or( Ok( () ) , check_time )?;
	check_excludes( &input.excludes )?;
	input.skip.as_deref().map_or( Ok( () ) , junk::check )?;
	check_repo( c , &input.repo )?;
	let known = store.read( |tx| clients::get( tx , &input.id ) )?;
	let drives = c.app.clients.about( &input.id ).unwrap_or( known.about ).drives;
	let ( drive , below ) = wire::place( &drives , &input.path )
		.ok_or_else( || invalid_field( "path" , "that folder is on no drive of this computer" ) )?;
	let task = Task {
		client: input.id.clone(),
		name: input.name.trim().to_string(),
		repo: input.repo.clone(),
		drive: drive.id.clone(),
		drive_name: drive.name.clone(),
		below,
		path: input.path.clone(),
		excludes: input.excludes,
		skip: input.skip.unwrap_or_else( junk::usual ),
		at: input.at,
		..Task::default()
	};
	let task = store.write( |tx| clients::add_task( tx , task ) )?;
	let detail = json!( { "computer": known.name , "backup": task.name , "repo": task.repo } );
	c.audit( Kind::Admin , "backup added" , detail );
	changed( c , &input.id )?;
	Ok( AddTaskOut { task: task.id } )
}

#[schema]
pub struct ChangeTaskIn {
	#[field( path )]
	pub id: String,
	#[field( path )]
	pub task: String,
	#[field( omit , min_length = 1 , max_length = 60 , error = "name must be 1 to 60 characters" )]
	pub name: Option<String>,
	#[field( omit )]
	pub repo: Option<String>,
	/// HH:MM, or empty for one that runs only when asked.
	#[field( omit )]
	pub at: Option<String>,
	#[field( omit )]
	pub paused: Option<bool>,
	#[field( omit )]
	pub excludes: Option<Vec<String>>,
	/// Groups of the usual junk to leave out from its next run on.
	#[field( omit )]
	pub skip: Option<Vec<String>>,
}

/// Change a backup. What is left out stays as it is.
#[route(
	"POST /api/owner/clients/{id}/tasks/{task}",
	summary = "Change a backup",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 ],
)]
fn change_task( c: &Ctx , input: ChangeTaskIn ) -> Result<ClientChangedOut> {
	let store = control( c )?;
	input.at.as_deref().filter( |at| !at.is_empty() ).map_or( Ok( () ) , check_time )?;
	input.excludes.as_deref().map_or( Ok( () ) , check_excludes )?;
	input.skip.as_deref().map_or( Ok( () ) , junk::check )?;
	input.repo.as_deref().map_or( Ok( () ) , |repo| check_repo( c , repo ) )?;
	let task = store.write( |tx| {
		clients::change_task( tx , &input.id , &input.task , |task| {
			if let Some( name ) = &input.name {
				task.name = name.trim().to_string();
			}
			if let Some( repo ) = &input.repo {
				task.repo = repo.clone();
			}
			if let Some( at ) = &input.at {
				task.at = Some( at.clone() ).filter( |at| !at.is_empty() );
			}
			if let Some( paused ) = input.paused {
				task.paused = paused;
			}
			if let Some( excludes ) = &input.excludes {
				task.excludes = excludes.clone();
			}
			if let Some( skip ) = &input.skip {
				task.skip.clone_from( skip );
			}
		})
	})?;
	c.audit( Kind::Admin , "backup changed" , json!( { "backup": task.name , "repo": task.repo , "paused": task.paused } ) );
	changed( c , &input.id )
}

#[schema]
pub struct TaskIn {
	#[field( path )]
	pub id: String,
	#[field( path )]
	pub task: String,
}

/// The run of a task that has not ended.
fn running( c: &Ctx , input: &TaskIn ) -> Result<Option<Run>> {
	control( c )?.read( |tx| {
		clients::task( tx , &input.id , &input.task )?;
		Ok( clients::open_runs( tx )?.into_iter().find( |run| run.task == input.task ) )
	})
}

/// Run a backup now, or as soon as its computer is connected.
#[route(
	"POST /api/owner/clients/{id}/tasks/{task}/run",
	summary = "Run a backup now",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	status = 202,
	errors = [ 404 , 409 ],
)]
fn run_task( c: &Ctx , input: TaskIn ) -> Result<ClientChangedOut> {
	if running( c , &input )?.is_some() {
		return Err( conflict( "this backup is running" ).into() );
	}
	let task = control( c )?.write( |tx| clients::change_task( tx , &input.id , &input.task , |task| task.wanted = true ) )?;
	c.audit( Kind::Admin , "backup asked for" , json!( { "backup": task.name } ) );
	changed( c , &input.id )
}

/// Stop a backup that is running, or that waits for its computer. What was sent stays, so the next
/// run goes on from there.
#[route(
	"POST /api/owner/clients/{id}/tasks/{task}/cancel",
	summary = "Stop a backup",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	status = 202,
	errors = [ 404 ],
)]
fn cancel_task( c: &Ctx , input: TaskIn ) -> Result<ClientChangedOut> {
	if let Some( run ) = running( c , &input )? {
		c.app.clients.cancel( &input.id , &run.id );
	}
	let task = control( c )?.write( |tx| clients::change_task( tx , &input.id , &input.task , |task| task.wanted = false ) )?;
	c.audit( Kind::Admin , "backup stopped" , json!( { "backup": task.name } ) );
	changed( c , &input.id )
}

/// Remove a backup and its history. Its snapshots stay in the repo.
#[route(
	"POST /api/owner/clients/{id}/tasks/{task}/delete",
	summary = "Remove a backup",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 ],
)]
fn remove_task( c: &Ctx , input: TaskIn ) -> Result<ClientChangedOut> {
	let store = control( c )?;
	let task = store.read( |tx| clients::task( tx , &input.id , &input.task ) )?;
	if let Some( run ) = store.write( |tx| clients::remove_task( tx , &input.id , &input.task ) )? {
		crate::clients::clear( &c.app , &run );
	}
	c.audit( Kind::Admin , "backup removed" , json!( { "backup": task.name } ) );
	changed( c , &input.id )
}

#[schema]
pub struct ListRunsOut {
	pub runs: Vec<RunRow>,
}

/// How a backup went, the newest run first. The last 50 are kept.
#[route(
	"GET /api/owner/clients/{id}/tasks/{task}/runs",
	summary = "The runs of a backup",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 ],
)]
fn list_runs( c: &Ctx , input: TaskIn ) -> Result<ListRunsOut> {
	let runs = control( c )?.read( |tx| {
		clients::task( tx , &input.id , &input.task )?;
		clients::runs_of( tx , &input.task )
	})?;
	Ok( ListRunsOut { runs: runs.into_iter().map( |run| run_row( c , run ) ).collect() } )
}

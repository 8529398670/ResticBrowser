//! Linked computers: the clients, the install tokens they are linked with,
//! the folders they back up and how each backup went. All of it is in
//! `control.db`.

use serde::{ Deserialize , Serialize };
use wire::{ About , Progress , State };

use super::credentials;
use crate::db::{ CLIENTS , CLIENT_INSTALLS , CLIENT_RUNS , CLIENT_TASKS , Tx };
use crate::encryption;
use crate::errors::{ Refusal , Result , code , conflict , not_found , refuse };
use crate::time::Time;

const INSTALL_MINUTES: i64 = 15;
/// Runs kept of each task.
const RUNS_KEPT: usize = 50;
pub const MOST_CLIENTS: usize = 50;
pub const MOST_TASKS: usize = 50;

#[derive( Debug , Clone , Default , Serialize , Deserialize )]
#[serde( default )]
pub struct Client {
	pub id: String,
	pub name: String,
	secret_hash: String,
	pub created_at: Option<Time>,
	pub last_seen: Option<Time>,
	/// The host to go through, from its ssh config. Empty for HTTPS.
	pub ssh_host: String,
	/// What it said of itself last.
	pub about: About,
}

/// Lets one computer register, once and soon.
#[derive( Debug , Clone , Default , Serialize , Deserialize )]
#[serde( default )]
struct Install {
	id: String,
	secret_hash: String,
	name: String,
	expires_at: Option<Time>,
}

/// A folder of a computer and the repo it is backed up to.
#[derive( Debug , Clone , Default , PartialEq , Serialize , Deserialize )]
#[serde( default )]
pub struct Task {
	pub id: String,
	pub client: String,
	pub name: String,
	pub repo: String,
	pub drive: String,
	pub drive_name: String,
	pub below: String,
	pub path: String,
	pub excludes: Vec<String>,
	/// The groups of the usual junk it leaves out (restic/junk.rs).
	pub skip: Vec<String>,
	/// `HH:MM` by the computer's own clock. None runs only when asked.
	pub at: Option<String>,
	pub paused: bool,
	/// Someone asked for a run that has not started yet.
	pub wanted: bool,
	pub created_at: Option<Time>,
	pub last_start: Option<Time>,
	pub last_success: Option<Time>,
}

#[derive( Debug , Clone , Default , Serialize , Deserialize )]
#[serde( default )]
pub struct Run {
	pub id: String,
	pub client: String,
	pub task: String,
	pub repo: String,
	pub started_at: Option<Time>,
	pub ended_at: Option<Time>,
	pub progress: Progress,
	/// The lock files it made and has not removed.
	pub locks: Vec<String>,
	/// Which repo it writes to: another can get the same name.
	pub fingerprint: Option<String>,
}

fn no_client() -> Refusal {
	refuse( 401 , "this computer is not linked" ).code( code::NOT_AUTHENTICATED )
}

fn no_task() -> Refusal {
	not_found( "no such backup" )
}

fn over() -> Refusal {
	refuse( 410 , "this backup run is over" )
}

// ---------------------------------------------------------------------------
// Linking

/// The credential for the install command.
pub fn make_install( tx: &Tx , name: &str ) -> Result<( String , Time )> {
	tx.delete_where::<Install>( CLIENT_INSTALLS , |install| install.expires_at.is_none_or( Time::is_past ) )?;
	if tx.list::<Client>( CLIENTS )?.len() >= MOST_CLIENTS {
		return Err( conflict( format!( "at most {MOST_CLIENTS} computers can be linked" ) ).into() );
	}
	let ( id , secret ) = ( encryption::random_token::<9>() , encryption::random_token::<32>() );
	let expires_at = Time::now().plus_minutes( INSTALL_MINUTES );
	let install = Install {
		id: id.clone(),
		secret_hash: encryption::hash_token( &secret ),
		name: name.to_string(),
		expires_at: Some( expires_at ),
	};
	tx.put( CLIENT_INSTALLS , &id , &install )?;
	Ok( ( credentials::join( &id , &secret ) , expires_at ) )
}

fn find_install( tx: &Tx , token: &str ) -> Result<Install> {
	let refused = || refuse( 401 , "this install command was used already or is too old: make a new one" );
	let credential = credentials::parse( token ).ok_or_else( refused )?;
	let install = tx.get::<Install>( CLIENT_INSTALLS , credential.id )?.ok_or_else( refused )?;
	let is_good = encryption::token_matches( credential.secret , &install.secret_hash )
		&& install.expires_at.is_some_and( |at| !at.is_past() );
	if is_good { Ok( install ) } else { Err( refused().into() ) }
}

/// Whether an install token could still be used. The program is downloaded
/// with it before it registers.
pub fn check_install( tx: &Tx , token: &str ) -> Result<()> {
	find_install( tx , token ).map( |_| () )
}

/// Uses an install token up and answers the client with its own token. An
/// install over an older copy keeps that computer's tasks.
pub fn register( tx: &Tx , token: &str , register: &wire::Register ) -> Result<( Client , String )> {
	let install = find_install( tx , token )?;
	tx.delete( CLIENT_INSTALLS , &install.id )?;
	let secret = encryption::random_token::<32>();
	let mut client = match authenticate( tx , &register.replaces ) {
		Ok( client ) => client,
		Err( _ ) => Client {
			id: encryption::random_token::<9>(),
			created_at: Some( Time::now() ),
			..Client::default()
		},
	};
	client.secret_hash = encryption::hash_token( &secret );
	if !install.name.is_empty() {
		client.name = install.name;
	} else if client.name.is_empty() {
		let hostname = register.hostname.trim_end_matches( ".local" );
		client.name = if hostname.is_empty() { "Computer".into() } else { clean( hostname , 60 ) };
	}
	client.about.hostname = clean( &register.hostname , 100 );
	client.about.system = clean( &register.system , 40 );
	tx.put( CLIENTS , &client.id , &client )?;
	let token = credentials::join( &client.id , &secret );
	Ok( ( client , token ) )
}

fn clean( text: &str , most: usize ) -> String {
	text.chars().filter( |c| !c.is_control() ).take( most ).collect()
}

/// The client a token belongs to.
pub fn authenticate( tx: &Tx , token: &str ) -> Result<Client> {
	let credential = credentials::parse( token ).ok_or_else( no_client )?;
	let client = tx.get::<Client>( CLIENTS , credential.id )?.ok_or_else( no_client )?;
	if !encryption::token_matches( credential.secret , &client.secret_hash ) {
		return Err( no_client().into() );
	}
	Ok( client )
}

pub fn list( tx: &Tx ) -> Result<Vec<Client>> {
	let mut all = tx.list::<Client>( CLIENTS )?;
	all.sort_by( |a , b| ( a.created_at , &a.id ).cmp( &( b.created_at , &b.id ) ) );
	Ok( all )
}

pub fn get( tx: &Tx , id: &str ) -> Result<Client> {
	tx.get( CLIENTS , id )?.ok_or_else( || not_found( "no such computer" ).into() )
}

pub fn change( tx: &Tx , id: &str , change: impl FnOnce( &mut Client ) ) -> Result<Client> {
	let changed = tx.update::<Client>( CLIENTS , id , |client| {
		change( client );
		Ok( () )
	})?;
	changed.ok_or_else( || not_found( "no such computer" ).into() )
}

/// Unlinks a computer. Its backups stay in their repos. Answers the runs that
/// had not ended.
pub fn remove( tx: &Tx , id: &str ) -> Result<Vec<Run>> {
	get( tx , id )?;
	let open = open_runs( tx )?.into_iter().filter( |run| run.client == id ).collect();
	tx.delete( CLIENTS , id )?;
	tx.delete_where::<Task>( CLIENT_TASKS , |task| task.client == id )?;
	tx.delete_where::<Run>( CLIENT_RUNS , |run| run.client == id )?;
	Ok( open )
}

// ---------------------------------------------------------------------------
// Tasks

pub fn tasks( tx: &Tx ) -> Result<Vec<Task>> {
	let mut all = tx.list::<Task>( CLIENT_TASKS )?;
	all.sort_by( |a , b| ( a.created_at , &a.id ).cmp( &( b.created_at , &b.id ) ) );
	Ok( all )
}

pub fn tasks_of( tx: &Tx , client: &str ) -> Result<Vec<Task>> {
	let mut all = tasks( tx )?;
	all.retain( |task| task.client == client );
	Ok( all )
}

/// A task, if it is this client's.
pub fn task( tx: &Tx , client: &str , id: &str ) -> Result<Task> {
	let task = tx.get::<Task>( CLIENT_TASKS , id )?.filter( |task| task.client == client );
	task.ok_or_else( || no_task().into() )
}

pub fn add_task( tx: &Tx , task: Task ) -> Result<Task> {
	get( tx , &task.client )?;
	if tasks_of( tx , &task.client )?.len() >= MOST_TASKS {
		return Err( conflict( format!( "a computer can have at most {MOST_TASKS} backups" ) ).into() );
	}
	let task = Task { id: encryption::random_token::<9>() , created_at: Some( Time::now() ) , ..task };
	tx.put( CLIENT_TASKS , &task.id , &task )?;
	Ok( task )
}

pub fn change_task( tx: &Tx , client: &str , id: &str , change: impl FnOnce( &mut Task ) ) -> Result<Task> {
	let mut task = task( tx , client , id )?;
	change( &mut task );
	tx.put( CLIENT_TASKS , id , &task )?;
	Ok( task )
}

/// Removes a task and its history. Answers its run, if one had not ended.
pub fn remove_task( tx: &Tx , client: &str , id: &str ) -> Result<Option<Run>> {
	task( tx , client , id )?;
	let open = open_runs( tx )?.into_iter().find( |run| run.task == id );
	tx.delete( CLIENT_TASKS , id )?;
	tx.delete_where::<Run>( CLIENT_RUNS , |run| run.task == id )?;
	Ok( open )
}

// ---------------------------------------------------------------------------
// Runs

/// Starts a run. An earlier one of the same task that never said it ended is
/// over by now, and answered so its locks can go.
pub fn start_run( tx: &Tx , client: &str , id: &str ) -> Result<( Task , Run , Option<Run> )> {
	let known = task( tx , client , id )?;
	if known.paused && !known.wanted {
		return Err( conflict( "this backup is paused" ).into() );
	}
	let before = open_runs( tx )?.into_iter().find( |run| run.task == id );
	if let Some( before ) = &before {
		end_run( tx , &before.id , Progress {
			state: State::Failed,
			problem: "the computer stopped before it was done".into(),
			..before.progress.clone()
		})?;
	}
	let now = Time::now();
	let task = change_task( tx , client , id , |task| {
		task.last_start = Some( now );
		task.wanted = false;
	})?;
	let run = Run {
		id: encryption::random_token::<16>(),
		client: client.to_string(),
		task: id.to_string(),
		repo: task.repo.clone(),
		started_at: Some( now ),
		..Run::default()
	};
	tx.put( CLIENT_RUNS , &run.id , &run )?;
	let mut old = runs_of( tx , id )?;
	for run in old.drain( RUNS_KEPT.min( old.len() ).. ) {
		tx.delete( CLIENT_RUNS , &run.id )?;
	}
	Ok( ( task , run , before ) )
}

/// A run that has not ended, if it is this client's.
pub fn open_run( tx: &Tx , client: &str , id: &str ) -> Result<Run> {
	let run = tx.get::<Run>( CLIENT_RUNS , id )?;
	run.filter( |run| run.client == client && run.ended_at.is_none() ).ok_or_else( || over().into() )
}

pub fn open_runs( tx: &Tx ) -> Result<Vec<Run>> {
	let mut all = tx.list::<Run>( CLIENT_RUNS )?;
	all.retain( |run| run.ended_at.is_none() );
	Ok( all )
}

/// The runs of a task, newest first.
pub fn runs_of( tx: &Tx , task: &str ) -> Result<Vec<Run>> {
	let mut all = tx.list::<Run>( CLIENT_RUNS )?;
	all.retain( |run| run.task == task );
	all.sort_by( |a , b| ( b.started_at , &b.id ).cmp( &( a.started_at , &a.id ) ) );
	Ok( all )
}

/// The newest run of every task.
pub fn last_runs( tx: &Tx ) -> Result<Vec<Run>> {
	let mut all = tx.list::<Run>( CLIENT_RUNS )?;
	all.sort_by( |a , b| ( &a.task , b.started_at ).cmp( &( &b.task , a.started_at ) ) );
	all.dedup_by( |a , b| a.task == b.task );
	Ok( all )
}

/// Changes a run that has not ended.
pub fn change_run( tx: &Tx , client: &str , id: &str , change: impl FnOnce( &mut Run ) ) -> Result<()> {
	let mut run = open_run( tx , client , id )?;
	change( &mut run );
	tx.put( CLIENT_RUNS , id , &run )
}

/// Writes down how a run ended. Answers it as it was, with the locks it left.
pub fn end_run( tx: &Tx , id: &str , progress: Progress ) -> Result<Run> {
	let run = tx.get::<Run>( CLIENT_RUNS , id )?.filter( |run| run.ended_at.is_none() ).ok_or_else( over )?;
	let now = Time::now();
	let has_snapshot = matches!( progress.state , State::Done | State::Partial );
	let ended = Run { ended_at: Some( now ) , locks: Vec::new() , progress , ..run.clone() };
	tx.put( CLIENT_RUNS , id , &ended )?;
	if has_snapshot {
		tx.update::<Task>( CLIENT_TASKS , &run.task , |task| {
			task.last_success = Some( now );
			Ok( () )
		})?;
	}
	Ok( run )
}

#[cfg( test )]
mod tests {
	use super::super::credentials::test_support::store;
	use super::*;
	use crate::db::Store;
	use crate::errors::as_refusal;

	fn status<T>( result: Result<T> ) -> u16 {
		as_refusal( &result.err().expect( "refused" ) ).expect( "a refusal" ).status
	}

	fn link( store: &Store , replaces: &str ) -> ( Client , String ) {
		store
			.write( |tx| {
				let ( token , _ ) = make_install( tx , "" )?;
				let about = wire::Register { hostname: "laptop.local".into() , system: "linux".into() , replaces: replaces.into() };
				register( tx , &token , &about )
			})
			.unwrap()
	}

	fn add( store: &Store , client: &Client ) -> Task {
		let task = Task { client: client.id.clone() , name: "photos".into() , repo: "one".into() , ..Task::default() };
		store.write( |tx| add_task( tx , task ) ).unwrap()
	}

	#[test]
	fn an_install_token_works_once() {
		let ( _folder , store ) = store();
		let ( token , _ ) = store.write( |tx| make_install( tx , "Desk" ) ).unwrap();
		store.read( |tx| check_install( tx , &token ) ).unwrap();
		let ( client , own ) = store.write( |tx| register( tx , &token , &wire::Register::default() ) ).unwrap();
		assert_eq!( client.name , "Desk" );
		assert_eq!( store.read( |tx| authenticate( tx , &own ) ).unwrap().id , client.id );
		assert_eq!( status( store.write( |tx| register( tx , &token , &wire::Register::default() ) ) ) , 401 );
		// Neither kind of token is good for the other.
		assert_eq!( status( store.read( |tx| authenticate( tx , &token ) ) ) , 401 );
		assert_eq!( status( store.read( |tx| check_install( tx , &own ) ) ) , 401 );
	}

	#[test]
	fn an_old_install_token_does_not_work() {
		let ( _folder , store ) = store();
		let ( token , _ ) = store.write( |tx| make_install( tx , "" ) ).unwrap();
		let id = token.split_once( '.' ).unwrap().0;
		store
			.write( |tx| {
				tx.update::<Install>( CLIENT_INSTALLS , id , |install| {
					install.expires_at = Some( Time::now().plus_minutes( -1 ) );
					Ok( () )
				})
			})
			.unwrap();
		assert_eq!( status( store.read( |tx| check_install( tx , &token ) ) ) , 401 );
	}

	#[test]
	fn installing_again_keeps_the_tasks_and_ends_the_old_token() {
		let ( _folder , store ) = store();
		let ( first , old ) = link( &store , "" );
		assert_eq!( first.name , "laptop" );
		add( &store , &first );
		let ( again , new ) = link( &store , &old );
		assert_eq!( again.id , first.id );
		assert_eq!( store.read( |tx| tasks_of( tx , &again.id ) ).unwrap().len() , 1 );
		assert_eq!( status( store.read( |tx| authenticate( tx , &old ) ) ) , 401 );
		store.read( |tx| authenticate( tx , &new ) ).unwrap();
	}

	#[test]
	fn an_unlinked_computer_has_nothing_left() {
		let ( _folder , store ) = store();
		let ( client , token ) = link( &store , "" );
		let task = add( &store , &client );
		let ( _ , run , _ ) = store.write( |tx| start_run( tx , &client.id , &task.id ) ).unwrap();
		let open = store.write( |tx| remove( tx , &client.id ) ).unwrap();
		assert_eq!( open.len() , 1 );
		assert_eq!( status( store.read( |tx| authenticate( tx , &token ) ) ) , 401 );
		assert_eq!( status( store.read( |tx| open_run( tx , &client.id , &run.id ) ) ) , 410 );
		assert!( store.read( tasks ).unwrap().is_empty() );
	}

	#[test]
	fn a_client_reaches_only_its_own_tasks_and_runs() {
		let ( _folder , store ) = store();
		let ( ( one , _ ) , ( two , _ ) ) = ( link( &store , "" ) , link( &store , "" ) );
		let task = add( &store , &one );
		assert_eq!( status( store.write( |tx| start_run( tx , &two.id , &task.id ) ) ) , 404 );
		let ( _ , run , _ ) = store.write( |tx| start_run( tx , &one.id , &task.id ) ).unwrap();
		assert_eq!( status( store.read( |tx| open_run( tx , &two.id , &run.id ) ) ) , 410 );
		store.read( |tx| open_run( tx , &one.id , &run.id ) ).unwrap();
	}

	#[test]
	fn a_new_run_ends_the_one_before_and_only_so_many_are_kept() {
		let ( _folder , store ) = store();
		let ( client , _ ) = link( &store , "" );
		let task = add( &store , &client );
		let start = || store.write( |tx| start_run( tx , &client.id , &task.id ) ).unwrap();
		let ( _ , first , before ) = start();
		assert!( before.is_none() );
		store.write( |tx| change_run( tx , &client.id , &first.id , |run| run.locks.push( "ab".into() ) ) ).unwrap();
		let ( _ , _ , before ) = start();
		assert_eq!( before.unwrap().locks , [ "ab" ] );
		assert_eq!( status( store.read( |tx| open_run( tx , &client.id , &first.id ) ) ) , 410 );
		assert_eq!( status( store.write( |tx| change_run( tx , &client.id , &first.id , |_| {} ) ) ) , 410 );
		for _ in 0..RUNS_KEPT + 5 {
			start();
		}
		assert_eq!( store.read( |tx| runs_of( tx , &task.id ) ).unwrap().len() , RUNS_KEPT );
		assert_eq!( store.read( open_runs ).unwrap().len() , 1 );
	}

	#[test]
	fn only_a_run_with_a_snapshot_counts_as_a_backup() {
		let ( _folder , store ) = store();
		let ( client , _ ) = link( &store , "" );
		let task = add( &store , &client );
		for ( state , counts ) in [ ( State::Failed , false ) , ( State::Cancelled , false ) , ( State::Partial , true ) ] {
			let ( _ , run , _ ) = store.write( |tx| start_run( tx , &client.id , &task.id ) ).unwrap();
			let progress = Progress { state , ..Progress::default() };
			store.write( |tx| end_run( tx , &run.id , progress.clone() ) ).unwrap();
			let now = store.read( |tx| super::task( tx , &client.id , &task.id ) ).unwrap();
			assert_eq!( now.last_success.is_some() , counts , "{state:?}" );
			assert_eq!( status( store.write( |tx| end_run( tx , &run.id , progress ) ) ) , 410 );
		}
	}
}

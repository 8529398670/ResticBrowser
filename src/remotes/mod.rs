//! Folders that are not on this computer: Samba shares, Google Drive and all
//! else rclone knows. One rclone runs while they are used, reached through a
//! socket in a folder nobody else can open. Its config is written there anew
//! (`config`), from the server's own rclone config and the remotes added in the
//! app. In the container that folder is in memory, so no secret of theirs gets
//! to a disk in the clear.

pub mod config;

use std::collections::BTreeMap;
use std::io::{ self , Read , Write };
use std::path::{ Path , PathBuf };
use std::process::{ Child , Command , Stdio };
use std::sync::{ Arc , LazyLock , Mutex , MutexGuard };
use std::time::{ Duration , Instant , SystemTime };

use anyhow::{ Context , bail };
use bytes::{ Buf , Bytes };
use percent_encoding::{ AsciiSet , NON_ALPHANUMERIC , utf8_percent_encode };
use serde_json::{ Value , json };
use tokio::runtime::Runtime;

use self::config::Section;
use crate::config::{ Config , IN_CONTAINER };
use crate::db::Store;
use crate::encryption;
use crate::errors::{ Result , conflict , not_found , unavailable };
use crate::links::{ self , Links };
use crate::models::remotes;

/// Where docker/run.sh mounts the folder with the server's rclone config.
const CONTAINER_RCLONE: &str = "/run/rclone";
const START_PATIENCE: Duration = Duration::from_secs( 15 );
/// For one answer. A folder with very many files takes a while to list.
pub const ANSWER_PATIENCE: Duration = Duration::from_secs( 5 * 60 );
/// For a file to be on the remote. A slow connection sends the largest pack for a
/// while, and rclone itself gives up on one that stands still.
pub const SEND_PATIENCE: Duration = Duration::from_secs( 2 * 60 * 60 );
/// How long a file can stand still while it is read.
pub const READ_PATIENCE: Duration = Duration::from_secs( 3 * 60 );
/// A new server config is looked for this often.
const LOOK_EVERY: Duration = Duration::from_secs( 5 );
const IN_PATH: &AsciiSet = &NON_ALPHANUMERIC.remove( b'/' ).remove( b'.' ).remove( b'-' ).remove( b'_' );

/// The calls are made from threads that block, some of them not the server's.
pub static RUNTIME: LazyLock<Runtime> = LazyLock::new( || {
	let made = tokio::runtime::Builder::new_multi_thread().worker_threads( 1 ).thread_name( "remotes" ).enable_all().build();
	made.expect( "a runtime for the calls to rclone" )
});

fn lock<T>( mutex: &Mutex<T> ) -> MutexGuard<'_ , T> {
	mutex.lock().unwrap_or_else( |err| err.into_inner() )
}

#[derive( Debug , Clone , PartialEq )]
pub struct Remote {
	pub name: String,
	/// `Samba`, `Google Drive`.
	pub kind: String,
	pub address: String,
	/// The folder on it that everything is below.
	pub root: String,
	/// Added in the app, and not from the server's rclone config.
	pub is_added: bool,
	/// Why it cannot be used.
	pub problem: String,
}

/// What is in a folder of a remote.
#[derive( Debug , Clone , PartialEq )]
pub struct Entry {
	pub name: String,
	pub is_folder: bool,
	/// Not known for some, such as Google Docs.
	pub size: Option<u64>,
	pub modified: Option<jiff::Timestamp>,
	/// What the remote itself knows it by. Two of one name have the same path.
	pub id: Option<String>,
}

/// An answer of rclone that is not the one asked for.
#[derive( Debug , thiserror::Error )]
#[error( "{message}" )]
pub struct Failed {
	pub message: String,
	/// What was asked for is not there, though the remote answers.
	pub is_missing: bool,
}

pub struct Remotes {
	binary: String,
	/// The server's rclone config, if there can be one.
	host_file: Option<PathBuf>,
	/// Where the socket and the config for rclone are.
	folder: PathBuf,
	store: Arc<Store>,
	/// The linked servers. A repo of one is a place like any other here, named
	/// by [`links::PREFIX`] and the server's id.
	pub links: Arc<Links>,
	state: Mutex<State>,
	/// As a remote that does not know how large its files are.
	#[cfg( test )]
	pub hides_sizes: std::sync::atomic::AtomicBool,
	/// As a remote that can have two of one name: `a~1.txt` is listed as `a.txt`.
	#[cfg( test )]
	pub has_doubles: std::sync::atomic::AtomicBool,
}

#[derive( Default )]
struct State {
	child: Option<Child>,
	client: Option<reqwest::Client>,
	/// The server's config as it was read last.
	host: Host,
	/// What rclone's config was made of.
	made_of: String,
	/// Names and the folders they begin at, for those that can be used.
	roots: BTreeMap<String , String>,
}

#[derive( Clone , Default )]
struct Host {
	looked: Option<Instant>,
	stamp: Option<( SystemTime , u64 )>,
	sections: Vec<Section>,
	problem: String,
}

/// `docker.rclone_dir` as this process sees it.
fn host_file( config: &Config ) -> Option<PathBuf> {
	let named = config.docker.rclone_dir.as_str();
	if named.is_empty() {
		return None;
	}
	let folder = match named.strip_prefix( "~/" ) {
		_ if IN_CONTAINER => PathBuf::from( CONTAINER_RCLONE ),
		Some( rest ) => std::env::home_dir()?.join( rest ),
		None => named.into(),
	};
	Some( folder.join( "rclone.conf" ) )
}

/// A path on a remote without what could lead out of the folder it is in.
pub fn clean( path: &str ) -> Result<String> {
	let parts: Vec<&str> = path.split( '/' ).filter( |part| !part.is_empty() ).collect();
	if path.len() > 4000 || parts.iter().any( |part| matches!( *part , "." | ".." ) || part.contains( char::is_control ) ) {
		return Err( crate::errors::invalid_field( "path" , "that is no path on a remote" ).into() );
	}
	Ok( parts.join( "/" ) )
}

fn join( folder: &str , below: &str ) -> String {
	[ folder , below ].into_iter().filter( |part| !part.is_empty() ).collect::<Vec<_>>().join( "/" )
}

impl Remotes {
	pub fn new( config: &Config , store: Arc<Store> , links: Arc<Links> ) -> Remotes {
		let binary = if IN_CONTAINER { "/usr/local/bin/rclone" } else { &config.restic.rclone_binary };
		let folder = std::env::temp_dir().join( format!( "rb-{}" , encryption::random_token::<6>() ) );
		Remotes {
			binary: binary.to_string(),
			host_file: host_file( config ),
			folder,
			store,
			links,
			state: Mutex::default(),
			#[cfg( test )]
			hides_sizes: Default::default(),
			#[cfg( test )]
			has_doubles: Default::default(),
		}
	}

	/// Every remote, the server's own first. The second is what is wrong with
	/// the server's config as a whole.
	pub fn all( &self ) -> Result<( Vec<Remote> , String )> {
		let mut state = lock( &self.state );
		self.look( &mut state );
		let ( sections , roots ) = self.sections( &state )?;
		let problems = config::problems( &sections );
		let made = sections.iter().map( |( one , is_host )| Remote {
			name: one.name.clone(),
			kind: if one.kind().is_empty() { one.get( "type" ) } else { one.kind() }.to_string(),
			address: one.address(),
			root: roots.get( &one.name ).cloned().unwrap_or_default(),
			is_added: !is_host,
			problem: problems.get( &one.name ).cloned().unwrap_or_default(),
		});
		Ok( ( made.collect() , state.host.problem.clone() ) )
	}

	pub fn get( &self , name: &str ) -> Result<Remote> {
		let found = self.all()?.0.into_iter().find( |one| one.name == name );
		found.ok_or_else( || not_found( format!( "there is no remote named {name}" ) ).into() )
	}

	/// Adds remotes, or changes ones that were added before.
	pub fn save( &self , sections: &[ Section ] , root: &str , is_new: bool ) -> Result<()> {
		let mut state = lock( &self.state );
		self.look( &mut state );
		if state.child.is_some() {
			self.keep( &state )?;
		}
		let is_named = |name: &str| sections.iter().any( |one| one.name.eq_ignore_ascii_case( name ) );
		let ( mut all , _ ) = self.sections( &state )?;
		if is_new && let Some( ( one , _ ) ) = all.iter().find( |( one , _ )| is_named( &one.name ) ) {
			return Err( conflict( format!( "there is a remote named {} already" , one.name ) ).field( "name" ).into() );
		}
		all.retain( |( one , _ )| !is_named( &one.name ) );
		all.extend( sections.iter().cloned().map( |one| ( one , false ) ) );
		let problems = config::problems( &all );
		if let Some( ( name , problem ) ) = sections.iter().find_map( |one| problems.get_key_value( &one.name ) ) {
			return Err( conflict( format!( "{name} cannot be used: {problem}" ) ).into() );
		}
		self.store.write( |tx| {
			for one in sections {
				remotes::save( tx , &one.name , &one.write() , root , is_new )?;
			}
			Ok( () )
		})
	}

	/// The settings of one that was added here.
	pub fn added( &self , name: &str ) -> Result<Section> {
		let saved = self.store.read( remotes::list )?.into_iter().find( |one| one.name == name );
		let saved = saved.ok_or_else( || not_found( format!( "no remote named {name} was added here" ) ) )?;
		config::read( &saved.section ).unwrap_or_default().pop().context( "the saved remote does not read" )
	}

	/// Reads the server's config again if it changed.
	fn look( &self , state: &mut State ) {
		let Some( file ) = &self.host_file else { return };
		if state.host.looked.is_some_and( |at| at.elapsed() < LOOK_EVERY ) {
			return;
		}
		let stamp = std::fs::metadata( file ).and_then( |facts| Ok( ( facts.modified()? , facts.len() ) ) ).ok();
		if stamp != state.host.stamp {
			( state.host.sections , state.host.problem ) = match std::fs::read_to_string( file ) {
				Ok( text ) => match config::read( &text ) {
					Ok( sections ) => ( sections , String::new() ),
					Err( problem ) => ( Vec::new() , problem ),
				},
				Err( err ) if err.kind() == io::ErrorKind::NotFound => Default::default(),
				Err( err ) => ( Vec::new() , format!( "the server's rclone config does not read: {err}" ) ),
			};
			state.host.stamp = stamp;
		}
		state.host.looked = Some( Instant::now() );
	}

	/// Tests do not wait for `LOOK_EVERY`.
	#[cfg( test )]
	pub fn look_again( &self ) {
		lock( &self.state ).host.looked = None;
	}

	/// All sections, each with whether it is the server's, and where the added
	/// ones begin. An added one wins over the server's of the same name, as it
	/// was there first.
	fn sections( &self , state: &State ) -> Result<( Vec<( Section , bool )> , BTreeMap<String , String> )> {
		let saved = self.store.read( remotes::list )?;
		let is_added = |name: &str| saved.iter().any( |one| one.name.eq_ignore_ascii_case( name ) );
		let host = state.host.sections.iter().filter( |one| !is_added( &one.name ) ).cloned().map( |one| ( one , true ) );
		let mut all: Vec<( Section , bool )> = host.collect();
		let mut roots = BTreeMap::new();
		for one in saved {
			roots.insert( one.name.clone() , one.root );
			all.extend( config::read( &one.section ).unwrap_or_default().into_iter().map( |section| ( section , false ) ) );
		}
		Ok( ( all , roots ) )
	}

	// -----------------------------------------------------------------------
	// The program

	fn config_file( &self ) -> PathBuf {
		self.folder.join( "rclone.conf" )
	}

	fn socket( &self ) -> PathBuf {
		self.folder.join( "s" )
	}

	/// What rclone wrote into its config: a sign-in it had to renew.
	fn renewed( &self ) -> BTreeMap<String , Section> {
		let text = std::fs::read_to_string( self.config_file() ).unwrap_or_default();
		config::read( &text ).unwrap_or_default().into_iter().map( |one| ( one.name.clone() , one ) ).collect()
	}

	/// Saves the renewed sign-ins of remotes added in the app.
	pub fn keep_sign_ins( &self ) -> Result<()> {
		let state = lock( &self.state );
		if state.child.is_none() { Ok( () ) } else { self.keep( &state ) }
	}

	fn keep( &self , state: &State ) -> Result<()> {
		let renewed = self.renewed();
		// The saved remotes whose sign-in rclone renewed, with the new one.
		let changed = |tx: &crate::db::Tx| -> Result<Vec<( remotes::SavedRemote , Section )>> {
			let mut changed = Vec::new();
			for one in remotes::list( tx )? {
				let Some( mut section ) = config::read( &one.section ).unwrap_or_default().pop() else { continue };
				// One that was changed since rclone got its config is not touched.
				if !state.made_of.contains( &section.write() ) {
					continue;
				}
				let token = renewed.get( &one.name ).map( |new| new.get( "token" ) ).unwrap_or_default();
				if !token.is_empty() && token != section.get( "token" ) {
					section.settings.insert( "token".into() , token.to_string() );
					changed.push( ( one , section ) );
				}
			}
			Ok( changed )
		};
		// Mostly there is none, and this is called before every use of rclone.
		if self.store.read( |tx| changed( tx ) )?.is_empty() {
			return Ok( () );
		}
		self.store.write( |tx| {
			changed( tx )?.iter().try_for_each( |( one , section )| remotes::save( tx , &one.name , &section.write() , &one.root , false ) )
		})
	}

	/// Has rclone running with the config as it is now.
	fn client( &self ) -> Result<( reqwest::Client , BTreeMap<String , String> )> {
		let mut state = lock( &self.state );
		self.look( &mut state );
		let is_running = state.child.as_mut().is_some_and( |child| matches!( child.try_wait() , Ok( None ) ) );
		if is_running {
			self.keep( &state )?;
		}
		let ( sections , mut roots ) = self.sections( &state )?;
		let problems = config::problems( &sections );
		let usable: Vec<&( Section , bool )> = sections.iter().filter( |( one , _ )| !problems.contains_key( &one.name ) ).collect();
		let made_of: String = usable.iter().map( |( one , _ )| one.write() ).collect();
		if !is_running || made_of != state.made_of {
			let renewed = self.renewed();
			let before = config::read( &state.made_of ).unwrap_or_default();
			let mut text = String::new();
			for ( one , is_host ) in &usable {
				let mut one = one.clone();
				// The server's own file does not have what rclone renewed here.
				if *is_host
					&& before.contains( &one )
					&& let Some( token ) = renewed.get( &one.name ).map( |new| new.get( "token" ) ).filter( |token| !token.is_empty() )
				{
					one.settings.insert( "token".into() , token.to_string() );
				}
				text += &one.write();
			}
			self.write_config( &text )?;
			state.made_of = made_of;
			if is_running && let Some( client ) = &state.client {
				call( client , "fscache/clear" , json!( {} ) )?;
			}
		}
		if !is_running {
			state.client = None;
			state.child = Some( self.start()? );
			state.client = Some( self.connect( &mut state )? );
		}
		roots.retain( |name , _| !problems.contains_key( name ) );
		for ( one , _ ) in &usable {
			roots.entry( one.name.clone() ).or_default();
		}
		state.roots = roots;
		Ok( ( state.client.clone().context( "rclone does not run" )? , state.roots.clone() ) )
	}

	fn write_config( &self , text: &str ) -> Result<()> {
		let mut builder = std::fs::DirBuilder::new();
		let mut options = std::fs::OpenOptions::new();
		options.write( true ).create( true ).truncate( true );
		#[cfg( unix )]
		{
			use std::os::unix::fs::{ DirBuilderExt , OpenOptionsExt };

			builder.mode( 0o700 );
			options.mode( 0o600 );
		}
		if !self.folder.is_dir() {
			builder.create( &self.folder ).with_context( || format!( "making {}" , self.folder.display() ) )?;
		}
		let aside = self.folder.join( "new.conf" );
		options.open( &aside )?.write_all( text.as_bytes() )?;
		Ok( std::fs::rename( aside , self.config_file() )? )
	}

	fn start( &self ) -> Result<Child> {
		let _ = std::fs::remove_file( self.socket() );
		let mut command = Command::new( &self.binary );
		// Nothing of the environment: rclone takes settings from there too.
		command.env_clear().env( "HOME" , &self.folder );
		if let Some( path ) = std::env::var_os( "PATH" ) {
			command.env( "PATH" , path );
		}
		command
			.arg( "rcd" )
			.arg( "--config" )
			.arg( self.config_file() )
			.arg( "--cache-dir" )
			.arg( self.folder.join( "cache" ) )
			.arg( "--rc-addr" )
			.arg( format!( "unix://{}" , self.socket().display() ) )
			.args( [ "--rc-no-auth" , "--rc-serve" , "--log-level" , "ERROR" ] )
			// A large file can take longer than the hour that is the default.
			.args( [ "--rc-server-read-timeout" , "240h" , "--rc-server-write-timeout" , "240h" ] )
			.args( [ "--contimeout" , "15s" , "--timeout" , "2m" , "--low-level-retries" , "3" ] )
			.stdin( Stdio::null() )
			.stdout( Stdio::null() )
			// What it says can have an address with a password in it.
			.stderr( Stdio::null() );
		command.spawn().with_context( || format!( "starting {}: is rclone installed?" , self.binary ) )
	}

	fn connect( &self , state: &mut State ) -> Result<reqwest::Client> {
		let client = self.new_client()?;
		let until = Instant::now() + START_PATIENCE;
		while call( &client , "rc/noop" , json!( {} ) ).is_err() {
			let ended = state.child.as_mut().and_then( |child| child.try_wait().ok().flatten() );
			if let Some( status ) = ended {
				bail!( "rclone ended at once ({status})" );
			}
			if Instant::now() > until {
				bail!( "rclone does not answer" );
			}
			std::thread::sleep( Duration::from_millis( 30 ) );
		}
		Ok( client )
	}

	#[cfg( unix )]
	fn new_client( &self ) -> Result<reqwest::Client> {
		let builder = reqwest::Client::builder().unix_socket( self.socket() ).no_proxy().redirect( reqwest::redirect::Policy::none() );
		Ok( builder.build()? )
	}

	#[cfg( not( unix ) )]
	fn new_client( &self ) -> Result<reqwest::Client> {
		Err( conflict( "remotes need Linux or macOS" ).into() )
	}

	/// Ends rclone. It starts again when a remote is used.
	pub fn stop( &self ) {
		let mut state = lock( &self.state );
		if state.child.is_some()
			&& let Err( err ) = self.keep( &state )
		{
			eprintln!( "[remotes] a renewed sign-in was not saved: {err:#}" );
		}
		if let Some( mut child ) = state.child.take() {
			let _ = child.kill();
			let _ = child.wait();
		}
		state.client = None;
		state.made_of.clear();
		// Made by this process, under a name nobody else has.
		let _ = std::fs::remove_dir_all( &self.folder );
	}

	// -----------------------------------------------------------------------
	// What is on them

	fn ready( &self , name: &str ) -> Result<( reqwest::Client , String )> {
		let ( client , roots ) = self.client()?;
		if let Some( root ) = roots.get( name ) {
			return Ok( ( client , root.clone() ) );
		}
		let problem = self.get( name )?.problem;
		Err( conflict( format!( "{name} cannot be used: {problem}" ) ).into() )
	}

	/// Whether a folder of it can have two of one name, which are read by their
	/// ids: Google Drive.
	pub fn tells_apart( &self , name: &str ) -> bool {
		#[cfg( test )]
		if self.has_doubles.load( std::sync::atomic::Ordering::Relaxed ) {
			return true;
		}
		self.get( name ).is_ok_and( |one| one.kind == config::DRIVE )
	}

	/// How rclone is asked for a path: the remote, and the path on it. With the
	/// id of a folder, the path is one below that.
	fn place( &self , name: &str , root: &str , above: Option<&str> , path: &str ) -> ( String , String ) {
		match above {
			#[cfg( test )]
			Some( id ) if self.has_doubles.load( std::sync::atomic::Ordering::Relaxed ) => ( format!( "{name}:" ) , join( id , path ) ),
			Some( id ) => ( format!( "{name},root_folder_id={id}:" ) , path.to_string() ),
			None => ( format!( "{name}:" ) , join( root , path ) ),
		}
	}

	/// What is in a folder, in no order.
	pub fn list( &self , name: &str , path: &str ) -> Result<Vec<Entry>> {
		self.list_below( name , None , path )
	}

	/// What is in a folder below the one with that id.
	pub fn list_below( &self , name: &str , above: Option<&str> , path: &str ) -> Result<Vec<Entry>> {
		if name.starts_with( links::PREFIX ) {
			return self.links.list( name , path );
		}
		let ( client , root ) = self.ready( name )?;
		let ( place , full ) = self.place( name , &root , above , path );
		let ask = json!( { "fs": place , "remote": full , "opt": { "noMimeType": true } } );
		let answer = call( &client , "operations/list" , ask )?;
		let listed = answer[ "list" ].as_array().cloned().unwrap_or_default();
		#[cfg( test )]
		if self.hides_sizes.load( std::sync::atomic::Ordering::Relaxed ) {
			return Ok( listed.iter().map( |one| Entry { size: None , ..entry( one ) } ).collect() );
		}
		#[cfg( test )]
		if self.has_doubles.load( std::sync::atomic::Ordering::Relaxed ) {
			return Ok( listed.iter().map( |one| {
				let ( mut made , path ) = ( entry( one ) , one[ "Path" ].as_str().map( str::to_string ) );
				if let Some( at ) = made.name.find( '~' ) {
					made.name.replace_range( at .. at + 2 , "" );
				}
				Entry { id: path , ..made }
			}).collect() );
		}
		Ok( listed.iter().map( entry ).collect() )
	}

	/// How much there is and how much is free, if the remote says. `path` is a
	/// folder on it: those of one linked server can be on several drives.
	pub fn space( &self , name: &str , path: &str ) -> Result<( Option<u64> , Option<u64> )> {
		if name.starts_with( links::PREFIX ) {
			return self.links.space( name , path );
		}
		let ( client , _ ) = self.ready( name )?;
		let answer = call( &client , "operations/about" , json!( { "fs": format!( "{name}:" ) } ) )?;
		Ok( ( answer[ "total" ].as_u64() , answer[ "free" ].as_u64() ) )
	}

	/// A password as rclone keeps one in its config.
	pub fn obscure( &self , password: &str ) -> Result<String> {
		let ( client , _ ) = self.client()?;
		let answer = call( &client , "core/obscure" , json!( { "clear": password } ) )?;
		answer[ "obscured" ].as_str().map( str::to_string ).context( "rclone gave no password back" )
	}

	/// Every file below a folder with its size, by its path there.
	pub fn walk( &self , name: &str , path: &str ) -> Result<Vec<( String , u64 )>> {
		if name.starts_with( links::PREFIX ) {
			return self.links.walk( name , path );
		}
		let ( client , root ) = self.ready( name )?;
		let top = join( &root , path );
		let options = json!( { "recurse": true , "filesOnly": true , "noModTime": true , "noMimeType": true } );
		let answer = call( &client , "operations/list" , json!( { "fs": format!( "{name}:" ) , "remote": top , "opt": options } ) )?;
		let listed = answer[ "list" ].as_array().map( Vec::as_slice ).unwrap_or_default();
		let below = |full: &str| full.strip_prefix( &top ).unwrap_or( full ).trim_start_matches( '/' ).to_string();
		Ok( listed.iter().map( |one| ( below( one[ "Path" ].as_str().unwrap_or_default() ) , one[ "Size" ].as_u64().unwrap_or( 0 ) ) ).collect() )
	}

	/// How large a file is, or `None` when there is none.
	pub fn stat( &self , name: &str , path: &str ) -> Result<Option<u64>> {
		if name.starts_with( links::PREFIX ) {
			return self.links.stat( name , path );
		}
		let ( client , root ) = self.ready( name )?;
		let answer = call( &client , "operations/stat" , json!( { "fs": format!( "{name}:" ) , "remote": join( &root , path ) } ) )?;
		Ok( answer[ "item" ][ "Size" ].as_i64().map( |size| u64::try_from( size ).unwrap_or( 0 ) ) )
	}

	/// Puts a file of this computer on a remote, whole or not at all: rclone
	/// compares size and hash, where the remote has one. It replaces nothing.
	pub fn send( &self , file: &Path , name: &str , path: &str ) -> Result<()> {
		if name.starts_with( links::PREFIX ) {
			return self.links.send( file , name , path );
		}
		let ( client , root ) = self.ready( name )?;
		let ( Some( folder ) , Some( own ) ) = ( file.parent() , file.file_name().and_then( |own| own.to_str() ) ) else {
			bail!( "that is no file to send" );
		};
		let ask = json!( {
			"srcFs": folder , "srcRemote": own,
			"dstFs": format!( "{name}:" ) , "dstRemote": join( &root , path ),
			"_config": { "IgnoreExisting": true },
		});
		call_for( &client , "operations/copyfile" , ask , SEND_PATIENCE ).map( |_| () )
	}

	/// Deletes a file. One that is not there is no failure.
	pub fn delete( &self , name: &str , path: &str ) -> Result<()> {
		if name.starts_with( links::PREFIX ) {
			return Err( kept_there() );
		}
		let ( client , root ) = self.ready( name )?;
		unless_missing( call( &client , "operations/deletefile" , json!( { "fs": format!( "{name}:" ) , "remote": join( &root , path ) } ) ) )
	}

	/// Deletes a folder and those in it, as far as they are empty.
	pub fn delete_empty_folders( &self , name: &str , path: &str ) -> Result<()> {
		if name.starts_with( links::PREFIX ) {
			return Err( kept_there() );
		}
		let ( client , root ) = self.ready( name )?;
		let ask = json!( { "fs": format!( "{name}:" ) , "remote": join( &root , path ) , "leaveRoot": false } );
		unless_missing( call( &client , "operations/rmdirs" , ask ) )
	}

	/// Has restic use a repo on a remote. It starts an rclone of its own, which
	/// ends with it, and which can add files but not change or delete any.
	pub fn tell_restic( &self , command: &mut Command , name: &str , path: &str ) -> Result<()> {
		if name.starts_with( links::PREFIX ) {
			return self.links.tell_restic( command , name , path );
		}
		let ( _ , root ) = self.ready( name )?;
		command
			.args( [ "--repo" , &format!( "rclone:{name}:{}" , join( &root , path ) ) ] )
			.args( [ "-o" , &option( &format!( "rclone.program={}" , quoted( &self.binary ) ) ) ] )
			.args( [ "-o" , &option( &format!( "rclone.args=serve restic --stdio --append-only --config {}" , quoted( &self.config_file().display().to_string() ) ) ) ] )
			.env( "HOME" , &self.folder );
		Ok( () )
	}

	/// Copies the file with that id to this computer. Only so can it be read when
	/// another has the same path: rclone gives out no file by its id, nor one
	/// below a folder that is named by its id.
	pub fn fetch( &self , name: &str , id: &str , to: &Path , is_stopping: &dyn Fn() -> bool ) -> Result<()> {
		let ( client , _ ) = self.ready( name )?;
		let place = format!( "{name}:" );
		let ask = json!( { "fs": place , "command": "copyid" , "arg": [ id , to ] , "_async": true } );
		let what = "backend/command";
		#[cfg( test )]
		let ( what , ask ) = if self.has_doubles.load( std::sync::atomic::Ordering::Relaxed ) {
			let own = to.file_name().and_then( |own| own.to_str() );
			( "operations/copyfile" , json!( { "srcFs": place , "srcRemote": id , "dstFs": to.parent() , "dstRemote": own , "_async": true } ) )
		} else {
			( what , ask )
		};
		let job = json!( { "jobid": call( &client , what , ask )?[ "jobid" ] } );
		let since = Instant::now();
		loop {
			let status = call( &client , "job/status" , job.clone() )?;
			if status[ "finished" ].as_bool() == Some( true ) {
				if status[ "success" ].as_bool() == Some( true ) {
					return Ok( () );
				}
				return Err( Failed { message: worded( &status.to_string() ) , is_missing: false }.into() );
			}
			let is_late = since.elapsed() > SEND_PATIENCE;
			if is_late || is_stopping() {
				let _ = call( &client , "job/stop" , job );
				return Err( if is_late { too_slow() } else { anyhow::anyhow!( "it was stopped" ) } );
			}
			std::thread::sleep( Duration::from_millis( 100 ) );
		}
	}

	/// Reads a file, all of it or what comes after its first bytes.
	pub fn open( &self , name: &str , path: &str , from: u64 ) -> Result<Reading> {
		self.open_part( name , path , from , None )
	}

	/// Reads a part of a file: from there on, that many bytes or the rest.
	pub fn open_part( &self , name: &str , path: &str , from: u64 , length: Option<u64> ) -> Result<Reading> {
		if name.starts_with( links::PREFIX ) {
			return self.links.open_part( name , path , from , length );
		}
		let ( client , root ) = self.ready( name )?;
		let full = join( &root , path );
		let place = format!( "[{name}:]/{full}" );
		let url = format!( "http://rclone/{}" , utf8_percent_encode( &place , IN_PATH ) );
		RUNTIME.block_on( async {
			let mut ask = client.get( url );
			let is_part = from > 0 || length.is_some();
			if is_part {
				let last = length.map( |length| ( from + length ).saturating_sub( 1 ).to_string() ).unwrap_or_default();
				ask = ask.header( "Range" , format!( "bytes={from}-{last}" ) );
			}
			let answer = tokio::time::timeout( ANSWER_PATIENCE , ask.send() ).await.map_err( |_| too_slow() )?.map_err( gone )?;
			let status = answer.status();
			if from > 0 && status == reqwest::StatusCode::OK {
				bail!( "the remote cannot go on in the middle of a file" );
			}
			if !status.is_success() {
				let is_missing = status == reqwest::StatusCode::NOT_FOUND;
				let message = if is_missing { "the file is not there any more".into() } else { worded( &answer.text().await.unwrap_or_default() ) };
				return Err( Failed { message , is_missing }.into() );
			}
			Ok( Reading::new( answer ) )
		})
	}
}

impl Drop for Remotes {
	fn drop( &mut self ) {
		self.stop();
	}
}

fn kept_there() -> anyhow::Error {
	conflict( "nothing can be deleted from a linked server" ).into()
}

fn gone( err: reqwest::Error ) -> anyhow::Error {
	unavailable( format!( "rclone does not answer: {}" , err.without_url() ) ).into()
}

/// What went wrong, out of the answer rclone gives.
fn worded( answer: &str ) -> String {
	let said = serde_json::from_str::<Value>( answer ).ok().and_then( |answer| answer[ "error" ].as_str().map( str::to_string ) );
	let said = said.unwrap_or_else( || answer.trim().to_string() );
	let short: String = said.trim_start_matches( "error in ListJSON: " ).chars().filter( |each| !each.is_control() ).take( 300 ).collect();
	if short.is_empty() { "the remote did not answer".into() } else { short }
}

fn too_slow() -> anyhow::Error {
	Failed { message: "the remote did not answer in time".into() , is_missing: false }.into()
}

fn unless_missing( answer: Result<Value> ) -> Result<()> {
	match answer {
		Err( err ) if !err.downcast_ref::<Failed>().is_some_and( |failed| failed.is_missing ) => Err( err ),
		_ => Ok( () ),
	}
}

/// As restic reads `-o`: a line of a CSV file, which can have more than one.
fn option( text: &str ) -> String {
	format!( "\"{}\"" , text.replace( '"' , "\"\"" ) )
}

/// As restic splits an option into arguments.
fn quoted( text: &str ) -> String {
	format!( "\"{}\"" , text.replace( '\\' , "\\\\" ).replace( '"' , "\\\"" ) )
}

fn call( client: &reqwest::Client , what: &str , ask: Value ) -> Result<Value> {
	call_for( client , what , ask , ANSWER_PATIENCE )
}

fn call_for( client: &reqwest::Client , what: &str , ask: Value , patience: Duration ) -> Result<Value> {
	let request = client
		.post( format!( "http://rclone/{what}" ) )
		.header( "Content-Type" , "application/json" )
		.body( ask.to_string() );
	RUNTIME.block_on( async {
		let whole = async {
			let answer = request.send().await.map_err( gone )?;
			let status = answer.status();
			Ok::<_ , anyhow::Error>( ( status , answer.text().await.map_err( gone )? ) )
		};
		let ( status , text ) = tokio::time::timeout( patience , whole ).await.map_err( |_| too_slow() )??;
		if !status.is_success() {
			let is_missing = status == reqwest::StatusCode::NOT_FOUND;
			return Err( Failed { message: worded( &text ) , is_missing }.into() );
		}
		Ok( serde_json::from_str( &text )? )
	})
}

/// An id as a remote says it, if it is one that can be put into the name of a
/// remote. That of a shortcut on Google Drive is after the one it leads to.
fn id( text: &str ) -> Option<String> {
	let id = text.split( '\t' ).next().unwrap_or_default();
	let is_plain = !id.is_empty() && id.chars().all( |each| each.is_ascii_alphanumeric() || matches!( each , '-' | '_' ) );
	is_plain.then( || id.to_string() )
}

fn entry( from: &Value ) -> Entry {
	Entry {
		name: from[ "Name" ].as_str().unwrap_or_default().to_string(),
		is_folder: from[ "IsDir" ].as_bool().unwrap_or( false ),
		size: from[ "Size" ].as_u64(),
		modified: from[ "ModTime" ].as_str().and_then( |text| text.parse().ok() ),
		id: from[ "ID" ].as_str().and_then( id ),
	}
}

/// Less than 1 KB a second, over more than five minutes of waiting. A server that
/// sends a byte now and then would hold up all that waits for it.
fn is_too_slow( got: u64 , waited: Duration ) -> bool {
	waited > Duration::from_secs( 300 ) && got < waited.as_secs() << 10
}

/// A file on its way here. It ends with an error if it was cut off.
pub struct Reading {
	answer: reqwest::Response,
	piece: Bytes,
	got: u64,
	/// How long it was waited for in all.
	waited: Duration,
}

impl Reading {
	pub fn new( answer: reqwest::Response ) -> Reading {
		Reading { answer , piece: Bytes::new() , got: 0 , waited: Duration::ZERO }
	}
}

impl Read for Reading {
	fn read( &mut self , into: &mut [ u8 ] ) -> io::Result<usize> {
		if into.is_empty() {
			return Ok( 0 );
		}
		if self.piece.is_empty() {
			let since = Instant::now();
			let next = RUNTIME.block_on( async { tokio::time::timeout( READ_PATIENCE , self.answer.chunk() ).await } );
			self.waited += since.elapsed();
			if is_too_slow( self.got , self.waited ) {
				return Err( io::Error::new( io::ErrorKind::TimedOut , "the remote sends too slowly" ) );
			}
			let next = next.map_err( |_| io::Error::new( io::ErrorKind::TimedOut , "the remote stopped sending" ) )?;
			match next.map_err( |err| io::Error::other( format!( "the file was cut off: {}" , err.without_url() ) ) )? {
				Some( piece ) => {
					self.got += piece.len() as u64;
					self.piece = piece;
				}
				None => return Ok( 0 ),
			}
		}
		let some = into.len().min( self.piece.len() );
		self.piece.copy_to_slice( &mut into[ ..some ] );
		Ok( some )
	}
}

/// The section of a Samba share. The host can have a port: `nas:4450`.
pub fn samba( name: &str , host: &str , user: &str , obscured: &str , domain: &str ) -> Section {
	let ( host , port ) = match host.rsplit_once( ':' ) {
		// More than one : is an address of IPv6.
		Some( ( name , port ) ) if !name.contains( ':' ) => ( name , port ),
		_ => ( host , "" ),
	};
	let settings = [ ( "type" , "smb" ) , ( "host" , host ) , ( "port" , port ) , ( "user" , user ) , ( "pass" , obscured ) , ( "domain" , domain ) ];
	let settings = settings.into_iter().filter( |( _ , value )| !value.is_empty() );
	Section { name: name.to_string() , settings: settings.map( |( key , value )| ( key.to_string() , value.to_string() ) ).collect() }
}

//! The Servers screen: linking this server with others of this app, and which
//! repos each of them may use. What they call is in `peer.rs`.

use macros::{ route , schema };
use serde_json::json;

use super::repos::scan;
use super::restic::library;
use crate::errors::{ Result , invalid_field , not_found };
use crate::http::Ctx;
use crate::links::{ Links , PREFIX };
use crate::logs::Kind;
use crate::models::links::{ self , Share };
use crate::restic::library::NewRepo;
use crate::time::Time;

fn links( c: &Ctx ) -> Result<&Links> {
	Ok( &library( c )?.remotes.links )
}

#[schema]
pub struct ServerChangedOut {
	pub ok: bool,
}

fn changed( c: &Ctx ) -> Result<ServerChangedOut> {
	c.app.servers_changed();
	Ok( ServerChangedOut { ok: true } )
}

/// A repo of this server that a linked one may use.
#[schema]
pub struct ServerShare {
	pub repo: String,
	/// It can add snapshots too. It can never change or delete any.
	pub can_add: bool,
}

/// A repo of a linked server that this one may use.
#[schema]
pub struct ServerOffer {
	/// Its name there.
	pub repo: String,
	pub can_add: bool,
	/// Its drive is connected there.
	pub connected: bool,
	/// The name it was added under here, if it was.
	pub added_as: Option<String>,
	pub total_bytes: Option<u64>,
	pub free_bytes: Option<u64>,
}

#[schema]
pub struct ServerRow {
	pub id: String,
	pub name: String,
	/// How it is reached now: lan, tailscale or public. Not set when it is not.
	pub through: Option<String>,
	pub address: String,
	/// Why it is not reached. Empty when it is, or was not tried yet.
	pub problem: String,
	/// When either of the two last heard from the other.
	pub last_seen: Option<Time>,
	pub shares: Vec<ServerShare>,
	pub offers: Vec<ServerOffer>,
}

#[schema]
pub struct ShareableRepo {
	pub repo: String,
	/// A linked server can be let add to it. Those listed in config.yaml are only read.
	pub can_add: bool,
}

#[schema]
pub struct ListServersOut {
	/// This server, as the others see it.
	pub name: String,
	/// The link port is open: docker.link_address is set.
	pub link_port: bool,
	/// Where the others reach that port.
	pub addresses: Vec<String>,
	/// The public address they reach this one at. Empty when it has none with HTTPS.
	pub url: String,
	pub servers: Vec<ServerRow>,
	/// The repos that can be shared.
	pub repos: Vec<ShareableRepo>,
}

/// The servers this one is linked with, how each is reached, and what they share.
#[route(
	"GET /api/owner/servers",
	summary = "The linked servers",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
)]
fn list_servers( c: &Ctx ) -> Result<ListServersOut> {
	let ( library , links ) = ( library( c )? , links( c )? );
	let own = links.reach()?;
	let repos = library.repos();
	let added_as = |server: &str , name: &str| {
		let place = format!( "{PREFIX}{server}" );
		let there = |repo: &&std::sync::Arc<crate::restic::library::Repo>| repo.far().is_some_and( |far| far.remote == place && far.folder == name );
		repos.iter().find( there ).map( |repo| repo.entry.name.clone() )
	};
	let rows = c.app.instances.control().store.read( links::list )?.into_iter().map( |link| {
		let status = links.status( &link.id );
		ServerRow {
			through: status.through.map( |through| through.name().to_string() ),
			address: status.address,
			problem: status.problem,
			last_seen: link.last_seen,
			shares: link.shares.into_iter().map( |share| ServerShare { repo: share.repo , can_add: share.can_add } ).collect(),
			offers: status
				.shared
				.into_iter()
				.map( |one| ServerOffer {
					added_as: added_as( &link.id , &one.repo ),
					repo: one.repo,
					can_add: one.can_add,
					connected: one.is_there,
					total_bytes: one.total_bytes,
					free_bytes: one.free_bytes,
				})
				.collect(),
			id: link.id,
			name: link.name,
		}
	});
	Ok( ListServersOut {
		name: own.name,
		link_port: links.is_listening(),
		addresses: own.addresses,
		url: own.url,
		servers: rows.collect(),
		repos: repos.iter().filter( |repo| !repo.is_linked() ).map( |repo| ShareableRepo { repo: repo.entry.name.clone() , can_add: repo.is_added() } ).collect(),
	})
}

#[schema]
pub struct ServerCodeOut {
	/// To paste on the other server. It works once.
	pub code: String,
	pub expires_at: Time,
}

/// Make a code that links one other server with this one, within 15 minutes.
#[route(
	"POST /api/owner/servers/code",
	summary = "Make a code to link a server",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 409 ],
)]
fn make_server_code( c: &Ctx ) -> Result<ServerCodeOut> {
	let ( code , expires_at ) = links( c )?.make_code()?;
	c.audit( Kind::Admin , "code to link a server made" , json!( {} ) );
	Ok( ServerCodeOut { code , expires_at } )
}

#[schema]
pub struct LinkServerIn {
	/// The code the other server made.
	#[field( min_length = 1 , max_length = 8000 , error = "code must be 1 to 8000 characters" )]
	pub code: String,
	/// An IP address of the other server that is tried first, with or without a port. It has to be the
	/// server of the code.
	#[field( default = "" , max_length = 100 , error = "address must be at most 100 characters" )]
	pub address: String,
}

/// Link this server with the one that made a code. Nothing is shared yet.
#[route(
	"POST /api/owner/servers/link",
	summary = "Link a server",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	status = 201,
	errors = [ 409 , 503 ],
)]
fn link_server( c: &Ctx , input: LinkServerIn ) -> Result<ServerChangedOut> {
	let link = links( c )?.join( &input.code , &input.address )?;
	c.audit( Kind::Admin , "server linked" , json!( { "server": link.name , "id": link.id } ) );
	changed( c )
}

#[schema]
pub struct FoundServer {
	pub address: String,
	/// What it says it is called. Only its code proves which server it is.
	pub name: String,
	pub linked: bool,
}

#[schema]
pub struct FindServersOut {
	pub servers: Vec<FoundServer>,
}

/// Look for other servers of this app on the local network. It takes a few seconds. Only those with an
/// open link port are found.
#[route(
	"POST /api/owner/servers/find",
	summary = "Find servers on the local network",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 409 ],
)]
fn find_servers( c: &Ctx ) -> Result<FindServersOut> {
	let found = links( c )?.find()?;
	let known = c.app.instances.control().store.read( links::list )?;
	let of = |one: crate::links::finder::Found| FoundServer { linked: known.iter().any( |link| link.id == one.id ) , address: one.address , name: one.name };
	Ok( FindServersOut { servers: found.into_iter().map( of ).collect() } )
}

#[schema]
pub struct NameServerIn {
	/// Empty for the name of the computer.
	#[field( max_length = 60 , error = "name must be at most 60 characters" )]
	pub name: String,
}

/// Change what other servers see this one as.
#[route(
	"POST /api/owner/servers/name",
	summary = "Name this server",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
)]
fn name_server( c: &Ctx , input: NameServerIn ) -> Result<ServerChangedOut> {
	links( c )?.own()?;
	c.app.instances.control().store.write( |tx| links::rename_own( tx , &input.name ) )?;
	links( c )?.greet_again();
	c.audit( Kind::Admin , "server named" , json!( { "name": input.name } ) );
	changed( c )
}

#[schema]
pub struct ServerIn {
	#[field( path )]
	pub id: String,
}

/// Look for the best way to a linked server now, and ask what it shares.
#[route(
	"POST /api/owner/servers/{id}/check",
	summary = "Try a linked server",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 ],
)]
fn check_server( c: &Ctx , input: ServerIn ) -> Result<ServerChangedOut> {
	let link = c.app.instances.control().store.read( |tx| links::get( tx , &input.id ) )?;
	// Why it does not answer shows in the list.
	let _ = links( c )?.connect( &link.id , Some( library( c )?.offers( &link.shares ) ) );
	let _ = c.app.jobs.run_now( crate::jobs::builtin::REMOTES );
	changed( c )
}

#[schema]
pub struct ShareWithServerIn {
	#[field( path )]
	pub id: String,
	/// The repos it may read.
	#[field( default = [] )]
	pub read: Vec<String>,
	/// The repos it may read and add snapshots to.
	#[field( default = [] )]
	pub add: Vec<String>,
}

/// Say which repos a linked server may use. It gets the password of each, which ending the share does
/// not take back. It can never change or delete what is in a repo.
#[route(
	"POST /api/owner/servers/{id}/shares",
	summary = "Share repos with a server",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 , 409 , 503 ],
)]
fn share_with_server( c: &Ctx , input: ShareWithServerIn ) -> Result<ServerChangedOut> {
	let library = library( c )?;
	let control = c.app.instances.control().store;
	let before = control.read( |tx| links::get( tx , &input.id ) )?;
	let mut shares: Vec<Share> = Vec::new();
	for ( name , can_add ) in input.add.iter().map( |name| ( name , true ) ).chain( input.read.iter().map( |name| ( name , false ) ) ) {
		if shares.iter().any( |share| share.repo == *name ) {
			return Err( invalid_field( "read" , format!( "{name} is there twice" ) ).into() );
		}
		// One that is shared already stays so while its drive is away.
		let known = before.shares.iter().find( |share| share.repo == *name && share.can_add == can_add ).cloned();
		shares.push( match library.share( name , can_add ) {
			Ok( share ) => share,
			Err( err ) => known.ok_or( err )?,
		});
	}
	control.write( |tx| links::set_shares( tx , &input.id , &shares ) )?;
	c.audit( Kind::Admin , "repos shared with a server" , json!( { "server": before.name , "read": input.read , "add": input.add } ) );
	// It hears of it at once if it answers, and within minutes if not.
	let app = c.app.clone();
	std::thread::spawn( move || {
		let _ = app.restic.remotes.links.connect( &input.id , Some( app.restic.offers( &shares ) ) );
		app.servers_changed();
	});
	changed( c )
}

/// End the link with a server. Neither can use the repos of the other through this app any more. A
/// password it got, and what it copied, stay with it.
#[route(
	"POST /api/owner/servers/{id}/delete",
	summary = "Unlink a server",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	errors = [ 404 ],
)]
fn unlink_server( c: &Ctx , input: ServerIn ) -> Result<ServerChangedOut> {
	let link = links( c )?.unlink( &input.id )?;
	c.audit( Kind::Admin , "server unlinked" , json!( { "server": link.name , "id": link.id } ) );
	changed( c )
}

#[schema]
pub struct AddServerRepoIn {
	#[field( path )]
	pub id: String,
	/// Its name on the other server.
	pub repo: String,
	/// What it is called here: 1 to 40 letters, digits, - or _. Empty for the same name.
	#[field( default = "" , max_length = 40 , error = "name must be 1 to 40 letters, digits, - or _, starting with a letter or digit" )]
	pub name: String,
}

/// Add a repo that a linked server shares to the repos of this one, to browse it and to copy, merge and
/// clone it. Its files stay there.
#[route(
	"POST /api/owner/servers/{id}/repos",
	summary = "Add a repo of a linked server",
	tag = "Backups",
	access = SESSION_ONLY,
	role = OWNER,
	status = 201,
	errors = [ 404 , 409 , 503 ],
)]
fn add_server_repo( c: &Ctx , input: AddServerRepoIn ) -> Result<ServerChangedOut> {
	let ( library , links ) = ( library( c )? , links( c )? );
	let place = format!( "{PREFIX}{}" , input.id );
	if links.shared( &place , &input.repo ).is_none() {
		return Err( not_found( "that server shares no repo of this name now" ).into() );
	}
	let password = links.password( &place , &input.repo ).map_err( crate::restic::far::worded )?;
	let name = if input.name.is_empty() { &input.repo } else { &input.name };
	let repo = library.add( &NewRepo { name , remote: &place , path: &input.repo , password: &password , view: "merged" , missing_files: "grey" } )?;
	c.audit( Kind::Admin , "repo of a linked server added" , json!( { "repo": name , "server": input.id , "there": input.repo } ) );
	c.app.repos_changed();
	scan( c , repo );
	changed( c )
}

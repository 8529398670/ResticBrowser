//! The link port: TLS, and nothing but what linked servers call. The web app
//! and its logins are not there.

use std::collections::HashMap;
use std::io;
use std::net::{ IpAddr , SocketAddr };
use std::pin::Pin;
use std::sync::{ Arc , Mutex };
use std::task::{ Context as Poller , Poll , ready };
use std::time::Duration;

use anyhow::Context;
use axum::body::Body;
use axum::extract::connect_info::Connected;
use axum::extract::{ ConnectInfo , Request };
use axum::response::{ IntoResponse , Response };
use axum::serve::IncomingStream;
use http_body_util::Limited;
use tokio::io::{ AsyncRead , AsyncWrite , ReadBuf };
use tokio::net::{ TcpListener , TcpStream };
use tokio::sync::{ Semaphore , mpsc , watch };
use tokio::task::JoinHandle;
use tokio::time::{ Instant , Sleep };
use tokio_rustls::TlsAcceptor;
use tokio_rustls::server::TlsStream;

use super::messages::{ APP , HELLO , Hello , LINK , PEER_HEADER };
use super::{ lock , tls };
use crate::app::App;
use crate::config::IN_CONTAINER;
use crate::errors::Result;
use crate::http::limits::{ self , Budget };
use crate::models::links;

/// For the greeting of TLS. One that takes longer is let go.
const HANDSHAKE: Duration = Duration::from_secs( 10 );
/// How many of them go on at once.
const MOST_HANDSHAKES: usize = 64;
/// How many connections there can be, and how many of them from one address.
const MOST_CONNECTIONS: usize = 256;
const MOST_FROM_ONE: usize = 32;
/// A connection on which nothing moves for this long is closed. Putting a large
/// file on a slow remote takes a while, and says nothing meanwhile.
const IDLE: Duration = Duration::from_secs( 15 * 60 );
/// For what a server sends to link itself, as nobody knows it yet.
const MOST_OF_A_JOIN: usize = 16 << 10;

/// The connections there are, by the address they come from.
#[derive( Default )]
struct Seats( Mutex<HashMap<IpAddr , usize>> );

impl Seats {
	fn take( self: &Arc<Self> , from: IpAddr ) -> Option<Seat> {
		let mut taken = lock( &self.0 );
		if taken.values().sum::<usize>() >= MOST_CONNECTIONS || taken.get( &from ).is_some_and( |own| *own >= MOST_FROM_ONE ) {
			return None;
		}
		*taken.entry( from ).or_default() += 1;
		Some( Seat { seats: self.clone() , from } )
	}
}

struct Seat {
	seats: Arc<Seats>,
	from: IpAddr,
}

impl Drop for Seat {
	fn drop( &mut self ) {
		let mut taken = lock( &self.seats.0 );
		if let Some( own ) = taken.get_mut( &self.from ) {
			*own -= 1;
			if *own == 0 {
				taken.remove( &self.from );
			}
		}
	}
}

/// A connection that keeps its seat until it ends, and ends when it is idle.
pub struct Connection {
	stream: TlsStream<TcpStream>,
	idle: Pin<Box<Sleep>>,
	_seat: Seat,
}

impl Connection {
	fn moved<T>( &mut self , step: Poll<io::Result<T>> , cx: &mut Poller<'_> ) -> Poll<io::Result<T>> {
		if step.is_ready() {
			self.idle.as_mut().reset( Instant::now() + IDLE );
			return step;
		}
		ready!( self.idle.as_mut().poll( cx ) );
		Poll::Ready( Err( io::ErrorKind::TimedOut.into() ) )
	}
}

impl AsyncRead for Connection {
	fn poll_read( mut self: Pin<&mut Self> , cx: &mut Poller<'_> , into: &mut ReadBuf<'_> ) -> Poll<io::Result<()>> {
		let step = Pin::new( &mut self.stream ).poll_read( cx , into );
		self.moved( step , cx )
	}
}

impl AsyncWrite for Connection {
	fn poll_write( mut self: Pin<&mut Self> , cx: &mut Poller<'_> , from: &[ u8 ] ) -> Poll<io::Result<usize>> {
		let step = Pin::new( &mut self.stream ).poll_write( cx , from );
		self.moved( step , cx )
	}

	fn poll_flush( mut self: Pin<&mut Self> , cx: &mut Poller<'_> ) -> Poll<io::Result<()>> {
		// There is nothing to flush most times, so it says nothing of the other side.
		Pin::new( &mut self.stream ).poll_flush( cx )
	}

	fn poll_shutdown( mut self: Pin<&mut Self> , cx: &mut Poller<'_> ) -> Poll<io::Result<()>> {
		let step = Pin::new( &mut self.stream ).poll_shutdown( cx );
		self.moved( step , cx )
	}
}

/// Connections that are past the greeting of TLS.
pub struct Encrypted {
	ready: mpsc::Receiver<( Connection , SocketAddr )>,
	address: SocketAddr,
	accepting: JoinHandle<()>,
}

impl Encrypted {
	pub fn new( listener: TcpListener , acceptor: TlsAcceptor ) -> std::io::Result<Encrypted> {
		let address = listener.local_addr()?;
		let ( sender , ready ) = mpsc::channel( MOST_HANDSHAKES );
		let accepting = tokio::spawn( async move {
			let ( greetings , seats ) = ( Arc::new( Semaphore::new( MOST_HANDSHAKES ) ) , Arc::new( Seats::default() ) );
			loop {
				let Ok( greeting ) = greetings.clone().acquire_owned().await else { return };
				let ( stream , peer ) = match listener.accept().await {
					Ok( accepted ) => accepted,
					Err( _ ) => {
						// Mostly there are too many open files for a moment.
						tokio::time::sleep( Duration::from_millis( 500 ) ).await;
						continue;
					}
				};
				let Some( seat ) = seats.take( peer.ip() ) else { continue };
				let ( acceptor , sender ) = ( acceptor.clone() , sender.clone() );
				tokio::spawn( async move {
					let _greeting = greeting;
					let _ = stream.set_nodelay( true );
					if let Ok( Ok( stream ) ) = tokio::time::timeout( HANDSHAKE , acceptor.accept( stream ) ).await {
						let connection = Connection { stream , idle: Box::pin( tokio::time::sleep( IDLE ) ) , _seat: seat };
						let _ = sender.send( ( connection , peer ) ).await;
					}
				});
			}
		});
		Ok( Encrypted { ready , address , accepting } )
	}
}

impl Drop for Encrypted {
	fn drop( &mut self ) {
		self.accepting.abort();
	}
}

impl axum::serve::Listener for Encrypted {
	type Io = Connection;
	type Addr = SocketAddr;

	async fn accept( &mut self ) -> ( Self::Io , Self::Addr ) {
		match self.ready.recv().await {
			Some( ready ) => ready,
			// Never, as the task that sends them ends with this.
			None => std::future::pending().await,
		}
	}

	fn local_addr( &self ) -> std::io::Result<SocketAddr> {
		Ok( self.address )
	}
}

#[derive( Clone , Copy )]
struct Peer( SocketAddr );

impl Connected<IncomingStream<'_ , Encrypted>> for Peer {
	fn connect_info( stream: IncomingStream<'_ , Encrypted> ) -> Peer {
		Peer( *stream.remote_addr() )
	}
}

/// Opens the link port, if it is on. It is served until `stopping` says so.
pub async fn open( app: &Arc<App> , mut stopping: watch::Receiver<bool> ) -> Result<Option<( SocketAddr , JoinHandle<()> )>> {
	let config = app.live.boot().clone();
	if config.docker.link_address.is_empty() {
		return Ok( None );
	}
	let host = if IN_CONTAINER { "0.0.0.0" } else { &config.docker.link_address };
	let address = SocketAddr::new( host.parse().context( "docker.link_address" )? , u16::try_from( config.docker.link_port ).context( "docker.link_port" )? );
	let own = app.restic.remotes.links.own()?;
	let listener = TcpListener::bind( address ).await.with_context( || format!( "listening on {address}" ) )?;
	let listener = Encrypted::new( listener , TlsAcceptor::from( tls::server( &own )? ) )?;
	let address = listener.address;
	let answers = {
		let app = app.clone();
		axum::Router::new().fallback( move |ConnectInfo( Peer( peer ) ): ConnectInfo<Peer> , request: Request| answer( app.clone() , peer , request ) )
	};
	let serving = axum::serve( listener , answers.into_make_service_with_connect_info::<Peer>() )
		.with_graceful_shutdown( async move {
			let _ = stopping.changed().await;
		})
		.into_future();
	let task = tokio::spawn( async move {
		if let Err( err ) = serving.await {
			eprintln!( "[links] the link port closed: {err}" );
		}
	});
	Ok( Some( ( address , task ) ) )
}

async fn answer( app: Arc<App> , peer: SocketAddr , mut request: Request ) -> Response {
	let path = limits::normalise( request.uri().path() );
	if path == HELLO {
		return hello( app , peer ).await;
	}
	if !path.starts_with( "/api/peer/" ) {
		return axum::http::StatusCode::NOT_FOUND.into_response();
	}
	// No proxy is in front of this port, and nobody is signed in on it.
	let headers = request.headers_mut();
	headers.remove( &app.config().server.proxy_header );
	headers.remove( axum::http::header::COOKIE );
	headers.remove( axum::http::header::AUTHORIZATION );
	// What a stranger sends is not read, but for the little it takes to link.
	if path == LINK {
		request = request.map( |body| Body::new( Limited::new( body , MOST_OF_A_JOIN ) ) );
	} else {
		let token = request.headers().get( PEER_HEADER ).and_then( |token| token.to_str().ok() ).unwrap_or_default().to_string();
		if !is_linked( &app , token ).await {
			*request.body_mut() = Body::empty();
		}
	}
	crate::http::handle( app , peer , request ).await
}

async fn is_linked( app: &Arc<App> , token: String ) -> bool {
	let store = app.instances.control().store;
	tokio::task::spawn_blocking( move || store.read( |tx| links::authenticate( tx , &token ) ).is_ok() ).await.unwrap_or( false )
}

async fn hello( app: Arc<App> , peer: SocketAddr ) -> Response {
	let server = &app.config().server;
	let window = Duration::from_secs( server.rate_limit_window_seconds.max( 0 ) as u64 );
	if app.visitors.take( ( Budget::General , limits::budget_key( peer.ip() ) ) , server.rate_limit_max , window ).is_err() {
		return axum::http::StatusCode::TOO_MANY_REQUESTS.into_response();
	}
	let reach = tokio::task::spawn_blocking( move || app.restic.remotes.links.reach() ).await;
	let Ok( Ok( reach ) ) = reach else { return axum::http::StatusCode::SERVICE_UNAVAILABLE.into_response() };
	let hello = Hello { app: APP.into() , id: reach.id , name: reach.name };
	let text = serde_json::to_string( &hello ).unwrap_or_default();
	( [ ( axum::http::header::CONTENT_TYPE , "application/json" ) ] , text ).into_response()
}

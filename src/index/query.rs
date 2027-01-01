//! Answers what a page asks, from the indexes of one repo or several at once.
//!
//! A page asks for a *shown* path. With `Paths::Backup` that starts at the
//! folder that was backed up, so repos made on different computers line up;
//! with `Paths::Full` it is the real path.

use std::cell::RefCell;
use std::collections::{ BTreeMap , BTreeSet , HashMap , HashSet };
use std::rc::Rc;
use std::sync::Arc;

use macros::schema;

use super::{ Child , Index , Kind , NEVER_CUT , Snapshot , Version , join , latest , split };
use crate::db::Tx;
use crate::errors::{ Result , not_found };
use crate::time::Time;

/// How many matches a search looks for.
pub const MOST_MATCHES: usize = 2000;
/// How many folders are looked into to see whether a gone folder only moved.
const LOOK_INTO: usize = 500;
const MOST_COPIES: usize = 200;

#[derive( Debug , Clone , Copy , PartialEq , Eq )]
pub enum View {
	Merged,
	Moved,
	Newest,
	Point,
}

#[derive( Debug , Clone , Copy , PartialEq , Eq )]
pub enum Paths {
	Full,
	Backup,
}

#[derive( Debug , Clone , Copy )]
pub struct Ask {
	pub view: View,
	pub paths: Paths,
	/// For `View::Point`: milliseconds since 1970.
	pub at: i64,
	pub hide_missing: bool,
}

/// One repo to look in.
#[derive( Clone )]
pub struct Source {
	pub name: String,
	pub index: Arc<Index>,
}

/// One file or folder.
#[schema]
pub struct Row {
	/// Where it is in the tree that was asked for.
	pub path: String,
	pub name: String,
	/// folder, file, link or other.
	pub kind: String,
	/// How many snapshots hold it.
	pub snapshots: u64,
	/// How many different contents it had.
	pub versions: u64,
	pub first_seen: Time,
	pub last_seen: Time,
	/// The newest version's own date.
	pub modified: Option<Time>,
	/// When the file was created. Only backups made on Windows have it.
	pub created: Option<Time>,
	/// The newest version's size in bytes. A folder's is the total of its files.
	pub size: u64,
	/// How many files a folder holds, in its newest version.
	pub files: Option<u64>,
	/// It is not in the latest snapshot of its files.
	pub missing: bool,
	/// The repos that hold it.
	pub repos: Vec<String>,
	/// How many other places it was at before, in the moved view.
	pub moved_from: u64,
	/// Where its newest version is, to download it.
	pub newest: Pick,
}

/// One version in one snapshot.
#[schema]
pub struct Pick {
	pub repo: String,
	/// The snapshot's id.
	pub snapshot: String,
	/// The real path in the snapshot.
	pub path: String,
}

#[schema]
pub struct VersionRow {
	pub repo: String,
	/// The real path it had.
	pub path: String,
	pub kind: String,
	pub size: u64,
	pub files: Option<u64>,
	pub modified: Option<Time>,
	/// When the file was created. Only backups made on Windows have it.
	pub created: Option<Time>,
	/// The ids of the snapshots that hold this version, oldest first.
	pub snapshots: Vec<String>,
	pub last_seen: Time,
	/// Versions with the same number have the same content.
	pub content: u64,
	/// The content could not be compared, because each repo cuts big files its own way: the size and
	/// the date are the same, so it is likely the same.
	pub likely: bool,
	/// Where a link points.
	pub target: Option<String>,
}

/// Another place with the same content.
#[schema]
pub struct Copy {
	pub repo: String,
	pub path: String,
	pub size: u64,
	/// It is in the latest snapshot there.
	pub current: bool,
	/// Only the name, the size and the date are the same.
	pub likely: bool,
}

#[schema]
pub struct Difference {
	pub path: String,
	pub name: String,
	pub kind: String,
	/// added, removed, changed, or likely_same when the repos cut the file differently and only its
	/// size and date could be compared.
	pub status: String,
	pub size_before: Option<u64>,
	pub size_after: Option<u64>,
	pub modified_before: Option<Time>,
	pub modified_after: Option<Time>,
	/// Where it is in the first snapshot, to download it.
	pub before: Option<Pick>,
	/// Where it is in the second snapshot, to download it.
	pub after: Option<Pick>,
}

pub fn time_of( ms: i64 ) -> Time {
	Time::from( jiff::Timestamp::from_millisecond( ms ).unwrap_or( jiff::Timestamp::UNIX_EPOCH ) )
}

fn kind_name( kind: Kind ) -> &'static str {
	match kind {
		Kind::Folder => "folder",
		Kind::File => "file",
		Kind::Link => "link",
		Kind::Other => "other",
	}
}

/// One repo in a fixed moment, seen through a view.
struct Eye<'a> {
	name: &'a str,
	index: &'a Index,
	tx: &'a Tx<'a>,
	/// The snapshots the view shows, by number.
	shown: HashMap<u32 , Snapshot>,
	/// The ones a file has to be in not to be missing.
	current: HashSet<u32>,
	/// The backed-up folders of the shown snapshots.
	tops: BTreeSet<String>,
	/// Folders already read: a search asks for one many times.
	read: RefCell<HashMap<String , Rc<Vec<Child>>>>,
}

/// A version somewhere, as a view shows it.
#[derive( Clone )]
struct State {
	eye: usize,
	path: String,
	version: Version,
	/// When it was last seen.
	last: i64,
	first: i64,
}

impl Eye<'_> {
	fn folder( &self , path: &str ) -> Result<Rc<Vec<Child>>> {
		if let Some( known ) = self.read.borrow().get( path ) {
			return Ok( known.clone() );
		}
		let mut children = self.index.folder( self.tx , path )?;
		for child in &mut children {
			for version in &mut child.versions {
				version.runs.keep( |number| self.shown.contains_key( &number ) );
			}
			child.versions.retain( |version| !version.runs.is_empty() );
		}
		children.retain( |child| !child.versions.is_empty() );
		let children = Rc::new( children );
		self.read.borrow_mut().insert( path.to_string() , children.clone() );
		Ok( children )
	}

	fn at( &self , path: &str , is_folder: bool ) -> Result<Option<Child>> {
		let Some( ( folder , name ) ) = split( path ) else { return Ok( None ) };
		let children = self.folder( folder )?;
		Ok( children.iter().find( |child| child.name == name && child.is_folder() == is_folder ).cloned() )
	}

	fn is_current( &self , child: &Child ) -> bool {
		child.versions.iter().any( |version| self.holds_current( version ) )
	}

	fn holds_current( &self , version: &Version ) -> bool {
		version.runs.iter().any( |number| self.current.contains( &number ) )
	}

	/// The real paths a shown path stands for here.
	fn real( &self , shown: &str , paths: Paths ) -> Vec<String> {
		if paths == Paths::Full {
			return vec![ shown.to_string() ];
		}
		let rest = shown.trim_start_matches( '/' );
		let ( first , below ) = match rest.split_once( '/' ) {
			Some( ( first , below ) ) => ( first , Some( below ) ),
			None => ( rest , None ),
		};
		self.tops
			.iter()
			.filter_map( |top| match split( top ) {
				None => Some( shown.to_string() ),
				Some( ( _ , name ) ) if name == first => {
					Some( below.map_or_else( || top.clone() , |below| join( top , below ) ) )
				}
				Some( _ ) => None,
			})
			.collect()
	}

	/// The path a real one is shown at.
	fn shown_at( &self , real: &str , paths: Paths ) -> Option<String> {
		if paths == Paths::Full {
			return Some( real.to_string() );
		}
		let top = self
			.tops
			.iter()
			.filter( |top| {
				top.as_str() == "/" || real == *top
					|| real.strip_prefix( top.as_str() ).is_some_and( |rest| rest.starts_with( '/' ) )
			})
			.max_by_key( |top| top.len() )?;
		let Some( ( _ , name ) ) = split( top ) else { return Some( real.to_string() ) };
		Some( format!( "/{name}{}" , &real[ top.len().. ] ) )
	}

	/// The children of a shown folder, each with its real path.
	fn inside( &self , shown: &str , paths: Paths ) -> Result<Vec<( String , Child )>> {
		let mut found = Vec::new();
		if paths == Paths::Backup && shown == "/" {
			for top in &self.tops {
				if top == "/" {
					let children = self.folder( "/" )?;
					found.extend( children.iter().map( |child| ( join( "/" , &child.name ) , child.clone() ) ) );
				} else {
					for is_folder in [ true , false ] {
						found.extend( self.at( top , is_folder )?.map( |child| ( top.clone() , child ) ) );
					}
				}
			}
			return Ok( found );
		}
		for folder in self.real( shown , paths ) {
			let children = self.folder( &folder )?;
			found.extend( children.iter().map( |child| ( join( &folder , &child.name ) , child.clone() ) ) );
		}
		Ok( found )
	}

	/// Whether everything in a gone folder is somewhere else now.
	fn only_moved( &self , path: &str , left: &mut usize ) -> Result<bool> {
		if *left == 0 {
			return Ok( false );
		}
		*left -= 1;
		for child in self.folder( path )?.iter() {
			let own = join( path , &child.name );
			let moved = if child.is_folder() {
				self.only_moved( &own , left )?
			} else {
				self.index.moved( self.tx , &own )?.is_some_and( |moved| moved.to.is_some() )
			};
			if !moved {
				return Ok( false );
			}
		}
		Ok( true )
	}

	fn states( &self , eye: usize , path: &str , child: &Child ) -> Vec<State> {
		child
			.versions
			.iter()
			.filter_map( |version| {
				let times = || version.runs.iter().filter_map( |number| self.shown.get( &number ) );
				Some( State {
					eye,
					path: path.to_string(),
					version: version.clone(),
					first: times().map( |snapshot| snapshot.time ).min()?,
					last: times().map( |snapshot| snapshot.time ).max()?,
				})
			})
			.collect()
	}

	/// The last snapshot that holds a version.
	fn last_holding( &self , version: &Version ) -> Option<&Snapshot> {
		version
			.runs
			.iter()
			.filter_map( |number| self.shown.get( &number ) )
			.max_by_key( |snapshot| ( snapshot.time , snapshot.number ) )
	}
}

/// The backed-up folders, without those inside another one: they show there.
fn outermost<'a>( paths: impl Iterator<Item = &'a String> ) -> BTreeSet<String> {
	let all: BTreeSet<String> = paths
		.filter( |path| path.starts_with( '/' ) )
		.map( |path| if path.len() > 1 { path.trim_end_matches( '/' ).to_string() } else { path.clone() } )
		.collect();
	let is_inside = |path: &str| {
		path != "/"
			&& path.match_indices( '/' ).any( |( end , _ )| all.contains( if end == 0 { "/" } else { &path[ ..end ] } ) )
	};
	all.iter().filter( |path| !is_inside( path ) ).cloned().collect()
}

/// Runs `work` with every source open at one moment.
fn look<R>(
	sources: &[ Source ],
	choose: &dyn Fn( usize , &[ Snapshot ] ) -> ( Vec<u32> , Vec<u32> ),
	work: &mut dyn FnMut( &[ Eye ] ) -> Result<R>,
) -> Result<R> {
	fn open<'a , R>(
		sources: &'a [ Source ],
		eyes: Vec<Eye<'a>>,
		choose: &dyn Fn( usize , &[ Snapshot ] ) -> ( Vec<u32> , Vec<u32> ),
		work: &mut dyn FnMut( &[ Eye ] ) -> Result<R>,
	) -> Result<R> {
		let at = eyes.len();
		let Some( source ) = sources.get( at ) else { return work( &eyes ) };
		source.index.store.read( |tx| {
			let snapshots = source.index.snapshots( tx )?;
			let ( shown , current ) = choose( at , &snapshots );
			let shown: HashMap<u32 , Snapshot> = snapshots
				.into_iter()
				.filter( |snapshot| snapshot.ready && shown.contains( &snapshot.number ) )
				.map( |snapshot| ( snapshot.number , snapshot ) )
				.collect();
			let tops = outermost( shown.values().flat_map( |snapshot| snapshot.tops.iter().flatten() ) );
			let mut more: Vec<Eye> = Vec::with_capacity( at + 1 );
			more.extend( eyes );
			more.push( Eye {
				name: &source.name,
				index: &source.index,
				tx,
				shown,
				current: current.into_iter().collect(),
				tops,
				read: RefCell::default(),
			});
			open( sources , more , choose , work )
		})
	}
	open( sources , Vec::new() , choose , work )
}

fn see<R>(
	sources: &[ Source ],
	ask: &Ask,
	mut work: impl FnMut( &[ Eye ] ) -> Result<R>,
) -> Result<R> {
	let choose = |_: usize , snapshots: &[ Snapshot ]| {
		let at = if ask.view == View::Point { ask.at } else { i64::MAX };
		let current = latest( snapshots , at );
		if ask.view == View::Point {
			( current.clone() , current )
		} else {
			( snapshots.iter().map( |snapshot| snapshot.number ).collect() , current )
		}
	};
	look( sources , &choose , &mut work )
}

#[derive( PartialEq )]
enum Match {
	Same,
	Likely,
	Different,
}

fn compare( a: &State , b: &State ) -> Match {
	let ( one , other ) = ( &a.version , &b.version );
	if one.kind != other.kind || one.size != other.size || one.target != other.target {
		return Match::Different;
	}
	if one.content == other.content {
		return Match::Same;
	}
	let seconds = |version: &Version| version.modified.map( |ms| ms.div_euclid( 1000 ) );
	let looks_same = match one.kind {
		Kind::Folder => one.look.is_some() && one.look == other.look,
		_ => one.size >= NEVER_CUT && one.modified.is_some() && seconds( one ) == seconds( other ),
	};
	if a.eye != b.eye && looks_same { Match::Likely } else { Match::Different }
}

/// Numbers the contents of `states`, and marks the ones only likely the same.
fn number_contents( states: &[ State ] ) -> Vec<( u64 , bool )> {
	let mut firsts: Vec<usize> = Vec::new();
	states
		.iter()
		.enumerate()
		.map( |( at , state )| {
			let find = |wanted: Match| firsts.iter().position( |first| compare( &states[ *first ] , state ) == wanted );
			if let Some( same ) = find( Match::Same ) {
				return ( same as u64 , false );
			}
			if let Some( likely ) = find( Match::Likely ) {
				return ( likely as u64 , true );
			}
			firsts.push( at );
			( firsts.len() as u64 - 1 , false )
		})
		.collect()
}

fn newest( states: &[ State ] ) -> Option<&State> {
	states.iter().max_by_key( |state| ( state.last , state.version.modified ) )
}

/// The newest version's creation date, or that of the last one that has any.
fn created( states: &[ State ] , newest: &State ) -> Option<i64> {
	newest.version.created.or_else( || {
		let dated = states.iter().filter( |state| state.version.created.is_some() );
		dated.max_by_key( |state| ( state.last , state.version.modified ) )?.version.created
	})
}

fn pick( eyes: &[ Eye ] , state: &State ) -> Pick {
	let eye = &eyes[ state.eye ];
	Pick {
		repo: eye.name.to_string(),
		snapshot: eye.last_holding( &state.version ).map( |snapshot| snapshot.id.clone() ).unwrap_or_default(),
		path: state.path.clone(),
	}
}

/// Everything that goes into one row.
#[derive( Default )]
struct Gathered {
	states: Vec<State>,
	moved_from: u64,
}

/// Adds one repo's file or folder to its row, the way the view wants it.
fn gather( eyes: &[ Eye ] , at: usize , ask: &Ask , path: &str , child: &Child , into: &mut Gathered ) -> Result<()> {
	let eye = &eyes[ at ];
	if ask.view == View::Moved {
		if child.is_folder() {
			if !eye.is_current( child ) && eye.only_moved( path , &mut LOOK_INTO.clone() )? {
				return Ok( () );
			}
		} else if let Some( moved ) = eye.index.moved( eye.tx , path )? {
			if moved.to.is_some() {
				return Ok( () );
			}
			for from in &moved.from {
				if let Some( before ) = eye.at( from , false )? {
					into.states.extend( eye.states( at , from , &before ) );
					into.moved_from += 1;
				}
			}
		}
	}
	into.states.extend( eye.states( at , path , child ) );
	Ok( () )
}

fn row( eyes: &[ Eye ] , path: String , name: String , gathered: Gathered ) -> Option<Row> {
	let Gathered { states , moved_from } = gathered;
	let newest = newest( &states )?;
	let mut held: HashSet<( usize , u32 )> = HashSet::new();
	for state in &states {
		held.extend( state.version.runs.iter().map( |number| ( state.eye , number ) ) );
	}
	let contents = number_contents( &states );
	let repos: BTreeSet<usize> = states.iter().map( |state| state.eye ).collect();
	Some( Row {
		path,
		name,
		kind: kind_name( newest.version.kind ).into(),
		snapshots: held.len() as u64,
		versions: contents.iter().map( |( number , _ )| number ).collect::<HashSet<_>>().len() as u64,
		first_seen: time_of( states.iter().map( |state| state.first ).min()? ),
		last_seen: time_of( newest.last ),
		modified: newest.version.modified.map( time_of ),
		created: created( &states , newest ).map( time_of ),
		size: newest.version.size,
		files: newest.version.files,
		missing: !states.iter().any( |state| eyes[ state.eye ].holds_current( &state.version ) ),
		repos: repos.into_iter().map( |eye| eyes[ eye ].name.to_string() ).collect(),
		moved_from,
		newest: pick( eyes , newest ),
	})
}

/// What a shown folder holds.
pub fn tree( sources: &[ Source ] , ask: &Ask , folder: &str ) -> Result<Vec<Row>> {
	see( sources , ask , |eyes| {
		let mut rows: BTreeMap<( String , bool ) , Gathered> = BTreeMap::new();
		for ( at , eye ) in eyes.iter().enumerate() {
			for ( path , child ) in eye.inside( folder , ask.paths )? {
				let key = ( child.name.clone() , child.is_folder() );
				gather( eyes , at , ask , &path , &child , rows.entry( key ).or_default() )?;
			}
		}
		let rows = rows.into_iter().filter_map( |( ( name , _ ) , gathered )| {
			row( eyes , join( folder , &name ) , name , gathered )
		});
		Ok( rows.filter( |row| !( ask.hide_missing && row.missing ) ).collect() )
	})
}

/// Rows whose name has every word of `words`, by path. A word with a `/` in it
/// is looked for in the whole path. The answer also says whether there may be
/// more.
pub fn search( sources: &[ Source ] , ask: &Ask , words: &str ) -> Result<( Vec<Row> , bool )> {
	let words: Vec<String> = words.split_whitespace().map( str::to_lowercase ).collect();
	if words.is_empty() {
		return Ok( ( Vec::new() , false ) );
	}
	see( sources , ask , |eyes| {
		let mut rows: BTreeMap<( String , bool ) , Gathered> = BTreeMap::new();
		let mut more = false;
		for ( at , eye ) in eyes.iter().enumerate() {
			let mut failure = None;
			eye.index.each_name( eye.tx , |found| {
				let path = found.path.to_lowercase();
				let name = split( &path ).map_or( "" , |( _ , name )| name );
				if !words.iter().all( |word| if word.contains( '/' ) { path.contains( word ) } else { name.contains( word ) } ) {
					return true;
				}
				let mut add = || -> Result<()> {
					let Some( child ) = eye.at( &found.path , found.is_folder )? else { return Ok( () ) };
					// Above the backed-up folder there is nothing to show.
					let Some( shown ) = eye.shown_at( &found.path , ask.paths ) else { return Ok( () ) };
					if ask.hide_missing && !eye.is_current( &child ) && sources.len() == 1 {
						return Ok( () );
					}
					let mut gathered = Gathered::default();
					gather( eyes , at , ask , &found.path , &child , &mut gathered )?;
					if !gathered.states.is_empty() {
						let own = rows.entry( ( shown , found.is_folder ) ).or_default();
						own.states.extend( gathered.states );
						own.moved_from += gathered.moved_from;
					}
					Ok( () )
				};
				if let Err( err ) = add() {
					failure = Some( err );
					return false;
				}
				more = rows.len() >= MOST_MATCHES;
				!more
			})?;
			if let Some( err ) = failure {
				return Err( err );
			}
		}
		let rows = std::mem::take( &mut rows ).into_iter().filter_map( |( ( path , _ ) , gathered )| {
			let name = split( &path ).map_or( "" , |( _ , name )| name ).to_string();
			row( eyes , path , name , gathered )
		});
		Ok( ( rows.filter( |row| !( ask.hide_missing && row.missing ) ).collect() , more ) )
	})
}

pub struct Versions {
	pub versions: Vec<VersionRow>,
	pub moved_from: Vec<String>,
	pub moved_to: Option<String>,
}

/// Every version of what is at a shown path, newest first.
pub fn versions( sources: &[ Source ] , ask: &Ask , path: &str , is_folder: bool ) -> Result<Versions> {
	see( sources , ask , |eyes| {
		let mut gathered = Gathered::default();
		let mut moved_from = Vec::new();
		let mut moved_to = None;
		for ( at , eye ) in eyes.iter().enumerate() {
			for real in eye.real( path , ask.paths ) {
				let Some( child ) = eye.at( &real , is_folder )? else { continue };
				gather( eyes , at , ask , &real , &child , &mut gathered )?;
				if !is_folder && let Some( moved ) = eye.index.moved( eye.tx , &real )? {
					moved_from.extend( moved.from );
					moved_to = moved_to.or( moved.to );
				}
			}
		}
		let mut states = std::mem::take( &mut gathered.states );
		if states.is_empty() {
			return Err( not_found( "nothing is at this path in these snapshots" ).into() );
		}
		states.sort_by_key( |state| std::cmp::Reverse( ( state.last , state.version.modified ) ) );
		let contents = number_contents( &states );
		let versions = states
			.iter()
			.zip( contents )
			.map( |( state , ( content , likely ) )| {
				let eye = &eyes[ state.eye ];
				let mut held: Vec<&Snapshot> =
					state.version.runs.iter().filter_map( |number| eye.shown.get( &number ) ).collect();
				held.sort_by_key( |snapshot| ( snapshot.time , snapshot.number ) );
				VersionRow {
					repo: eye.name.to_string(),
					path: state.path.clone(),
					kind: kind_name( state.version.kind ).into(),
					size: state.version.size,
					files: state.version.files,
					modified: state.version.modified.map( time_of ),
					created: state.version.created.map( time_of ),
					snapshots: held.into_iter().map( |snapshot| snapshot.id.clone() ).collect(),
					last_seen: time_of( state.last ),
					content,
					likely,
					target: state.version.target.clone(),
				}
			})
			.collect();
		Ok( Versions { versions , moved_from: std::mem::take( &mut moved_from ) , moved_to: moved_to.take() } )
	})
}

/// The other places, in any of the repos, that have what one version holds.
pub fn copies( sources: &[ Source ] , of: &Located , repo: &str ) -> Result<Vec<Copy>> {
	let ask = Ask { view: View::Merged , paths: Paths::Full , at: 0 , hide_missing: false };
	let Some( content ) = of.version.content.clone().filter( |_| of.version.kind == Kind::File ) else {
		return Ok( Vec::new() );
	};
	let name = split( &of.path ).map_or( "" , |( _ , name )| name );
	see( sources , &ask , |eyes| {
		let mut found: Vec<Copy> = Vec::new();
		for eye in eyes {
			let is_own = |path: &str| eye.name == repo && path == of.path;
			let mut exact = HashSet::new();
			for place in eye.index.places( eye.tx , &content )? {
				let is_shown = place.runs.iter().any( |number| eye.shown.contains_key( &number ) );
				if !is_shown || is_own( &place.path ) || found.len() >= MOST_COPIES {
					continue;
				}
				exact.insert( place.path.clone() );
				found.push( Copy {
					repo: eye.name.to_string(),
					current: place.runs.iter().any( |number| eye.current.contains( &number ) ),
					path: place.path,
					size: place.size,
					likely: false,
				});
			}
			if eye.name == repo || of.version.size < NEVER_CUT {
				continue;
			}
			let mut candidates = Vec::new();
			eye.index.each_name( eye.tx , |row| {
				let same_name = split( &row.path ).is_some_and( |( _ , other )| other == name );
				if !row.is_folder && same_name && !exact.contains( &row.path ) {
					candidates.push( row.path );
				}
				candidates.len() < MOST_COPIES
			})?;
			for path in candidates {
				let Some( child ) = eye.at( &path , false )? else { continue };
				let seconds = |version: &Version| version.modified.map( |ms| ms.div_euclid( 1000 ) );
				let like = |version: &&Version| {
					version.size == of.version.size && seconds( version ) == seconds( &of.version )
				};
				if let Some( version ) = child.versions.iter().find( like ) && found.len() < MOST_COPIES {
					let current = eye.holds_current( version );
					found.push( Copy { repo: eye.name.to_string() , path , size: version.size , current , likely: true } );
				}
			}
		}
		Ok( found )
	})
}

/// What is at a real path in one snapshot.
pub struct Located {
	pub path: String,
	pub version: Version,
	pub snapshot: Snapshot,
}

/// Finds a snapshot by its id, or by the start of it.
pub fn snapshot( index: &Index , id: &str ) -> Result<Snapshot> {
	let found = index.store.read( |tx| index.snapshots( tx ) )?;
	let mut found = found.into_iter().filter( |snapshot| snapshot.ready && snapshot.id.starts_with( id ) );
	match ( found.next() , found.next() ) {
		( Some( only ) , None ) if id.len() >= 8 => Ok( only ),
		_ => Err( not_found( "no such snapshot" ).into() ),
	}
}

pub fn locate( index: &Index , id: &str , path: &str ) -> Result<Located> {
	let snapshot = snapshot( index , id )?;
	let version = index.store.read( |tx| {
		let children = index.at( tx , path )?;
		Ok( children
			.into_iter()
			.flat_map( |child| child.versions )
			.find( |version| version.runs.iter().any( |number| number == snapshot.number ) ) )
	})?;
	let version = version.ok_or_else( || not_found( "nothing is at this path in this snapshot" ) )?;
	Ok( Located { path: path.to_string() , version , snapshot } )
}

/// The id of a latest snapshot that has a file at this real path.
pub fn current_holder( index: &Index , path: &str ) -> Result<Option<String>> {
	index.store.read( |tx| {
		let snapshots = index.snapshots( tx )?;
		let current = latest( &snapshots , i64::MAX );
		let held: HashSet<u32> = index
			.at( tx , path )?
			.iter()
			.flat_map( |child| &child.versions )
			.flat_map( |version| version.runs.iter() )
			.collect();
		let holder = snapshots.iter().rev().find( |one| current.contains( &one.number ) && held.contains( &one.number ) );
		Ok( holder.map( |snapshot| snapshot.id.clone() ) )
	})
}

/// What differs in one shown folder between two snapshots, which may be of two
/// repos. A folder is changed when anything below it is.
pub fn differences( before: ( &Source , u32 ) , after: ( &Source , u32 ) , paths: Paths , folder: &str ) -> Result<Vec<Difference>> {
	// Each side is one snapshot of its own repo. For one repo both sides look
	// at the same place, so "another repo" is asked of the names.
	let sources = [ before.0.clone() , after.0.clone() ];
	let numbers = [ before.1 , after.1 ];
	let one_repo = before.0.name == after.0.name;
	let choose = |at: usize , _: &[ Snapshot ]| ( vec![ numbers[ at ] ] , vec![ numbers[ at ] ] );
	look( &sources , &choose , &mut |eyes| {
		let mut sides: BTreeMap<( String , bool ) , [ Vec<State>; 2 ]> = BTreeMap::new();
		for ( at , eye ) in eyes.iter().enumerate() {
			for ( path , child ) in eye.inside( folder , paths )? {
				let key = ( child.name.clone() , child.is_folder() );
				sides.entry( key ).or_default()[ at ].extend( eye.states( at , &path , &child ) );
			}
		}
		let mut found = Vec::new();
		for ( ( name , is_folder ) , [ old , new ] ) in sides {
			let status = match ( old.first() , new.first() ) {
				( Some( old ) , Some( new ) ) => match compare( old , new ) {
					Match::Same => continue,
					Match::Likely if !one_repo => "likely_same",
					_ => "changed",
				},
				( None , Some( _ ) ) => "added",
				( Some( _ ) , None ) => "removed",
				( None , None ) => continue,
			};
			let either = old.first().or( new.first() );
			found.push( Difference {
				path: join( folder , &name ),
				kind: if is_folder { "folder" } else { either.map_or( "file" , |state| kind_name( state.version.kind ) ) }.into(),
				name,
				status: status.into(),
				size_before: old.first().map( |state| state.version.size ),
				size_after: new.first().map( |state| state.version.size ),
				modified_before: old.first().and_then( |state| state.version.modified ).map( time_of ),
				modified_after: new.first().and_then( |state| state.version.modified ).map( time_of ),
				before: old.first().map( |state| pick( eyes , state ) ),
				after: new.first().map( |state| pick( eyes , state ) ),
			});
		}
		Ok( found )
	})
}

#[cfg( test )]
mod tests {
	use super::*;

	#[test]
	fn a_folder_inside_another_backed_up_one_is_not_a_top() {
		let tops = |paths: &[ &str ]| {
			let paths: Vec<String> = paths.iter().map( |path| path.to_string() ).collect();
			outermost( paths.iter() ).into_iter().collect::<Vec<_>>()
		};
		assert_eq!( tops( &[ "/a/b" , "/a/bc" , "/a/b/c/" , "/d/" , "relative" ] ) , [ "/a/b" , "/a/bc" , "/d" ] );
		assert_eq!( tops( &[ "/a/b" , "/" , "/d" ] ) , [ "/" ] );
	}
}

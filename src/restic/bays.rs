//! The bays of a USB drive enclosure, by the serial number of the USB bridge
//! that is built into each. Linux tells it all without any rights: `/sys` has
//! the bridges and the drives behind them, `/run/udev/data` the names.

use std::collections::{ BTreeMap , HashSet };
use std::fs;
use std::path::{ Path , PathBuf };
use std::sync::Mutex;
use std::sync::mpsc;
use std::time::Duration;

use serde::{ Deserialize , Serialize };

use super::places;
use crate::time::Time;

const SYSTEM: &str = "/sys";
const UDEV: &str = "/run/udev/data";
/// How long a drive may take to list its top folder.
const ANSWER: Duration = Duration::from_secs( 3 );
const SEEN_EVERY: i64 = 60 * 60;

/// What is known of drive models: kind, and how they record. udev does not tell.
const MODELS: &[ ( &str , &str , &str ) ] = &[
	( "ST8000NM0065" , "server" , "CMR" ),
	( "HUH721212AL4200" , "server" , "CMR" ),
	( "ST8000DM004" , "desktop" , "SMR" ),
	( "WD2002FYPS" , "server" , "CMR" ),
];

/// One entry of `restic.bays`.
#[derive( Debug , Clone , PartialEq , Deserialize )]
#[serde( deny_unknown_fields )]
pub struct BayEntry {
	#[serde( deserialize_with = "number" )]
	pub number: u32,
	/// The serial number of the bay's USB bridge.
	pub bridge: String,
}

/// The config hands every value of a list entry over as text.
fn number<'de , D: serde::Deserializer<'de>>( from: D ) -> Result<u32 , D::Error> {
	String::deserialize( from )?.trim().parse().map_err( serde::de::Error::custom )
}

/// Reads every entry, or answers everything that is wrong with them.
pub fn read( entries: &[ String ] ) -> Result<Vec<BayEntry> , Vec<String>> {
	let mut bays = Vec::new();
	let mut problems = Vec::new();
	let ( mut numbers , mut bridges ) = ( HashSet::new() , HashSet::new() );
	for ( at , text ) in entries.iter().enumerate() {
		let place = at + 1;
		let Ok( bay ) = serde_json::from_str::<BayEntry>( text ) else {
			problems.push( format!( "entry {place} needs number, a whole number, and bridge, a text in quotes, and nothing else" ) );
			continue;
		};
		if !( 1..=99 ).contains( &bay.number ) || !numbers.insert( bay.number ) {
			problems.push( format!( "entry {place}: number must be 1 to 99 and used once" ) );
		}
		if bay.bridge.trim().is_empty() || !bridges.insert( bay.bridge.clone() ) {
			problems.push( format!( "entry {place}: bridge must not be empty and is used once" ) );
		}
		bays.push( bay );
	}
	if problems.is_empty() { Ok( bays ) } else { Err( problems ) }
}

#[derive( Debug , Clone , Copy , PartialEq , Eq )]
pub enum Status {
	/// Its bridge is not there: the enclosure is off or the bay dropped out.
	Offline,
	Empty,
	/// There is a drive, but it is in no slot.
	NotMounted,
	/// It is in a slot, and its folder cannot be read.
	NotAnswering,
	Ok,
}

impl Status {
	pub fn name( self ) -> &'static str {
		match self {
			Status::Offline => "offline",
			Status::Empty => "empty",
			Status::NotMounted => "not_mounted",
			Status::NotAnswering => "not_answering",
			Status::Ok => "ok",
		}
	}
}

#[derive( Debug , Clone , Default , PartialEq , Eq , Serialize , Deserialize )]
pub struct BayDrive {
	pub model: String,
	pub serial: String,
	pub bytes: u64,
}

#[derive( Debug , Clone , PartialEq )]
pub struct Bay {
	pub number: u32,
	pub status: Status,
	/// Megabits a second.
	pub usb_speed: Option<u64>,
	pub drive: Option<BayDrive>,
	/// Turns a minute.
	pub rpm: Option<u64>,
	/// server or desktop. Empty is not known.
	pub kind: &'static str,
	/// CMR or SMR. Empty is not known.
	pub recording: &'static str,
	pub slots: Vec<u32>,
	pub last_seen: Option<LastSeen>,
}

#[derive( Debug , Clone , PartialEq , Serialize , Deserialize )]
pub struct LastSeen {
	pub drive: BayDrive,
	pub at: Time,
}

/// The bays, and the last drive seen in each.
pub struct Bays {
	entries: Vec<BayEntry>,
	file: PathBuf,
	seen: Mutex<Option<BTreeMap<u32 , LastSeen>>>,
	/// Slots that were asked and have not answered yet: they are not asked again.
	asked: std::sync::Arc<Mutex<HashSet<PathBuf>>>,
}

impl Bays {
	pub fn new( entries: Vec<BayEntry> , file: PathBuf ) -> Bays {
		Bays { entries , file , seen: Mutex::default() , asked: std::sync::Arc::default() }
	}

	/// What is in each bay now. `slots` is the slots folder.
	pub fn look( &self , slots: Option<&Path> ) -> Vec<Bay> {
		if self.entries.is_empty() {
			return Vec::new();
		}
		let mounts = slots.map( places::slot_mounts ).unwrap_or_default();
		let mut bays = look( &self.entries , Path::new( SYSTEM ) , Path::new( UDEV ) , &mounts );
		for bay in bays.iter_mut().filter( |bay| bay.status == Status::Ok ) {
			let answers = bay.slots.iter().all( |slot| slots.is_none_or( |slots| self.answers( &slots.join( slot.to_string() ) ) ) );
			if !answers {
				bay.status = Status::NotAnswering;
			}
		}
		self.remember( &mut bays );
		bays
	}

	/// Whether a folder can be read. A drive that hangs never answers, so it is
	/// asked on a thread of its own.
	fn answers( &self , folder: &Path ) -> bool {
		if !super::library::lock( &self.asked ).insert( folder.to_path_buf() ) {
			return false;
		}
		let ( tell , told ) = mpsc::channel();
		let ( asked , folder ) = ( self.asked.clone() , folder.to_path_buf() );
		std::thread::spawn( move || {
			let fine = fs::read_dir( &folder ).is_ok_and( |mut all| all.next().is_none_or( |first| first.is_ok() ) );
			super::library::lock( &asked ).remove( &folder );
			let _ = tell.send( fine );
		});
		told.recv_timeout( ANSWER ).unwrap_or( false )
	}

	fn remember( &self , bays: &mut [ Bay ] ) {
		let mut seen = super::library::lock( &self.seen );
		let seen = seen.get_or_insert_with( || {
			fs::read( &self.file ).ok().and_then( |text| serde_json::from_slice( &text ).ok() ).unwrap_or_default()
		});
		if note( seen , bays , Time::now() ) {
			let text = serde_json::to_vec( seen ).unwrap_or_default();
			let fresh = self.file.with_extension( "tmp" );
			let _ = self.file.parent().map( fs::create_dir_all );
			if let Err( err ) = fs::write( &fresh , text ).and_then( |()| fs::rename( &fresh , &self.file ) ) {
				eprintln!( "[restic] the drives last seen in the bays were not kept: {err}" );
			}
		}
	}
}

/// Notes the drives that are there, and tells each bay what it had last.
/// Answers whether that is worth keeping.
fn note( seen: &mut BTreeMap<u32 , LastSeen> , bays: &mut [ Bay ] , now: Time ) -> bool {
	let mut changed = false;
	for bay in bays {
		if let Some( drive ) = &bay.drive {
			let is_known = seen.get( &bay.number ).is_some_and( |last| last.drive == *drive && now.seconds_since( last.at ) < SEEN_EVERY );
			if !is_known {
				seen.insert( bay.number , LastSeen { drive: drive.clone() , at: now } );
				changed = true;
			}
		}
		bay.last_seen = seen.get( &bay.number ).cloned();
	}
	changed
}

fn text( file: PathBuf ) -> Option<String> {
	Some( fs::read_to_string( file ).ok()?.trim().to_string() )
}

fn inside( folder: &Path ) -> Vec<PathBuf> {
	let mut all: Vec<PathBuf> = fs::read_dir( folder ).into_iter().flatten().flatten().map( |one| one.path() ).collect();
	all.sort();
	all
}

/// `mounts` has the number of each device in a slot, such as `8:17`, and the slot.
fn look( entries: &[ BayEntry ] , system: &Path , udev: &Path , mounts: &[ ( String , u32 ) ] ) -> Vec<Bay> {
	let bridges: Vec<( String , PathBuf )> = inside( &system.join( "bus/usb/devices" ) )
		.into_iter()
		.filter_map( |device| Some( ( text( device.join( "serial" ) )? , fs::canonicalize( &device ).ok()? ) ) )
		.collect();
	let disks: Vec<PathBuf> = inside( &system.join( "class/block" ) )
		.into_iter()
		.filter_map( |disk| fs::canonicalize( disk ).ok() )
		.filter( |disk| !disk.join( "partition" ).exists() )
		.collect();
	entries
		.iter()
		.map( |entry| {
			let mut bay = Bay {
				number: entry.number,
				status: Status::Offline,
				usb_speed: None,
				drive: None,
				rpm: None,
				kind: "",
				recording: "",
				slots: Vec::new(),
				last_seen: None,
			};
			let Some( ( _ , bridge ) ) = bridges.iter().find( |( serial , _ )| *serial == entry.bridge ) else { return bay };
			bay.status = Status::Empty;
			bay.usb_speed = text( bridge.join( "speed" ) ).and_then( |speed| speed.parse().ok() );
			let Some( disk ) = disks.iter().find( |disk| disk.starts_with( bridge ) ) else { return bay };
			// Always in units of 512 bytes, whatever the drive's own are.
			let bytes = text( disk.join( "size" ) ).and_then( |size| size.parse::<u64>().ok() ).unwrap_or( 0 ) * 512;
			if bytes == 0 {
				return bay;
			}
			let number = text( disk.join( "dev" ) ).unwrap_or_default();
			let names = fs::read_to_string( udev.join( format!( "b{number}" ) ) ).unwrap_or_default();
			let model = places::named( &names , "ID_MODEL" ).replace( '_' , " " );
			if let Some( ( _ , kind , recording ) ) = MODELS.iter().find( |( known , .. )| model.contains( known ) ) {
				( bay.kind , bay.recording ) = ( kind , recording );
			}
			bay.rpm = places::named( &names , "ID_ATA_ROTATION_RATE_RPM" ).parse().ok().filter( |rpm| *rpm > 0 );
			bay.drive = Some( BayDrive { model , serial: places::named( &names , "ID_SERIAL_SHORT" ) , bytes } );
			let mut numbers = vec![ number ];
			numbers.extend( inside( disk ).into_iter().filter( |part| part.join( "partition" ).exists() ).filter_map( |part| text( part.join( "dev" ) ) ) );
			bay.slots = mounts.iter().filter( |( device , _ )| numbers.contains( device ) ).map( |( _ , slot )| *slot ).collect();
			bay.slots.sort_unstable();
			bay.slots.dedup();
			bay.status = if bay.slots.is_empty() { Status::NotMounted } else { Status::Ok };
			bay
		})
		.collect()
}

#[cfg( test )]
mod tests {
	use super::*;

	fn write( file: PathBuf , text: &str ) {
		fs::create_dir_all( file.parent().unwrap() ).unwrap();
		fs::write( file , text ).unwrap();
	}

	#[cfg( unix )]
	fn link( from: &Path , to: &Path ) {
		fs::create_dir_all( to.parent().unwrap() ).unwrap();
		std::os::unix::fs::symlink( from , to ).unwrap();
	}

	/// Bay 1 is mounted, bay 2 is not, bay 3 has no drive and bay 4 is gone.
	#[cfg( unix )]
	#[test]
	fn each_bay_is_found_by_its_bridge() {
		let folder = tempfile::tempdir().unwrap();
		let ( system , udev ) = ( folder.path().join( "sys" ) , folder.path().join( "udev" ) );
		for ( at , size , number ) in [ ( 1 , "16" , "8:16" ) , ( 2 , "16" , "8:32" ) , ( 3 , "0" , "8:48" ) ] {
			let device = system.join( format!( "devices/usb2/2-{at}" ) );
			write( device.join( "serial" ) , &format!( "BRIDGE{at}\n" ) );
			write( device.join( "speed" ) , "5000\n" );
			link( &device , &system.join( format!( "bus/usb/devices/2-{at}" ) ) );
			let disk = device.join( format!( "host/block/sd{at}" ) );
			write( disk.join( "size" ) , size );
			write( disk.join( "dev" ) , number );
			let part = disk.join( format!( "sd{at}1" ) );
			write( part.join( "partition" ) , "1" );
			write( part.join( "dev" ) , &number.replace( '6' , "7" ) );
			link( &disk , &system.join( format!( "class/block/sd{at}" ) ) );
			link( &part , &system.join( format!( "class/block/sd{at}1" ) ) );
		}
		write( udev.join( "b8:16" ) , "E:ID_MODEL=ST8000DM004-TEST\nE:ID_SERIAL_SHORT=TEST1\nE:ID_ATA_ROTATION_RATE_RPM=5425\n" );
		let entries: Vec<BayEntry> = ( 1..=4 ).map( |number| BayEntry { number , bridge: format!( "BRIDGE{number}" ) } ).collect();
		let mut bays = look( &entries , &system , &udev , &[ ( "8:17".into() , 5 ) ] );
		let statuses: Vec<Status> = bays.iter().map( |bay| bay.status ).collect();
		assert_eq!( statuses , [ Status::Ok , Status::NotMounted , Status::Empty , Status::Offline ] );
		let first = &bays[ 0 ];
		assert_eq!( ( first.usb_speed , first.rpm , first.kind , first.recording ) , ( Some( 5000 ) , Some( 5425 ) , "desktop" , "SMR" ) );
		assert_eq!( first.slots , [ 5 ] );
		assert_eq!( first.drive , Some( BayDrive { model: "ST8000DM004-TEST".into() , serial: "TEST1".into() , bytes: 8192 } ) );
		assert_eq!( ( bays[ 1 ].kind , bays[ 3 ].usb_speed ) , ( "" , None ) );

		// A drive that is gone is still known, and the same one is not noted again at once.
		let mut seen = BTreeMap::new();
		let now = Time::now();
		assert!( note( &mut seen , &mut bays , now ) );
		assert!( !note( &mut seen , &mut bays , now ) );
		bays.iter_mut().for_each( |bay| bay.drive = None );
		assert!( !note( &mut seen , &mut bays , now.plus_days( 1 ) ) );
		assert_eq!( bays[ 0 ].last_seen.as_ref().unwrap().at , now );
	}

	#[test]
	fn a_folder_that_cannot_be_read_does_not_answer() {
		let folder = tempfile::tempdir().unwrap();
		let bays = Bays::new( Vec::new() , folder.path().join( "bays.json" ) );
		assert!( bays.answers( folder.path() ) );
		assert!( !bays.answers( &folder.path().join( "gone" ) ) );
	}

	#[test]
	fn entries_are_checked() {
		let read = |all: &[ &str ]| read( &all.iter().map( |one| one.to_string() ).collect::<Vec<_>>() );
		assert_eq!( read( &[ r#"{"number":"1","bridge":"A"}"# ] ).unwrap() , [ BayEntry { number: 1 , bridge: "A".into() } ] );
		assert!( read( &[ r#"{"number":"1","bridge":"A"}"# , r#"{"number":"1","bridge":"B"}"# ] ).unwrap_err()[ 0 ].contains( "used once" ) );
		assert!( read( &[ r#"{"number":"1","bridge":"A"}"# , r#"{"number":"2","bridge":"A"}"# ] ).is_err() );
		assert!( read( &[ r#"{"number":"one","bridge":"A"}"# ] ).is_err() );
		assert!( read( &[ r#"{"number":"1"}"# ] ).is_err() );
		assert!( read( &[ r#"{"number":"1","bridge":""}"# ] ).is_err() );
	}

	#[test]
	fn entries_are_read_as_they_are_written_in_the_config() {
		let decoded = crate::config::decode( "restic:\n  bays:\n    - number: 1\n      bridge: \"0123\"\n" ).unwrap();
		assert_eq!( super::read( &decoded.config.restic.bays ).unwrap() , [ BayEntry { number: 1 , bridge: "0123".into() } ] );
	}
}

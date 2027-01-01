//! Which drive a folder is on, in the words the owner knows it by: its label,
//! its model and how it is connected. Linux tells it all without any rights:
//! `/proc/self/mountinfo` has the mounts, `/run/udev/data` the names, and
//! `/sys` the way to the drive. Elsewhere only the folder is known.

use std::fs;
use std::path::{ Path , PathBuf };

use serde::{ Deserialize , Serialize };

const MOUNTS: &str = "/proc/self/mountinfo";
/// docker/run.sh mounts it read-only.
const UDEV: &str = "/run/udev/data";
const SYSTEM: &str = "/sys";

/// What is known of the drive a folder is on. Empty means not known.
#[derive( Debug , Clone , Default , PartialEq , Eq , Serialize , Deserialize )]
#[serde( default )]
pub struct Drive {
	/// The partition: `/dev/sdb2`.
	pub device: String,
	pub label: String,
	pub model: String,
	/// usb, nvme, sata, sd or virtual.
	pub connection: String,
	pub filesystem: String,
	pub uuid: String,
}

/// Where a copy of a repo is.
#[derive( Debug , Clone , Default , PartialEq , Eq , Serialize , Deserialize )]
#[serde( default )]
pub struct Place {
	/// The remote it is on. Empty for a drive in a slot.
	pub remote: String,
	/// Below the slots folder: `1/backups/photos`. On a remote, the folder there.
	pub path: String,
	/// Its path on the drive itself, which stays when the drive goes to another
	/// slot. Only known on Linux.
	pub inside: String,
	pub drive: Drive,
}

impl Place {
	/// Below `slots`, whether something is there or not.
	pub fn at( slots: &Path , path: &str ) -> Place {
		let folder = slots.join( path );
		let mount = fs::read_to_string( MOUNTS ).ok().and_then( |all| mount_of( &all , &folder ) );
		let inside = mount.as_ref().and_then( |mount| inside( mount , &folder ) ).unwrap_or_default();
		Place { remote: String::new() , path: path.to_string() , inside , drive: mount.as_ref().map( drive ).unwrap_or_default() }
	}

	/// On a remote.
	pub fn far( remote: &str , path: &str ) -> Place {
		Place { remote: remote.to_string() , path: path.to_string() , ..Place::default() }
	}

	/// The same place on the same drive, whatever slot that is in.
	pub fn is( &self , other: &Place ) -> bool {
		if !self.remote.is_empty() || !other.remote.is_empty() {
			return self.remote == other.remote && self.path == other.path;
		}
		if self.is_known() && other.is_known() {
			return self.drive.uuid == other.drive.uuid && self.inside == other.inside;
		}
		self.path == other.path
	}

	/// The drive can be told from any other.
	pub fn is_known( &self ) -> bool {
		!self.drive.uuid.is_empty() && !self.inside.is_empty()
	}
}

/// The number of the device in each slot, such as `8:17`, and the slot.
pub( super ) fn slot_mounts( slots: &Path ) -> Vec<( String , u32 )> {
	let all = fs::read_to_string( MOUNTS ).unwrap_or_default();
	all.lines()
		.filter_map( parse )
		.filter_map( |mount| Some( ( mount.number , mount.at.strip_prefix( slots ).ok()?.to_str()?.parse().ok()? ) ) )
		.collect()
}

fn inside( mount: &Mount , folder: &Path ) -> Option<String> {
	Some( mount.top.join( folder.strip_prefix( &mount.at ).ok()? ).to_string_lossy().trim_end_matches( '/' ).to_string() + "/" )
}

/// One line of mountinfo.
#[derive( Debug , Clone , PartialEq , Eq )]
struct Mount {
	/// `8:18`
	number: String,
	/// The folder of the file system that is mounted: `/` for all of it.
	top: PathBuf,
	at: PathBuf,
	filesystem: String,
	device: String,
}

/// mountinfo writes a space as `\040`.
fn plain( text: &str ) -> String {
	let mut out = Vec::new();
	let mut rest = text.as_bytes();
	while let Some( ( first , after ) ) = rest.split_first() {
		let code = ( *first == b'\\' ).then( || after.get( ..3 ) ).flatten();
		let code = code.and_then( |code| std::str::from_utf8( code ).ok() ).and_then( |code| u8::from_str_radix( code , 8 ).ok() );
		match code {
			Some( byte ) => {
				out.push( byte );
				rest = &after[ 3.. ];
			}
			None => {
				out.push( *first );
				rest = after;
			}
		}
	}
	String::from_utf8_lossy( &out ).into_owned()
}

fn parse( line: &str ) -> Option<Mount> {
	let ( own , system ) = line.split_once( " - " )?;
	let own: Vec<&str> = own.split( ' ' ).collect();
	let mut system = system.split( ' ' );
	Some( Mount {
		number: own.get( 2 )?.to_string(),
		top: plain( own.get( 3 )? ).into(),
		at: plain( own.get( 4 )? ).into(),
		filesystem: system.next()?.to_string(),
		device: plain( system.next()? ),
	})
}

/// The mount a folder is in. Of two at one place, the later one hides the other.
fn mount_of( mountinfo: &str , folder: &Path ) -> Option<Mount> {
	mountinfo
		.lines()
		.filter_map( parse )
		.filter( |mount| folder.starts_with( &mount.at ) )
		.reduce( |best , mount| if mount.at.as_os_str().len() >= best.at.as_os_str().len() { mount } else { best } )
}

/// udev keeps what is not plain in a name as `\x20`.
pub( super ) fn named( udev: &str , key: &str ) -> String {
	let start = format!( "E:{key}=" );
	let value = udev.lines().find_map( |line| line.strip_prefix( &start ) ).unwrap_or_default();
	value.replace( "\\x20" , " " ).trim().to_string()
}

/// udev's own ID_BUS says ata for a USB drive that speaks ATA inside, so the
/// way to the device is what tells.
fn connection( way: &str ) -> &'static str {
	let kinds = [ ( "/usb" , "usb" ) , ( "/nvme" , "nvme" ) , ( "/ata" , "sata" ) , ( "/mmc" , "sd" ) , ( "/virtio" , "virtual" ) ];
	kinds.into_iter().find( |( part , _ )| way.contains( part ) ).map_or( "" , |( _ , name )| name )
}

/// The drive of a folder as it is now.
pub fn drive_of( folder: &Path ) -> Option<Drive> {
	Some( drive( &mount_of( &fs::read_to_string( MOUNTS ).ok()? , folder )? ) )
}

fn drive( mount: &Mount ) -> Drive {
	let udev = fs::read_to_string( format!( "{UDEV}/b{}" , mount.number ) ).unwrap_or_default();
	let way = fs::canonicalize( format!( "{SYSTEM}/dev/block/{}" , mount.number ) ).unwrap_or_default();
	describe( mount , &udev , &way.to_string_lossy() )
}

fn describe( mount: &Mount , udev: &str , way: &str ) -> Drive {
	let label = named( udev , "ID_FS_LABEL" );
	Drive {
		// Something like overlay is no device.
		device: if mount.device.starts_with( '/' ) { mount.device.clone() } else { String::new() },
		label: if label.is_empty() { named( udev , "ID_PART_ENTRY_NAME" ) } else { label },
		model: named( udev , "ID_MODEL" ).replace( '_' , " " ),
		connection: connection( way ).into(),
		filesystem: mount.filesystem.clone(),
		uuid: named( udev , "ID_FS_UUID" ),
	}
}

/// Where a slot's folder is on the host. docker/lib.sh notes it when a slot
/// holds a folder of a drive and not the drive itself. `slots` is that
/// setting's folder on the host, `seen` the same folder as this process has it.
pub fn on_host( slots: &str , seen: &Path , slot: &str ) -> String {
	let usual = format!( "{}/{slot}" , slots.trim_end_matches( '/' ) );
	let Ok( noted ) = fs::read_to_string( seen.join( format!( ".source-{slot}" ) ) ) else { return usual };
	let noted = noted.trim_end_matches( '\n' );
	let mount = fs::read_to_string( MOUNTS ).ok().and_then( |all| mount_of( &all , &seen.join( slot ) ) );
	// The note may be of what was in the slot before.
	match mount {
		Some( mount ) if noted.starts_with( '/' ) && is_note_of( noted , &mount.top ) => noted.to_string(),
		_ => usual,
	}
}

fn is_note_of( noted: &str , top: &Path ) -> bool {
	top != Path::new( "/" ) && top.file_name().is_some() && Path::new( noted ).file_name() == top.file_name()
}

#[cfg( test )]
mod tests {
	use super::*;

	const MOUNTINFO: &str = "\
5700 5600 0:120 / / ro,relatime master:900 - overlay overlay ro,lowerdir=/x
5798 5733 8:2 /home/me/restic-slots /slots ro,relatime master:1 - ext4 /dev/sda2 rw
5832 5798 8:18 / /slots/1 ro,nosuid,nodev,noexec,relatime master:614 - exfat /dev/sdb2 ro,uid=1000
4957 5798 259:1 /restic-clients /slots/2 rw,noatime master:136 - ext4 /dev/nvme0n1p1 rw
4958 5798 8:33 /My\\040Files /slots/10 rw - ext4 /dev/sdc1 rw
";
	const USB: &str = "\
S:disk/by-uuid/681A-9FFC
E:ID_BUS=ata
E:ID_MODEL=ST8000DM004-2U9188
E:ID_FS_LABEL=81
E:ID_FS_UUID=681A-9FFC
E:ID_FS_TYPE=exfat
";
	const USB_WAY: &str = "/sys/devices/pci0000:00/0000:00:14.0/usb2/2-9/2-9:1.0/host5/target5:0:0/5:0:0:0/block/sdb/sdb2";

	#[test]
	fn a_folder_is_on_the_innermost_mount() {
		let device = |folder: &str| mount_of( MOUNTINFO , Path::new( folder ) ).unwrap().device;
		assert_eq!( device( "/slots/1/RESTIC/School" ) , "/dev/sdb2" );
		assert_eq!( device( "/slots/2" ) , "/dev/nvme0n1p1" );
		assert_eq!( device( "/slots/3" ) , "/dev/sda2" );
		// Slot 10 is not in slot 1.
		assert_eq!( device( "/slots/10" ) , "/dev/sdc1" );
		assert_eq!( mount_of( MOUNTINFO , Path::new( "/slots/10" ) ).unwrap().top , Path::new( "/My Files" ) );
		assert_eq!( mount_of( "nonsense\n\n" , Path::new( "/slots/1" ) ) , None );
	}

	#[test]
	fn a_later_mount_hides_the_one_before() {
		let both = format!( "{MOUNTINFO}6000 5798 8:49 / /slots/1 rw - ext4 /dev/sdd1 rw\n" );
		assert_eq!( mount_of( &both , Path::new( "/slots/1" ) ).unwrap().device , "/dev/sdd1" );
	}

	#[test]
	fn a_usb_drive_is_not_taken_for_an_internal_one() {
		let mount = mount_of( MOUNTINFO , Path::new( "/slots/1" ) ).unwrap();
		let drive = describe( &mount , USB , USB_WAY );
		assert_eq!( drive , Drive {
			device: "/dev/sdb2".into(),
			label: "81".into(),
			model: "ST8000DM004-2U9188".into(),
			connection: "usb".into(),
			filesystem: "exfat".into(),
			uuid: "681A-9FFC".into(),
		});
		// Without the names of udev, the rest still shows.
		let bare = describe( &mount , "" , "" );
		assert_eq!( ( bare.device.as_str() , bare.label.as_str() , bare.connection.as_str() ) , ( "/dev/sdb2" , "" , "" ) );
	}

	#[test]
	fn the_way_tells_the_connection() {
		assert_eq!( connection( "/sys/devices/pci0000:00/0000:00:1b.0/0000:01:00.0/nvme/nvme0/nvme0n1/nvme0n1p1" ) , "nvme" );
		assert_eq!( connection( "/sys/devices/pci0000:00/0000:00:17.0/ata1/host0/target0:0:0/0:0:0:0/block/sda/sda2" ) , "sata" );
		assert_eq!( connection( "" ) , "" );
	}

	#[test]
	fn a_place_is_known_in_any_slot() {
		let place = |path: &str , uuid: &str| {
			let folder = Path::new( "/slots" ).join( path );
			let mount = mount_of( MOUNTINFO , &folder ).unwrap();
			let drive = Drive { uuid: uuid.into() , ..Drive::default() };
			Place { path: path.into() , inside: inside( &mount , &folder ).unwrap() , drive , ..Place::default() }
		};
		assert_eq!( place( "1/RESTIC/School" , "" ).inside , "/RESTIC/School/" );
		assert_eq!( place( "2/x" , "" ).inside , "/restic-clients/x/" );
		assert_eq!( place( "2" , "" ).inside , "/restic-clients/" );
		assert_eq!( place( "1" , "" ).inside , "/" );
		let moved = Place { path: "7/RESTIC/School".into() , ..place( "1/RESTIC/School" , "a" ) };
		assert!( moved.is( &place( "1/RESTIC/School" , "a" ) ) );
		// Another drive in the same slot, or another folder of the same one.
		assert!( !place( "1/x" , "a" ).is( &place( "1/x" , "b" ) ) );
		assert!( !place( "1/x" , "a" ).is( &place( "1/a/x" , "a" ) ) );
		// With no drive known, the path has to do.
		assert!( place( "1/x" , "" ).is( &place( "1/x" , "a" ) ) );
	}

	#[test]
	fn an_old_note_is_not_believed() {
		assert!( is_note_of( "/mnt/storage/restic-clients" , Path::new( "/restic-clients" ) ) );
		assert!( !is_note_of( "/mnt/storage/restic-clients" , Path::new( "/" ) ) );
		assert!( !is_note_of( "/mnt/storage/restic-clients" , Path::new( "/other" ) ) );
		let folder = tempfile::tempdir().unwrap();
		assert_eq!( on_host( "~/restic-slots/" , folder.path() , "2" ) , "~/restic-slots/2" );
	}
}

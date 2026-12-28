//! The drives of this computer. Each has an id that stays the same wherever
//! it is mounted, so a backup finds its drive again, and never takes another
//! one for it.

use std::path::{ Path , PathBuf };

use wire::{ Drive , Listing , Task };

/// How many folders one look answers.
const MOST_FOLDERS: usize = 1000;

/// Why a task cannot run now.
#[derive( Debug , PartialEq )]
pub struct Missing;

/// Where a task's folder is now.
pub fn find( task: &Task , drives: &[ Drive ] ) -> Result<PathBuf , Missing> {
	let folder = if task.drive.is_empty() {
		// A network folder that is not mounted leaves an empty one in its place,
		// on a drive that does have an id.
		let is_mounted = wire::place( drives , &task.path ).is_some_and( |( drive , _ )| drive.id.is_empty() );
		if !is_mounted {
			return Err( Missing );
		}
		PathBuf::from( &task.path )
	} else {
		let drive = drives.iter().find( |drive| drive.id == task.drive ).ok_or( Missing )?;
		Path::new( &drive.path ).join( &task.below )
	};
	if folder.is_dir() { Ok( folder ) } else { Err( Missing ) }
}

/// The folders in a folder, for someone who picks one.
pub fn look( path: &str ) -> Listing {
	let entries = match std::fs::read_dir( path ) {
		Ok( entries ) => entries,
		Err( err ) => return Listing { problem: explain( &err ) , ..Listing::default() },
	};
	let mut folders: Vec<String> = entries
		.flatten()
		.filter( |entry| entry.file_type().is_ok_and( |kind| kind.is_dir() ) )
		.filter_map( |entry| entry.file_name().into_string().ok() )
		.filter( |name| !is_junk( name ) )
		.collect();
	folders.sort_by_key( |name| ( name.starts_with( '.' ) , name.to_lowercase() ) );
	let cut = folders.len() > MOST_FOLDERS;
	folders.truncate( MOST_FOLDERS );
	Listing { folders , cut , problem: String::new() }
}

fn explain( err: &std::io::Error ) -> String {
	// macOS's own guard answers EPERM. An ordinary refusal is EACCES.
	if cfg!( target_os = "macos" ) && err.raw_os_error() == Some( 1 ) {
		return PRIVACY.to_string();
	}
	err.to_string()
}

pub const PRIVACY: &str = "macOS does not let restic-client read this. On that Mac, open System Settings, \
	Privacy & Security, Full Disk Access, and switch restic-client on.";

/// What systems keep on drives for themselves. It is never backed up.
pub const JUNK: &[ &str ] = &[
	"$RECYCLE.BIN",
	"System Volume Information",
	".Trashes",
	".Spotlight-V100",
	".fseventsd",
	".TemporaryItems",
	".DocumentRevisions-V100",
	".DS_Store",
	"Thumbs.db",
	"desktop.ini",
];

fn is_junk( name: &str ) -> bool {
	JUNK.iter().any( |junk| junk.eq_ignore_ascii_case( name ) )
}

/// Without an id of its own a drive goes by its size, which another at the
/// same place seldom shares.
fn by_size( total_bytes: u64 ) -> String {
	if total_bytes == 0 { String::new() } else { format!( "size-{total_bytes}" ) }
}

#[cfg( unix )]
fn space( path: &Path ) -> ( u64 , u64 ) {
	use std::os::unix::ffi::OsStrExt;

	let Ok( path ) = std::ffi::CString::new( path.as_os_str().as_bytes() ) else { return ( 0 , 0 ) };
	let mut stats = std::mem::MaybeUninit::<libc::statvfs>::uninit();
	// SAFETY: `path` ends in a NUL and `stats` is a writable statvfs, which the
	// call fills in when it answers 0.
	if unsafe { libc::statvfs( path.as_ptr() , stats.as_mut_ptr() ) } != 0 {
		return ( 0 , 0 );
	}
	// SAFETY: an answer of 0 means it was filled in.
	let stats = unsafe { stats.assume_init() };
	#[allow( clippy::unnecessary_cast )]
	let ( unit , free , total ) = ( stats.f_frsize as u64 , stats.f_bavail as u64 , stats.f_blocks as u64 );
	( free * unit , total * unit )
}

#[cfg( target_os = "macos" )]
pub use macos::Drives;
#[cfg( all( unix , not( target_os = "macos" ) ) )]
pub use linux::Drives;
#[cfg( windows )]
pub use windows::Drives;

#[cfg( target_os = "macos" )]
mod macos {
	use std::collections::HashMap;
	use std::os::unix::fs::MetadataExt;

	use super::*;

	/// Asking diskutil takes a moment, so each mount is asked about once.
	#[derive( Default )]
	pub struct Drives {
		known: HashMap<( PathBuf , u64 ) , String>,
	}

	impl Drives {
		pub fn list( &mut self ) -> Vec<Drive> {
			let mut mounts = vec![ PathBuf::from( "/" ) ];
			for entry in std::fs::read_dir( "/Volumes" ).into_iter().flatten().flatten() {
				// The start volume is there as a link.
				if entry.file_type().is_ok_and( |kind| kind.is_dir() ) {
					mounts.push( entry.path() );
				}
			}
			let top = Path::new( "/Volumes" ).metadata().map_or( 0 , |facts| facts.dev() );
			let ( mut known , mut drives ) = ( HashMap::new() , Vec::new() );
			for path in mounts {
				let Ok( facts ) = path.metadata() else { continue };
				let is_start = path == Path::new( "/" );
				// A folder somebody left in /Volumes is no drive.
				if !is_start && facts.dev() == top {
					continue;
				}
				let ( free_bytes , total_bytes ) = space( &path );
				// Upgrades of macOS replace the volume at /, and keep this one.
				let own = Path::new( "/System/Volumes/Data" );
				let key = ( path.clone() , facts.dev() );
				let id = self.known.get( &key ).cloned().unwrap_or_else( || id_of( if is_start { own } else { &path } , total_bytes ) );
				known.insert( key , id.clone() );
				let name = if is_start {
					"This computer".to_string()
				} else {
					path.file_name().unwrap_or_default().to_string_lossy().into_owned()
				};
				drives.push( Drive { id , name , path: path.display().to_string() , free_bytes , total_bytes } );
			}
			self.known = known;
			drives
		}
	}

	/// A network folder is no disk to diskutil, and has no id.
	fn id_of( path: &Path , total_bytes: u64 ) -> String {
		let Ok( said ) = std::process::Command::new( "/usr/sbin/diskutil" ).args( [ "info" , "-plist" ] ).arg( path ).output()
		else {
			return String::new();
		};
		if !said.status.success() {
			return String::new();
		}
		value_of( &String::from_utf8_lossy( &said.stdout ) , "VolumeUUID" ).unwrap_or_else( || by_size( total_bytes ) )
	}

	fn value_of( plist: &str , key: &str ) -> Option<String> {
		let after = plist.split_once( &format!( "<key>{key}</key>" ) )?.1.trim_start();
		let value = after.strip_prefix( "<string>" )?.split_once( "</string>" )?.0;
		( !value.is_empty() ).then( || value.to_string() )
	}
}

#[cfg( all( unix , not( target_os = "macos" ) ) )]
mod linux {
	use std::collections::HashSet;

	use super::*;

	const NETWORK: &[ &str ] = &[ "nfs" , "nfs4" , "cifs" , "smb3" , "fuse.sshfs" , "fuse.rclone" ];
	const HIDDEN: &[ &str ] = &[ "/boot" , "/efi" , "/snap" , "/var/lib/docker" , "/var/snap" ];

	#[derive( Default )]
	pub struct Drives;

	impl Drives {
		pub fn list( &mut self ) -> Vec<Drive> {
			let text = std::fs::read_to_string( "/proc/self/mountinfo" ).unwrap_or_default();
			let mut seen = HashSet::new();
			let mut drives = Vec::new();
			for Mount { path , kind , source , root } in mounts( &text ) {
				if !seen.insert( path.clone() ) {
					continue;
				}
				let ( free_bytes , total_bytes ) = space( Path::new( &path ) );
				let id = if NETWORK.contains( &kind.as_str() ) {
					String::new()
				} else {
					let id = uuid_of( &source ).unwrap_or_else( || by_size( total_bytes ) );
					// Parts of one drive, as btrfs has them, share its id.
					if root == "/" { id } else { format!( "{id}:{root}" ) }
				};
				let name = match path.as_str() {
					"/" => "This computer".to_string(),
					path => path.rsplit( '/' ).next().unwrap_or( path ).to_string(),
				};
				drives.push( Drive { id , name , path , free_bytes , total_bytes } );
			}
			drives
		}
	}

	pub struct Mount {
		pub path: String,
		pub kind: String,
		pub source: String,
		/// The folder of the drive that is mounted.
		pub root: String,
	}

	/// Where real drives and network folders are mounted.
	pub fn mounts( text: &str ) -> Vec<Mount> {
		let mut found = Vec::new();
		for line in text.lines() {
			let Some( ( before , after ) ) = line.split_once( " - " ) else { continue };
			let ( before , after ): ( Vec<&str> , Vec<&str> ) = ( before.split( ' ' ).collect() , after.split( ' ' ).collect() );
			let ( Some( root ) , Some( path ) , [ kind , source , .. ] ) = ( before.get( 3 ) , before.get( 4 ) , &after[ .. ] ) else {
				continue;
			};
			let path = unescape( path );
			let is_hidden = HIDDEN.iter().any( |hidden| Path::new( &path ).starts_with( hidden ) );
			let is_drive = source.starts_with( "/dev/" ) && !source.starts_with( "/dev/loop" ) && *kind != "squashfs";
			// One file mounted over another, as containers do.
			let is_folder = path == "/" || !Path::new( &path ).is_file();
			if ( is_drive || NETWORK.contains( kind ) ) && !is_hidden && is_folder {
				found.push( Mount { path , kind: kind.to_string() , source: unescape( source ) , root: unescape( root ) } );
			}
		}
		found
	}

	/// The kernel writes a space as `\040`.
	fn unescape( text: &str ) -> String {
		let ( mut out , mut rest ) = ( Vec::new() , text.as_bytes() );
		while let Some( ( first , after ) ) = rest.split_first() {
			let code = after.get( ..3 ).filter( |_| *first == b'\\' ).and_then( |code| std::str::from_utf8( code ).ok() );
			match code.and_then( |code| u8::from_str_radix( code , 8 ).ok() ) {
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

	fn uuid_of( source: &str ) -> Option<String> {
		let device = std::fs::canonicalize( source ).ok()?;
		std::fs::read_dir( "/dev/disk/by-uuid" ).ok()?.flatten().find_map( |entry| {
			let is_same = std::fs::canonicalize( entry.path() ).is_ok_and( |target| target == device );
			is_same.then( || entry.file_name().to_string_lossy().into_owned() )
		})
	}

	#[test]
	fn only_drives_and_network_folders_are_listed() {
		let text = "\
22 1 8:2 / / rw,relatime shared:1 - ext4 /dev/sda2 rw
23 22 0:5 / /proc rw - proc proc rw
24 22 8:17 / /media/her/My\\040Drive rw - exfat /dev/sdb1 rw
25 22 7:1 / /snap/core/1 ro - squashfs /dev/loop1 ro
26 22 8:1 / /boot/efi rw - vfat /dev/sda1 rw
27 22 0:50 / /mnt/nas rw - nfs4 nas:/files rw
";
		let paths: Vec<String> = mounts( text ).into_iter().map( |mount| mount.path ).collect();
		assert_eq!( paths , [ "/" , "/media/her/My Drive" , "/mnt/nas" ] );
	}
}

#[cfg( windows )]
mod windows {
	use std::ptr::null_mut;

	use windows_sys::Win32::Storage::FileSystem::{
		GetDiskFreeSpaceExW , GetDriveTypeW , GetLogicalDrives , GetVolumeInformationW,
	};

	use super::*;

	// As winbase.h has them.
	const REMOVABLE: u32 = 2;
	const FIXED: u32 = 3;
	const REMOTE: u32 = 4;

	#[derive( Default )]
	pub struct Drives;

	impl Drives {
		pub fn list( &mut self ) -> Vec<Drive> {
			// SAFETY: the call takes nothing.
			let letters = unsafe { GetLogicalDrives() };
			( 0..26u8 ).filter( |at| letters & ( 1 << at ) != 0 ).filter_map( |at| look_at( b'A' + at ) ).collect()
		}
	}

	fn look_at( letter: u8 ) -> Option<Drive> {
		let path = format!( "{}:\\" , letter as char );
		let wide: Vec<u16> = path.encode_utf16().chain( [ 0 ] ).collect();
		// SAFETY: every pointer below is to a buffer of the length given, and
		// `wide` ends in a NUL.
		let kind = unsafe { GetDriveTypeW( wide.as_ptr() ) };
		if ![ REMOVABLE , FIXED , REMOTE ].contains( &kind ) {
			return None;
		}
		let ( mut name , mut serial ) = ( [ 0u16; 261 ] , 0u32 );
		let is_there = unsafe {
			GetVolumeInformationW(
				wide.as_ptr() , name.as_mut_ptr() , name.len() as u32 , &mut serial,
				null_mut() , null_mut() , null_mut() , 0,
			)
		};
		if is_there == 0 {
			return None;
		}
		let ( mut free_bytes , mut total_bytes ) = ( 0u64 , 0u64 );
		unsafe { GetDiskFreeSpaceExW( wide.as_ptr() , &mut free_bytes , &mut total_bytes , null_mut() ) };
		let end = name.iter().position( |c| *c == 0 ).unwrap_or( 0 );
		let label = String::from_utf16_lossy( &name[ ..end ] );
		let id = match ( kind , serial ) {
			( REMOTE , _ ) => String::new(),
			( _ , 0 ) => by_size( total_bytes ),
			( _ , serial ) => format!( "{serial:08x}" ),
		};
		let name = if label.is_empty() { path[ ..2 ].to_string() } else { format!( "{label} ({})" , &path[ ..2 ] ) };
		Some( Drive { id , name , path , free_bytes , total_bytes } )
	}
}

#[cfg( test )]
mod tests {
	use super::*;

	#[test]
	fn a_backup_follows_its_drive_and_takes_no_other_for_it() {
		let place = tempfile::tempdir().unwrap();
		let at = |name: &str| place.path().join( name ).display().to_string();
		std::fs::create_dir_all( place.path().join( "one/photos" ) ).unwrap();
		std::fs::create_dir_all( place.path().join( "two/photos" ) ).unwrap();
		let drive = |id: &str , name: &str| Drive { id: id.into() , path: at( name ) , ..Drive::default() };
		let task = Task { drive: "a".into() , below: "photos".into() , path: at( "one/photos" ) , ..Task::default() };
		assert_eq!( find( &task , &[ drive( "a" , "two" ) ] ) , Ok( place.path().join( "two/photos" ) ) );
		assert_eq!( find( &task , &[ drive( "b" , "one" ) ] ) , Err( Missing ) );
		let by_path = Task { drive: String::new() , ..task };
		assert_eq!( find( &by_path , &[ drive( "" , "one" ) ] ) , Ok( place.path().join( "one/photos" ) ) );
		assert_eq!( find( &by_path , &[ drive( "c" , "" ) ] ) , Err( Missing ) , "the network folder is not mounted" );
	}

	#[test]
	fn this_computer_has_a_drive_with_an_id_and_space() {
		let drives = Drives::default().list();
		let ( own , _ ) = wire::place( &drives , &std::env::temp_dir().display().to_string() ).unwrap();
		assert!( own.total_bytes > 0 && !own.name.is_empty() , "{own:?}" );
	}

	#[test]
	fn a_look_lists_folders_only() {
		let place = tempfile::tempdir().unwrap();
		for name in [ "b" , "A" , ".hidden" , ".Trashes" ] {
			std::fs::create_dir( place.path().join( name ) ).unwrap();
		}
		std::fs::write( place.path().join( "file" ) , "" ).unwrap();
		assert_eq!( look( place.path().to_str().unwrap() ).folders , [ "A" , "b" , ".hidden" ] );
		assert!( !look( "/definitely/not/here" ).problem.is_empty() );
	}
}

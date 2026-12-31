//! What systems, apps and tools leave lying around, which nobody misses in a
//! backup. An owner picks groups of it to leave out, and the new backup or
//! import has the usual ones picked already.
//!
//! A backup keeps the ids of its groups rather than their patterns, so a longer
//! list here is in use from its next run. A name goes on a list only when it
//! cannot be a folder of someone's own: `target/debug` is, `target` is not.

use super::importing::patterns;
use crate::errors::{ Result , invalid_field };

pub struct Group {
	/// Its texts are junk.<id> and junk.<id>_help in language.yaml.
	pub id: &'static str,
	/// Picked for something new.
	pub usual: bool,
	/// As restic's --exclude takes them, and none begins with a /.
	pub patterns: &'static [ &'static str ],
}

pub const GROUPS: &[ Group ] = &[
	Group {
		id: "system",
		usual: true,
		patterns: &[
			// macOS
			".DS_Store" , ".AppleDouble" , ".AppleDB" , ".AppleDesktop" , ".apdisk" , ".DocumentRevisions-V100" , ".Spotlight-V100" ,
			".TemporaryItems" , ".fseventsd" , ".com.apple.timemachine.donotpresent" , ".PKInstallSandboxManager" , ".PKInstallSandboxManager-SystemSoftware" ,
			// Windows
			"System Volume Information" , "Thumbs.db" , "Thumbs.db:encryptable" , "ehthumbs.db" , "ehthumbs_vista.db" , "desktop.ini" , "Desktop.ini" ,
			"pagefile.sys" , "hiberfil.sys" , "swapfile.sys" , "DumpStack.log.tmp" , "$WINDOWS.~BT" , "$Windows.~WS" , "$WinREAgent" ,
			// Linux and network drives
			"lost+found" , ".directory" , ".nfs[0-9a-f]*" , ".fuse_hidden*" , "@eaDir" , ".@__thumb" , "#snapshot" , ".zfs/snapshot" ,
		],
	},
	Group {
		id: "trash",
		usual: true,
		patterns: &[
			"$RECYCLE.BIN" , "$Recycle.Bin" , "RECYCLER" , ".Trash" , ".Trashes" , ".Trash-*" , ".local/share/Trash" , "Network Trash Folder" ,
			"#recycle" , "@Recycle" , ".recycle" , ".trashed-*" ,
		],
	},
	Group {
		id: "caches",
		usual: true,
		patterns: &[
			".cache" , ".thumbnails" , "GPUCache" , "Code Cache" , "ShaderCache" , "GrShaderCache" , "GraphiteDawnCache" , "DawnCache" ,
			"Service Worker/CacheStorage" , "Service Worker/ScriptCache" , "cache2" , "startupCache" , "Crashpad" , "steamapps/shadercache" ,
			// macOS
			"Library/Caches" , "Library/Logs" , "Library/Application Support/**/Cache" , "Library/Application Support/**/CachedData" ,
			// Windows
			"AppData/**/Cache" , "AppData/**/CachedData" , "AppData/Local/Temp" , "AppData/LocalLow/Temp" , "AppData/Local/CrashDumps" ,
			"AppData/Local/D3DSCache" , "AppData/Local/NVIDIA/DXCache" , "AppData/Local/NVIDIA/GLCache" , "AppData/Local/AMD/DxCache" ,
			"AppData/Local/Microsoft/Windows/INetCache" , "AppData/Local/Microsoft/Windows/WebCache" , "AppData/Local/Microsoft/Windows/WER" ,
			"AppData/Local/Microsoft/Windows/Explorer/*.db" , "AppData/Local/Packages/*/AC/INetCache" , "AppData/Local/Packages/*/TempState" ,
			"AppData/Local/npm-cache" , "AppData/Local/pip/cache" , "Temporary Internet Files" , "Local Settings/Temp" ,
			"Windows/Temp" , "Windows/Prefetch" , "Windows/SoftwareDistribution/Download" , "ProgramData/Microsoft/Windows/WER" ,
			// Linux
			"var/cache" , "var/tmp" , "var/crash" , ".var/app/*/cache" ,
		],
	},
	Group {
		id: "android",
		usual: true,
		patterns: &[
			"Android/data/**/cache" , "Android/data/**/Cache" , "Android/data/**/caches" , "Android/data/**/.cache" , "Android/data/**/code_cache" ,
			"Android/data/**/image_cache" , "Android/data/**/tmp" , "Android/data/**/temp" , "Android/data/*/files/il2cpp" ,
			"Android/media/**/cache" , "Android/media/**/.cache" , "Android/obb" ,
			"data/data/*/cache" , "data/data/*/code_cache" , "data/user/*/*/cache" , "data/user/*/*/code_cache" ,
			"data/user_de/*/*/cache" , "data/user_de/*/*/code_cache" , "data/dalvik-cache" , "data/tombstones" , "data/anr" ,
			".thumbdata*" , ".pending-*" ,
		],
	},
	Group {
		id: "programming",
		usual: true,
		patterns: &[
			// History. What is left of .git is its config, the files of git-annex, which are nowhere else in the folder, and
			// modules: a submodule can have files of git-annex too, at a depth that its name decides.
			".git/[^acm]*" , ".git/annex/[^o]*" , ".git/annex/othertmp*" , ".hg" , ".svn" ,
			// JavaScript
			"node_modules" , "bower_components" , ".npm/_cacache" , ".npm/_npx" , ".npm/_logs" , ".pnpm-store" , ".yarn/cache" , ".yarn/unplugged" ,
			".bun/install/cache" , ".next" , ".nuxt" , ".svelte-kit" , ".parcel-cache" , ".turbo" , ".angular/cache" , ".sass-cache" , ".nyc_output" , ".eslintcache" , "*.tsbuildinfo" ,
			// Python
			"__pycache__" , "*.pyc" , "*.pyo" , ".ipynb_checkpoints" , ".venv" , "venv" , ".tox" , ".nox" , ".eggs" , ".pytest_cache" , ".mypy_cache" , ".ruff_cache" , ".hypothesis" ,
			".conda/pkgs" , "anaconda3/pkgs" , "miniconda3/pkgs" ,
			// Rust, Go, C
			"target/debug" , "target/release" , "target/*-*-*/debug" , "target/*-*-*/release" , ".cargo/registry" , ".cargo/git" , ".rustup/toolchains" ,
			".rustup/downloads" , "go/pkg/mod" , ".ccache" , "CMakeFiles" , "cmake-build-debug" , "cmake-build-release" ,
			// Java, Android, .NET, Dart
			".gradle/caches" , ".gradle/daemon" , ".gradle/native" , ".gradle/wrapper/dists" , ".m2/repository" , ".ivy2/cache" , "build/intermediates" ,
			".android/cache" , ".nuget/packages" , ".dart_tool" , ".pub-cache" ,
			// Xcode
			"DerivedData" , "Library/Developer/Xcode/iOS DeviceSupport" , "Library/Developer/Xcode/watchOS DeviceSupport" , "Library/Developer/CoreSimulator/Caches" ,
			// Others
			".terraform/providers" , ".vscode/extensions" , ".vscode-server/bin" , ".vscode-server/extensions" ,
		],
	},
	Group {
		id: "unfinished",
		usual: true,
		patterns: &[ "*.tmp" , "*.temp" , "~$*" , ".~lock.*#" , "*.crdownload" , "*.opdownload" , "*.partial" , "*.!ut" , "*.!qB" , "steamapps/downloading" , "steamapps/temp" ],
	},
	Group {
		id: "downloads",
		usual: false,
		patterns: &[
			"steamapps/common" , "steamapps/workshop" , ".ollama/models" , ".lmstudio/models" , ".vagrant.d/boxes" ,
			"var/lib/flatpak" , ".local/share/flatpak" , "var/lib/snapd" ,
		],
	},
];

/// What is no file of its own on a computer that is backed up from the top.
/// Not for imports: /dev on a drive is a folder somebody made.
const OF_COMPUTERS: &[ &str ] = &[ "/proc" , "/sys" , "/dev" , "/tmp" , "/private/tmp" , "/private/var/folders" , "/private/var/vm" , "/swapfile" , "/swap.img" ];

/// The groups something new has when nobody picked any.
pub fn usual() -> Vec<String> {
	GROUPS.iter().filter( |group| group.usual ).map( |group| group.id.to_string() ).collect()
}

pub fn check( ids: &[ String ] ) -> Result<()> {
	match ids.iter().find( |id| !GROUPS.iter().any( |group| group.id == *id ) ) {
		Some( id ) => Err( invalid_field( "skip" , format!( "there is no filter {id}" ) ).into() ),
		None => Ok( () ),
	}
}

/// The patterns of these groups.
pub fn of( ids: &[ String ] ) -> Vec<String> {
	let picked = GROUPS.iter().filter( |group| ids.iter().any( |id| id == group.id ) );
	picked.flat_map( |group| group.patterns ).map( |pattern| pattern.to_string() ).collect()
}

/// The patterns for backing up `path` of a computer. restic leaves out all that
/// is below a match, so one that fits the picked folder itself, or a folder
/// that is in, would leave nothing to back up.
pub fn for_computer( ids: &[ String ] , path: &str , is_windows: bool ) -> Vec<String> {
	let path = if is_windows { path.replace( '\\' , "/" ) } else { path.to_string() };
	let mut all = of( ids );
	if !is_windows && ids.iter().any( |id| id == "system" ) {
		all.extend( OF_COMPUTERS.iter().map( |pattern| pattern.to_string() ) );
	}
	let mut ways = vec![ String::new() ];
	for part in path.split( '/' ).filter( |part| !part.is_empty() ) {
		let above = &ways[ ways.len() - 1 ];
		ways.push( if above.is_empty() { part.to_string() } else { format!( "{above}/{part}" ) } );
	}
	// Every one of them can be read, which a test makes sure of.
	let Ok( set ) = patterns( &all ) else { return all };
	let over: Vec<usize> = ways.iter().flat_map( |way| set.matches( way ) ).collect();
	all.into_iter().enumerate().filter( |( at , _ )| !over.contains( at ) ).map( |( _ , pattern )| pattern ).collect()
}

#[cfg( test )]
mod tests {
	use super::*;

	fn ids( all: &[ &str ] ) -> Vec<String> {
		all.iter().map( |id| id.to_string() ).collect()
	}

	#[test]
	fn every_pattern_can_be_read() {
		for group in GROUPS {
			for pattern in group.patterns {
				assert!( !pattern.starts_with( [ '/' , '!' ] ) && !pattern.ends_with( '/' ) , "{pattern}" );
				patterns( &[ pattern.to_string() ] ).unwrap();
			}
		}
		assert!( check( &usual() ).is_ok() );
		assert!( check( &ids( &[ "nothing" ] ) ).is_err() );
	}

	#[test]
	fn junk_goes_and_files_stay() {
		let set = patterns( &of( &usual() ) ).unwrap();
		for path in [
			"Root/Android/data/com.groupme.android/cache",
			"Android/data/org.app/files/a/cache",
			"DCIM/.thumbnails",
			"DCIM/.trashed-1700000000-photo.jpg",
			"home/ann/.cache",
			"Users/Ann/AppData/Local/Google/Chrome/User Data/Default/Cache",
			"Users/Ann/AppData/Local/Temp",
			"Users/ann/Library/Caches",
			"code/app/node_modules",
			"code/app/target/x86_64-unknown-linux-gnu/release",
			"code/app/.git/objects",
			"code/app/.git/HEAD",
			"code/app/.git/index",
			"data/set/.git/annex/journal",
			"data/set/.git/annex/othertmp",
			"Documents/~$letter.docx",
			"$RECYCLE.BIN",
		] {
			assert!( set.is_match( path ) , "{path}" );
		}
		for path in [
			"DCIM/Camera/photo.jpg",
			"Android/data/org.app/files/save.dat",
			"Android/media/com.whatsapp/WhatsApp/Databases/msgstore.db.crypt14",
			"Users/ann/Library/Application Support/MobileSync/Backup",
			"code/app/.git",
			"code/app/.git/config",
			"code/app/.gitignore",
			"data/set/.git/annex",
			"data/set/.git/annex/objects",
			"data/set/.git/annex/objects/0f/Zq/MD5E-s1--a.nii/MD5E-s1--a.nii",
			"data/set/.git/modules/sub/a/annex/objects/0f/Zq/k/k",
			"code/app/.env",
			"code/app/target",
			"code/app/build",
			"Documents/cache",
			"dev",
			"tmp",
			"Games/steamapps/common",
		] {
			assert!( !set.is_match( path ) , "{path}" );
		}
	}

	#[test]
	fn the_picked_folder_is_never_left_out() {
		let has = |path: &str , is_windows , pattern: &str| for_computer( &usual() , path , is_windows ).iter().any( |one| one == pattern );
		assert!( has( "/home/ann" , false , ".cache" ) );
		assert!( !has( "/home/ann/.cache/thing" , false , ".cache" ) );
		assert!( has( "/home/ann/.cache/thing" , false , "node_modules" ) );
		assert!( has( "/" , false , "/proc" ) );
		assert!( !has( "/tmp/work" , false , "/tmp" ) );
		assert!( !has( "C:\\Users\\Ann\\AppData\\Local\\Temp\\x" , true , "AppData/Local/Temp" ) );
		assert!( !has( "C:\\" , true , "/dev" ) );
		assert!( for_computer( &[] , "/" , false ).is_empty() );
	}

	#[test]
	#[ignore = "needs restic"]
	fn restic_reads_the_patterns_the_same_way() {
		let folder = tempfile::tempdir().unwrap();
		let from = folder.path().canonicalize().unwrap().join( "from" );
		let ( kept , junk ) = (
			[ "Android/data/a/files/x" , "app/.git/config" , "app/.git/annex/objects/0f/Zq/k/k" , "app/.git/modules/sub/a/annex/objects/0f/Zq/k/k" , "app/target/notes" ],
			[ "Android/data/a/cache/x" , "Android/data/a/files/b/cache/x" , "app/node_modules/x" , "app/.git/HEAD" , "app/.git/objects/0f/x" , "app/.git/annex/index" , "app/.git/annex/othertmp/x" , "app/target/debug/x" , "~$x.docx" , "$RECYCLE.BIN/x" , ".~lock.x#" ],
		);
		for name in kept.iter().chain( &junk ) {
			std::fs::create_dir_all( from.join( name ).parent().unwrap() ).unwrap();
			std::fs::write( from.join( name ) , name ).unwrap();
		}
		let restic = |arguments: &[ &str ]| {
			let mut command = std::process::Command::new( "restic" );
			command.args( [ "-q" , "--no-cache" , "--password-command" , "echo test-only" , "-r" ] ).arg( folder.path().join( "repo" ) );
			let ended = command.args( arguments ).output().unwrap();
			assert!( ended.status.success() , "{}" , String::from_utf8_lossy( &ended.stderr ) );
			String::from_utf8( ended.stdout ).unwrap()
		};
		restic( &[ "init" ] );
		// The picked folder is one that would be left out itself.
		for picked in [ from.clone() , from.join( "app/node_modules" ) ] {
			let excludes: Vec<String> = for_computer( &usual() , picked.to_str().unwrap() , false ).iter().map( |one| format!( "--exclude={one}" ) ).collect();
			let mut arguments = vec![ "backup" ];
			arguments.extend( excludes.iter().map( String::as_str ) );
			arguments.extend( [ "--" , picked.to_str().unwrap() ] );
			restic( &arguments );
			let listed = restic( &[ "ls" , "latest" ] );
			let has = |name: &str| listed.lines().any( |line| line == from.join( name ).to_str().unwrap() );
			if picked == from {
				assert!( kept.iter().all( |name| has( name ) ) , "{listed}" );
				assert!( !junk.iter().any( |name| has( name ) ) , "{listed}" );
			} else {
				assert!( has( "app/node_modules/x" ) , "{listed}" );
			}
		}
	}
}

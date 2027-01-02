package restic

// What systems, apps and tools leave lying around, which nobody misses in a
// backup. An owner picks groups of it to leave out, and the new backup or
// import has the usual ones picked already.
//
// A backup keeps the ids of its groups rather than their patterns, so a longer
// list here is in use from its next run. A name goes on a list only when it
// cannot be a folder of someone's own: `target/debug` is, `target` is not.

import (
	strings "strings"

	refusal "resticbrowser/server/refusal"
)

// Group is a kind of junk.
type Group struct {
	// ID has its texts as junk.<id> and junk.<id>_help in language.yaml.
	ID string
	// Usual says it is picked for something new.
	Usual bool
	// Patterns are as restic's --exclude takes them, and none begins with a /.
	Patterns []string
}

// Groups are all the kinds of junk there are.
var Groups = []Group{
	{
		ID: "system",
		Usual: true,
		Patterns: []string{
			// macOS
			".DS_Store" , ".AppleDouble" , ".AppleDB" , ".AppleDesktop" , ".apdisk" , ".DocumentRevisions-V100" , ".Spotlight-V100" ,
			".TemporaryItems" , ".fseventsd" , ".com.apple.timemachine.donotpresent" , ".PKInstallSandboxManager" , ".PKInstallSandboxManager-SystemSoftware" ,
			// Windows
			"System Volume Information" , "Thumbs.db" , "Thumbs.db:encryptable" , "ehthumbs.db" , "ehthumbs_vista.db" , "desktop.ini" , "Desktop.ini" ,
			"pagefile.sys" , "hiberfil.sys" , "swapfile.sys" , "DumpStack.log.tmp" , "$WINDOWS.~BT" , "$Windows.~WS" , "$WinREAgent" ,
			// Linux and network drives
			"lost+found" , ".directory" , ".nfs[0-9a-f]*" , ".fuse_hidden*" , "@eaDir" , ".@__thumb" , "#snapshot" , ".zfs/snapshot" ,
		},
	},
	{
		ID: "trash",
		Usual: true,
		Patterns: []string{
			"$RECYCLE.BIN" , "$Recycle.Bin" , "RECYCLER" , ".Trash" , ".Trashes" , ".Trash-*" , ".local/share/Trash" , "Network Trash Folder" ,
			"#recycle" , "@Recycle" , ".recycle" , ".trashed-*" ,
		},
	},
	{
		ID: "caches",
		Usual: true,
		Patterns: []string{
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
		},
	},
	{
		ID: "android",
		Usual: true,
		Patterns: []string{
			"Android/data/**/cache" , "Android/data/**/Cache" , "Android/data/**/caches" , "Android/data/**/.cache" , "Android/data/**/code_cache" ,
			"Android/data/**/image_cache" , "Android/data/**/tmp" , "Android/data/**/temp" , "Android/data/*/files/il2cpp" ,
			"Android/media/**/cache" , "Android/media/**/.cache" , "Android/obb" ,
			"data/data/*/cache" , "data/data/*/code_cache" , "data/user/*/*/cache" , "data/user/*/*/code_cache" ,
			"data/user_de/*/*/cache" , "data/user_de/*/*/code_cache" , "data/dalvik-cache" , "data/tombstones" , "data/anr" ,
			".thumbdata*" , ".pending-*" ,
		},
	},
	{
		ID: "programming",
		Usual: true,
		Patterns: []string{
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
		},
	},
	{
		ID: "unfinished",
		Usual: true,
		Patterns: []string{ "*.tmp" , "*.temp" , "~$*" , ".~lock.*#" , "*.crdownload" , "*.opdownload" , "*.partial" , "*.!ut" , "*.!qB" , "steamapps/downloading" , "steamapps/temp" },
	},
	{
		ID: "downloads",
		Usual: false,
		Patterns: []string{
			"steamapps/common" , "steamapps/workshop" , ".ollama/models" , ".lmstudio/models" , ".vagrant.d/boxes" ,
			"var/lib/flatpak" , ".local/share/flatpak" , "var/lib/snapd" ,
		},
	},
}


// junkOfComputers is what is no file of its own on a computer that is backed
// up from the top. Not for imports: /dev on a drive is a folder somebody made.
var junkOfComputers = []string{ "/proc" , "/sys" , "/dev" , "/tmp" , "/private/tmp" , "/private/var/folders" , "/private/var/vm" , "/swapfile" , "/swap.img" }

// Usual is the groups something new has when nobody picked any.
func Usual() ( ids []string ) {
	ids = []string{}
	for _ , group := range Groups {
		if group.Usual { ids = append( ids , group.ID ) }
	}
	return
}

// Check refuses an id that is no group.
func Check( ids []string ) ( err error ) {
	for _ , id := range ids {
		found := false
		for _ , group := range Groups {
			if group.ID == id { found = true }
		}
		if found == false {
			err = refusal.InvalidField( "skip" , "there is no filter %s" , id )
			return
		}
	}
	return
}

// Of is the patterns of these groups.
func Of( ids []string ) ( all []string ) {
	all = []string{}
	for _ , group := range Groups {
		picked := false
		for _ , id := range ids {
			if id == group.ID { picked = true }
		}
		if picked { all = append( all , group.Patterns... ) }
	}
	return
}

// ForComputer is the patterns for backing up path of a computer. restic leaves
// out all that is below a match, so one that fits the picked folder itself, or
// a folder that is in, would leave nothing to back up.
func ForComputer( ids []string , path string , is_windows bool ) ( kept []string ) {
	if is_windows { path = strings.ReplaceAll( path , "\\" , "/" ) }
	all := Of( ids )
	if is_windows == false {
		for _ , id := range ids {
			if id == "system" {
				all = append( all , junkOfComputers... )
				break
			}
		}
	}
	ways := []string{ "" }
	for _ , part := range strings.Split( path , "/" ) {
		if part == "" { continue }
		above := ways[ len( ways ) - 1 ]
		if above == "" { ways = append( ways , part ) } else { ways = append( ways , above + "/" + part ) }
	}
	// Every one of them can be read, which a test makes sure of.
	set , err := Patterns( all )
	if err != nil {
		kept = all
		return
	}
	over := map[int]bool{}
	for _ , way := range ways {
		for _ , at := range set.Matches( way ) { over[ at ] = true }
	}
	kept = []string{}
	for at , pattern := range all {
		if over[ at ] == false { kept = append( kept , pattern ) }
	}
	return
}

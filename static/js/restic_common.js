// What the screens about backups share: the repos, their snapshots, how this
// account likes to look at them, and the calls to the server.
//
// app.js calls Repos.init( me ) once. The screens are un-hidden only when the
// server answers: an instance that may not see the backups gets a 404, and
// someone looking through a view link a 403.
const Repos = {
	list: [],
	// Every snapshot, oldest first.
	snapshots: [],
	settings: { repos: [] , layout: "" , view: "" , paths: "" , missing: "" , style: "" , columns: [] },
	viewOnly: false,
	colors: 8,

	async init( me ) {
		if ( me.scope === "c" || me.viewing ) return;
		this.viewOnly = me.role === "viewer";
		this.isAdmin = App.isAdmin( me );
		this.isOwner = Boolean( me.is_owner );
		try {
			this.list = ( await this.get( "/api/repos" ) ).repos;
			this.settings = await this.get( "/api/view-settings" );
		} catch ( error ) {
			if ( error.status !== 404 && error.status !== 403 ) throw error;
			return;
		}
		await this.loadSnapshots();
		Nav.fallback = "browse";
		[ "browse-panel" , "compare-panel" , "duplicates-panel" , "repos-panel" ].forEach( ( id ) => Dom.show( Dom.get( id ) , true ) );
		Browse.init();
		Compare.init();
		Duplicates.init();
		ReposScreen.init();
		SnapshotsScreen.init();
		if ( this.isOwner ) {
			DrivesScreen.init();
			await ResticJobs.init();
			CleanupScreen.init();
			await Clients.init();
			await MergeScreen.init();
			await CopyScreen.init();
			await Moves.init();
			await FolderMoves.init();
			await Clones.init();
			await Remotes.init();
			await Servers.init();
		}
		Changes.watch( "repos" , { refresh: () => this.refresh() } );
	},

	get( path , params ) {
		return Api.request( path + Api.query( params || {} ) );
	},

	// Every page of a list.
	async all( path , params , field , most ) {
		const found = [];
		let offset = 0;
		while ( offset !== null && offset !== undefined && found.length < ( most || Infinity ) ) {
			const page = await this.get( path , { ...params , limit: 1000 , offset: offset } );
			found.push( ...page[ field ] );
			offset = page.next;
		}
		return { rows: found , next: offset };
	},

	async loadSnapshots() {
		this.snapshots = ( await this.all( "/api/snapshots" , {} , "snapshots" ) ).rows.reverse();
	},

	// The server says a scan began, went on or ended. Only an ended one that
	// found something changes what the screens show.
	async refresh() {
		const stamp = ( list ) => list.map( ( repo ) => repo.name + repo.scanned_at + repo.snapshots ).join( "|" );
		const before = stamp( this.list );
		this.list = ( await this.get( "/api/repos" ) ).repos;
		const changed = before !== stamp( this.list );
		if ( changed ) await this.loadSnapshots();
		window.dispatchEvent( new CustomEvent( "repos" , { detail: { changed: changed } } ) );
	},

	// A password for a repo that is made here, so it is known even if the
	// answer to making it never comes.
	newPassword() {
		const random = crypto.getRandomValues( new Uint8Array( 24 ) );
		return btoa( String.fromCharCode( ...random ) ).replace( /\+/g , "-" ).replace( /\//g , "_" );
	},

	named( name ) {
		return this.list.find( ( repo ) => repo.name === name );
	},

	// The repos chosen in the view settings. One that is gone from the config
	// is forgotten, and none left means all.
	chosen() {
		const chosen = this.list.filter( ( repo ) => this.settings.repos.includes( repo.name ) );
		return chosen.length > 0 ? chosen : this.list;
	},

	layout() {
		return this.settings.layout || "separate";
	},

	// A choice the account never made is the repo's own, from config.yaml.
	view( repo ) {
		return this.settings.view || ( repo || this.chosen()[ 0 ] || {} ).view || "merged";
	},

	missing( repo ) {
		return this.settings.missing || ( repo || this.chosen()[ 0 ] || {} ).missing_files || "grey";
	},

	style() {
		return this.settings.style || "tree";
	},

	paths() {
		return this.settings.paths || "backup";
	},

	async choose( changes ) {
		Object.assign( this.settings , changes );
		if ( this.viewOnly ) return;
		try {
			await Api.post( "/api/view-settings" , this.settings );
		} catch ( error ) {
			App.showError( error.message );
		}
	},

	snapshot( repo , id ) {
		return this.snapshots.find( ( snapshot ) => snapshot.id === id && snapshot.repo === repo );
	},

	date( value ) {
		const date = new Date( value || "" );
		return isNaN( date.getTime() ) ? "" : date.toLocaleDateString( undefined , { year: "numeric" , month: "short" , day: "numeric" } );
	},

	time( value ) {
		const date = new Date( value || "" );
		return isNaN( date.getTime() ) ? "" : date.toLocaleString( undefined , { dateStyle: "medium" , timeStyle: "short" } );
	},

	snapshotText( snapshot ) {
		const text = this.time( snapshot.time );
		return this.list.length > 1 ? text + " · " + snapshot.repo : text;
	},

	downloadPath( pick , archive ) {
		return "/api/download" + Api.query( { repo: pick.repo , snapshot: pick.snapshot , path: pick.path , archive: archive } );
	},

	// A link and not a script, so the browser shows its own progress and the
	// file never passes through this page.
	downloadLink( pick , options ) {
		const settings = options || {};
		const name = pick.path.split( "/" ).pop() + ( settings.archive ? "." + settings.archive : "" );
		return Dom.el( "a" , {
			class: settings.class || "btn btn-sm btn-outline-secondary",
			attrs: { href: this.downloadPath( pick , settings.archive ) , download: name },
			children: [ this.icon( "download" ) , Dom.el( "span" , { text: settings.text || I18n.get( "backups.download" ) } ) ],
		});
	},

	// ---- where things are ----

	// A drive as its owner knows it: "storage · internal NVMe".
	driveName( location ) {
		const kind = location.remote && location.model ? location.model : location.connection ? I18n.get( "backups.connection_" + location.connection ) : "";
		return [ location.label || location.model || location.device , kind ].filter( Boolean ).join( " · " );
	},

	// The rest of what is known of it.
	driveFacts( location ) {
		const size = location.total_bytes ? Dom.size( location.total_bytes ) : "";
		return [ location.label && !location.remote ? location.model : "" , location.device , location.filesystem , size ].filter( Boolean ).join( " · " );
	},

	// One drive or remote of a menu to pick from.
	slotOption( slot ) {
		if ( slot.remote ) return this.driveName( slot.location );
		const size = Dom.size( slot.free_bytes || 0 );
		const name = this.driveName( slot.location );
		return name ? this.fill( "slot_option_named" , { name: name , size: size , slot: slot.number } ) : this.fill( "slot_option" , { slot: slot.number , size: size } );
	},

	// Under such a menu: the drive in full, and the folder a new repo gets.
	slotNote( slot , ...folders ) {
		if ( !slot ) return [];
		const below = folders.map( ( folder ) => folder.trim().replace( /^\/+|\/+$/g , "" ) ).filter( Boolean ).join( "/" );
		const path = slot.location.path + ( below && !slot.remote ? "/" : "" ) + below;
		return [
			...( slot.remote ? [] : [ Dom.el( "div" , { class: "text-break" , text: this.driveFacts( slot.location ) } ) ] ),
			Dom.el( "div" , { class: "text-break" , children: [ document.createTextNode( I18n.get( "backups.new_path" ) + " " ) , Dom.el( "code" , { text: path } ) ] } ),
		];
	},

	// The remotes that can be used, as slots like those of the drives.
	remoteSlots( remotes ) {
		return remotes.filter( ( one ) => !one.problem ).map( ( one ) => ( {
			remote: one.name,
			free_bytes: null,
			location: { remote: one.name , path: one.name + ":" , label: one.name , model: one.kind , connection: "remote" , device: "" , filesystem: "" , total_bytes: null , free_bytes: null },
		} ) );
	},

	// What the server is told of a place picked in such a menu.
	placeOf( value ) {
		return value.startsWith( "remote:" ) ? { remote: value.slice( 7 ) } : { slot: Number( value ) };
	},

	// Under a menu of drives and remotes: the place in full, and what to expect
	// of a remote.
	placeNote( places , value , ...folders ) {
		const place = places.find( ( one ) => one.value === value );
		if ( !place ) return [];
		return this.slotNote( place.slot , ...folders ).concat( place.slot.remote ? [ Dom.el( "div" , { class: "mt-1" , text: I18n.get( "backups.remote_slow" ) } ) ] : [] );
	},

	// Where a repo is: the path, and the drive below it. Nothing for someone
	// the server does not tell.
	where( repo ) {
		const location = repo && repo.location;
		if ( !location ) return [];
		const slot = location.slot ? this.fill( "slot_number" , { slot: location.slot } ) : "";
		const drive = [ this.driveName( location ) , slot ].filter( Boolean ).join( " · " );
		return [
			Dom.el( "div" , { class: "small text-break font-monospace app-place" , text: location.path } ),
			Dom.el( "div" , { class: "small text-body-secondary text-break" , text: repo.connected ? drive : this.fill( "was_on" , { drive: drive } ) } ),
		];
	},

	icon( name ) {
		return Dom.el( "i" , { class: "bi bi-" + name , attrs: { "aria-hidden": "true" } } );
	},

	parent( path ) {
		return path.slice( 0 , path.lastIndexOf( "/" ) ) || "/";
	},

	// A number with its word: one and many are two keys in language.yaml.
	count( key , number ) {
		return I18n.get( "backups." + key + ( number === 1 ? "_one" : "_many" ) ).replace( "{count}" , number.toLocaleString() );
	},

	fill( key , values ) {
		return Object.entries( values ).reduce( ( text , [ name , value ] ) => text.replace( "{" + name + "}" , () => value ) , I18n.get( "backups." + key ) );
	},

	fileIcon( name , kind ) {
		if ( kind === "folder" ) return "folder2";
		if ( kind === "link" ) return "link-45deg";
		const extension = name.includes( "." ) ? name.split( "." ).pop().toLowerCase() : "";
		const kinds = {
			"file-earmark-image": [ "png" , "jpg" , "jpeg" , "gif" , "webp" , "avif" , "heic" , "svg" , "bmp" , "tif" , "tiff" , "raw" , "dng" , "psd" ],
			"file-earmark-pdf": [ "pdf" ],
			"file-earmark-text": [ "txt" , "md" , "rtf" , "log" , "csv" ],
			"file-earmark-word": [ "doc" , "docx" , "odt" , "pages" ],
			"file-earmark-excel": [ "xls" , "xlsx" , "ods" , "numbers" ],
			"file-earmark-slides": [ "ppt" , "pptx" , "key" ],
			"file-earmark-zip": [ "zip" , "gz" , "tar" , "7z" , "rar" , "xz" , "bz2" , "dmg" , "iso" ],
			"file-earmark-play": [ "mp4" , "mov" , "mkv" , "avi" , "webm" , "m4v" ],
			"file-earmark-music": [ "mp3" , "m4a" , "wav" , "flac" , "ogg" , "aac" ],
			"file-earmark-code": [ "js" , "ts" , "py" , "rs" , "go" , "c" , "h" , "cpp" , "java" , "sh" , "html" , "css" , "json" , "yaml" , "yml" , "toml" , "xml" ],
		};
		const found = Object.entries( kinds ).find( ( [ , extensions ] ) => extensions.includes( extension ) );
		return found ? found[ 0 ] : "file-earmark";
	},

	// Makes a Wunderbaum tree in holder. The row height has to be known to the
	// script and the stylesheet alike; a finger needs the taller one.
	tree( holder , options ) {
		const element = Dom.el( "div" , { class: "wunderbaum app-tree wb-skeleton-off" } );
		Dom.swap( holder , element );
		const tall = window.matchMedia( "(pointer: coarse)" ).matches;
		element.classList.toggle( "app-tree-tall" , tall );
		return new mar10.Wunderbaum( {
			element: element,
			debugLevel: 1,
			rowHeightPx: tall ? 44 : 32,
			adjustHeight: false,
			quicksearch: false,
			// Rows are gone to, not cells.
			navigationModeOption: "row",
			strings: {
				loadError: I18n.get( "backups.load_error" ),
				loading: I18n.get( "ui.loading" ),
				noData: I18n.get( "backups.folder_empty" ),
			},
			...options,
		});
	},

	// The columns there is room for beside a name of a readable width. order
	// says which go last: the first ones named stay the longest.
	fitting( holder , columns , order ) {
		let room = holder.clientWidth - ( window.innerWidth < 768 ? 170 : 280 );
		const kept = new Set();
		for ( const id of order ) {
			const column = columns.find( ( each ) => each.id === id );
			if ( !column ) continue;
			room -= parseInt( column.width , 10 );
			if ( room < 0 && kept.size > 0 ) break;
			kept.add( id );
		}
		return columns.filter( ( column ) => column.id === "*" || kept.has( column.id ) );
	},

	// Calls run when holder has become wider or narrower, once it has settled.
	onWidth( holder , run ) {
		let width = holder.clientWidth;
		let timer = null;
		new ResizeObserver( () => {
			if ( holder.clientWidth === width || holder.clientWidth === 0 ) return;
			width = holder.clientWidth;
			window.clearTimeout( timer );
			timer = window.setTimeout( run , 200 );
		}).observe( holder );
	},

	// Fills the columns of a tree's row, and marks the row.
	fillColumns( event , texts ) {
		for ( const column of Object.values( event.renderColInfosById ) ) {
			const value = texts[ column.id ];
			Dom.text( column.elem , value );
			column.elem.title = value || "";
		}
	},
};

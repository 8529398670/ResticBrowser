// The Remotes screen: Samba shares, clouds and all else rclone reaches, and the
// folders that are imported from them, or from a drive, into a repo. The owner
// only. The server does the work; this shows how far each import is.
const Remotes = {
	list: [],
	imports: [],
	server: "",
	// What each remote said when it was asked, by name. Null while it is asked.
	checks: new Map(),
	cards: new Map(),
	turn: 0,
	// The dialog: the import that is changed (null for a new one), the number of
	// the last look into a folder, and the drives a new repo can be made on.
	one: null,
	looked: 0,
	places: [],

	async init() {
		Dom.show( Dom.get( "remotes-panel" ) , true );
		Dom.onPress( Dom.get( "remotes-samba" ) , () => this.onSamba() );
		Dom.onPress( Dom.get( "remotes-paste" ) , () => this.onPaste() );
		Dom.onPress( Dom.get( "imports-add" ) , () => this.onImport() );
		Dom.onSubmit( Dom.get( "import-form" ) , async ( event ) => {
			event.preventDefault();
			await this.onSave();
		});
		this.picker = FolderPicker.make( "import-put" , {
			repo: () => { const repo = Dom.get( "import-repo" ).value; return repo === "new" ? "" : repo.slice( 5 ); },
			leaf: () => Dom.get( "import-put" ).placeholder.split( "/" ).pop(),
		});
		Dom.get( "import-repo" ).addEventListener( "input" , () => this.picker.reset() );
		Dom.onPress( Dom.get( "import-up" ) , () => this.open( this.path().split( "/" ).slice( 0 , -1 ).join( "/" ) ) );
		Dom.get( "import-path" ).addEventListener( "change" , () => this.open( this.path() ) );
		Dom.get( "import-from" ).addEventListener( "change" , () => this.open( "" ) );
		for ( const id of [ "import-daily" , "import-repo" , "import-slot" , "import-new-name" ] ) {
			Dom.get( id ).addEventListener( "input" , () => this.showFields() );
		}
		try { await this.load(); } catch ( error ) { App.showError( error.message ); }
		Changes.watch( "imports" , {
			screen: "remotes",
			refresh: () => this.load(),
			// A redraw would take an open menu away.
			hold: () => Boolean( Dom.get( "remotes-panel" ).querySelector( ".dropdown-menu.show" ) ),
		});
	},

	t( key , values ) {
		return Object.entries( values || {} ).reduce( ( text , [ name , value ] ) => text.replace( "{" + name + "}" , () => value ) , I18n.get( "remotes." + key ) );
	},

	async load() {
		const turn = ++this.turn;
		const [ remotes , imports ] = await Promise.all( [ Repos.get( "/api/owner/remotes" ) , Repos.get( "/api/owner/imports" ) ] );
		if ( turn !== this.turn ) return;
		this.list = remotes.remotes;
		this.server = remotes.server_config;
		this.imports = imports.imports;
		const problem = Dom.get( "remotes-problem" );
		Dom.text( problem , remotes.problem );
		Dom.show( problem , remotes.problem !== "" );
		Dom.text( Dom.get( "remotes-from" ) , this.server ? this.t( "from_help" , { folder: this.server } ) : this.t( "from_help_off" ) );
		this.renderRemotes();
		this.renderImports();
	},

	// Runs a call, says what went wrong, and shows how things are now.
	async act( work , done ) {
		try {
			await work();
			if ( done ) Dom.toast( done , "ok" );
			await this.load();
		} catch ( error ) { App.showError( error.message ); }
	},

	// -----------------------------------------------------------------------
	// Remotes

	small( text , tone ) {
		return Dom.el( "div" , { class: "small text-break " + ( tone || "text-body-secondary" ) , text: text } );
	},

	// What the remote said when it was asked.
	status( remote ) {
		if ( remote.problem ) return [ Dom.badge( this.t( "unusable" ) , "secondary" ) , this.small( remote.problem ) ];
		if ( !this.checks.has( remote.name ) ) return [ this.small( this.t( "not_tested" ) ) ];
		const check = this.checks.get( remote.name );
		if ( check === null ) return [ this.small( this.t( "testing" ) ) ];
		if ( !check.ok ) return [ Dom.badge( this.t( "does_not_open" ) , "danger" ) , this.small( check.problem ) ];
		const sizes = { free: Dom.size( check.free_bytes || 0 ) , total: Dom.size( check.total_bytes || 0 ) };
		const space = check.free_bytes === null ? "" : this.t( check.total_bytes === null ? "free" : "free_of" , sizes );
		return [ Dom.badge( this.t( "connected" ) , "success" ) , ...( space ? [ this.small( space ) ] : [] ) ];
	},

	// The repos on a remote, and the clones there.
	holds( name ) {
		const repos = Repos.list.filter( ( repo ) => repo.location && repo.location.remote === name ).map( ( repo ) => repo.name );
		const clones = Clones.list.filter( ( one ) => one.to.remote === name ).map( ( one ) => one.repo );
		return [ repos.length > 0 ? this.t( "holds_repos" , { names: repos.join( ", " ) } ) : "" , clones.length > 0 ? this.t( "holds_clones" , { names: clones.join( ", " ) } ) : "" ].filter( Boolean );
	},

	renderRemotes() {
		const button = ( key , run , tone ) => Dom.el( "button" , { class: "btn btn-sm btn-outline-" + ( tone || "secondary" ) , text: this.t( key ) , attrs: { type: "button" } , on: { click: run } } );
		const rows = this.list.map( ( remote ) => Dom.el( "tr" , { children: [
			Dom.el( "td" , { children: [
				Dom.el( "div" , { class: "fw-semibold text-break remote-name" , text: remote.name } ),
				...this.holds( remote.name ).map( ( text ) => this.small( text ) ),
			] } ),
			Dom.el( "td" , { children: [
				Dom.el( "div" , { text: remote.kind } ),
				...( remote.address || remote.folder ? [ Dom.el( "div" , { class: "small text-break font-monospace" , text: [ remote.address , remote.folder ].filter( Boolean ).join( "/" ) } ) ] : [] ),
			] } ),
			Dom.el( "td" , { text: this.t( remote.added ? "from_app" : "from_server" ) } ),
			Dom.el( "td" , { children: this.status( remote ) } ),
			Dom.el( "td" , { children: [ Dom.el( "div" , { class: "d-flex flex-wrap gap-2" , attrs: { role: "group" , "aria-label": remote.name } , children: [
				...( remote.problem ? [] : [ button( "import" , () => this.onImport( null , remote.name ) , "primary" ) , button( "test" , () => this.onTest( remote.name ) ) ] ),
				...( remote.samba ? [ button( "edit" , () => this.onSamba( remote ) ) ] : [] ),
				...( remote.added && !remote.samba ? [ button( "replace" , () => this.onPaste( remote ) ) ] : [] ),
				...( remote.added ? [ button( "remove" , () => this.onRemove( remote ) , "danger" ) ] : [] ),
			] } ) ] } ),
		] } ) );
		if ( rows.length === 0 ) rows.push( Dom.el( "tr" , { children: [ Dom.el( "td" , { class: "text-body-secondary" , text: this.t( "none" ) , attrs: { colspan: "5" } } ) ] } ) );
		Dom.get( "remotes-table" ).querySelector( "tbody" ).replaceChildren( ...rows );
	},

	async onTest( name ) {
		this.checks.set( name , null );
		this.renderRemotes();
		let check;
		try { check = await Api.post( "/api/owner/remotes/" + encodeURIComponent( name ) + "/check" ); }
		catch ( error ) { check = { ok: false , problem: error.message }; }
		this.checks.set( name , check );
		this.renderRemotes();
	},

	async onSamba( remote ) {
		const old = remote || {};
		const saved = await Dom.form( {
			title: remote ? this.t( "edit_heading" , { name: remote.name } ) : this.t( "add_samba" ),
			fields: [
				...( remote ? [] : [ { name: "name" , label: this.t( "name" ) , required: true , maxLength: 60 , help: this.t( "name_help" ) } ] ),
				{ name: "server" , label: this.t( "server" ) , value: old.address , required: true , maxLength: 250 , help: this.t( "server_help" ) },
				{ name: "folder" , label: this.t( "share" ) , value: old.folder , maxLength: 1000 , help: this.t( "share_help" ) },
				{ name: "user" , label: this.t( "user" ) , value: old.user , maxLength: 200 , help: this.t( "user_help" ) },
				{ name: "password" , label: this.t( "password" ) , type: "password" , maxLength: 1000 , help: this.t( remote ? "password_keep" : "password_help" ) },
				{ name: "domain" , label: this.t( "domain" ) , value: old.domain , maxLength: 200 , help: this.t( "domain_help" ) },
			],
			save: async ( values ) => {
				const body = { ...values , name: remote ? remote.name : values.name , replace: Boolean( remote ) };
				if ( !body.password ) delete body.password;
				await Api.post( "/api/owner/remotes/samba" , body );
				return body.name;
			},
		});
		if ( !saved ) return;
		await this.load();
		await this.onTest( saved );
	},

	async onPaste( remote ) {
		const saved = await Dom.form( {
			title: remote ? this.t( "replace_heading" , { name: remote.name } ) : this.t( "add_paste" ),
			fields: [ { name: "config" , label: this.t( "config" ) , type: "textarea" , required: true , maxLength: 100000 , placeholder: "[" + ( remote ? remote.name : "photos" ) + "]\ntype = …" , help: this.t( "config_help" ) } ],
			save: ( values ) => Api.post( "/api/owner/remotes/paste" , { config: values.config , replace: Boolean( remote ) } ),
		});
		if ( !saved ) return;
		if ( remote ) this.checks.delete( remote.name );
		await this.load();
	},

	async onRemove( remote ) {
		if ( !( await Dom.confirm( this.t( "remove_confirm" , { name: remote.name } ) ) ) ) return;
		this.checks.delete( remote.name );
		await this.act( () => Api.post( "/api/owner/remotes/" + encodeURIComponent( remote.name ) + "/delete" ) , this.t( "removed" , { name: remote.name } ) );
	},

	// -----------------------------------------------------------------------
	// Imports

	renderImports() {
		const ids = this.imports.map( ( one ) => one.id );
		Array.from( this.cards.keys() ).filter( ( id ) => !ids.includes( id ) ).forEach( ( id ) => this.cards.delete( id ) );
		const nodes = this.imports.map( ( one ) => {
			if ( !this.cards.has( one.id ) ) this.cards.set( one.id , this.make( one ) );
			const card = this.cards.get( one.id );
			this.update( card , one );
			return card.element;
		});
		MergeScreen.order( Dom.get( "imports-list" ) , nodes );
		Dom.show( Dom.get( "imports-none" ) , nodes.length === 0 );
	},

	fact( key , ...lines ) {
		return Dom.el( "div" , { class: "merge-fact" , children: [
			Dom.el( "dt" , { class: "fw-normal text-body-secondary" , text: this.t( key ) } ),
			Dom.el( "dd" , { class: "mb-0 text-break" , children: lines.filter( Boolean ) } ),
		] } );
	},

	line( text , tone ) {
		return text ? Dom.el( "div" , { class: "small " + ( tone || "text-body-secondary" ) , text: text } ) : null;
	},

	// Where the files come from: the remote and folder, or the drive.
	source( one ) {
		if ( !one.from ) return this.fact( "from" , this.line( one.remote + ":" + one.folder , "font-monospace" ) );
		return this.fact( "from" , this.line( one.from.path , "font-monospace" ) , this.line( Repos.driveName( one.from ) ) );
	},

	// Parts are made once and updated in place, so a button keeps its focus
	// while the numbers move.
	make( one ) {
		const id = "import-" + one.id;
		const ref = { one: one };
		ref.heading = Dom.el( "h4" , { class: "fs-6 mb-0 text-break" , attrs: { id: id } } );
		ref.badge = Dom.el( "span" , { class: "badge" } );
		ref.facts = Dom.el( "dl" , { class: "merge-facts my-2" } );
		ref.bar = Dom.el( "progress" , { class: "merge-bar" , attrs: { max: "1" , "aria-labelledby": id } } );
		ref.numbers = Dom.el( "p" , { class: "small text-body-secondary mb-1" } );
		ref.file = Dom.el( "p" , { class: "small text-body-secondary text-break mb-2" } );
		ref.problem = Dom.el( "div" , { class: "alert alert-warning text-break my-2" } );
		ref.skipped = Dom.el( "details" , { class: "small my-2" } );
		const button = ( key , tone , run ) => Dom.el( "button" , { class: "btn btn-sm btn-" + tone , text: this.t( key ) , attrs: { type: "button" , "aria-describedby": id } , on: { click: run } } );
		ref.stop = button( "stop" , "outline-secondary" , () => this.send( ref.one , "/stop" ) );
		ref.run = button( "run" , "primary" , () => this.send( ref.one , "/run" ) );
		ref.rename = button( "rename_run" , "primary" , () => this.onRename( ref.one ) );
		ref.pause = button( "pause" , "outline-secondary" , () => this.send( ref.one , "" , { paused: !ref.one.paused } ) );
		ref.edit = button( "edit" , "outline-secondary" , () => this.onImport( ref.one ) );
		ref.remove = button( "remove" , "outline-danger" , () => this.onRemoveImport( ref.one ) );
		ref.element = Dom.el( "section" , { class: "merge-done" , attrs: { "data-key": id , "aria-labelledby": id } , children: [
			Dom.el( "div" , { class: "merge-head" , children: [ ref.heading , ref.badge ] } ),
			ref.facts,
			ref.bar,
			ref.numbers,
			ref.file,
			ref.problem,
			ref.skipped,
			Dom.el( "div" , { class: "merge-actions" , children: [ ref.rename , ref.run , ref.stop , ref.pause , ref.edit , ref.remove ] } ),
		] } );
		return ref;
	},

	update( ref , one ) {
		ref.one = one;
		const set = MergeScreen.set;
		const active = one.state === "running" || one.state === "waiting";
		const partial = one.state === "done" && one.skipped_count > 0;
		const tones = { running: "primary" , waiting: "warning" , stopped: "secondary" , failed: "danger" , done: "success" };
		set( ref.heading , one.name );
		set( ref.badge , partial ? this.t( "partial" ) : one.state === "running" && !one.live ? this.t( "queued" ) : I18n.get( "merge.state_" + one.state ) );
		ref.badge.className = "badge text-bg-" + ( partial ? "warning" : one.state === "running" && !one.live ? "secondary" : tones[ one.state ] );
		const facts = JSON.stringify( [ one.remote , one.folder , one.from , one.repo , one.put , one.at , one.paused , one.next_at , one.last_success ] );
		if ( ref.facts_were !== facts ) {
			ref.facts_were = facts;
			const next = one.next_at ? this.t( "next" , { when: Repos.time( one.next_at ) } ) : "";
			Dom.swap( ref.facts,
				this.source( one ),
				this.fact( "into" , this.line( one.repo , "fw-semibold" ) , this.line( one.put , "font-monospace" ) ),
				this.fact( "when" , this.line( one.at ? this.t( "every_day" , { time: one.at } ) : this.t( "once" ) , "text-body" ) , this.line( one.at && one.paused ? this.t( "paused" ) : next ) ),
				this.fact( "last" , one.last_success ? Dom.el( "div" , { class: "small" , children: [ Dom.when( one.last_success , "" ) ] } ) : this.line( this.t( "never" ) ) ) );
		}
		Dom.show( ref.bar , one.live );
		const counted = one.live && one.total_files !== null;
		// Without a value it only shows that something goes on.
		if ( counted ) ref.bar.value = this.share( one );
		else ref.bar.removeAttribute( "value" );
		const ran = one.live || one.files > 0 || one.state === "done";
		set( ref.numbers , ran ? [
			counted ? this.t( "progress" , { done: one.done_files.toLocaleString() , total: one.total_files.toLocaleString() , size: Dom.size( one.done_bytes ) , all: Dom.size( one.total_bytes ) } ) : one.live ? this.t( "counting" ) : "",
			counted ? "" : one.unchanged ? this.t( "unchanged" ) : this.t( one.files === 1 ? "files_one" : "files_many" , { count: one.files.toLocaleString() , size: Dom.size( one.bytes ) } ),
			one.written > 0 ? this.t( "written" , { size: Dom.size( one.written ) } ) : "",
			one.renamed > 0 && !one.live ? this.t( one.renamed === 1 ? "renamed_one" : "renamed_many" , { count: one.renamed.toLocaleString() } ) : "",
			one.live && !counted ? this.t( one.folders === 1 ? "folders_one" : "folders_many" , { count: one.folders.toLocaleString() } ) : "",
			one.bytes_per_second ? I18n.get( "merge.per_second" ).replace( "{size}" , () => Dom.size( one.bytes_per_second ) ) : "",
			counted && one.bytes_per_second && one.total_bytes > one.done_bytes ? this.t( "time_left" , { time: MergeScreen.duration( Math.ceil( ( one.total_bytes - one.done_bytes ) / one.bytes_per_second ) ) } ) : "",
		].filter( Boolean ).join( " · " ) : "" );
		Dom.show( ref.numbers , ref.numbers.textContent !== "" );
		set( ref.file , one.file ? MergeScreen.short( one.file ) : "" );
		ref.file.title = one.file;
		Dom.show( ref.file , one.live && one.file !== "" );
		set( ref.problem , one.problem + ( one.retry_at ? " " + this.t( "retry" , { when: new Date( one.retry_at ).toLocaleTimeString( undefined , { timeStyle: "short" } ) } ) : "" ) );
		Dom.show( ref.problem , one.problem !== "" );
		const skipped = JSON.stringify( [ one.skipped_count , one.skipped ] );
		if ( ref.skipped_were !== skipped ) {
			ref.skipped_were = skipped;
			Dom.swap( ref.skipped,
				Dom.el( "summary" , { text: this.t( one.skipped_count === 1 ? "skipped_one" : "skipped_many" , { count: one.skipped_count.toLocaleString() } ) } ),
				Dom.el( "div" , { class: "merge-files mt-2" , children: one.skipped.map( ( file ) => Dom.el( "div" , { class: "merge-file text-break" , children: [
					Dom.el( "div" , { class: "font-monospace" , text: file.path } ),
					Dom.el( "div" , { class: "text-body-secondary" , text: file.problem } ),
				] } ) ) } ) );
		}
		Dom.show( ref.skipped , one.skipped_count > 0 );
		Dom.show( ref.stop , active );
		set( ref.stop , one.stopping ? I18n.get( "merge.stopping" ) : this.t( "stop" ) );
		ref.stop.classList.toggle( "disabled" , one.stopping );
		Dom.show( ref.run , one.state !== "running" );
		Dom.show( ref.rename , one.can_rename && !active );
		ref.run.classList.toggle( "btn-primary" , !one.can_rename );
		ref.run.classList.toggle( "btn-outline-secondary" , one.can_rename );
		set( ref.run , this.t( one.state === "stopped" || one.state === "failed" ? "continue" : "run" ) );
		Dom.show( ref.pause , Boolean( one.at ) );
		set( ref.pause , this.t( one.paused ? "resume" : "pause" ) );
		Dom.show( ref.remove , !active );
	},

	// From 0 to 1. A small file takes its time too, so each counts as some bytes.
	share( one ) {
		const each = 200000;
		const all = one.total_bytes + one.total_files * each;
		return all === 0 ? 1 : Math.min( 1 , ( one.done_bytes + one.done_files * each ) / all );
	},

	// Has those that were left out for their names imported under new ones.
	onRename( one ) {
		const path = "/api/owner/imports/" + encodeURIComponent( one.id );
		return this.act( async () => {
			await Api.post( path , { rename: true } );
			await Api.post( path + "/run" );
		});
	},

	send( one , what , body ) {
		if ( one.stopping ) return Promise.resolve();
		return this.act( () => Api.post( "/api/owner/imports/" + encodeURIComponent( one.id ) + what , body ) );
	},

	async onRemoveImport( one ) {
		if ( await Dom.confirm( this.t( "remove_import_confirm" , { name: one.name } ) ) ) await this.send( one , "/delete" );
	},

	// -----------------------------------------------------------------------
	// The dialog

	path() {
		return Dom.get( "import-path" ).value.split( "/" ).filter( Boolean ).join( "/" );
	},

	async onImport( one , remote ) {
		this.one = one || null;
		try { await Junk.load(); } catch ( error ) { return App.showError( error.message ); }
		const option = ( value , label ) => Dom.el( "option" , { text: label , attrs: { value: value } } );
		if ( !one ) {
			let drives;
			try { [ drives , this.places ] = await Promise.all( [ Repos.get( "/api/owner/drives" ) , ReposScreen.places() ] ); } catch ( error ) { return App.showError( error.message ); }
			const writable = drives.slots.filter( ( slot ) => slot.takes_repos );
			const open = Repos.list.filter( ( repo ) => repo.added && repo.connected && ( repo.location.remote || writable.some( ( slot ) => slot.number === repo.location.slot ) ) );
			if ( this.places.length === 0 ) return App.showError( I18n.get( "backups.no_place" ) );
			const usable = this.list.filter( ( each ) => !each.problem );
			Dom.get( "import-from" ).replaceChildren(
				...usable.map( ( each ) => option( "remote:" + each.name , each.name + " · " + each.kind ) ),
				option( "drive" , this.t( "a_drive" ) ) );
			Dom.get( "import-from" ).value = remote ? "remote:" + remote : Dom.get( "import-from" ).options[ 0 ].value;
			Dom.get( "import-repo" ).replaceChildren( ...open.map( ( repo ) => option( "repo:" + repo.name , repo.name ) ) , option( "new" , this.t( "repo_new" ) ) );
			Dom.get( "import-slot" ).replaceChildren( ...this.places.map( ( place ) => option( place.value , place.label ) ) );
			Dom.get( "import-new-name" ).value = "";
			this.picker.reset();
		}
		Dom.text( Dom.get( "import-title" ) , one ? this.t( "edit_heading" , { name: one.name } ) : this.t( "new_import" ) );
		Dom.get( "import-name" ).value = one ? one.name : "";
		Dom.get( "import-daily" ).checked = Boolean( one && one.at );
		Dom.get( "import-time" ).value = ( one && one.at ) || "03:00";
		Dom.get( "import-rename" ).checked = one ? one.rename : true;
		Dom.get( "import-excludes" ).value = one ? one.excludes.join( "\n" ) : "";
		Junk.show( "import" , one ? one.skip : null );
		Dom.show( Dom.get( "import-where" ) , !one );
		Dom.show( Dom.get( "import-into" ) , !one );
		Dom.show( Dom.get( "import-problem" ) , false );
		Dom.text( Dom.get( "import-save" ) , one ? I18n.get( "ui.save" ) : this.t( "import" ) );
		this.showFields();
		if ( !one ) this.open( "" );
		bootstrap.Modal.getOrCreateInstance( Dom.get( "import-modal" ) ).show();
	},

	remote() {
		const from = Dom.get( "import-from" ).value;
		return from.startsWith( "remote:" ) ? from.slice( 7 ) : "";
	},

	// The name a repo can have, from any text.
	repoName( text ) {
		return text.replace( /[^A-Za-z0-9_-]+/g , "-" ).replace( /^[-_]+|-+$/g , "" ).slice( 0 , 36 ) || "imports";
	},

	showFields() {
		const repo = Dom.get( "import-repo" ).value;
		const fresh = !this.one && repo === "new";
		Dom.show( Dom.get( "import-time-field" ) , Dom.get( "import-daily" ).checked );
		Dom.show( Dom.get( "import-new" ) , fresh );
		// No other kind can have two of one name.
		const from = this.one ? this.one.remote : this.remote();
		Dom.show( Dom.get( "import-rename-field" ) , this.list.some( ( each ) => each.name === from && each.kind === "Google Drive" ) );
		Dom.swap( Dom.get( "import-repo-place" ) , ...( fresh || this.one ? [] : Repos.where( Repos.named( repo.slice( 5 ) ) ) ) );
		const place = this.places.find( ( each ) => each.value === Dom.get( "import-slot" ).value );
		const name = Dom.get( "import-new-name" );
		Dom.swap( Dom.get( "import-slot-note" ) , ...( fresh && place ? Repos.placeNote( this.places , place.value , name.value.trim() || name.placeholder ) : [] ) );
	},

	// Shows what is in a folder, and picks it.
	async open( path ) {
		const list = Dom.get( "import-folders" );
		const note = Dom.get( "import-folder-problem" );
		const number = this.looked += 1;
		const remote = this.remote();
		Dom.get( "import-path" ).value = path;
		Dom.text( note , I18n.get( "ui.loading" ) );
		this.suggest( remote , path );
		let answer;
		try { answer = await Repos.get( "/api/owner/import-folders" , { remote: remote , path: path } ); }
		catch ( error ) { answer = { folders: [] , files: 0 , problem: error.message }; }
		// Another folder was opened meanwhile.
		if ( number !== this.looked ) return;
		const slots = !remote && path === "";
		const place = ( slot ) => this.places.find( ( each ) => each.value === slot );
		list.replaceChildren( ...answer.folders.map( ( name ) => Dom.el( "button" , {
			class: "list-group-item list-group-item-action py-1 text-break" , attrs: { type: "button" , "data-no-track": "" },
			children: [ Repos.icon( slots ? "hdd" : "folder" ) , Dom.el( "span" , { text: " " + ( !slots ? name : place( name ) ? place( name ).label : Repos.fill( "slot_number" , { slot: name } ) ) } ) ],
			on: { click: () => this.open( path ? path + "/" + name : name ) },
		}) ) );
		list.scrollTop = 0;
		const files = this.t( answer.files === 1 ? "in_it_one" : "in_it_many" , { count: answer.files.toLocaleString() } );
		Dom.text( note , answer.problem || ( slots ? this.t( "pick_drive" ) : answer.cut ? this.t( "folders_cut" ) : files ) );
	},

	// What the fields nobody filled in stand for.
	suggest( remote , path ) {
		const parts = path.split( "/" ).filter( Boolean );
		const label = !remote && parts.length > 0 ? this.driveLabel( parts[ 0 ] ) : remote;
		const below = remote ? parts : parts.slice( 1 );
		Dom.get( "import-name" ).placeholder = ( below[ below.length - 1 ] || label || "" ).slice( 0 , 60 );
		Dom.get( "import-put" ).placeholder = "/" + [ label , ...below ].filter( Boolean ).join( "/" );
		Dom.get( "import-new-name" ).placeholder = this.repoName( label || "" );
		this.picker.rename();
		this.showFields();
	},

	driveLabel( slot ) {
		const place = this.places.find( ( each ) => each.value === slot );
		return ( place && place.slot.location.label.replace( /\//g , "-" ) ) || "slot-" + slot;
	},

	async onSave() {
		const problem = Dom.get( "import-problem" );
		const fail = ( text ) => {
			Dom.text( problem , text );
			Dom.show( problem , true );
			problem.scrollIntoView( { block: "nearest" } );
		};
		Dom.show( problem , false );
		const filled = ( id ) => Dom.get( id ).value.trim() || Dom.get( id ).placeholder;
		const daily = Dom.get( "import-daily" ).checked;
		const at = daily ? Dom.get( "import-time" ).value.slice( 0 , 5 ) : "";
		if ( daily && !at ) return fail( I18n.get( "clients.need_time" ) );
		const zone = Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
		const excludes = Dom.get( "import-excludes" ).value.split( "\n" ).map( ( line ) => line.trim() ).filter( Boolean );
		const element = Dom.get( "import-modal" );
		// Closing it half way would hide a new repo's password.
		const hold = ( event ) => event.preventDefault();
		element.addEventListener( "hide.bs.modal" , hold );
		const close = () => new Promise( ( resolve ) => {
			element.removeEventListener( "hide.bs.modal" , hold );
			element.addEventListener( "hidden.bs.modal" , resolve , { once: true } );
			bootstrap.Modal.getOrCreateInstance( element ).hide();
		});
		let made = null;
		try {
			if ( this.one ) {
				const name = Dom.get( "import-name" ).value.trim() || this.one.name;
				await Api.post( "/api/owner/imports/" + encodeURIComponent( this.one.id ) , { name: name , at: at , zone: zone , excludes: excludes , skip: Junk.picked( "import" ) , rename: Dom.get( "import-rename" ).checked } );
				await close();
				return this.load();
			}
			if ( !this.remote() && !this.path() ) return fail( this.t( "pick_drive" ) );
			let repo = Dom.get( "import-repo" ).value.slice( 5 );
			if ( Dom.get( "import-repo" ).value === "new" ) {
				made = await ReposScreen.create( filled( "import-new-name" ) , Dom.get( "import-slot" ).value );
				if ( made.problem ) throw new Error( made.problem );
				repo = made.name;
			}
			const body = { name: filled( "import-name" ) , remote: this.remote() , folder: this.path() , repo: repo , put: filled( "import-put" ) , excludes: excludes , skip: Junk.picked( "import" ) , rename: Dom.get( "import-rename" ).checked , zone: zone };
			if ( at ) body.at = at;
			await Api.post( "/api/owner/imports" , body );
			await close();
			Dom.toast( this.t( "started" , { name: body.name } ) , "ok" );
		} catch ( error ) {
			if ( !made ) return fail( Dom.worded( error ) );
			await close();
			App.showError( this.t( "made_not_added" , { name: made.name , problem: error.message } ) );
		}
		finally { element.removeEventListener( "hide.bs.modal" , hold ); }
		// Whatever else went wrong, nobody can get this password again.
		if ( made ) await ReposScreen.showPassword( made );
		await Repos.refresh();
		await this.load();
	},
};

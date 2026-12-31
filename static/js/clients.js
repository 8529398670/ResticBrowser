// The Clients screen: the linked computers, how each reaches this server, and
// what it backs up, where to and when. The computers do the work: this only
// writes down what they should do, and they ask for it.
const Clients = {
	list: [],
	systems: [],
	// Known before an install command was made, to notice the one it links.
	before: null,
	token: "",
	// The dialog: the computer, the backup that is changed (null for a new
	// one), and the number of the last look into a folder.
	client: null,
	task: null,
	looked: 0,
	// The drives a new repo can be made on.
	places: [],

	async init() {
		Dom.show( Dom.get( "clients-panel" ) , true );
		Dom.onPress( Dom.get( "clients-add" ) , () => this.onAdd() );
		Dom.onPress( Dom.get( "clients-copy" ) , () => Dom.copy( Dom.get( "clients-command" ) ) );
		Dom.get( "clients-system" ).addEventListener( "change" , () => this.showCommand() );
		Dom.onSubmit( Dom.get( "backup-form" ) , async ( event ) => {
			event.preventDefault();
			await this.onSave();
		});
		Dom.onPress( Dom.get( "backup-up" ) , () => this.open( this.above( Dom.get( "backup-path" ).value ) ) );
		Dom.get( "backup-path" ).addEventListener( "change" , () => this.open( Dom.get( "backup-path" ).value.trim() ) );
		Dom.get( "backup-daily" ).addEventListener( "change" , () => this.showFields() );
		Dom.get( "backup-repo" ).addEventListener( "change" , () => this.showFields() );
		Dom.get( "backup-slot" ).addEventListener( "change" , () => this.showFields() );
		Changes.watch( "clients" , {
			screen: "clients",
			refresh: () => this.refresh(),
			// A redraw would take an open menu away.
			hold: () => Boolean( Dom.get( "clients-list" ).querySelector( ".dropdown-menu.show" ) ),
		});
		window.addEventListener( "repos" , () => this.render() );
		await this.refresh();
	},

	t( key , values ) {
		return Object.entries( values || {} ).reduce( ( text , [ name , value ] ) => text.replace( "{" + name + "}" , () => value ) , I18n.get( "clients." + key ) );
	},

	path( client , rest ) {
		return "/api/owner/clients/" + encodeURIComponent( client.id ) + ( rest || "" );
	},

	async refresh() {
		const answer = await Repos.get( "/api/owner/clients" );
		this.list = answer.clients;
		this.systems = answer.systems;
		const fresh = this.before && this.list.find( ( client ) => !this.before.includes( client.id ) );
		if ( fresh ) {
			this.before = null;
			this.token = "";
			Dom.text( Dom.get( "clients-command" ) , "" );
			Dom.show( Dom.get( "clients-install" ) , false );
			Dom.toast( this.t( "linked" , { name: fresh.name } ) , "ok" );
		}
		this.render();
	},

	// Runs a call, says what went wrong, and shows how things are now.
	async act( work , done ) {
		try {
			await work();
			if ( done ) Dom.toast( done , "ok" );
			await this.refresh();
		} catch ( error ) { App.showError( error.message ); }
	},

	// -----------------------------------------------------------------------
	// Computers

	async onAdd() {
		if ( this.systems.length === 0 ) return App.showError( this.t( "not_built" ) );
		const isLocal = [ "localhost" , "127.0.0.1" , "[::1]" ].includes( location.hostname );
		if ( location.protocol !== "https:" && !isLocal ) return App.showError( this.t( "needs_https" ) );
		try {
			const made = await Api.post( "/api/owner/clients/install" , { name: "" } );
			this.before = this.list.map( ( client ) => client.id );
			this.token = made.token;
			const time = new Date( made.expires_at ).toLocaleTimeString( undefined , { timeStyle: "short" } );
			Dom.text( Dom.get( "clients-expires" ) , this.t( "expires" , { time: time } ) );
			Dom.get( "clients-system" ).value = /Windows/.test( navigator.userAgent ) ? "windows" : "unix";
			this.showCommand();
			Dom.show( Dom.get( "clients-install" ) , true );
			Dom.reveal( Dom.get( "clients-install" ) );
		} catch ( error ) { App.showError( error.message ); }
	},

	showCommand() {
		const from = location.origin;
		const command = Dom.get( "clients-system" ).value === "windows"
			? `& ([scriptblock]::Create((irm ${from}/api/client/install.ps1))) ${from} ${this.token}`
			: `curl -fsSL ${from}/api/client/install.sh | sh -s -- ${from} ${this.token}`;
		Dom.text( Dom.get( "clients-command" ) , command );
	},

	async onRename( client ) {
		await Dom.form( {
			title: this.t( "rename" ),
			fields: [ { name: "name" , label: this.t( "name" ) , value: client.name , required: true , maxLength: 60 } ],
			save: ( values ) => Api.post( this.path( client ) , values ),
		});
		await this.refresh();
	},

	async onConnection( client ) {
		const hosts = client.ssh_hosts.includes( client.ssh_host ) || !client.ssh_host ? client.ssh_hosts : [ client.ssh_host , ...client.ssh_hosts ];
		await Dom.form( {
			title: this.t( "connection_heading" , { name: client.name } ),
			fields: [ { name: "ssh_host" , label: this.t( "connection" ) , type: "select" , value: client.ssh_host , help: this.t( "connection_help" ),
				options: [ { value: "" , label: this.t( "https" ) } , ...hosts.map( ( host ) => ( { value: host , label: this.t( "ssh_host" , { host: host } ) } ) ) ] } ],
			save: ( values ) => Api.post( this.path( client ) , values ),
		});
		await this.refresh();
	},

	async onUnlink( client ) {
		if ( !( await Dom.confirm( this.t( "unlink_confirm" , { name: client.name } ) ) ) ) return;
		await this.act( () => Api.post( this.path( client , "/delete" ) ) , this.t( "unlinked" , { name: client.name } ) );
	},

	// -----------------------------------------------------------------------
	// Backups

	call( client , task , what , body ) {
		return Api.post( this.path( client , "/tasks/" + encodeURIComponent( task.id ) + what ) , body );
	},

	async onRemove( client , task ) {
		if ( !( await Dom.confirm( this.t( "remove_confirm" , { name: task.name } ) ) ) ) return;
		await this.act( () => this.call( client , task , "/delete" ) , this.t( "removed" , { name: task.name } ) );
	},

	async onHistory( client , task , holder ) {
		if ( holder.childElementCount > 0 ) return Dom.clear( holder );
		try {
			const runs = ( await Repos.get( this.path( client , "/tasks/" + encodeURIComponent( task.id ) + "/runs" ) ) ).runs;
			Dom.swap( holder , Dom.el( "div" , { class: "fw-semibold small mt-2" , text: this.t( "history_heading" , { name: task.name } ) } ),
				...runs.map( ( run ) => Dom.el( "div" , { class: "small mt-1" , children: this.outcome( run ) } ) ),
				...( runs.length === 0 ? [ Dom.el( "div" , { class: "small" , text: this.t( "never" ) } ) ] : [] ) );
		} catch ( error ) { App.showError( error.message ); }
	},

	// Repos only this computer backs up to, and those it can share.
	repos( client ) {
		const users = ( repo ) => this.list.filter( ( other ) => other.tasks.some( ( task ) => task.repo === repo.name ) );
		const open = Repos.list.filter( ( repo ) => repo.accepts_backups );
		const isOwn = ( repo ) => { const all = users( repo ); return all.length === 1 && all[ 0 ].id === client.id; };
		return { own: open.filter( isOwn ) , shared: open.filter( ( repo ) => !isOwn( repo ) ) };
	},

	repoName( client ) {
		return client.name.replace( /[^A-Za-z0-9_-]+/g , "-" ).replace( /^[-_]+|-+$/g , "" ).slice( 0 , 36 ) || "computer";
	},

	// Makes a repo named after the computer. A name can be taken by a repo here
	// or by a folder on the drive, so the server is asked for the next one.
	async createFor( client , slot ) {
		const base = this.repoName( client );
		for ( let number = 1; ; number += 1 ) {
			try {
				return await ReposScreen.create( number === 1 ? base : base + "-" + number , slot );
			} catch ( error ) {
				if ( error.status !== 409 || number === 20 ) throw error;
			}
		}
	},

	async onBackup( client , task ) {
		this.client = client;
		this.task = task || null;
		const own = this.repos( client );
		let places = [];
		try {
			await Junk.load();
			if ( !task ) places = await ReposScreen.places();
		} catch ( error ) { return App.showError( error.message ); }
		const option = ( value , label ) => Dom.el( "option" , { text: label , attrs: { value: value } } );
		Dom.get( "backup-repo" ).replaceChildren(
			...own.own.map( ( repo ) => option( "own:" + repo.name , this.t( "repo_own" , { name: repo.name } ) ) ),
			option( "new" , this.t( "repo_new" ) ),
			...own.shared.map( ( repo ) => option( "shared:" + repo.name , this.t( "repo_shared" , { name: repo.name } ) ) ) );
		this.places = places;
		Dom.get( "backup-slot" ).replaceChildren( ...places.map( ( place ) => option( place.value , place.label ) ) );
		Dom.text( Dom.get( "backup-title" ) , task ? this.t( "edit_heading" , { name: task.name } ) : this.t( "new_backup" ) );
		Dom.get( "backup-name" ).value = task ? task.name : "";
		Dom.get( "backup-daily" ).checked = task ? Boolean( task.at ) : true;
		Dom.get( "backup-time" ).value = ( task && task.at ) || "03:00";
		Dom.get( "backup-excludes" ).value = task ? task.excludes.join( "\n" ) : "";
		Junk.show( "backup" , task ? task.skip : null );
		Dom.show( Dom.get( "backup-where" ) , !task );
		Dom.show( Dom.get( "backup-into" ) , !task );
		Dom.show( Dom.get( "backup-problem" ) , false );
		this.showFields();
		if ( !task ) {
			Dom.get( "backup-drives" ).replaceChildren( ...client.drives.map( ( drive ) => Dom.el( "button" , {
				class: "btn btn-sm btn-outline-secondary" , attrs: { type: "button" , title: drive.path },
				children: [ Repos.icon( "hdd" ) , Dom.el( "span" , { text: " " + drive.name } ) ],
				on: { click: () => this.open( drive.path === "/" ? client.home : drive.path ) },
			}) ) );
			this.open( client.home );
		}
		bootstrap.Modal.getOrCreateInstance( Dom.get( "backup-modal" ) ).show();
	},

	showFields() {
		const repo = Dom.get( "backup-repo" ).value;
		Dom.show( Dom.get( "backup-time-field" ) , Dom.get( "backup-daily" ).checked );
		Dom.show( Dom.get( "backup-drive-field" ) , !this.task && repo === "new" );
		Dom.text( Dom.get( "backup-repo-help" ) , this.t( repo.startsWith( "shared:" ) ? "help_shared" : "help_own" ) );
		Dom.swap( Dom.get( "backup-repo-place" ) , ...Repos.where( Repos.named( repo.slice( repo.indexOf( ":" ) + 1 ) ) ) );
		const place = this.places.find( ( one ) => one.value === Dom.get( "backup-slot" ).value );
		Dom.swap( Dom.get( "backup-slot-note" ) , ...( place ? Repos.placeNote( this.places , place.value , this.repoName( this.client ) ) : [] ) );
	},

	mark( path ) {
		return path.includes( "\\" ) ? "\\" : "/";
	},

	above( path ) {
		const mark = this.mark( path );
		const parts = path.replace( /[\\/]+$/ , "" ).split( mark );
		if ( parts.length < 2 ) return path;
		parts.pop();
		return parts.length === 1 ? parts[ 0 ] + mark : parts.join( mark );
	},

	// Shows what is in a folder of the computer, and picks it.
	async open( path ) {
		const list = Dom.get( "backup-folders" );
		const note = Dom.get( "backup-folder-problem" );
		const number = this.looked += 1;
		Dom.get( "backup-path" ).value = path;
		Dom.text( note , I18n.get( "ui.loading" ) );
		let answer;
		try {
			answer = await Repos.get( this.path( this.client , "/folders" ) , { path: path } );
		} catch ( error ) {
			answer = { folders: [] , problem: this.client.online ? error.message : this.t( "offline_pick" ) };
		}
		// Another folder was opened meanwhile.
		if ( number !== this.looked ) return;
		const base = path + ( /[\\/]$/.test( path ) ? "" : this.mark( path ) );
		list.replaceChildren( ...answer.folders.map( ( name ) => Dom.el( "button" , {
			class: "list-group-item list-group-item-action py-1 text-break" , attrs: { type: "button" , "data-no-track": "" },
			children: [ Repos.icon( "folder" ) , Dom.el( "span" , { text: " " + name } ) ],
			on: { click: () => this.open( base + name ) },
		}) ) );
		list.scrollTop = 0;
		Dom.text( note , answer.problem || ( answer.cut ? this.t( "folders_cut" ) : answer.folders.length === 0 ? this.t( "folders_none" ) : "" ) );
		const suggested = path.replace( /[\\/]+$/ , "" ).split( /[\\/]/ ).pop();
		Dom.get( "backup-name" ).placeholder = suggested || this.client.name;
	},

	async onSave() {
		const problem = Dom.get( "backup-problem" );
		const fail = ( text ) => {
			Dom.text( problem , text );
			Dom.show( problem , true );
			problem.scrollIntoView( { block: "nearest" } );
		};
		Dom.show( problem , false );
		const daily = Dom.get( "backup-daily" ).checked;
		const at = daily ? Dom.get( "backup-time" ).value.slice( 0 , 5 ) : "";
		const path = Dom.get( "backup-path" ).value.trim();
		const name = Dom.get( "backup-name" ).value.trim() || ( this.task ? this.task.name : Dom.get( "backup-name" ).placeholder.slice( 0 , 60 ) );
		const excludes = Dom.get( "backup-excludes" ).value.split( "\n" ).map( ( line ) => line.trim() ).filter( Boolean );
		if ( daily && !at ) return fail( this.t( "need_time" ) );
		if ( !this.task && !path ) return fail( this.t( "need_folder" ) );
		const client = this.client;
		const element = Dom.get( "backup-modal" );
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
			if ( this.task ) {
				await this.call( client , this.task , "" , { name: name , at: at , excludes: excludes , skip: Junk.picked( "backup" ) } );
				await close();
				return this.refresh();
			}
			const choice = Dom.get( "backup-repo" ).value;
			let repo = choice.slice( choice.indexOf( ":" ) + 1 );
			if ( choice === "new" ) {
				const slot = Dom.get( "backup-slot" ).value;
				if ( !slot ) return fail( I18n.get( "backups.no_writable" ) );
				made = await this.createFor( client , slot );
				if ( made.problem ) throw new Error( made.problem );
				repo = made.name;
			}
			const task = { name: name , path: path , repo: repo , excludes: excludes , skip: Junk.picked( "backup" ) };
			if ( at ) task.at = at;
			await Api.post( this.path( client , "/tasks" ) , task );
			await close();
			Dom.toast( this.t( "added_toast" , { name: name } ) , "ok" );
		} catch ( error ) {
			if ( !made ) return fail( Dom.worded( error ) );
			await close();
			App.showError( this.t( "made_not_added" , { name: made.name , problem: error.message } ) );
		}
		finally { element.removeEventListener( "hide.bs.modal" , hold ); }
		// Whatever else went wrong, nobody can get this password again.
		if ( made ) await ReposScreen.showPassword( made );
		await Repos.refresh();
		await this.refresh();
	},

	// -----------------------------------------------------------------------
	// Drawing

	small( text , tone ) {
		return Dom.el( "div" , { class: "small text-break " + ( tone || "text-body-secondary" ) , text: text } );
	},

	outcome( run ) {
		const tones = { running: "primary" , done: "success" , partial: "warning" , failed: "danger" , cancelled: "secondary" };
		const parts = [ Dom.badge( this.t( "state_" + run.state ) , tones[ run.state ] ) , document.createTextNode( " " ) , Dom.when( run.ended_at || run.started_at , "" ) ];
		if ( run.state === "running" ) {
			const share = run.bytes_total > 0 ? Math.min( 100 , Math.round( 100 * run.bytes_done / run.bytes_total ) ) : 0;
			const bar = Dom.el( "div" , { class: "progress-bar" } );
			bar.style.width = share + "%";
			parts.push( Dom.el( "div" , { class: "progress mt-1" , attrs: { role: "progressbar" , "aria-valuenow": share , "aria-valuemin": 0 , "aria-valuemax": 100 , "aria-label": this.t( "state_running" ) } , children: [ bar ] } ) );
			if ( run.bytes_total > 0 ) parts.push( this.small( this.t( "progress" , { done: Dom.size( run.bytes_done ) , total: Dom.size( run.bytes_total ) } ) ) );
		} else if ( run.state === "done" || run.state === "partial" ) {
			parts.push( this.small( run.snapshot ? this.t( "added" , { size: Dom.size( run.bytes_added ) } ) : this.t( "nothing_new" ) ) );
		}
		if ( run.problem ) parts.push( this.small( run.problem , "text-body" ) );
		return parts;
	},

	// When it runs, and what it waits for.
	when( client , task ) {
		const parts = [ Dom.el( "div" , { text: task.at ? this.t( "every_day" , { time: task.at } ) : this.t( "when_asked" ) } ) ];
		const repo = Repos.named( task.repo );
		if ( task.last_run && task.last_run.state === "running" ) return parts;
		if ( repo && !repo.accepts_backups ) parts.push( this.small( this.t( "repo_closed" , { name: task.repo } ) , "text-body" ) );
		else if ( task.missing ) parts.push( this.small( this.t( "missing" ) , "text-body" ) );
		else if ( task.wanted ) parts.push( this.small( this.t( client.online ? "starting" : "waiting" ) ) );
		else if ( task.paused ) parts.push( Dom.badge( this.t( "paused" ) ) );
		else if ( task.next ) parts.push( this.small( this.t( "next" , { when: Repos.time( task.next ) } ) ) );
		return parts;
	},

	row( client , task ) {
		const history = Dom.el( "div" , { attrs: { "data-history": task.id } } );
		const button = ( key , run , tone = "secondary" ) => Dom.el( "button" , { class: "btn btn-sm btn-outline-" + tone , text: this.t( key ) , attrs: { type: "button" } , on: { click: run } } );
		const isRunning = Boolean( task.last_run && task.last_run.state === "running" );
		const first = isRunning
			? button( "cancel" , () => this.act( () => this.call( client , task , "/cancel" ) ) )
			: button( "run" , () => this.act( () => this.call( client , task , "/run" ) , this.t( "run_asked" , { name: task.name } ) ) );
		const last = task.last_run ? this.outcome( task.last_run ) : [ document.createTextNode( this.t( "never" ) ) ];
		if ( task.last_run && [ "failed" , "cancelled" ].includes( task.last_run.state ) && task.last_success ) {
			last.push( this.small( this.t( "last_success" , { when: Repos.time( task.last_success ) } ) ) );
		}
		return Dom.el( "tr" , { attrs: { "data-key": "task-" + task.id } , children: [
			Dom.el( "td" , { children: [ Dom.el( "div" , { class: "fw-semibold" , text: task.name } ) , this.small( task.path ) , ...( task.drive_name && task.drive_name !== task.path ? [ this.small( this.t( "on_drive" , { name: task.drive_name } ) ) ] : [] ) ] } ),
			Dom.el( "td" , { children: [ Dom.el( "div" , { text: task.repo } ) , ...Repos.where( Repos.named( task.repo ) ) ] } ),
			Dom.el( "td" , { children: this.when( client , task ) } ),
			Dom.el( "td" , { children: last.concat( history ) } ),
			Dom.el( "td" , { children: [ Dom.rowActions( task.name , [
				first,
				button( "edit" , () => this.onBackup( client , task ) ),
				button( task.paused ? "resume" : "pause" , () => this.act( () => this.call( client , task , "" , { paused: !task.paused } ) ) ),
				button( "history" , () => this.onHistory( client , task , history ) ),
				button( "remove" , () => this.onRemove( client , task ) , "danger" ),
			] , 1 ) ] } ),
		]});
	},

	card( client ) {
		const button = ( key , run , tone = "outline-secondary" ) => Dom.el( "button" , { class: "btn btn-sm btn-" + tone , text: this.t( key ) , attrs: { type: "button" } , on: { click: run } } );
		const facts = [ client.hostname , client.system , client.via === "ssh" ? this.t( "via_ssh" , { host: client.ssh_host } ) : this.t( "via_https" ) ];
		if ( !client.online && client.last_seen ) facts.push( this.t( "last_seen" , { when: Repos.time( client.last_seen ) } ) );
		const drives = client.drives.map( ( drive ) => Dom.el( "li" , { class: "small text-body-secondary text-break" , children: [
			Repos.icon( "hdd" ),
			Dom.el( "span" , { class: "ms-1" , text: this.t( "free" , { name: drive.name , free: Dom.size( drive.free_bytes ) , total: Dom.size( drive.total_bytes ) } ) } ),
			...( drive.path === drive.name ? [] : [ Dom.el( "span" , { class: "font-monospace ms-2" , text: drive.path } ) ] ),
		]}) );
		const id = "client-" + client.id;
		const heads = [ "backup" , "repo" , "when" , "last" , "actions" ].map( ( key ) => Dom.el( "th" , { text: this.t( "table_" + key ) , attrs: { scope: "col" } } ) );
		const table = Dom.el( "table" , { class: "table table-hover align-middle mb-0" , attrs: { "aria-labelledby": id } , children: [
			Dom.el( "thead" , { children: [ Dom.el( "tr" , { children: heads } ) ] } ),
			Dom.el( "tbody" , { children: client.tasks.map( ( task ) => this.row( client , task ) ) } ),
		]});
		return Dom.el( "section" , { class: "card" , attrs: { "data-key": id } , children: [ Dom.el( "div" , { class: "card-body" , children: [
			Dom.el( "div" , { class: "d-flex flex-wrap justify-content-between align-items-start gap-2" , children: [
				Dom.el( "h3" , { class: "card-title mb-0 d-flex flex-wrap align-items-center gap-2" , attrs: { id: id } , children: [
					Dom.el( "span" , { class: "text-break" , text: client.name } ),
					Dom.badge( this.t( client.online ? "online" : "offline" ) , client.online ? "success" : "secondary" ),
				]}),
				Dom.rowActions( client.name , [
					button( "new_backup" , () => this.onBackup( client ) , "primary" ),
					button( "connection" , () => this.onConnection( client ) ),
					button( "rename" , () => this.onRename( client ) ),
					button( "unlink" , () => this.onUnlink( client ) , "outline-danger" ),
				] , 1 ),
			]}),
			this.small( facts.join( " · " ) ),
			Dom.el( "ul" , { class: "list-unstyled mt-1 mb-0" , children: drives } ),
			...( client.ssh_problem ? [ this.small( client.ssh_problem , "text-body" ) ] : [] ),
			client.tasks.length > 0
				? Dom.el( "div" , { class: "table-responsive mt-3" , children: [ table ] } )
				: Dom.el( "p" , { class: "text-body-secondary mt-3 mb-0" , text: this.t( "no_backups" ) } ),
		]})]});
	},

	render() {
		// An open history stays open.
		const open = new Map( Dom.all( "[data-history]" , Dom.get( "clients-list" ) ).filter( ( holder ) => holder.childElementCount > 0 ).map( ( holder ) => [ holder.dataset.history , [ ...holder.childNodes ] ] ) );
		const cards = this.list.map( ( client ) => this.card( client ) );
		if ( cards.length === 0 ) cards.push( Dom.el( "section" , { class: "card" , children: [ Dom.el( "div" , { class: "card-body text-body-secondary" , text: this.t( "none" ) } ) ] } ) );
		cards.forEach( ( card ) => Dom.all( "[data-history]" , card ).forEach( ( holder ) => holder.append( ...( open.get( holder.dataset.history ) || [] ) ) ) );
		Dom.swap( Dom.get( "clients-list" ) , ...cards );
	},
};

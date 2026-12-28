// The Repos screen: what is known of each repo, how its scan is doing, and
// every snapshot.
const ReposScreen = {
	init() {
		const button = Dom.get( "repos-refresh" );
		Dom.show( button , Repos.isAdmin );
		Dom.onPress( button , () => this.onRefresh() );
		Dom.show( Dom.get( "repos-add" ) , Repos.isOwner );
		Dom.onPress( Dom.get( "repos-add" ) , () => this.onAdd() );
		Dom.show( Dom.get( "repos-create" ) , Repos.isOwner );
		Dom.onPress( Dom.get( "repos-create" ) , () => this.onCreate() );
		Dom.onPress( Dom.get( "repo-password-copy" ) , () => Dom.copy( Dom.get( "repo-password-value" ) ) );
		Dom.show( Dom.get( "repos-location" ) , Repos.isAdmin );
		this.render();
		window.addEventListener( "repos" , ( event ) => {
			this.render();
			if ( event.detail.changed ) this.renderSnapshots();
			// Looking in the slots takes a moment, so not at every step of a scan.
			if ( Nav.current() === "repos" && !Repos.list.some( ( repo ) => repo.scanning ) ) this.loadDrives();
		});
		window.addEventListener( "nav" , ( event ) => {
			if ( event.detail.screen !== "repos" ) return;
			this.renderSnapshots();
			this.loadDrives();
		});
	},

	async onRefresh() {
		try {
			await Api.post( "/api/refresh" );
			Dom.toast( I18n.get( "backups.refresh_started" ) , "ok" );
		} catch ( error ) {
			App.showError( error.status === 409 ? I18n.get( "backups.refresh_running" ) : error.message );
		}
	},

	// Only what the server found on the drives can be added, so there is a list
	// to pick from and no path to type.
	async onAdd() {
		let drives;
		try {
			drives = await Repos.get( "/api/owner/drives" );
		} catch ( error ) {
			App.showError( error.message );
			return;
		}
		const found = drives.repos.filter( ( repo ) => !repo.added_as );
		if ( found.length === 0 ) {
			const why = !drives.enabled ? "slots_off" : drives.slots.length === 0 ? "slots_empty" : drives.repos.length > 0 ? "all_added" : "none_found";
			App.showError( I18n.get( "backups." + why ) );
			return;
		}
		const place = ( repo ) => {
			const slot = drives.slots.find( ( one ) => one.number === repo.slot );
			const drive = slot ? Repos.driveName( slot.location ) : "";
			const path = repo.path.split( "/" ).slice( 1 ).join( "/" ) || "/";
			return drive ? Repos.fill( "repo_place_named" , { drive: drive , slot: repo.slot , path: path } ) : Repos.fill( "repo_place" , { slot: repo.slot , path: path } );
		};
		const added = await Dom.form( {
			title: I18n.get( "backups.add_repo" ),
			submit: I18n.get( "backups.add_submit" ),
			fields: [
				{ name: "path" , label: I18n.get( "backups.add_which" ) , type: "select" , options: found.map( ( repo ) => ( { value: repo.path , label: place( repo ) } ) ),
					help: drives.cut ? I18n.get( "backups.add_cut" ) : "" },
				{ name: "name" , label: I18n.get( "backups.add_name" ) , maxLength: 40 , help: I18n.get( "backups.add_name_help" ) },
				{ name: "password" , label: I18n.get( "backups.password_label" ) , type: "password" , required: true , maxLength: 1000 , help: I18n.get( "backups.password_help" ) },
			],
			note: ( values ) => {
				const repo = found.find( ( one ) => one.path === values.path );
				return repo ? [ Dom.el( "code" , { class: "text-break" , text: repo.full_path } ) ] : [];
			},
			save: async ( values ) => {
				const folder = values.path.split( "/" ).pop().replace( /[^A-Za-z0-9_-]+/g , "-" ).replace( /^[-_]+/ , "" ).slice( 0 , 40 );
				const name = values.name || folder;
				await Api.post( "/api/owner/repos" , { name: name , path: values.path , password: values.password } );
				return name;
			},
		});
		if ( added ) Dom.toast( Repos.fill( "repo_added" , { name: added } ) , "ok" );
	},

	// The drives a new repo can be made on, as options of a select.
	async places() {
		const drives = await Repos.get( "/api/owner/drives" );
		return drives.slots.filter( ( slot ) => slot.takes_repos ).map( ( slot ) => ( {
			value: String( slot.number ),
			label: Repos.slotOption( slot ),
			slot: slot,
		} ) );
	},

	async onCreate() {
		let places;
		try { places = await this.places(); } catch ( error ) { return App.showError( error.message ); }
		if ( places.length === 0 ) return App.showError( I18n.get( "backups.no_writable" ) );
		const made = await Dom.form( {
			title: I18n.get( "backups.create_repo" ),
			fields: [
				{ name: "name" , label: I18n.get( "backups.table_name" ) , required: true , maxLength: 40 , help: I18n.get( "backups.create_name_help" ) },
				{ name: "slot" , label: I18n.get( "backups.create_slot" ) , type: "select" , options: places },
			],
			note: ( values ) => Repos.slotNote( places.find( ( place ) => place.value === values.slot ).slot , values.name ),
			save: ( values ) => this.create( values.name , values.slot ),
		});
		if ( !made ) return;
		if ( made.problem ) App.showError( made.problem );
		await this.showPassword( made );
	},

	// The password is made here, so it is known even if the answer never comes.
	// Only a plain refusal means there is no repo; after anything else there may
	// be one, and what went wrong is answered with the password.
	async create( name , slot ) {
		const password = Repos.newPassword();
		const made = { name: name , password: password , problem: "" };
		try {
			await Api.post( "/api/owner/repos/create" , { name: name , slot: Number( slot ) , password: password } );
		} catch ( error ) {
			if ( error.status >= 400 && error.status < 500 ) throw error;
			made.problem = error.message;
		}
		return made;
	},

	// Resolves once it was said to be saved. The page forgets it then.
	showPassword( made ) {
		const element = Dom.get( "repo-password-modal" );
		const value = Dom.get( "repo-password-value" );
		Dom.text( Dom.get( "repo-password-title" ) , Repos.fill( "new_password" , { name: made.name } ) );
		Dom.text( value , made.password );
		return new Promise( ( resolve ) => {
			element.addEventListener( "hidden.bs.modal" , () => {
				Dom.text( value , "" );
				resolve();
			} , { once: true } );
			bootstrap.Modal.getOrCreateInstance( element ).show();
		});
	},

	async onAccepts( repo ) {
		const accepts = !repo.accepts_backups;
		try {
			await Api.post( "/api/owner/repos/" + encodeURIComponent( repo.name ) + "/accepts-backups" , { accepts: accepts } );
			await Repos.refresh();
			Dom.toast( Repos.fill( accepts ? "accepts_on_done" : "accepts_off_done" , { name: repo.name } ) , "ok" );
		} catch ( error ) { App.showError( error.message ); }
	},

	async onPassword( repo ) {
		const saved = await Dom.form( {
			title: Repos.fill( "password_heading" , { name: repo.name } ),
			fields: [ { name: "password" , label: I18n.get( "backups.password_label" ) , type: "password" , required: true , maxLength: 1000 , help: I18n.get( "backups.password_change_help" ) } ],
			save: async ( values ) => { await Api.post( "/api/owner/repos/" + encodeURIComponent( repo.name ) + "/password" , values ); },
		});
		if ( saved ) Dom.toast( I18n.get( "backups.password_saved" ) , "ok" );
	},

	// No undo: the password is gone, so it asks first.
	async onRemove( repo ) {
		if ( !( await Dom.confirm( Repos.fill( "remove_confirm" , { name: repo.name } ) ) ) ) return;
		try {
			await Api.post( "/api/owner/repos/" + encodeURIComponent( repo.name ) + "/delete" );
			Dom.toast( Repos.fill( "repo_removed" , { name: repo.name } ) , "ok" );
		} catch ( error ) { App.showError( error.message ); }
	},

	async onMap( repo ) {
		try {
			await Api.post( "/api/maps" , { repo: repo.name } );
			Dom.toast( Repos.fill( "map_started" , { name: repo.name } ) , "ok" );
		} catch ( error ) { App.showError( error.message ); }
	},

	map( repo ) {
		if ( repo.mapping ) return [ Dom.badge( I18n.get( "backups.map_making" ) , "primary" ) ];
		const parts = [ Dom.when( repo.map && repo.map.made_at , I18n.get( "backups.map_none" ) ) ];
		if ( repo.map ) parts.push( Dom.el( "div" , { class: "small text-body-secondary" , text: Dom.size( repo.map.bytes ) } ) );
		if ( repo.map_problem ) parts.push( Dom.el( "div" , { class: "small text-break mt-1" , text: Repos.fill( "map_failed" , { problem: repo.map_problem } ) } ) );
		return parts;
	},

	actions( repo ) {
		const button = ( key , run , tone = "secondary" ) => Dom.el( "button" , { class: "btn btn-sm btn-outline-" + tone , text: I18n.get( "backups." + key ) , attrs: { type: "button" } , on: { click: run } } );
		const buttons = [];
		if ( Repos.isAdmin && repo.connected ) {
			const make = button( "map_make" , () => this.onMap( repo ) );
			make.disabled = repo.mapping;
			buttons.push( make );
		}
		if ( Repos.isAdmin && repo.map ) {
			buttons.push( Dom.el( "a" , { class: "btn btn-sm btn-outline-secondary" , text: I18n.get( "backups.map_download" ),
				attrs: { href: "/api/maps/download" + Api.query( { id: repo.map.id } ) , download: "" } } ) );
		}
		if ( Repos.isOwner && repo.added ) {
			buttons.push( button( repo.accepts_backups ? "accepts_off" : "accepts_on" , () => this.onAccepts( repo ) ) );
			if ( repo.connected ) buttons.push( button( "move_button" , () => Moves.onMove( repo ) ) );
			buttons.push( button( "password_button" , () => this.onPassword( repo ) ) , button( "remove_button" , () => this.onRemove( repo ) , "danger" ) );
		}
		// The table is wide as it is, so only the first button shows.
		return buttons.length > 0 ? [ Dom.rowActions( repo.name , buttons , 1 ) ] : [];
	},

	status( repo ) {
		if ( repo.scanning ) return Dom.badge( Repos.fill( "status_scanning" , { count: repo.folders_read.toLocaleString() } ) , "primary" );
		if ( !repo.connected ) return Dom.badge( I18n.get( "backups.status_disconnected" ) , "warning" );
		if ( repo.problem ) return Dom.badge( I18n.get( "backups.status_failed" ) , "danger" );
		return Dom.badge( I18n.get( "backups.status_ready" ) , "success" );
	},

	// ---- the drives in the slots ----

	async loadDrives() {
		if ( !Repos.isOwner || this.loadingDrives ) return;
		this.loadingDrives = true;
		try {
			const drives = await Repos.get( "/api/owner/drives" );
			Dom.show( Dom.get( "drives-card" ) , drives.enabled );
			if ( drives.enabled ) this.renderDrives( drives );
		} catch ( error ) { App.showError( error.message ); } finally { this.loadingDrives = false; }
	},

	renderDrives( drives ) {
		const small = ( text ) => Dom.el( "div" , { class: "small text-body-secondary text-break" , text: text } );
		const rows = Array.from( { length: drives.count } , ( _ , index ) => index + 1 ).map( ( number ) => {
			const slot = drives.slots.find( ( one ) => one.number === number );
			const cells = slot ? this.driveCells( drives , slot , small ) : [ [ small( I18n.get( "backups.slot_empty" ) ) ] , [] , [] , [] ];
			return Dom.el( "tr" , { attrs: { "data-key": "slot-" + number } , children: [
				Dom.el( "td" , { class: "fw-semibold" , text: String( number ) } ),
				...cells.map( ( children ) => Dom.el( "td" , { children: children } ) ),
			]});
		});
		Dom.swap( Dom.get( "drives-table" ).querySelector( "tbody" ) , ...rows );
		Pager.label( "drives-table" );
	},

	driveCells( drives , slot , small ) {
		const place = slot.location;
		const inside = drives.repos.filter( ( repo ) => repo.slot === slot.number );
		const space = place.total_bytes ? Repos.fill( "free_of" , { free: Dom.size( place.free_bytes || 0 ) , total: Dom.size( place.total_bytes ) } ) : "";
		return [
			[ Dom.el( "div" , { class: "fw-semibold text-break" , text: Repos.driveName( place ) || Repos.fill( "slot_number" , { slot: slot.number } ) } ) , small( Repos.driveFacts( place ) ) ],
			[ Dom.el( "div" , { class: "small text-break font-monospace app-place" , text: place.path } ) ],
			[ Dom.badge( I18n.get( slot.takes_repos ? "backups.drive_takes" : "backups.drive_read_only" ) , slot.takes_repos ? "success" : "secondary" ) , small( space ) ],
			inside.map( ( repo ) => Dom.el( "div" , { children: [
				Dom.el( "span" , { class: "text-break" , text: repo.added_as || repo.path.split( "/" ).pop() } ),
				...( repo.added_as ? [] : [ document.createTextNode( " " ) , Dom.badge( I18n.get( "backups.not_added" ) ) ] ),
				...( repo.old_copy ? [
					document.createTextNode( " " ) , Dom.badge( I18n.get( "moves.old_copy" ) , "warning" ) , document.createTextNode( " " ),
					Dom.el( "button" , { class: "btn btn-sm btn-outline-danger my-1" , text: I18n.get( "moves.delete_old" ) , attrs: { type: "button" , "aria-label": I18n.get( "moves.delete_old_label" ).replace( "{name}" , () => repo.added_as ) } , on: { click: () => Moves.onDeleteOld( repo , slot ) } } ),
				] : [] ),
			] , attrs: { title: repo.full_path } } ) ),
		];
	},

	render() {
		const rows = Repos.list.map( ( repo ) => Dom.el( "tr" , { attrs: { "data-key": "repo-" + repo.name } , children: [
			Dom.el( "td" , { class: "fw-semibold" , text: repo.name } ),
			Dom.el( "td" , { children: [ this.status( repo ) ].concat( repo.accepts_backups ? [ Dom.el( "div" , { class: "small mt-1" , text: I18n.get( "backups.accepts" ) } ) ] : [] , repo.writable && !repo.accepts_backups ? [ Dom.el( "div" , { class: "small mt-1" , text: I18n.get( "backups.drive_writable" ) } ) ] : [] , repo.problem && !repo.scanning ? [ Dom.el( "div" , { class: "small text-break mt-1" , text: repo.problem } ) ] : [] ) } ),
			...( Repos.isAdmin ? [ Dom.el( "td" , { children: Repos.where( repo ) } ) ] : [] ),
			Dom.el( "td" , { text: repo.snapshots.toLocaleString() } ),
			Dom.el( "td" , { text: repo.files.toLocaleString() } ),
			Dom.el( "td" , { children: [ Dom.when( repo.latest_snapshot , I18n.get( "backups.no_snapshots" ) ) ] } ),
			Dom.el( "td" , { children: [ Dom.when( repo.scanned_at , I18n.get( "backups.never_scanned" ) ) ] } ),
			Dom.el( "td" , { children: this.map( repo ) } ),
			Dom.el( "td" , { children: this.actions( repo ) } ),
		]}));
		Dom.swap( Dom.get( "repos-table" ).querySelector( "tbody" ) , ...rows );
		if ( rows.length === 0 ) Pager.empty( Dom.get( "repos-table" ) );
		Pager.label( "repos-table" );
	},

	renderSnapshots() {
		return Pager.load( "snapshots-table" , "snapshots" , ( offset ) => Repos.get( "/api/snapshots" , { offset: offset , limit: 100 } ) , ( row ) => {
			Dom.get( "snapshots-table" ).querySelector( "tbody" ).appendChild( Dom.el( "tr" , { children: [
				Dom.el( "td" , { class: "text-nowrap" , text: Repos.time( row.time ) } ),
				Dom.el( "td" , { children: [ Dom.el( "div" , { text: row.repo } ) , ...Repos.where( Repos.named( row.repo ) ).slice( 1 ) ] } ),
				Dom.el( "td" , { text: row.host } ),
				Dom.el( "td" , { class: "text-break small" , text: row.paths.join( ", " ) } ),
				Dom.el( "td" , { text: row.tags.join( ", " ) } ),
				Dom.el( "td" , { children: [ Dom.el( "code" , { text: row.id.slice( 0 , 8 ) } ) ] } ),
			]}));
		});
	},
};

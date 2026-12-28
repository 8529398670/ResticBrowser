// The Repos screen: what is known of each repo, how its scan is doing, and
// every snapshot.
const ReposScreen = {
	init() {
		const button = Dom.get( "repos-refresh" );
		Dom.show( button , Repos.isAdmin );
		Dom.onPress( button , () => this.onRefresh() );
		Dom.show( Dom.get( "repos-add" ) , Repos.isOwner );
		Dom.onPress( Dom.get( "repos-add" ) , () => this.onAdd() );
		this.render();
		window.addEventListener( "repos" , ( event ) => {
			this.render();
			if ( event.detail.changed ) this.renderSnapshots();
		});
		window.addEventListener( "nav" , ( event ) => {
			if ( event.detail.screen === "repos" ) this.renderSnapshots();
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
		const place = ( repo ) => Repos.fill( "repo_place" , { slot: repo.slot , path: repo.path.split( "/" ).slice( 1 ).join( "/" ) || "/" } );
		const added = await Dom.form( {
			title: I18n.get( "backups.add_repo" ),
			submit: I18n.get( "backups.add_submit" ),
			fields: [
				{ name: "path" , label: I18n.get( "backups.add_which" ) , type: "select" , options: found.map( ( repo ) => ( { value: repo.path , label: place( repo ) } ) ),
					help: drives.cut ? I18n.get( "backups.add_cut" ) : "" },
				{ name: "name" , label: I18n.get( "backups.add_name" ) , maxLength: 40 , help: I18n.get( "backups.add_name_help" ) },
				{ name: "password" , label: I18n.get( "backups.password_label" ) , type: "password" , required: true , maxLength: 1000 , help: I18n.get( "backups.password_help" ) },
			],
			save: async ( values ) => {
				const folder = values.path.split( "/" ).pop().replace( /[^A-Za-z0-9_-]+/g , "-" ).replace( /^[-_]+/ , "" ).slice( 0 , 40 );
				const name = values.name || folder;
				await Api.post( "/api/owner/repos" , { name: name , path: values.path , password: values.password } );
				return name;
			},
		});
		if ( added ) Dom.toast( Repos.fill( "repo_added" , { name: added } ) , "ok" );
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

	render() {
		const rows = Repos.list.map( ( repo ) => Dom.el( "tr" , { attrs: { "data-key": "repo-" + repo.name } , children: [
			Dom.el( "td" , { class: "fw-semibold" , text: repo.name } ),
			Dom.el( "td" , { children: [ this.status( repo ) ].concat( repo.writable ? [ Dom.el( "div" , { class: "small mt-1" , text: I18n.get( "backups.drive_writable" ) } ) ] : [] , repo.problem && !repo.scanning ? [ Dom.el( "div" , { class: "small text-break mt-1" , text: repo.problem } ) ] : [] ) } ),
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
				Dom.el( "td" , { text: row.repo } ),
				Dom.el( "td" , { text: row.host } ),
				Dom.el( "td" , { class: "text-break small" , text: row.paths.join( ", " ) } ),
				Dom.el( "td" , { text: row.tags.join( ", " ) } ),
				Dom.el( "td" , { children: [ Dom.el( "code" , { text: row.id.slice( 0 , 8 ) } ) ] } ),
			]}));
		});
	},
};

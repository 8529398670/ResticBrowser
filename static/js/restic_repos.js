// The Repos screen: what is known of each repo, and how its scan is doing.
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
		window.addEventListener( "repos" , () => this.render() );
	},

	async onRefresh() {
		try {
			await Api.post( "/api/refresh" );
			Dom.toast( I18n.get( "backups.refresh_started" ) , "ok" );
		} catch ( error ) {
			App.showError( error.status === 409 ? I18n.get( "backups.refresh_running" ) : error.message );
		}
	},

	// Of the drives only what the server found can be added, so there is a list
	// to pick from. A remote is not searched: that could take hours.
	async onAdd() {
		let drives , remotes;
		try {
			[ drives , remotes ] = await Promise.all( [ Repos.get( "/api/owner/drives" ) , Repos.get( "/api/owner/remotes" ) ] );
		} catch ( error ) {
			App.showError( error.message );
			return;
		}
		const far = Repos.remoteSlots( remotes.remotes ).map( ( slot ) => ( { value: "remote:" + slot.remote , label: Repos.fill( "add_on_remote" , { name: slot.remote } ) , slot: slot } ) );
		const found = drives.repos.filter( ( repo ) => !repo.added_as );
		if ( found.length + far.length === 0 ) {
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
				{ name: "path" , label: I18n.get( "backups.add_which" ) , type: "select" , options: found.map( ( repo ) => ( { value: repo.path , label: place( repo ) } ) ).concat( far ),
					help: drives.cut ? I18n.get( "backups.add_cut" ) : "" },
				{ name: "folder" , label: I18n.get( "backups.add_folder" ) , maxLength: 1000 , help: I18n.get( "backups.add_folder_help" ) , when: ( values ) => values.path.startsWith( "remote:" ) , suggest: ( values ) => this.suggest( { ...values , place: values.path } ) },
				{ name: "name" , label: I18n.get( "backups.add_name" ) , maxLength: 40 , help: I18n.get( "backups.add_name_help" ) },
				{ name: "password" , label: I18n.get( "backups.password_label" ) , type: "password" , required: true , maxLength: 1000 , help: I18n.get( "backups.password_help" ) },
			],
			note: ( values ) => {
				if ( values.path.startsWith( "remote:" ) ) return [ Dom.el( "div" , { text: I18n.get( "backups.remote_slow" ) } ) ];
				const repo = found.find( ( one ) => one.path === values.path );
				return repo ? [ Dom.el( "code" , { class: "text-break" , text: repo.full_path } ) ] : [];
			},
			save: async ( values ) => {
				const at = values.path.startsWith( "remote:" ) ? { ...Repos.placeOf( values.path ) , path: values.folder } : { path: values.path };
				const folder = ( at.path || at.remote ).split( "/" ).filter( Boolean ).pop().replace( /[^A-Za-z0-9_-]+/g , "-" ).replace( /^[-_]+/ , "" ).slice( 0 , 40 );
				const name = values.name || folder;
				await Api.post( "/api/owner/repos" , { name: name , ...at , password: values.password } );
				return name;
			},
		});
		if ( added ) Dom.toast( Repos.fill( "repo_added" , { name: added } ) , "ok" );
	},

	// The drives and remotes a repo can be put on, as options of a select.
	async places() {
		const [ drives , remotes ] = await Promise.all( [ Repos.get( "/api/owner/drives" ) , Repos.get( "/api/owner/remotes" ) ] );
		return drives.slots.filter( ( slot ) => slot.takes_repos ).concat( Repos.remoteSlots( remotes.remotes ) ).map( ( slot ) => ( {
			value: slot.remote ? "remote:" + slot.remote : String( slot.number ),
			label: Repos.slotOption( slot ),
			slot: slot,
		} ) );
	},

	// The folders beside the one that is being typed, for a Dom.form field. Null
	// while there is nothing new to say.
	async suggest( values ) {
		const at = Repos.placeOf( values.place );
		const above = values.folder.split( "/" ).slice( 0 , -1 ).filter( Boolean ).join( "/" );
		const path = at.remote ? above : [ at.slot , above ].filter( Boolean ).join( "/" );
		const key = ( at.remote || "" ) + ":" + path;
		if ( key === ReposScreen.suggested ) return null;
		ReposScreen.suggested = key;
		try {
			const answer = await Repos.get( "/api/owner/import-folders" , { remote: at.remote || "" , path: path } );
			return answer.folders.map( ( name ) => ( above ? above + "/" : "" ) + name );
		} catch ( error ) { return []; }
	},

	async onCreate() {
		let places;
		try { places = await this.places(); } catch ( error ) { return App.showError( error.message ); }
		if ( places.length === 0 ) return App.showError( I18n.get( "backups.no_place" ) );
		const made = await Dom.form( {
			title: I18n.get( "backups.create_repo" ),
			fields: [
				{ name: "name" , label: I18n.get( "backups.table_name" ) , required: true , maxLength: 40 , help: I18n.get( "backups.create_name_help" ) },
				{ name: "place" , label: I18n.get( "backups.create_place" ) , type: "select" , options: places },
				{ name: "folder" , label: I18n.get( "backups.create_folder" ) , maxLength: 400 , help: I18n.get( "backups.create_folder_help" ) , suggest: this.suggest },
			],
			note: ( values ) => Repos.placeNote( places , values.place , values.folder , values.name ),
			save: ( values ) => this.create( values.name , values.place , values.folder ),
		});
		if ( !made ) return;
		if ( made.problem ) App.showError( made.problem );
		await this.showPassword( made );
	},

	// The password is made here, so it is known even if the answer never comes.
	// Only a plain refusal means there is no repo; after anything else there may
	// be one, and what went wrong is answered with the password.
	async create( name , place , folder = "" ) {
		const password = Repos.newPassword();
		const made = { name: name , password: password , problem: "" };
		try {
			await Api.post( "/api/owner/repos/create" , { name: name , ...Repos.placeOf( place ) , folder: folder , password: password } );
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
			// What a linked server has is moved, and backed up to, over there.
			const linked = Boolean( repo.location && repo.location.server );
			if ( !linked ) buttons.push( button( repo.accepts_backups ? "accepts_off" : "accepts_on" , () => this.onAccepts( repo ) ) );
			if ( repo.connected && !linked ) buttons.push( button( "move_button" , () => Moves.onMove( repo ) ) );
			if ( repo.connected ) buttons.push( button( "clone_button" , () => Clones.onClone( repo ) ) );
		}
		// One listed in config.yaml can be copied too, as it is only read for that.
		if ( Repos.isOwner && repo.connected ) buttons.push( button( "copy_button" , () => CopyScreen.open( repo.name ) ) );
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
			Dom.el( "td" , { children: [ this.status( repo ) ].concat( repo.accepts_backups ? [ Dom.el( "div" , { class: "small mt-1" , text: I18n.get( "backups.accepts" ) } ) ] : [] , repo.writable && !repo.accepts_backups ? [ Dom.el( "div" , { class: "small mt-1" , text: I18n.get( "backups.drive_writable" ) } ) ] : [] , repo.problem && !repo.scanning ? [ Dom.el( "div" , { class: "small text-break mt-1" , text: repo.problem } ) ] : [] ) } ),
			...( Repos.isAdmin ? [ Dom.el( "td" , { children: [ ...Repos.where( repo ) , ...Clones.lines( repo ) ] } ) ] : [] ),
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
};

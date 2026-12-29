// Moves of repos to another drive or folder, on the Repos screen. The owner
// only. The server does the work; this shows how far each is.
//
// A card is made once and its parts are updated in place, so a button keeps its
// focus while the numbers move.
const Moves = {
	list: [],
	cards: new Map(),
	turn: 0,

	async init() {
		try { await this.load(); } catch ( error ) { App.showError( error.message ); }
		Changes.watch( "moves" , { screen: "repos" , refresh: () => this.load() } );
	},

	t( key , values ) {
		return Object.entries( values || {} ).reduce( ( text , [ name , value ] ) => text.replace( "{" + name + "}" , () => value ) , I18n.get( "moves." + key ) );
	},

	async load() {
		const turn = ++this.turn;
		const answer = await Repos.get( "/api/owner/moves" );
		if ( turn !== this.turn ) return;
		this.list = answer.moves;
		const ids = this.list.map( ( one ) => one.id );
		Array.from( this.cards.keys() ).filter( ( id ) => !ids.includes( id ) ).forEach( ( id ) => this.cards.delete( id ) );
		const nodes = this.list.map( ( one ) => {
			if ( !this.cards.has( one.id ) ) this.cards.set( one.id , this.make( one ) );
			const card = this.cards.get( one.id );
			this.update( card , one );
			return card.element;
		});
		MergeScreen.order( Dom.get( "moves-list" ) , nodes );
		Dom.show( Dom.get( "moves-card" ) , nodes.length > 0 );
	},

	// Where it is or goes: the path, and the drive below it.
	place( key , location ) {
		if ( !location ) return null;
		const slot = location.slot ? Repos.fill( "slot_number" , { slot: location.slot } ) : "";
		return Dom.el( "div" , { class: "merge-fact" , children: [
			Dom.el( "dt" , { class: "fw-normal text-body-secondary" , text: this.t( key ) } ),
			Dom.el( "dd" , { class: "mb-0 text-break" , children: [
				Dom.el( "div" , { class: "font-monospace small" , text: location.path } ),
				Dom.el( "div" , { class: "small text-body-secondary" , text: [ Repos.driveName( location ) , slot ].filter( Boolean ).join( " · " ) } ),
			] } ),
		] } );
	},

	make( one ) {
		const id = "move-" + one.id;
		const ref = { one: one };
		ref.heading = Dom.el( "h4" , { class: "fs-6 mb-0 text-break" , text: this.t( "heading_" + one.kind , { name: one.repo } ) , attrs: { id: id } } );
		ref.badge = Dom.el( "span" , { class: "badge" } );
		ref.places = Dom.el( "dl" , { class: "merge-facts my-2" } );
		ref.phase = Dom.el( "p" , { class: "small mb-1" } );
		ref.bar = Dom.el( "progress" , { class: "merge-bar" , attrs: { max: "1" , value: "0" , "aria-label": this.t( "progress" , { name: one.repo } ) } } );
		ref.numbers = Dom.el( "p" , { class: "small text-body-secondary mb-2" } );
		ref.problem = Dom.el( "div" , { class: "alert alert-warning text-break my-2" } );
		const button = ( key , tone , run ) => Dom.el( "button" , { class: "btn btn-sm btn-" + tone , text: this.t( key ) , attrs: { type: "button" , "aria-describedby": id } , on: { click: run } } );
		ref.stop = button( "stop" , "outline-secondary" , () => this.send( ref.one , "/stop" ) );
		ref.continue = button( "continue" , "primary" , () => this.send( ref.one , "/continue" ) );
		ref.remove = button( "remove" , "outline-secondary" , () => this.onRemove( ref.one ) );
		ref.element = Dom.el( "section" , { class: "merge-done" , attrs: { "data-key": id , "aria-labelledby": id } , children: [
			Dom.el( "div" , { class: "merge-head" , children: [ ref.heading , ref.badge ] } ),
			ref.places,
			ref.phase,
			ref.bar,
			ref.numbers,
			ref.problem,
			Dom.el( "div" , { class: "merge-actions" , children: [ ref.stop , ref.continue , ref.remove ] } ),
		] } );
		return ref;
	},

	update( ref , one ) {
		ref.one = one;
		const set = MergeScreen.set;
		const active = one.state === "running" || one.state === "waiting";
		const queued = one.state === "running" && !one.phase;
		const tones = { running: "primary" , waiting: "warning" , stopped: "secondary" , failed: "danger" , done: "success" };
		set( ref.badge , queued ? this.t( "state_queued" ) : I18n.get( "merge.state_" + one.state ) );
		ref.badge.className = "badge text-bg-" + ( queued ? "secondary" : tones[ one.state ] );
		const sig = JSON.stringify( [ one.from , one.to , one.moved ] );
		if ( ref.sig !== sig ) {
			ref.sig = sig;
			Dom.swap( ref.places , this.place( "from" , one.from ) , this.place( "to" , one.to ) );
		}
		set( ref.phase , this.phase( one ) );
		Dom.show( ref.phase , ref.phase.textContent !== "" );
		const moving = one.state === "running" && Boolean( one.phase );
		const percent = MergeScreen.percent( one.done_bytes , one.total_bytes ) + "%";
		MergeScreen.bar( ref.bar , one.done_bytes , one.total_bytes , one.total_bytes === 0 , percent );
		Dom.show( ref.bar , moving );
		set( ref.numbers , moving && one.total_bytes > 0 ? [
			I18n.get( "merge.part_size" ).replace( "{done}" , () => Dom.size( one.done_bytes ) ).replace( "{total}" , () => Dom.size( one.total_bytes ) ),
			one.bytes_per_second ? I18n.get( "merge.per_second" ).replace( "{size}" , () => Dom.size( one.bytes_per_second ) ) : "",
			one.bytes_per_second ? this.t( "left" , { time: MergeScreen.duration( one.seconds_left ) } ) : "",
		].filter( Boolean ).join( " · " ) : "" );
		Dom.show( ref.numbers , ref.numbers.textContent !== "" );
		set( ref.problem , one.problem );
		Dom.show( ref.problem , one.problem !== "" );
		Dom.show( ref.stop , active );
		set( ref.stop , one.stopping ? I18n.get( "merge.stopping" ) : this.t( "stop" ) );
		ref.stop.classList.toggle( "disabled" , one.stopping );
		Dom.show( ref.continue , one.state === "stopped" || one.state === "failed" );
		Dom.show( ref.remove , !active );
	},

	phase( one ) {
		if ( one.state === "waiting" ) return I18n.get( "merge.waiting_note" );
		if ( one.state === "running" ) return one.phase ? this.t( "phase_" + one.phase ) : "";
		if ( one.state !== "done" ) return one.moved ? this.t( "note_moved" ) : one.kind === "move" ? this.t( "note_stays" ) : "";
		const left = one.files_left > 0 ? " " + this.t( one.files_left === 1 ? "files_left_one" : "files_left_many" , { count: one.files_left.toLocaleString() } ) : "";
		const what = one.kind === "delete" ? "done_deleted" : !one.from ? "done_renamed" : one.keep_old ? "done_kept" : "done_moved";
		return this.t( what ) + left;
	},

	async send( one , what ) {
		if ( one.stopping ) return;
		try {
			await Api.post( "/api/owner/moves/" + encodeURIComponent( one.id ) + what );
			await this.load();
		} catch ( error ) { App.showError( error.message ); }
	},

	async onRemove( one ) {
		const unfinished = one.kind === "move" && !one.moved;
		if ( unfinished && !( await Dom.confirm( this.t( "remove_confirm" , { name: one.repo } ) ) ) ) return;
		await this.send( one , "/delete" );
	},

	// What has to be typed on the server before the old copy can be deleted.
	commands( location ) {
		return [ "docker/slots.sh unmount " + location.slot , "docker/slots.sh mount " + location.slot + " " + ( location.device || "<drive>" ) + " --writable --keep" ].join( "\n" );
	},

	async onMove( repo ) {
		if ( !repo.added ) return App.showError( this.t( "in_config" , { name: repo.name } ) );
		if ( !repo.connected ) return App.showError( Repos.fill( "not_connected" , { name: repo.name } ) );
		let drives , places;
		try { [ drives , places ] = await Promise.all( [ Repos.get( "/api/owner/drives" ) , ReposScreen.places() ] ); } catch ( error ) { return App.showError( error.message ); }
		if ( places.length === 0 ) return App.showError( I18n.get( "backups.no_place" ) );
		const remote = repo.location.remote;
		const own = drives.repos.find( ( one ) => one.added_as === repo.name && !one.old_copy );
		const inside = remote ? repo.location.path.slice( remote.length + 1 ) : own ? own.path.split( "/" ).slice( 1 ).join( "/" ) : "";
		const from = drives.slots.find( ( slot ) => slot.number === repo.location.slot );
		const deletes = Boolean( remote || ( from && from.takes_repos ) );
		const other = places.find( ( place ) => place.slot.remote ? place.slot.remote !== remote : place.slot.number !== repo.location.slot ) || places[ 0 ];
		const fields = [
			{ name: "place" , label: I18n.get( "backups.create_place" ) , type: "select" , options: places , value: other.value },
			{ name: "folder" , label: I18n.get( "backups.create_folder" ) , value: inside || repo.name , required: true , maxLength: 500 , help: this.t( "folder_help" ) , suggest: ReposScreen.suggest },
		];
		if ( deletes ) fields.push( { name: "keep_old" , label: this.t( "keep_old" ) , type: "checkbox" , help: this.t( "keep_old_help" ) } );
		const saved = await Dom.form( {
			title: this.t( "form_heading" , { name: repo.name } ),
			submit: this.t( "form_submit" ),
			fields: fields,
			note: ( values ) => [
				Dom.el( "div" , { class: "mb-2" , children: [ document.createTextNode( this.t( "now_in" ) + " " ) , Dom.el( "code" , { class: "text-break" , text: repo.location.path } ) ] } ),
				...Repos.placeNote( places , values.place , values.folder ),
				...( deletes ? [] : [ Dom.el( "div" , { class: "alert alert-warning mt-3 mb-0" , children: [
					Dom.el( "p" , { class: "mb-2" , text: this.t( "read_only" ) } ),
					Dom.el( "pre" , { class: "mb-0 small text-wrap text-break" , text: this.commands( repo.location ) } ),
				] } ) ] ),
			],
			save: ( values ) => Api.post( "/api/owner/repos/" + encodeURIComponent( repo.name ) + "/move" , { ...Repos.placeOf( values.place ) , folder: values.folder , keep_old: deletes ? values.keep_old : true } ),
		});
		if ( !saved ) return;
		await this.load();
		Dom.toast( this.t( "started" , { name: repo.name } ) , "ok" );
	},

	async onDeleteOld( found , slot ) {
		if ( !slot.takes_repos ) return App.showError( this.t( "read_only" ) + "\n" + this.commands( slot.location ) );
		if ( !( await Dom.confirm( this.t( "delete_confirm" , { name: found.added_as , path: found.full_path } ) ) ) ) return;
		try {
			await Api.post( "/api/owner/repos/" + encodeURIComponent( found.added_as ) + "/old-copy/delete" , { path: found.path } );
			await this.load();
		} catch ( error ) { App.showError( error.message ); }
	},
};

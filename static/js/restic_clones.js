// Clones of repos that are kept on another drive or remote, on the Copy
// screen. The owner only. The server does the work; this shows how far each is.
//
// A card is made once and its parts are updated in place, so a button keeps its
// focus while the numbers move.
const Clones = {
	list: [],
	cards: new Map(),
	turn: 0,

	async init() {
		try { await this.load(); } catch ( error ) { App.showError( error.message ); }
		Dom.onPress( Dom.get( "clones-add" ) , () => this.onNew() );
		// The Repos screen says where the clones of a repo are. A redraw of its
		// table would take an open menu away.
		const hold = () => Boolean( Dom.get( "repos-panel" ).querySelector( ".dropdown-menu.show" ) );
		// A move can take an old copy away.
		[ "clones" , "moves" ].forEach( ( topic ) => {
			Changes.watch( topic , { screen: "copy" , refresh: () => this.load() } );
			Changes.watch( topic , { screen: "repos" , refresh: () => this.load() , hold: hold } );
		});
	},

	t( key , values ) {
		return Object.entries( values || {} ).reduce( ( text , [ name , value ] ) => text.replace( "{" + name + "}" , () => value ) , I18n.get( "clones." + key ) );
	},

	async load() {
		const turn = ++this.turn;
		const answer = await Repos.get( "/api/owner/clones" );
		if ( turn !== this.turn ) return;
		const were = JSON.stringify( this.list.map( ( one ) => this.gist( one ) ) );
		this.list = answer.clones;
		const ids = this.list.map( ( one ) => one.id );
		Array.from( this.cards.keys() ).filter( ( id ) => !ids.includes( id ) ).forEach( ( id ) => this.cards.delete( id ) );
		const nodes = this.list.map( ( one ) => {
			if ( !this.cards.has( one.id ) ) this.cards.set( one.id , this.make( one ) );
			const card = this.cards.get( one.id );
			this.update( card , one );
			return card.element;
		});
		MergeScreen.order( Dom.get( "clones-list" ) , nodes );
		this.renderOld( answer.old_on_remotes );
		Dom.show( Dom.get( "clones-none" ) , nodes.length + answer.old_on_remotes.length === 0 );
		if ( were !== JSON.stringify( this.list.map( ( one ) => this.gist( one ) ) ) ) ReposScreen.render();
	},

	// What the table of repos says of a clone.
	gist( one ) {
		return [ one.repo , one.to.path , one.state , one.last_success ];
	},

	// The clones of a repo, for its row of that table.
	lines( repo ) {
		return this.list.filter( ( one ) => one.repo === repo.name ).map( ( one ) => Dom.el( "div" , { class: "small text-break mt-1" , children: [
			document.createTextNode( this.t( "row" ) + " " ),
			Dom.el( "span" , { class: "font-monospace app-place" , text: one.to.path } ),
			document.createTextNode( " · " ),
			...( one.last_success ? [ document.createTextNode( this.t( "row_as_of" ) + " " ) , Dom.when( one.last_success , "" ) ] : [ document.createTextNode( this.t( "row_not_whole" ) ) ] ),
			...( one.state === "failed" ? [ document.createTextNode( " " ) , Dom.badge( I18n.get( "merge.state_failed" ) , "danger" ) ] : [] ),
		] } ) );
	},

	// What a move or a removed clone left on a remote. Those on drives are shown
	// with the drives.
	renderOld( old ) {
		Dom.swap( Dom.get( "clones-old" ) , ...old.map( ( one ) => {
			const path = one.remote + ":" + one.folder;
			return Dom.el( "div" , { class: "d-flex flex-wrap align-items-center gap-2 mt-3" , children: [
				Dom.badge( I18n.get( "moves.old_copy" ) , "warning" ),
				Dom.el( "span" , { class: "text-break" , text: one.repo } ),
				Dom.el( "span" , { class: "small font-monospace text-break app-place" , text: path } ),
				Dom.el( "button" , { class: "btn btn-sm btn-outline-danger" , text: I18n.get( "moves.delete_old" ),
					attrs: { type: "button" , "aria-label": I18n.get( "moves.delete_old_label" ).replace( "{name}" , () => one.repo ) },
					on: { click: () => this.onDeleteOld( one , path ) } } ),
			] } );
		}) );
	},

	async onDeleteOld( one , path ) {
		if ( !( await Dom.confirm( Moves.t( "delete_confirm" , { name: one.repo , path: path } ) ) ) ) return;
		try {
			await Api.post( "/api/owner/repos/" + encodeURIComponent( one.repo ) + "/old-copy/delete" , { remote: one.remote , path: one.folder } );
			await Moves.load();
		} catch ( error ) { App.showError( error.message ); }
	},

	fact( key , ...lines ) {
		return Dom.el( "div" , { class: "merge-fact" , children: [
			Dom.el( "dt" , { class: "fw-normal text-body-secondary" , text: this.t( key ) } ),
			Dom.el( "dd" , { class: "mb-0 text-break" , children: lines.filter( Boolean ).map( ( line ) => typeof line === "string" ? Dom.el( "div" , { class: "small" , text: line } ) : line ) } ),
		] } );
	},

	make( one ) {
		const id = "clone-" + one.id;
		const ref = { one: one };
		ref.heading = Dom.el( "h4" , { class: "fs-6 mb-0 text-break" , text: one.repo , attrs: { id: id } } );
		ref.badge = Dom.el( "span" , { class: "badge" } );
		ref.facts = Dom.el( "dl" , { class: "merge-facts my-2" } );
		ref.phase = Dom.el( "p" , { class: "small mb-1" } );
		ref.bar = Dom.el( "progress" , { class: "merge-bar" , attrs: { max: "1" , value: "0" , "aria-label": this.t( "progress" , { name: one.repo } ) } } );
		ref.numbers = Dom.el( "p" , { class: "small text-body-secondary mb-2" } );
		ref.problem = Dom.el( "div" , { class: "alert alert-warning text-break my-2" } );
		const button = ( key , tone , run ) => Dom.el( "button" , { class: "btn btn-sm btn-" + tone , text: this.t( key ) , attrs: { type: "button" , "aria-describedby": id } , on: { click: run } } );
		ref.run = button( "run" , "primary" , () => this.send( ref.one , "/run" ) );
		ref.stop = button( "stop" , "outline-secondary" , () => this.send( ref.one , "/stop" ) );
		ref.pause = button( "pause" , "outline-secondary" , () => this.send( ref.one , "" , { paused: !ref.one.paused } ) );
		ref.edit = button( "edit" , "outline-secondary" , () => this.onEdit( ref.one ) );
		ref.remove = button( "remove" , "outline-danger" , () => this.onRemove( ref.one ) );
		ref.element = Dom.el( "section" , { class: "merge-done" , attrs: { "data-key": id , "aria-labelledby": id } , children: [
			Dom.el( "div" , { class: "merge-head" , children: [ ref.heading , ref.badge ] } ),
			ref.facts,
			ref.phase,
			ref.bar,
			ref.numbers,
			ref.problem,
			Dom.el( "div" , { class: "merge-actions" , children: [ ref.run , ref.stop , ref.pause , ref.edit , ref.remove ] } ),
		] } );
		return ref;
	},

	update( ref , one ) {
		ref.one = one;
		const set = MergeScreen.set;
		const active = one.state === "running" || one.state === "waiting";
		const queued = one.state === "running" && !one.phase;
		const tones = { running: "primary" , waiting: "warning" , stopped: "secondary" , failed: "danger" , done: "success" };
		set( ref.badge , queued ? I18n.get( "moves.state_queued" ) : one.state === "done" ? this.t( "state_done" ) : I18n.get( "merge.state_" + one.state ) );
		ref.badge.className = "badge text-bg-" + ( queued ? "secondary" : tones[ one.state ] );
		const facts = JSON.stringify( [ one.to , one.at , one.paused , one.next_at , one.last_success ] );
		if ( ref.facts_were !== facts ) {
			ref.facts_were = facts;
			const small = ( text ) => Dom.el( "div" , { class: "small text-body-secondary" , text: text } );
			const slot = one.to.slot ? Repos.fill( "slot_number" , { slot: one.to.slot } ) : "";
			const next = one.at && one.paused ? Remotes.t( "paused" ) : one.next_at ? Remotes.t( "next" , { when: Repos.time( one.next_at ) } ) : "";
			Dom.swap( ref.facts,
				this.fact( "to" , Dom.el( "div" , { class: "font-monospace small" , text: one.to.path } ) , small( [ Repos.driveName( one.to ) , slot ].filter( Boolean ).join( " · " ) ) ),
				this.fact( "when" , one.at ? Remotes.t( "every_day" , { time: one.at } ) : this.t( "by_hand" ) , next && small( next ) ),
				this.fact( "as_of" , one.last_success ? Dom.el( "div" , { class: "small" , children: [ Dom.when( one.last_success , "" ) ] } ) : small( this.t( "row_not_whole" ) ) ) );
		}
		const moving = one.state === "running" && Boolean( one.phase );
		set( ref.phase , moving ? this.t( "phase_" + one.phase ) : "" );
		Dom.show( ref.phase , moving );
		MergeScreen.bar( ref.bar , one.done_bytes , one.total_bytes , one.total_bytes === 0 , MergeScreen.percent( one.done_bytes , one.total_bytes ) + "%" );
		Dom.show( ref.bar , moving );
		const sent = this.t( one.sent_files === 1 ? "sent_one" : "sent_many" , { count: one.sent_files.toLocaleString() , size: Dom.size( one.sent_bytes ) } );
		set( ref.numbers , moving && one.total_bytes > 0 ? [
			I18n.get( "merge.part_size" ).replace( "{done}" , () => Dom.size( one.done_bytes ) ).replace( "{total}" , () => Dom.size( one.total_bytes ) ),
			one.bytes_per_second ? I18n.get( "merge.per_second" ).replace( "{size}" , () => Dom.size( one.bytes_per_second ) ) : "",
			one.bytes_per_second ? Moves.t( "left" , { time: MergeScreen.duration( one.seconds_left ) } ) : "",
		].filter( Boolean ).join( " · " ) : one.state === "done" ? ( one.sent_files === 0 ? this.t( "sent_none" ) : sent ) : "" );
		Dom.show( ref.numbers , ref.numbers.textContent !== "" );
		set( ref.problem , one.problem + ( one.retry_at ? " " + Remotes.t( "retry" , { when: new Date( one.retry_at ).toLocaleTimeString( undefined , { timeStyle: "short" } ) } ) : "" ) );
		Dom.show( ref.problem , one.problem !== "" );
		Dom.show( ref.run , one.state !== "running" );
		set( ref.run , this.t( one.state === "stopped" || one.state === "failed" ? "continue" : "run" ) );
		Dom.show( ref.stop , active );
		set( ref.stop , one.stopping ? I18n.get( "merge.stopping" ) : this.t( "stop" ) );
		ref.stop.classList.toggle( "disabled" , one.stopping );
		Dom.show( ref.pause , Boolean( one.at ) );
		set( ref.pause , this.t( one.paused ? "resume" : "pause" ) );
		Dom.show( ref.remove , !active );
	},

	async send( one , what , body ) {
		if ( one.stopping ) return;
		try {
			await Api.post( "/api/owner/clones/" + encodeURIComponent( one.id ) + what , body );
			await this.load();
		} catch ( error ) { App.showError( error.message ); }
	},

	zone() {
		return Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
	},

	// The fields for when a clone is brought up to date.
	timing( one ) {
		return [
			{ name: "daily" , label: this.t( "daily" ) , type: "checkbox" , value: one ? Boolean( one.at ) : true , help: this.t( "daily_help" ) },
			{ name: "time" , label: this.t( "time" ) , type: "time" , value: ( one && one.at ) || "03:00" , when: ( values ) => values.daily },
		];
	},

	at( values ) {
		if ( values.daily && !values.time ) throw new Error( I18n.get( "clients.need_time" ) );
		return values.daily ? values.time.slice( 0 , 5 ) : "";
	},

	async onEdit( one ) {
		const saved = await Dom.form( {
			title: this.t( "edit_heading" , { name: one.repo } ),
			fields: this.timing( one ),
			save: ( values ) => Api.post( "/api/owner/clones/" + encodeURIComponent( one.id ) , { at: this.at( values ) , zone: this.zone() } ),
		});
		if ( saved ) await this.load();
	},

	// A clone that never was whole is of no use to anyone, so it always goes.
	async onRemove( one ) {
		if ( !one.whole ) {
			if ( await Dom.confirm( this.t( "remove_unfinished" , { name: one.repo , path: one.to.path } ) ) ) await this.send( one , "/delete" );
			return;
		}
		const saved = await Dom.form( {
			title: this.t( "remove_heading" , { name: one.repo } ),
			submit: this.t( "remove" ),
			fields: [ { name: "delete_files" , label: this.t( "delete_files" ) , type: "checkbox" , help: this.t( "delete_files_help" , { path: one.to.path } ) } ],
			save: ( values ) => Api.post( "/api/owner/clones/" + encodeURIComponent( one.id ) + "/delete" , values ),
		});
		if ( saved ) await this.load();
	},

	// From the Copy screen, where no repo was picked yet.
	async onNew() {
		const usable = Repos.list.filter( ( repo ) => repo.added && repo.connected );
		if ( usable.length === 0 ) return App.showError( this.t( "no_repo" ) );
		const name = await Dom.form( {
			title: this.t( "new" ),
			submit: this.t( "next" ),
			fields: [ { name: "repo" , label: this.t( "which" ) , type: "select" , options: usable.map( ( repo ) => ( { value: repo.name , label: repo.name } ) ) } ],
			save: async ( values ) => values.repo,
		});
		if ( name ) await this.onClone( Repos.named( name ) );
	},

	async onClone( repo ) {
		let places;
		try { places = await ReposScreen.places(); } catch ( error ) { return App.showError( error.message ); }
		if ( places.length === 0 ) return App.showError( I18n.get( "backups.no_place" ) );
		// Another disk is what a clone is for, best one that is somewhere else.
		const here = ( place ) => place.slot.remote ? place.slot.remote === repo.location.remote : place.slot.number === repo.location.slot;
		const best = places.find( ( place ) => place.slot.remote && !here( place ) ) || places.find( ( place ) => !here( place ) ) || places[ 0 ];
		const saved = await Dom.form( {
			title: this.t( "form_heading" , { name: repo.name } ),
			submit: this.t( "form_submit" ),
			fields: [
				{ name: "place" , label: I18n.get( "backups.create_place" ) , type: "select" , options: places , value: best.value },
				{ name: "folder" , label: I18n.get( "backups.create_folder" ) , value: "restic/" + repo.name , required: true , maxLength: 500 , help: Moves.t( "folder_help" ) , suggest: ReposScreen.suggest },
				...this.timing( null ),
			],
			note: ( values ) => Repos.placeNote( places , values.place , values.folder ).concat(
				here( places.find( ( place ) => place.value === values.place ) ) ? [ Dom.el( "div" , { class: "alert alert-warning mt-3 mb-0" , text: this.t( "same_place" ) } ) ] : [] ),
			save: ( values ) => {
				const at = this.at( values );
				return Api.post( "/api/owner/clones" , { repo: repo.name , ...Repos.placeOf( values.place ) , folder: values.folder , zone: this.zone() , ...( at ? { at: at } : {} ) } );
			},
		});
		if ( !saved ) return;
		await this.load();
		Dom.toast( this.t( "started" , { name: repo.name } ) , "ok" );
	},
};

// The Copy screen: the snapshots of one repo into another one. The owner only.
// The clones further down the screen are restic_clones.js.
//
// A copy is the work of a merge, so its cards and its list are those of
// MergeScreen, which this object is built on. What is different is here: where
// it is read from, the words ("copy." before "merge." in language.yaml), the
// form and what a finished one says.
const CopyScreen = Object.assign( Object.create( MergeScreen ) , {
	base: "copy",
	copies: [],
	targets: [],
	cards: new Map(),
	finished: new Map(),
	// The snapshots of the picked repo in the list: id -> its box.
	boxes: new Map(),
	boxesSig: null,
	preview: null,
	previewError: "",
	// Goes up with each request, so an answer that comes late is dropped.
	turn: 0,
	listTurn: 0,

	async init() {
		Dom.show( Dom.get( "copy-panel" ) , true );
		Dom.onSubmit( Dom.get( "copy-form" ) , async ( event ) => {
			event.preventDefault();
			await this.onStart();
		});
		Dom.get( "copy-from" ).addEventListener( "change" , () => this.onFrom() );
		Dom.get( "copy-into" ).addEventListener( "change" , () => this.loadPreview() );
		Dom.all( 'input[name="copy-which"]' ).forEach( ( radio ) => radio.addEventListener( "change" , () => this.onWhich() ) );
		Dom.get( "copy-snapshots" ).addEventListener( "change" , () => this.showRoom() );
		Dom.get( "copy-daily" ).addEventListener( "change" , () => this.onDaily() );
		Dom.onPress( Dom.get( "copy-tick-all" ) , () => this.tick( true ) );
		Dom.onPress( Dom.get( "copy-tick-none" ) , () => this.tick( false ) );
		try { await this.load(); } catch ( error ) { App.showError( error.message ); }
		const again = () => this.load().catch( ( error ) => App.showError( error.message ) );
		window.addEventListener( "repos" , () => {
			if ( Nav.current() === "copy" && !Repos.list.some( ( repo ) => repo.scanning ) ) again();
		});
		window.addEventListener( "nav" , ( event ) => {
			if ( event.detail.screen === "copy" ) again();
		});
		Changes.watch( "merges" , { screen: "copy" , refresh: () => this.load() } );
	},

	t( key , values ) {
		const own = I18n.get( "copy." + key );
		if ( own === "" ) return MergeScreen.t( key , values );
		return Object.entries( values || {} ).reduce( ( text , [ name , value ] ) => text.replace( "{" + name + "}" , () => value ) , own );
	},

	path( copy , rest ) {
		return "/api/owner/copies/" + encodeURIComponent( copy.id ) + rest;
	},

	async load() {
		const turn = ++this.listTurn;
		const answer = await Repos.get( "/api/owner/copies" );
		if ( turn !== this.listTurn ) return;
		this.copies = answer.copies.map( ( copy ) => ( { ...copy.work , ...copy , work: undefined } ) );
		this.targets = answer.targets;
		this.otherRuns = answer.other_runs;
		this.renderList( this.copies );
		this.fillFrom();
	},

	// ---- the form: which repos ----

	// Sets the options of a select and keeps what was picked, if it is there.
	fill( select , options ) {
		const sig = JSON.stringify( options );
		if ( select.sig === sig ) return;
		select.sig = sig;
		const was = select.value;
		select.replaceChildren( ...options.map( ( option ) => {
			const node = Dom.el( "option" , { text: option.label , attrs: { value: option.value } } );
			node.disabled = Boolean( option.off );
			return node;
		} ) );
		const usable = options.filter( ( option ) => !option.off );
		const kept = usable.find( ( option ) => option.value === was ) || usable[ 0 ];
		select.value = kept ? kept.value : "";
	},

	option( name , why ) {
		return { value: name , label: why ? this.t( "option_off" , { name: name , why: why } ) : name , off: Boolean( why ) };
	},

	fillFrom() {
		const select = Dom.get( "copy-from" );
		this.fill( select , Repos.list.map( ( repo ) => this.option( repo.name , this.reasonOf( repo ) ) ) );
		this.onFrom();
	},

	onFrom() {
		const from = Dom.get( "copy-from" ).value;
		const others = this.targets.filter( ( target ) => target.repo !== from );
		this.fill( Dom.get( "copy-into" ) , others.map( ( target ) => this.option( target.repo , target.problem ? this.t( "target_" + target.problem ) : "" ) ) );
		Dom.show( Dom.get( "copy-no-target" ) , !others.some( ( target ) => !target.problem ) );
		this.fillSnapshots();
		return this.loadPreview();
	},

	// From the menu of a repo on the Repos screen.
	open( name ) {
		Nav.go( "/copy" );
		Dom.get( "copy-from" ).value = name;
		this.onFrom();
		Dom.reveal( Dom.get( "copy-form" ) , "start" );
		Dom.get( "copy-into" ).focus( { preventScroll: true } );
	},

	// ---- the form: which snapshots ----

	picksSome() {
		return Dom.get( "copy-which-some" ).checked;
	},

	onWhich() {
		Dom.show( Dom.get( "copy-pick" ) , this.picksSome() );
		this.showRoom();
	},

	// Newest first. The rows stay while the snapshots do, so no tick is lost.
	fillSnapshots() {
		const from = Dom.get( "copy-from" ).value;
		const all = Repos.snapshots.filter( ( one ) => one.repo === from ).reverse();
		const sig = from + "\n" + all.map( ( one ) => one.id ).join( "," );
		if ( sig === this.boxesSig ) return;
		this.boxesSig = sig;
		const ticked = this.ticked();
		this.boxes = new Map();
		const rows = all.map( ( one ) => {
			const id = "copy-snapshot-" + one.id;
			const box = Dom.el( "input" , { class: "form-check-input" , attrs: { type: "checkbox" , id: id } } );
			box.checked = ticked.includes( one.id );
			this.boxes.set( one.id , box );
			return Dom.el( "li" , { class: "form-check copy-snapshot" , children: [
				box,
				Dom.el( "label" , { class: "form-check-label" , attrs: { for: id } , children: [
					Dom.el( "span" , { text: Repos.time( one.time ) } ),
					Dom.el( "span" , { class: "small text-body-secondary text-break d-block" , text: [ one.host , one.paths.join( ", " ) , one.tags.join( ", " ) , one.id.slice( 0 , 8 ) ].filter( Boolean ).join( " · " ) } ),
				] } ),
			] } );
		});
		Dom.swap( Dom.get( "copy-snapshots" ) , ...rows );
	},

	ticked() {
		return Array.from( this.boxes.entries() ).filter( ( [ , box ] ) => box.checked ).map( ( [ id ] ) => id );
	},

	tick( on ) {
		this.boxes.forEach( ( box ) => { box.checked = on; } );
		this.showRoom();
	},

	onDaily() {
		Dom.show( Dom.get( "copy-daily-more" ) , Dom.get( "copy-daily" ).checked );
	},

	// ---- the form: room, and the start ----

	async loadPreview() {
		const from = Dom.get( "copy-from" ).value;
		const into = Dom.get( "copy-into" ).value;
		const turn = ++this.turn;
		let preview = null;
		let problem = "";
		if ( from && into ) {
			try {
				preview = await Api.post( "/api/owner/copies/preview" , { from: from , into: into } );
			} catch ( error ) { problem = Dom.worded( error ); }
		}
		if ( turn !== this.turn ) return;
		this.preview = preview;
		this.previewError = problem;
		this.showRoom();
	},

	showRoom() {
		const line = Dom.get( "copy-room" );
		const preview = this.preview;
		const count = this.picksSome() ? this.ticked().length : preview ? preview.snapshots : 0;
		const short = Boolean( preview && preview.free_bytes !== null && preview.free_bytes !== undefined && preview.needed_bytes > preview.free_bytes );
		let text = this.previewError;
		if ( preview ) {
			const known = preview.free_bytes !== null && preview.free_bytes !== undefined;
			const values = { needed: Dom.size( preview.needed_bytes ) , free: known ? Dom.size( preview.free_bytes ) : "" };
			text = this.count( "goes" , count ) + " " + this.t( short ? "room_short" : known ? "room_fits" : "room_unknown" , values );
		}
		this.set( line , text );
		Dom.show( line , text !== "" );
		const bad = short || this.previewError !== "";
		line.classList.toggle( "text-danger" , bad );
		line.classList.toggle( "text-body-secondary" , !bad );
		Dom.get( "copy-start" ).disabled = !preview || short || count === 0;
	},

	async onStart() {
		const some = this.picksSome();
		const body = {
			from: Dom.get( "copy-from" ).value,
			into: Dom.get( "copy-into" ).value,
			snapshots: some ? this.ticked() : [],
			check: Dom.get( "copy-check" ).checked,
		};
		if ( Dom.get( "copy-daily" ).checked ) {
			const time = Dom.get( "copy-time" ).value.slice( 0 , 5 );
			if ( !time ) return App.showError( I18n.get( "clients.need_time" ) );
			Object.assign( body , { at: time , zone: Clones.zone() , both_ways: Dom.get( "copy-both" ).checked } );
		}
		// None would be all of them to the server.
		if ( some && body.snapshots.length === 0 ) return;
		try {
			await Api.post( "/api/owner/copies" , body );
		} catch ( error ) { return App.showError( error.message ); }
		this.tick( false );
		Dom.get( "copy-which-all" ).checked = true;
		Dom.get( "copy-daily" ).checked = Dom.get( "copy-both" ).checked = false;
		this.onDaily();
		this.onWhich();
		Dom.toast( this.t( "started" ) , "ok" );
		await this.load();
	},

	// ---- the cards ----

	headingOf( copy ) {
		return this.t( "running_heading" , { from: copy.from , into: copy.into } );
	},

	// When it runs by itself, in words. Empty when it does not.
	timing( copy ) {
		if ( !copy.at ) return "";
		const next = copy.paused ? Remotes.t( "paused" )
			: !copy.next_at ? "" : new Date( copy.next_at ) <= new Date() ? this.t( "next_soon" ) : Remotes.t( "next" , { when: Repos.time( copy.next_at ) } );
		return [ Remotes.t( "every_day" , { time: copy.at } ) , next ].filter( Boolean ).join( " · " );
	},

	schedule( copy , body ) {
		return Api.post( this.path( copy , "/schedule" ) , body );
	},

	async onPause( copy ) {
		try {
			await this.schedule( copy , { paused: !copy.paused } );
			await this.load();
		} catch ( error ) { App.showError( error.message ); }
	},

	async onSchedule( copy ) {
		const fields = Clones.timing( copy );
		fields[ 0 ].label = this.t( "daily" );
		fields[ 0 ].help = this.t( "daily_help" );
		const saved = await Dom.form( {
			title: this.t( "done_name" , { from: copy.from , into: copy.into } ),
			fields: fields,
			save: ( values ) => this.schedule( copy , { at: Clones.at( values ) , zone: Clones.zone() } ),
		});
		if ( saved ) await this.load();
	},

	// A daily copy that did not work has its times on its card too.
	makeCard( copy ) {
		const ref = MergeScreen.makeCard.call( this , copy );
		ref.timing = Dom.el( "p" , { class: "small mb-3" } );
		ref.actions.before( ref.timing );
		ref.pause = Dom.el( "button" , { class: "btn btn-sm btn-outline-secondary" , attrs: { type: "button" } , on: { click: () => this.onPause( ref.merge ) } } );
		ref.schedule = Dom.el( "button" , { class: "btn btn-sm btn-outline-secondary" , text: this.t( "schedule" ) , attrs: { type: "button" } , on: { click: () => this.onSchedule( ref.merge ) } } );
		ref.remove.before( ref.pause , ref.schedule );
		return ref;
	},

	updateCard( ref , copy ) {
		MergeScreen.updateCard.call( this , ref , copy );
		const timing = this.timing( copy );
		this.set( ref.timing , timing );
		Dom.show( ref.timing , timing !== "" );
		this.set( ref.pause , Clones.t( copy.paused ? "resume" : "pause" ) );
		Dom.show( ref.pause , Boolean( copy.at ) );
		Dom.show( ref.schedule , copy.state !== "running" && copy.state !== "waiting" );
	},

	makeFinished( copy ) {
		const id = "copy-done-" + copy.id;
		const button = ( key , tone , run ) => Dom.el( "button" , { class: "btn btn-sm btn-" + tone , text: this.t( key ) , attrs: { type: "button" , "aria-describedby": id } , on: { click: run } } );
		const actions = [];
		// The way back of a copy that goes both ways, before its first turn.
		const waits = Boolean( copy.at && !copy.last_success && !copy.ended_at );
		if ( copy.new_snapshots > 0 && !waits ) actions.push( button( "copy_new" , "primary" , () => this.onNew( copy ) ) );
		if ( copy.at ) actions.push( Dom.el( "button" , { class: "btn btn-sm btn-outline-secondary" , text: Clones.t( copy.paused ? "resume" : "pause" ) , attrs: { type: "button" , "aria-describedby": id } , on: { click: () => this.onPause( copy ) } } ) );
		actions.push( button( "schedule" , "outline-secondary" , () => this.onSchedule( copy ) ) );
		if ( Repos.named( copy.into ) ) actions.push( Dom.el( "a" , { class: "btn btn-sm btn-outline-secondary" , text: this.t( "browse" ) , attrs: { href: "/browse" , "aria-describedby": id } , on: { click: ( event ) => this.onBrowse( event , copy.into ) } } ) );
		actions.push( button( "remove" , "outline-danger" , () => this.onRemove( copy ) ) );
		return Dom.el( "article" , { class: "merge-done" , attrs: { "data-key": id , "aria-labelledby": id } , children: [
			Dom.el( "div" , { class: "merge-head" , children: [
				Dom.el( "h4" , { class: "h6 mb-0 text-break" , text: this.t( "done_name" , { from: copy.from , into: copy.into } ) , attrs: { id: id } } ),
				waits ? Dom.badge( Moves.t( "state_queued" ) , "secondary" ) : Dom.badge( this.t( "state_done" ) , "success" ),
			] } ),
			Dom.el( "p" , { class: "small text-body-secondary mb-2" , text: [ this.timing( copy ) , copy.last_success ? this.t( "as_of" , { when: Repos.time( copy.last_success ) } ) : copy.ended_at ? this.t( "done_ended" , { to: Repos.time( copy.ended_at ) } ) : "" ].filter( Boolean ).join( " · " ) } ),
			Dom.el( "ul" , { class: "list-unstyled merge-parts mb-2" , children: copy.parts.map( ( part ) => this.finishedPart( copy , part ) ) } ),
			Dom.el( "p" , { class: "small mb-1" , text: this.t( "written_saved" , { written: Dom.size( copy.written_bytes ) , saved: Dom.size( copy.saved_bytes ) } ) } ),
			Dom.el( "p" , { class: "small mb-3" , text: waits ? "" : copy.new_snapshots > 0 ? this.count( "new" , copy.new_snapshots ) : this.t( "new_none" , { from: copy.from } ) } ),
			Dom.el( "div" , { class: "merge-actions" , children: actions } ),
		] } );
	},

	async onNew( copy ) {
		try {
			await Api.post( this.path( copy , "/new" ) );
			await this.load();
		} catch ( error ) { App.showError( error.message ); }
	},
} );

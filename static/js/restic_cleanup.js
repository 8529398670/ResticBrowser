// The Clean up screen: takes snapshots off a repo's list and puts them back.
// The owner only. The server compares two snapshots again before one goes.
const CleanupScreen = {
	repos: [],
	leftovers: [],
	removed: [],
	// The leftovers in the list: repo and id -> the box and the row.
	boxes: new Map(),
	// What the picked snapshot alone has, once the server has answered.
	only: null,
	turn: 0,
	lookTurn: 0,

	init() {
		Dom.show( Dom.get( "cleanup-panel" ) , true );
		Dom.onPress( Dom.get( "cleanup-remove" ) , () => this.onRemoveTicked() );
		Dom.onPress( Dom.get( "cleanup-any-remove" ) , () => this.onRemoveAny() );
		Dom.get( "cleanup-leftovers" ).addEventListener( "change" , () => this.showButton() );
		Dom.get( "cleanup-any-repo" ).addEventListener( "change" , () => this.fillSnapshots() );
		Dom.get( "cleanup-any-snapshot" ).addEventListener( "change" , () => this.look() );
		Dom.get( "cleanup-any-sure" ).addEventListener( "change" , () => this.showAny() );
		const again = () => this.load().catch( ( error ) => App.showError( error.message ) );
		window.addEventListener( "repos" , ( event ) => {
			if ( Nav.current() === "cleanup" && ( event.detail.changed || !Repos.list.some( ( repo ) => repo.scanning ) ) ) again();
		});
		window.addEventListener( "nav" , ( event ) => {
			if ( event.detail.screen === "cleanup" ) again();
		});
		if ( Nav.current() === "cleanup" ) again();
	},

	t( key , values ) {
		return Object.entries( values || {} ).reduce( ( text , [ name , value ] ) => text.replace( "{" + name + "}" , () => value ) , I18n.get( "cleanup." + key ) );
	},

	count( key , number ) {
		return this.t( key + ( number === 1 ? "_one" : "_many" ) , { count: number.toLocaleString() } );
	},

	key( row ) {
		return row.repo + "\n" + row.snapshot;
	},

	// What was backed up, by the last names of the folders.
	name( paths ) {
		return paths.map( ( path ) => path.split( "/" ).filter( Boolean ).pop() || path ).join( ", " );
	},

	problem( repo ) {
		const found = this.repos.find( ( one ) => one.name === repo );
		return found && found.problem ? this.t( "problem_" + found.problem , { repo: repo } ) : "";
	},

	async load() {
		const turn = ++this.turn;
		const answer = await Repos.get( "/api/owner/cleanup" );
		if ( turn !== this.turn ) return;
		this.repos = answer.repos;
		this.leftovers = answer.leftovers;
		this.removed = answer.removed;
		this.renderLeftovers();
		this.renderRemoved();
		this.fillRepos();
	},

	facts( row ) {
		return [ row.repo , row.host , row.tags.join( ", " ) , row.snapshot.slice( 0 , 8 ) ].filter( Boolean ).join( " · " );
	},

	// The lines that say which snapshot a row is.
	lines( row , ...more ) {
		return [
			Dom.el( "span" , { class: "fw-semibold text-break" , text: this.name( row.paths ) } ),
			Dom.el( "span" , { text: " · " + Repos.time( row.time ) } ),
			...more.filter( Boolean ),
			Dom.el( "span" , { class: "small text-body-secondary text-break d-block" , text: this.facts( row ) } ),
			Dom.el( "span" , { class: "small text-body-secondary text-break d-block" , text: row.paths.join( ", " ) } ),
		];
	},

	// ---- leftovers ----

	renderLeftovers() {
		const ticked = this.ticked().map( ( row ) => this.key( row ) );
		this.boxes = new Map();
		const rows = this.leftovers.map( ( row , index ) => {
			const id = "cleanup-leftover-" + index;
			const problem = this.problem( row.repo );
			const box = Dom.el( "input" , { class: "form-check-input" , attrs: { type: "checkbox" , id: id } } );
			box.checked = !problem && ticked.includes( this.key( row ) );
			box.disabled = Boolean( problem );
			this.boxes.set( this.key( row ) , { box: box , row: row } );
			const why = ( row.missing_files === 0 ? this.t( "why_same" ) : this.count( "why_missing" , row.missing_files ) ).replace( "{keep}" , () => row.keep.slice( 0 , 8 ) );
			return Dom.el( "li" , { class: "form-check cleanup-row" , children: [
				box,
				Dom.el( "label" , { class: "form-check-label" , attrs: { for: id } , children: this.lines( row ,
					Dom.el( "span" , { class: "d-block" , text: why } ),
					problem ? Dom.el( "span" , { class: "d-block text-danger" , text: problem } ) : null
				) } ),
			] } );
		});
		Dom.swap( Dom.get( "cleanup-leftovers" ) , ...rows );
		Dom.show( Dom.get( "cleanup-leftovers-none" ) , rows.length === 0 );
		Dom.show( Dom.get( "cleanup-remove" ) , rows.length > 0 );
		this.showButton();
	},

	ticked() {
		return Array.from( this.boxes.values() ).filter( ( { box } ) => box.checked ).map( ( { row } ) => row );
	},

	showButton() {
		const count = this.ticked().length;
		const button = Dom.get( "cleanup-remove" );
		button.textContent = count === 0 ? this.t( "remove" ) : this.count( "remove" , count );
		button.disabled = count === 0;
	},

	// One after the other: each is compared before it goes, and the first that
	// is refused stops the rest.
	async onRemoveTicked() {
		const rows = this.ticked();
		if ( rows.length === 0 || !( await Dom.confirm( this.count( "confirm" , rows.length ) ) ) ) return;
		let done = 0;
		try {
			for ( const row of rows ) {
				await Api.post( "/api/owner/cleanup/remove" , { repo: row.repo , snapshot: row.snapshot , keep: row.keep } );
				done += 1;
			}
		} catch ( error ) { App.showError( error.message ); }
		if ( done > 0 ) Dom.toast( this.count( "removed_toast" , done ) , "ok" );
		await this.reload();
	},

	async reload() {
		try { await this.load(); } catch ( error ) { App.showError( error.message ); }
	},

	// ---- any other snapshot ----

	// Sets the options of a select and keeps what was picked, if it is there.
	// Answers whether another one is picked now.
	fill( select , options ) {
		const was = select.value;
		select.replaceChildren( ...options.map( ( option ) => Dom.el( "option" , { text: option.label , attrs: { value: option.value } } ) ) );
		select.value = options.some( ( option ) => option.value === was ) ? was : ( options[ 0 ] || { value: "" } ).value;
		return select.value !== was;
	},

	fillRepos() {
		this.fill( Dom.get( "cleanup-any-repo" ) , this.repos.map( ( repo ) => ( { value: repo.name , label: repo.name } ) ) );
		this.fillSnapshots();
	},

	fillSnapshots() {
		const repo = Dom.get( "cleanup-any-repo" ).value;
		const gone = this.removed.map( ( row ) => this.key( row ) );
		const all = Repos.snapshots.filter( ( one ) => one.repo === repo && !gone.includes( one.repo + "\n" + one.id ) ).reverse();
		const options = all.map( ( one ) => ( { value: one.id , label: [ this.name( one.paths ) , Repos.time( one.time ) , one.host , one.id.slice( 0 , 8 ) ].join( " · " ) } ) );
		this.fill( Dom.get( "cleanup-any-snapshot" ) , [ { value: "" , label: this.t( "pick" ) } , ...options ] );
		this.look();
	},

	async look() {
		const turn = ++this.lookTurn;
		const repo = Dom.get( "cleanup-any-repo" ).value;
		const snapshot = Dom.get( "cleanup-any-snapshot" ).value;
		const sig = repo + "\n" + snapshot;
		if ( !this.only || this.only.sig !== sig ) Dom.get( "cleanup-any-sure" ).checked = false;
		this.only = null;
		this.showAny();
		if ( snapshot === "" ) return;
		Dom.get( "cleanup-any-result" ).textContent = this.t( "looking" );
		try {
			const only = await Repos.get( "/api/owner/cleanup/only" , { repo: repo , snapshot: snapshot } );
			if ( turn !== this.lookTurn ) return;
			this.only = { ...only , sig: sig , repo: repo , snapshot: snapshot };
		} catch ( error ) {
			if ( turn === this.lookTurn ) Dom.get( "cleanup-any-result" ).textContent = error.message;
			return;
		}
		this.showAny();
	},

	showAny() {
		const only = this.only;
		const holder = Dom.get( "cleanup-any-result" );
		const problem = only ? this.problem( only.repo ) : "";
		const loses = Boolean( only && only.files > 0 );
		Dom.swap( holder , ...( !only ? [] : [
			Dom.el( "p" , { class: "mb-1" , text: loses ? this.count( "only" , only.files ).replace( "{size}" , () => Dom.size( only.bytes ) ) : this.t( "only_none" ) } ),
			loses ? Dom.el( "ul" , { class: "small text-break mb-1" , children: only.some.map( ( path ) => Dom.el( "li" , { text: path } ) ) } ) : null,
			loses && only.files > only.some.length ? Dom.el( "p" , { class: "small text-body-secondary mb-1" , text: this.t( "only_more" , { count: ( only.files - only.some.length ).toLocaleString() } ) } ) : null,
			problem ? Dom.el( "p" , { class: "text-danger mb-1" , text: problem } ) : null,
		] ).filter( Boolean ) );
		Dom.show( Dom.get( "cleanup-any-sure-row" ) , loses && !problem );
		const button = Dom.get( "cleanup-any-remove" );
		Dom.show( button , Boolean( only ) );
		button.disabled = !only || Boolean( problem ) || ( loses && !Dom.get( "cleanup-any-sure" ).checked );
	},

	async onRemoveAny() {
		const only = this.only;
		if ( !only || !( await Dom.confirm( this.count( "confirm" , 1 ) ) ) ) return;
		try {
			await Api.post( "/api/owner/cleanup/remove" , { repo: only.repo , snapshot: only.snapshot , lost_files: only.files } );
			Dom.toast( this.count( "removed_toast" , 1 ) , "ok" );
			Dom.get( "cleanup-any-snapshot" ).value = "";
		} catch ( error ) { App.showError( error.message ); }
		await this.reload();
	},

	// ---- removed ----

	renderRemoved() {
		const rows = this.removed.map( ( row , index ) => {
			const id = "cleanup-removed-" + index;
			const problem = this.problem( row.repo );
			const button = Dom.el( "button" , { class: "btn btn-sm btn-outline-secondary" , text: this.t( "put_back" ) , attrs: { type: "button" , "aria-describedby": id } , on: { click: () => this.onPutBack( row ) } } );
			button.disabled = Boolean( problem );
			return Dom.el( "li" , { class: "cleanup-row cleanup-removed" , children: [
				Dom.el( "div" , { attrs: { id: id } , children: this.lines( row ,
					Dom.el( "span" , { class: "d-block" , text: this.t( "removed_at" , { when: Repos.time( row.removed_at ) } ) } ),
					problem ? Dom.el( "span" , { class: "d-block text-danger" , text: problem } ) : null
				) } ),
				button,
			] } );
		});
		Dom.swap( Dom.get( "cleanup-removed" ) , ...rows );
		Dom.show( Dom.get( "cleanup-removed-none" ) , rows.length === 0 );
	},

	async onPutBack( row ) {
		try {
			await Api.post( "/api/owner/cleanup/removed/" + encodeURIComponent( row.id ) + "/put-back" );
			Dom.toast( this.t( "back_toast" ) , "ok" );
		} catch ( error ) { App.showError( error.message ); }
		await this.reload();
	},
};

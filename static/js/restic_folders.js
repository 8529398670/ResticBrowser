// Folders inside a repo: picking one, for the dialogs that ask where something
// goes, and moving one to another place in all snapshots. The owner only. The
// server does the move; the Repos screen shows how far each is.

// A path field with the folders of a repo below it. Opening one there puts its
// path in the field, with the name that goes into it at the end.
//
//   FolderPicker.make( "import-put" , { repo: () => name , leaf: () => "gdrive" } )
//
// takes the field with that id, and what is around it: -up, -folders and
// -folder-problem.
const FolderPicker = {
	make( id , options ) {
		const field = Dom.get( id );
		const list = Dom.get( id + "-folders" );
		const note = Dom.get( id + "-folder-problem" );
		const up = Dom.get( id + "-up" );
		const join = ( folder , name ) => ( folder === "/" ? "" : folder ) + "/" + name;
		const parent = ( path ) => path.slice( 0 , path.lastIndexOf( "/" ) ) || "/";
		const picker = { at: "/" , put: "" , turn: 0 };

		// The name at the end of the field, if what is before it is the open folder.
		const leaf = () => {
			const typed = field.value.trim();
			const name = typed.slice( typed.lastIndexOf( "/" ) + 1 );
			return name && typed !== picker.put && parent( typed ) === picker.at ? name : options.leaf();
		};

		picker.open = async ( path , fills ) => {
			const turn = picker.turn += 1;
			const repo = options.repo();
			const name = leaf();
			picker.at = path;
			if ( fills ) {
				field.value = picker.put = name ? join( path , name ) : path;
				if ( options.changed ) options.changed();
			}
			up.disabled = path === "/";
			if ( !repo ) {
				list.replaceChildren();
				return Dom.text( note , "" );
			}
			Dom.text( note , I18n.get( "ui.loading" ) );
			let rows = [];
			let problem = "";
			try { rows = ( await Repos.all( "/api/tree" , { repos: repo , paths: "full" , missing: "hidden" , path: path } , "rows" , 1000 ) ).rows; }
			catch ( error ) { problem = error.message; }
			// Another folder was opened meanwhile.
			if ( turn !== picker.turn ) return;
			const folders = rows.filter( ( row ) => row.kind === "folder" && !( options.hides && options.hides( row.path ) ) );
			list.replaceChildren( ...folders.map( ( row ) => Dom.el( "button" , {
				class: "list-group-item list-group-item-action py-1 text-break" , attrs: { type: "button" , "data-no-track": "" },
				children: [ Repos.icon( "folder" ) , Dom.el( "span" , { text: " " + row.name } ) ],
				on: { click: () => picker.open( row.path , true ) },
			}) ) );
			list.scrollTop = 0;
			Dom.text( note , problem || I18n.get( folders.length > 0 ? "folder_moves.open_in" : "folder_moves.open_empty" ).replace( "{path}" , () => path ) );
		};

		// What goes in has another name now. A path that was typed stays.
		picker.rename = () => {
			if ( picker.put && field.value === picker.put ) field.value = picker.put = join( picker.at , options.leaf() );
		};

		picker.reset = () => {
			picker.put = field.value = "";
			return picker.open( "/" , false );
		};

		up.addEventListener( "click" , () => picker.open( parent( picker.at ) , true ) );
		return picker;
	},
};

const FolderMoves = {
	list: [],
	cards: new Map(),
	turn: 0,
	// What the open dialog moves: { repo , path }.
	one: null,
	// The place that was looked at last, once the server said what it means.
	checked: "",

	async init() {
		this.picker = FolderPicker.make( "folder-move-to" , {
			repo: () => this.one && this.one.repo,
			leaf: () => this.one ? this.name( this.one.path ) : "",
			hides: ( path ) => path === this.one.path,
			changed: () => this.showSteps(),
		});
		Dom.get( "folder-move-to" ).addEventListener( "input" , () => this.showSteps() );
		Dom.onSubmit( Dom.get( "folder-move-form" ) , async ( event ) => {
			event.preventDefault();
			await this.onSubmit();
		});
		try { await this.load(); } catch ( error ) { App.showError( error.message ); }
		Changes.watch( "folder_moves" , { screen: "repos" , refresh: () => this.load() } );
	},

	t( key , values ) {
		return Object.entries( values || {} ).reduce( ( text , [ name , value ] ) => text.replaceAll( "{" + name + "}" , () => value ) , I18n.get( "folder_moves." + key ) );
	},

	count( key , count , values ) {
		return this.t( key + ( count === 1 ? "_one" : "_many" ) , { count: count.toLocaleString() , ...values } );
	},

	name( path ) {
		return path.slice( path.lastIndexOf( "/" ) + 1 );
	},

	// A button for a folder that can be moved, or null.
	button( version ) {
		const repo = Repos.named( version.repo );
		const linked = repo && repo.location && ( repo.location.server || repo.location.remote );
		if ( !Repos.isOwner || !repo || !repo.added || linked || version.kind !== "folder" || version.path === "/" ) return null;
		return Dom.el( "button" , {
			class: "btn btn-sm btn-outline-secondary",
			attrs: { type: "button" },
			children: [ Repos.icon( "folder-symlink" ) , Dom.el( "span" , { text: this.t( "button" ) } ) ],
			on: { click: () => this.onMove( version ) },
		});
	},

	// -----------------------------------------------------------------------
	// The dialog

	onMove( version ) {
		this.one = { repo: version.repo , path: version.path };
		this.checked = "";
		Dom.text( Dom.get( "folder-move-title" ) , this.t( "title" , { name: this.name( version.path ) } ) );
		Dom.text( Dom.get( "folder-move-from" ) , version.path );
		Dom.text( Dom.get( "folder-move-repo" ) , this.t( "in_repo" , { name: version.repo } ) );
		Dom.show( Dom.get( "folder-move-problem" ) , false );
		const field = Dom.get( "folder-move-to" );
		field.value = version.path;
		const at = version.path.slice( 0 , version.path.lastIndexOf( "/" ) ) || "/";
		this.picker.put = version.path;
		this.picker.open( at , true );
		bootstrap.Modal.getOrCreateInstance( Dom.get( "folder-move-modal" ) ).show();
	},

	to() {
		return "/" + Dom.get( "folder-move-to" ).value.split( "/" ).filter( Boolean ).join( "/" );
	},

	// Another place has to be looked at first.
	showSteps() {
		const fresh = this.checked === "" || this.checked !== this.to();
		if ( fresh ) {
			this.checked = "";
			Dom.swap( Dom.get( "folder-move-preview" ) );
			Dom.show( Dom.get( "folder-move-problem" ) , false );
		}
		Dom.text( Dom.get( "folder-move-save" ) , this.t( fresh ? "check" : "submit" ) );
	},

	async onSubmit() {
		const problem = Dom.get( "folder-move-problem" );
		const to = this.to();
		const one = this.one;
		const where = "/api/owner/repos/" + encodeURIComponent( one.repo ) + "/folders/";
		Dom.show( problem , false );
		try {
			if ( this.checked !== to ) {
				const found = await Api.post( where + "preview" , { from: one.path , to: to } );
				// The place was changed, or another folder was picked.
				if ( this.one !== one || this.to() !== to ) return;
				Dom.swap( Dom.get( "folder-move-preview" ) , ...this.preview( found , to ) );
				if ( found.clashes.length === 0 ) this.checked = to;
				Dom.get( "folder-move-preview" ).scrollIntoView( { block: "nearest" } );
				return;
			}
			await Api.post( where + "move" , { from: one.path , to: to } );
		} catch ( error ) {
			Dom.text( problem , Dom.worded( error ) );
			Dom.show( problem , true );
			problem.scrollIntoView( { block: "nearest" } );
			return;
		} finally {
			Dom.text( Dom.get( "folder-move-save" ) , this.t( this.checked ? "submit" : "check" ) );
		}
		bootstrap.Modal.getOrCreateInstance( Dom.get( "folder-move-modal" ) ).hide();
		Panel.close();
		Dom.toast( this.t( "started" , { name: this.name( one.path ) } ) , "ok" );
		await this.load();
	},

	// The first of many paths, and how many more there are.
	paths( paths ) {
		const most = 10;
		const lines = paths.slice( 0 , most ).map( ( path ) => Dom.el( "li" , { class: "font-monospace small text-break" , text: path } ) );
		if ( paths.length > most ) lines.push( Dom.el( "li" , { class: "small" , text: this.t( "more" , { count: ( paths.length - most ).toLocaleString() } ) } ) );
		return Dom.el( "ul" , { class: "mb-0 mt-1 ps-3" , children: lines } );
	},

	preview( found , to ) {
		const text = ( words ) => Dom.el( "p" , { class: "mb-2" , text: words } );
		const alert = ( ...children ) => Dom.el( "div" , { class: "alert alert-warning mb-2" , children: children } );
		const line = ( words ) => Dom.el( "div" , { text: words } );
		if ( found.clashes.length > 0 ) return [ alert( line( this.t( "clashes" ) ) , this.paths( found.clashes ) ) ];
		const parts = [ text( this.count( "changes" , found.snapshots , { files: Repos.count( "files" , found.files ) , size: Dom.size( found.bytes ) } ) ) ];
		if ( found.joined > 0 ) parts.push( text( this.t( "joined" , { path: to } ) ) );
		found.follows.forEach( ( name ) => parts.push( text( this.t( "follows" , { name: name } ) ) ) );
		found.comes_back.forEach( ( one ) => parts.push( alert( line( this.t( "comes_back_" + one.kind , { name: one.name , path: this.one.path } ) ) ) ) );
		if ( found.clones > 0 ) parts.push( alert( line( this.t( "clones" ) ) ) );
		parts.push( Dom.el( "p" , { class: "small text-body-secondary mb-0" , text: this.t( "undo" ) } ) );
		return parts;
	},

	// -----------------------------------------------------------------------
	// The Repos screen

	async load() {
		const turn = ++this.turn;
		const answer = await Repos.get( "/api/owner/folder-moves" );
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
		MergeScreen.order( Dom.get( "folder-moves-list" ) , nodes );
		Dom.show( Dom.get( "folder-moves-card" ) , nodes.length > 0 );
	},

	fact( key , path ) {
		return Dom.el( "div" , { class: "merge-fact" , children: [
			Dom.el( "dt" , { class: "fw-normal text-body-secondary" , text: I18n.get( "moves." + key ) } ),
			Dom.el( "dd" , { class: "mb-0 text-break font-monospace small" , text: path } ),
		] } );
	},

	// Parts are made once and updated in place, so a button keeps its focus.
	make( one ) {
		const id = "folder-move-" + one.id;
		const title = this.t( "heading" , { name: this.name( one.from ) , repo: one.repo } );
		const ref = { one: one };
		ref.badge = Dom.el( "span" , { class: "badge" } );
		ref.phase = Dom.el( "p" , { class: "small mb-1" } );
		ref.bar = Dom.el( "progress" , { class: "merge-bar" , attrs: { max: "1" , value: "0" , "aria-labelledby": id } } );
		ref.problem = Dom.el( "div" , { class: "alert alert-warning text-break my-2" } );
		const button = ( key , tone , what ) => Dom.el( "button" , { class: "btn btn-sm btn-" + tone , text: I18n.get( "moves." + key ) , attrs: { type: "button" , "aria-describedby": id } , on: { click: () => this.send( ref.one , what ) } } );
		ref.stop = button( "stop" , "outline-secondary" , "/stop" );
		ref.continue = button( "continue" , "primary" , "/continue" );
		ref.remove = button( "remove" , "outline-secondary" , "/delete" );
		ref.element = Dom.el( "section" , { class: "merge-done" , attrs: { "data-key": id , "aria-labelledby": id } , children: [
			Dom.el( "div" , { class: "merge-head" , children: [ Dom.el( "h4" , { class: "fs-6 mb-0 text-break" , text: title , attrs: { id: id } } ) , ref.badge ] } ),
			Dom.el( "dl" , { class: "merge-facts my-2" , children: [ this.fact( "from" , one.from ) , this.fact( "to" , one.to ) ] } ),
			ref.phase,
			ref.bar,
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
		set( ref.badge , queued ? I18n.get( "moves.state_queued" ) : I18n.get( "merge.state_" + one.state ) );
		ref.badge.className = "badge text-bg-" + ( queued ? "secondary" : tones[ one.state ] );
		set( ref.phase , this.phase( one ) );
		Dom.show( ref.phase , ref.phase.textContent !== "" );
		MergeScreen.bar( ref.bar , one.done , one.total , one.total === 0 , one.done + " / " + one.total );
		Dom.show( ref.bar , one.state === "running" && Boolean( one.phase ) );
		const problem = JSON.stringify( [ one.problem , one.clashes ] );
		if ( ref.problem_was !== problem ) {
			ref.problem_was = problem;
			Dom.swap( ref.problem , Dom.el( "div" , { text: one.clashes.length > 0 ? this.t( "clashes" ) : one.problem } ) , ...( one.clashes.length > 0 ? [ this.paths( one.clashes ) ] : [] ) );
		}
		Dom.show( ref.problem , one.problem !== "" );
		Dom.show( ref.stop , active );
		set( ref.stop , one.stopping ? I18n.get( "merge.stopping" ) : I18n.get( "moves.stop" ) );
		ref.stop.classList.toggle( "disabled" , one.stopping );
		Dom.show( ref.continue , one.state === "stopped" || one.state === "failed" );
		Dom.show( ref.remove , !active );
	},

	phase( one ) {
		if ( one.state === "waiting" ) return I18n.get( "merge.waiting_note" );
		if ( one.state === "running" ) return one.phase ? this.t( "phase_" + one.phase ) : "";
		if ( one.state === "done" ) return this.count( "done" , one.snapshots );
		return this.t( one.unfinished ? "note_both" : "note_nothing" );
	},

	async send( one , what ) {
		if ( one.stopping ) return;
		if ( what === "/delete" && one.unfinished && !( await Dom.confirm( this.t( "remove_confirm" ) ) ) ) return;
		try {
			await Api.post( "/api/owner/folder-moves/" + encodeURIComponent( one.id ) + what );
			await this.load();
		} catch ( error ) { App.showError( error.message ); }
	},
};

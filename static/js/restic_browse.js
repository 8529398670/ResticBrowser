// The Browse screen: one tree of everything that is in any snapshot.
//
// It shows as a tree whose folders open in place, or, like a file browser, as
// one folder at a time: a list (the same Wunderbaum tree, one level deep) or
// icons (restic_icons.js).
//
// A folder is read when it is opened. Clicking a row opens a strip of dots
// under it, one for each snapshot, and the side panel (restic_panel.js). The
// strip is a row of its own in the tree, so all rows keep one height and the
// tree draws only the ones in view.
const Browse = {
	tree: null,
	// The folders that are open, as "repo\npath", so a change of view keeps them.
	open: new Set(),
	// The path and kind of the row that is picked.
	picked: null,
	query: "",
	at: null,
	// The folder that the list and the icons show. No repo is the list of repos,
	// or all repos as one tree.
	place: { repo: null , path: "/" },
	// What to put the keyboard on once a folder is shown: { key }.
	landing: null,
	// Goes up with each load, so an answer that comes late is dropped.
	turn: 0,
	mostOpened: 60,

	init() {
		this.fillControls();
		Dom.get( "browse-view" ).addEventListener( "change" , ( event ) => this.set( { view: event.target.value } ) );
		Dom.get( "browse-paths" ).addEventListener( "change" , ( event ) => this.set( { paths: event.target.value } ) );
		Dom.get( "browse-missing" ).addEventListener( "change" , ( event ) => this.set( { missing: event.target.value } ) );
		Dom.get( "browse-layout" ).addEventListener( "change" , ( event ) => this.set( { layout: event.target.value } ) );
		Dom.get( "browse-style" ).addEventListener( "change" , ( event ) => this.set( { style: event.target.value } ) );
		Dom.get( "browse-options" ).addEventListener( "click" , ( event ) => {
			const button = event.currentTarget;
			button.setAttribute( "aria-expanded" , String( button.getAttribute( "aria-expanded" ) !== "true" ) );
		});
		Dom.get( "browse-time" ).addEventListener( "input" , () => this.onSlide() );
		Dom.typed( Dom.get( "browse-time" ) , () => this.reload() , 250 );
		Dom.typed( Dom.get( "browse-search" ) , () => this.onSearch() );
		Dom.get( "browse-search-form" ).addEventListener( "submit" , ( event ) => {
			event.preventDefault();
			this.onSearch();
		});
		Dom.get( "browse-columns-field" ).addEventListener( "show.bs.dropdown" , () => this.fillColumns() );
		Repos.onWidth( Dom.get( "browse-tree" ) , () => {
			this.fillColumns();
			if ( this.tree && this.shapeOf( this.columns() ) !== this.shape ) this.reload();
		});
		window.addEventListener( "repos" , ( event ) => {
			this.showStatus();
			if ( !event.detail.changed ) return;
			this.fillControls();
			this.reload();
		});
		// A tree made while its screen is hidden has no height to draw into.
		window.addEventListener( "nav" , ( event ) => {
			if ( event.detail.screen !== "browse" ) return;
			if ( this.tree ) this.tree.update( "resize" );
			else if ( !Icons.box ) this.reload();
		});
	},

	// ---- the controls ----

	fillControls() {
		const select = ( id , value ) => { Dom.get( id ).value = value; };
		select( "browse-view" , Repos.view() );
		select( "browse-paths" , Repos.paths() );
		select( "browse-missing" , Repos.missing() );
		select( "browse-layout" , Repos.layout() );
		Dom.get( "browse-style-" + Repos.style() ).checked = true;
		this.fillRepos();
		this.fillColumns();
		this.fillTimes();
		this.showStatus();
	},

	fillRepos() {
		const chosen = Repos.chosen();
		Dom.show( Dom.get( "browse-repos-field" ) , Repos.list.length > 1 );
		Dom.show( Dom.get( "browse-layout-field" ) , Repos.list.length > 1 );
		Dom.text( Dom.get( "browse-repos-text" ) , chosen.length === Repos.list.length
			? I18n.get( "backups.all_repos" )
			: chosen.map( ( repo ) => repo.name ).join( ", " ) );
		Dom.swap( Dom.get( "browse-repos-menu" ) , ...Repos.list.map( ( repo , index ) => {
			const id = "browse-repo-" + index;
			const box = Dom.el( "input" , { class: "form-check-input" , attrs: { type: "checkbox" , id: id } , on: { change: () => this.onRepos() } } );
			box.checked = chosen.includes( repo );
			box.value = repo.name;
			return Dom.el( "div" , { class: "form-check" , children: [
				box,
				Dom.el( "label" , { class: "form-check-label" , text: repo.name , attrs: { for: id } } ),
			]});
		}));
	},

	onRepos() {
		const boxes = Dom.all( "input" , Dom.get( "browse-repos-menu" ) );
		const names = boxes.filter( ( box ) => box.checked ).map( ( box ) => box.value );
		// None is not a view: the box that was just cleared is put back.
		if ( names.length === 0 ) {
			this.fillRepos();
			return;
		}
		this.set( { repos: names.length === boxes.length ? [] : names } );
	},

	fillColumns() {
		Dom.show( Dom.get( "browse-columns-field" ) , Repos.style() !== "icons" );
		const names = this.columnNames();
		const on = names.filter( ( id ) => this.columnsOn().includes( id ) );
		const fitting = this.columns().map( ( column ) => column.id );
		const isUsual = ( Repos.settings.columns || [] ).length === 0;
		Dom.text( Dom.get( "browse-columns-text" ) , isUsual ? I18n.get( "backups.columns_usual" ) : Repos.fill( "columns_chosen" , { count: on.length } ) );
		const menu = Dom.get( "browse-columns-menu" );
		// The box that was just changed is made again, and keeps the keyboard.
		const focused = menu.contains( document.activeElement ) ? document.activeElement.id : "";
		const boxes = names.map( ( id ) => {
			const own = "browse-column-" + id;
			const box = Dom.el( "input" , { class: "form-check-input" , attrs: { type: "checkbox" , id: own } , on: { change: () => this.onColumns() } } );
			box.checked = on.includes( id );
			box.value = id;
			return Dom.el( "div" , { class: "form-check text-nowrap" , children: [
				box,
				Dom.el( "label" , { class: "form-check-label" , attrs: { for: own } , children: [
					Dom.el( "span" , { text: I18n.get( "backups.column_" + id ) } ),
					...( box.checked && !fitting.includes( id ) ? [ Dom.el( "span" , { class: "small text-body-secondary" , text: " (" + I18n.get( "backups.columns_no_room" ) + ")" } ) ] : [] ),
				]}),
			]});
		});
		const reset = Dom.el( "button" , { class: "btn btn-sm btn-outline-secondary mt-2" , text: I18n.get( "backups.columns_reset" ) , attrs: { type: "button" , id: "browse-columns-reset" } , on: { click: () => this.set( { columns: [] } ) } } );
		Dom.swap( menu , ...boxes , Dom.el( "div" , { class: "small text-body-secondary mt-2" , text: I18n.get( "backups.columns_created_help" ) } ) , reset );
		if ( focused && Dom.get( focused ) ) Dom.get( focused ).focus();
	},

	onColumns() {
		const boxes = Dom.all( "input" , Dom.get( "browse-columns-menu" ) );
		const names = boxes.filter( ( box ) => box.checked ).map( ( box ) => box.value );
		// A column that this layout does not have keeps its choice.
		const there = boxes.map( ( box ) => box.value );
		names.push( ...this.columnsOn().filter( ( id ) => id !== "none" && !there.includes( id ) ) );
		this.set( { columns: names.length > 0 ? names : [ "none" ] } );
	},

	// The moments the slider stops at: when something was backed up.
	times() {
		const names = Repos.chosen().map( ( repo ) => repo.name );
		return [ ...new Set( Repos.snapshots.filter( ( one ) => names.includes( one.repo ) ).map( ( one ) => one.time ) ) ];
	},

	fillTimes() {
		const times = this.times();
		const slider = Dom.get( "browse-time" );
		const now = times.indexOf( this.at );
		slider.max = String( Math.max( times.length - 1 , 0 ) );
		slider.value = String( now >= 0 ? now : times.length - 1 );
		slider.disabled = times.length < 2;
		this.onSlide();
		Dom.show( Dom.get( "browse-time-field" ) , Repos.view() === "point" );
	},

	onSlide() {
		this.at = this.times()[ Number( Dom.get( "browse-time" ).value ) ] || null;
		const text = this.at ? Repos.time( this.at ) : "";
		Dom.text( Dom.get( "browse-time-text" ) , text );
		Dom.get( "browse-time" ).setAttribute( "aria-valuetext" , text );
	},

	async set( changes ) {
		// Not waited for: the tree need not wait until a choice is saved.
		Repos.choose( changes );
		// The same folder has another path now, or is not there.
		if ( changes.repos || changes.layout || changes.paths ) this.place = { repo: null , path: "/" };
		this.fillRepos();
		this.fillColumns();
		this.fillTimes();
		await this.reload();
	},

	showStatus() {
		const lines = [];
		const chosen = Repos.chosen();
		chosen.filter( ( repo ) => repo.scanning ).forEach( ( repo ) => {
			lines.push( Repos.fill( "scanning" , { name: repo.name , count: repo.folders_read.toLocaleString() } ) );
		});
		chosen.filter( ( repo ) => !repo.scanning && !repo.connected ).forEach( ( repo ) => lines.push( Repos.fill( "not_connected" , { name: repo.name } ) ) );
		chosen.filter( ( repo ) => !repo.scanning && repo.connected && repo.problem ).forEach( ( repo ) => {
			lines.push( Repos.fill( "scan_failed" , { name: repo.name , problem: repo.problem } ) );
		});
		if ( Repos.list.length === 0 ) lines.push( I18n.get( "backups.no_repos" ) );
		const box = Dom.get( "browse-status" );
		Dom.swap( box , ...lines.map( ( line ) => Dom.el( "div" , { text: line } ) ) );
		Dom.show( box , lines.length > 0 );
	},

	onSearch() {
		const query = Dom.get( "browse-search" ).value.trim();
		if ( query === this.query ) return;
		this.query = query;
		return this.reload();
	},

	// ---- one folder at a time ----

	byFolder() {
		return Repos.style() !== "tree";
	},

	separate() {
		return Repos.layout() === "separate" && Repos.list.length > 1;
	},

	// The folder shown, or null for the list of repos.
	here() {
		if ( !this.separate() ) return { repo: null , path: this.place.path };
		const chosen = Repos.chosen();
		const repo = chosen.length === 1 ? chosen[ 0 ] : chosen.find( ( each ) => each.name === this.place.repo );
		return repo ? { repo: repo , path: this.place.path } : null;
	},

	goTo( repo , path , landing ) {
		this.place = { repo: repo ? repo.name : null , path: path };
		this.landing = landing || null;
		this.query = "";
		Dom.get( "browse-search" ).value = "";
		this.close();
		return this.reload( true );
	},

	// Into a folder or a repo.
	enter( node , byKey ) {
		const { repo , row } = node.data;
		return this.goTo( repo , row ? row.path : "/" , byKey ? { key: null } : null );
	},

	// The way from the top to the folder shown: [ { text , repo , path } ].
	steps() {
		const here = this.here();
		const several = this.separate() && Repos.chosen().length > 1;
		const steps = [];
		if ( several || ( !this.separate() && Repos.chosen().length > 1 ) ) steps.push( { text: I18n.get( "backups.all_repos" ) , repo: null , path: "/" } );
		if ( !here ) return steps;
		if ( steps.length === 0 || several ) {
			const repo = here.repo || Repos.chosen()[ 0 ];
			steps.push( { text: repo ? repo.name : "/" , repo: here.repo , path: "/" } );
		}
		let path = "";
		here.path.split( "/" ).filter( Boolean ).forEach( ( name ) => {
			path += "/" + name;
			steps.push( { text: name , repo: here.repo , path: path } );
		});
		return steps;
	},

	// Up to one of steps(), landing on the folder that was left.
	goUp( steps , at ) {
		const left = steps[ at + 1 ];
		if ( at < 0 || !left ) return undefined;
		const key = left.path === "/" ? this.key( left.repo , "" ) : this.key( left.repo , left.path ) + "/";
		return this.goTo( steps[ at ].repo , steps[ at ].path , { key: key } );
	},

	up() {
		const steps = this.steps();
		return this.goUp( steps , steps.length - 2 );
	},

	showPath() {
		const bar = Dom.get( "browse-path" );
		const shown = this.byFolder() && this.query === "" && Repos.list.length > 0;
		Dom.show( bar , shown );
		if ( !shown ) return;
		const steps = this.steps();
		const last = steps.length - 1;
		const text = I18n.get( "backups.path_up" );
		const up = Dom.el( "button" , {
			class: "btn btn-sm btn-outline-secondary",
			attrs: { type: "button" , title: text , "aria-label": text },
			children: [ Repos.icon( "arrow-up" ) ],
			on: { click: () => { this.up(); } },
		});
		up.disabled = last < 1;
		const parts = [ up , Dom.el( "ol" , { class: "app-path-steps" , children: steps.map( ( step , at ) => Dom.el( "li" , { children: [
			at === last
				? Dom.el( "span" , { class: "app-path-step" , text: step.text , attrs: { "aria-current": "location" } } )
				: Dom.el( "button" , { class: "app-path-step" , text: step.text , attrs: { type: "button" } , on: { click: () => { this.goUp( steps , at ); } } } ),
		]}))})];
		const here = this.here();
		if ( here && here.path !== "/" ) {
			parts.push( Dom.el( "button" , {
				class: "btn btn-sm btn-outline-secondary",
				attrs: { type: "button" , title: I18n.get( "backups.path_versions" ) , "aria-label": I18n.get( "backups.path_versions" ) },
				children: [ Repos.icon( "clock-history" ) , Dom.el( "span" , { text: I18n.get( "backups.versions" ) } ) ],
				on: { click: () => { this.showHere( true ); } },
			}));
		}
		bar.replaceChildren( ...parts );
	},

	// The versions of the folder shown. It has no row to pick.
	async showHere( open ) {
		const { repo , path } = this.here();
		const row = { path: path , name: path.split( "/" ).pop() , kind: "folder" };
		this.dropDots();
		this.picked = { key: this.key( repo , path ) + "/" , here: true };
		Icons.mark( null );
		try {
			await Panel.show( this.look( repo ) , row , open );
		} catch ( error ) {
			App.showError( error.message );
		}
	},

	// ---- what the tree holds ----

	// What every request for a tree says. repo is null for all as one tree.
	look( repo ) {
		const view = Repos.view( repo );
		return {
			repos: repo ? repo.name : Repos.chosen().map( ( each ) => each.name ).join( "," ),
			view: view,
			paths: Repos.paths(),
			missing: Repos.missing( repo ),
			at: view === "point" ? this.at : undefined,
		};
	},

	key( repo , path ) {
		return ( repo ? repo.name : "" ) + "\n" + path;
	},

	isOpen( repo , path ) {
		if ( this.open.has( this.key( repo , path ) ) || this.open.has( this.key( null , path ) ) ) return true;
		return !repo && Repos.chosen().some( ( each ) => this.open.has( this.key( each , path ) ) );
	},

	node( repo , row ) {
		const isFolder = row.kind === "folder";
		return {
			title: row.name,
			key: this.key( repo , row.path ) + ( isFolder ? "/" : "" ),
			type: isFolder ? "folder" : "file",
			icon: "bi bi-" + Repos.fileIcon( row.name , row.kind ),
			lazy: isFolder && !this.byFolder(),
			classes: row.missing ? "app-row-missing" : "",
			repo: repo,
			row: row,
		};
	},

	// A folder's rows as nodes, with the folders that were open filled in.
	async children( repo , path , offset , budget ) {
		const page = await Repos.get( "/api/tree" , { ...this.look( repo ) , path: path , limit: 1000 , offset: offset || undefined } );
		const nodes = await Promise.all( page.rows.map( async ( row ) => {
			const node = this.node( repo , row );
			if ( budget && budget.left > 0 && row.kind === "folder" && this.isOpen( repo , row.path ) ) {
				budget.left -= 1;
				node.children = await this.children( repo , row.path , 0 , budget );
				node.expanded = true;
			}
			return node;
		}));
		if ( page.next ) nodes.push( this.moreNode( repo , path , page.next , page.total ) );
		return nodes;
	},

	moreNode( repo , path , next , total ) {
		return {
			title: Repos.fill( "more_rows" , { count: ( total - next ).toLocaleString() } ),
			statusNodeType: "paging",
			icon: "bi bi-three-dots",
			checkbox: false,
			colspan: true,
			repo: repo,
			path: path,
			next: next,
		};
	},

	async onMore( node ) {
		if ( node.data.busy ) return;
		node.data.busy = true;
		try {
			const nodes = await this.children( node.data.repo , node.data.path , node.data.next );
			const parent = node.parent;
			node.remove();
			parent.addChildren( nodes );
		} catch ( error ) {
			node.data.busy = false;
			App.showError( error.message );
		}
	},

	async search( repo ) {
		const answer = await Repos.all( "/api/search" , { ...this.look( repo ) , q: this.query } , "rows" );
		this.foundCount += answer.rows.length;
		this.foundMore = this.foundMore || answer.rows.length >= 2000;
		// By path, so a folder that matched comes before what is in it.
		return answer.rows.sort( ( a , b ) => a.path.localeCompare( b.path ) );
	},

	// Search answers rows. Their folders are put back around them.
	async found( repo ) {
		const rows = await this.search( repo );
		const top = [];
		const folders = new Map( [ [ "/" , top ] ] );
		const inside = ( path ) => {
			if ( folders.has( path ) ) return folders.get( path );
			const node = {
				title: path.split( "/" ).pop(),
				key: this.key( repo , path ) + "/",
				type: "folder",
				icon: "bi bi-folder2",
				expanded: true,
				children: [],
				repo: repo,
				row: { path: path , name: path.split( "/" ).pop() , kind: "folder" },
			};
			folders.set( path , node.children );
			inside( Repos.parent( path ) ).push( node );
			return node.children;
		};
		for ( const row of rows ) {
			if ( row.kind === "folder" && folders.has( row.path ) ) continue;
			const node = this.node( repo , row );
			inside( Repos.parent( row.path ) ).push( node );
		}
		return top;
	},

	repoNode( repo ) {
		return {
			title: repo.name,
			key: this.key( repo , "" ),
			type: "repo",
			icon: "bi bi-hdd",
			repo: repo,
			path: "/",
		};
	},

	// What the list and the icons show: a folder, the repos, or what was found.
	async folderSource() {
		if ( this.query !== "" ) {
			const found = await Promise.all( ( this.separate() ? Repos.chosen() : [ null ] ).map( async ( repo ) => {
				const rows = await this.search( repo );
				return rows.map( ( row ) => ( { ...this.node( repo , row ) , where: ( repo && Repos.chosen().length > 1 ? repo.name + ": " : "" ) + Repos.parent( row.path ) } ) );
			}));
			return found.flat();
		}
		const here = this.here();
		return here ? this.children( here.repo , here.path ) : Repos.chosen().map( ( repo ) => this.repoNode( repo ) );
	},

	async source() {
		const budget = { left: this.mostOpened };
		this.foundCount = 0;
		this.foundMore = false;
		if ( this.byFolder() ) return this.folderSource();
		const fill = ( repo ) => this.query === "" ? this.children( repo , "/" , 0 , budget ) : this.found( repo );
		const chosen = Repos.chosen();
		if ( !this.separate() ) return fill( null );
		return Promise.all( chosen.map( async ( repo ) => {
			const opened = this.query !== "" || chosen.length === 1 || this.isOpen( repo , "/" );
			const children = opened ? await fill( repo ) : null;
			return {
				...this.repoNode( repo ),
				lazy: !opened,
				expanded: opened && children.length > 0,
				children: children || undefined,
			};
		}));
	},

	// ---- the tree itself ----

	columns() {
		const column = ( id , width , end ) => ( { id: id , title: I18n.get( "backups.column_" + id ) , width: width , classes: end ? "app-column-end" : "" } );
		const name = { id: "*" , title: I18n.get( "backups.column_name" ) , width: "*" , minWidth: "150px" };
		const widths = { snapshots: "92px" , versions: "84px" , size: "90px" };
		const on = this.columnsOn();
		const shown = this.columnNames().filter( ( id ) => on.includes( id ) ).map( ( id ) => column( id , widths[ id ] || "120px" , Boolean( widths[ id ] ) ) );
		const where = this.byFolder() && this.query !== "" ? [ column( "where" , "200px" ) ] : [];
		return Repos.fitting( Dom.get( "browse-tree" ) , [ name , ...where , ...shown ],
			[ "where" , "size" , "modified" , "created" , "last_seen" , "versions" , "snapshots" , "repos" , "first_seen" ] );
	},

	// The columns there are to choose from, in the order they are shown.
	columnNames() {
		const several = Repos.layout() === "merged" && Repos.chosen().length > 1;
		return [ "snapshots" , "versions" , "size" , "created" , "modified" , "first_seen" , "last_seen" , ...( several ? [ "repos" ] : [] ) ];
	},

	// The ones that are switched on.
	columnsOn() {
		const chosen = Repos.settings.columns || [];
		if ( chosen.length > 0 ) return chosen;
		// These two views show one copy of each file, so its own dates matter more
		// than how often it was backed up.
		if ( [ "newest" , "point" ].includes( Repos.view() ) ) return [ "size" , "created" , "modified" , "last_seen" , "repos" ];
		return [ "snapshots" , "versions" , "size" , "created" , "modified" , "first_seen" , "last_seen" , "repos" ];
	},

	shapeOf( columns ) {
		return Repos.style() + ":" + columns.map( ( column ) => column.id ).join();
	},

	// afresh starts at the top, where the same rows filled again stay in place.
	async reload( afresh ) {
		const turn = this.turn += 1;
		const holder = Dom.get( "browse-tree" );
		holder.setAttribute( "aria-busy" , "true" );
		let nodes;
		try {
			nodes = await this.source();
		} catch ( error ) {
			if ( turn === this.turn ) {
				holder.removeAttribute( "aria-busy" );
				App.showError( error.message );
			}
			return;
		}
		if ( turn !== this.turn ) return;
		holder.removeAttribute( "aria-busy" );
		this.showFound( nodes );
		this.showPath();
		if ( Repos.style() === "icons" ) {
			if ( this.tree ) this.tree.destroy();
			this.tree = null;
			this.shape = null;
			Icons.fill( holder , nodes , afresh );
			this.land();
			this.pickAgain();
			return;
		}
		Icons.box = null;
		const columns = this.columns();
		const shape = this.shapeOf( columns );
		const scrolled = this.tree && !afresh ? this.tree.element.scrollTop : 0;
		if ( !this.tree || shape !== this.shape ) this.make( holder , columns , nodes );
		else await this.tree.load( nodes );
		this.shape = shape;
		await this.tree.ready;
		if ( turn !== this.turn ) return;
		this.tree.element.scrollTop = scrolled;
		this.land();
		this.pickAgain();
	},

	// Puts the keyboard where it was left, or on the first row.
	land() {
		const landing = this.landing;
		this.landing = null;
		if ( !landing ) return;
		if ( !this.tree ) {
			Icons.focus( landing.key );
			return;
		}
		const node = ( landing.key && this.tree.findKey( landing.key ) ) || this.tree.getFirstChild();
		this.tree.setFocus();
		if ( node ) node.setActive( true , { noEvents: true } );
	},

	showFound( nodes ) {
		const text = Dom.get( "browse-found" );
		let line = "";
		if ( this.query !== "" ) {
			line = this.foundCount === 0 ? I18n.get( "ui.no_matches" ) : Repos.count( "found" , this.foundCount );
			if ( this.foundMore ) line += " " + I18n.get( "backups.found_more" );
		} else if ( nodes.length === 0 ) {
			line = I18n.get( Repos.list.length === 0 ? "backups.no_repos" : "backups.nothing_here" );
		}
		Dom.text( text , line );
		Dom.show( text , line !== "" );
	},

	make( holder , columns , nodes ) {
		if ( this.tree ) this.tree.destroy();
		this.tree = Repos.tree( holder , {
			id: "browse",
			columns: columns,
			source: nodes,
			// One level has nothing to open in place, so no room for arrows.
			minExpandLevel: this.byFolder() ? 1 : 0,
			types: { folder: {} , file: {} , repo: {} , dots: { icon: false } },
			lazyLoad: ( event ) => {
				const { repo , row } = event.node.data;
				return this.children( repo , row ? row.path : "/" ).catch( ( error ) => {
					App.showError( error.message );
					throw error;
				});
			},
			expand: ( event ) => {
				const { repo , row , path } = event.node.data;
				const key = this.key( repo , row ? row.path : path );
				if ( event.flag ) this.open.add( key );
				else {
					this.open.delete( key );
					this.open.delete( this.key( null , row ? row.path : path ) );
				}
			},
			beforeActivate: ( event ) => event.node.type !== "dots",
			click: ( event ) => this.onClick( event ),
			clickPaging: ( event ) => this.onMore( event.node ),
			keydown: ( event ) => {
				// The tree has no focused row right after it was filled.
				const node = event.node || event.tree.getActiveNode();
				if ( this.byFolder() && this.onKey( event.event , node ) ) return false;
				if ( ( event.event.key === "Enter" || event.event.key === " " ) && node && node.data.row ) {
					event.event.preventDefault();
					this.pick( node );
					return false;
				}
				return undefined;
			},
			render: ( event ) => this.render( event ),
		});
		this.tree.element.setAttribute( "aria-label" , I18n.get( "nav.browse" ) );
	},

	// The keys of a file browser. Answers whether the key was one of them.
	onKey( event , node ) {
		if ( event.key === "Backspace" ) this.up();
		else if ( event.key === "Enter" && node && [ "folder" , "repo" ].includes( node.type ) ) this.enter( node , true );
		else return false;
		event.preventDefault();
		return true;
	},

	render( event ) {
		const { row } = event.node.data;
		const title = event.nodeElem.querySelector( ".wb-title" );
		if ( event.node.type === "dots" ) {
			let strip = event.nodeElem.querySelector( ".app-dots" );
			if ( !strip ) {
				strip = Dom.el( "span" , { class: "app-dots" } );
				title.hidden = true;
				event.nodeElem.appendChild( strip );
			}
			Panel.fillDots( strip , event.node.data.found );
			return;
		}
		if ( !row ) return;
		title.title = row.path;
		// A folder that only holds search results was not looked at itself.
		if ( !row.newest ) return;
		Repos.fillColumns( event , {
			snapshots: row.snapshots.toLocaleString(),
			versions: row.versions.toLocaleString(),
			size: row.kind === "link" ? "" : Dom.size( row.size ),
			created: Repos.date( row.created ),
			modified: Repos.date( row.modified ),
			first_seen: Repos.date( row.first_seen ),
			last_seen: Repos.date( row.last_seen ),
			repos: row.repos.join( ", " ),
			where: event.node.data.where,
		});
	},

	// ---- picking a row ----

	onClick( event ) {
		const target = event.event.target;
		if ( target.closest( ".app-dots" ) ) return false;
		if ( !event.node || target.closest( ".wb-expander" ) ) return undefined;
		if ( this.byFolder() ) {
			// The second click of a double click would land in the folder just opened.
			if ( event.event.detail > 1 ) return false;
			if ( [ "folder" , "repo" ].includes( event.node.type ) ) {
				this.enter( event.node );
				return false;
			}
		}
		// The arrow alone is a small thing to hit with a finger.
		if ( event.node.type === "repo" || ( event.node.type === "folder" && target.closest( ".wb-icon" ) ) ) {
			event.node.setExpanded( !event.node.isExpanded() );
			return undefined;
		}
		if ( event.node.data.row ) this.pick( event.node );
		return undefined;
	},

	dropDots() {
		Icons.showDots( null );
		if ( this.dots && this.dots.tree ) this.dots.remove();
		this.dots = null;
	},

	// A second click on the row closes it again.
	async pick( node ) {
		const { repo , row } = node.data;
		if ( this.picked && this.picked.key === node.key ) {
			this.close();
			return;
		}
		await this.show( node , repo , row , true );
	},

	close() {
		this.picked = null;
		this.dropDots();
		Icons.mark( null );
		Panel.close();
	},

	async show( node , repo , row , open ) {
		this.picked = { key: node.key };
		this.dropDots();
		if ( this.tree ) node.setActive( true , { noEvents: true } );
		else Icons.mark( node.key );
		let found;
		try {
			found = await Panel.show( this.look( repo ) , row , open );
		} catch ( error ) {
			App.showError( error.message );
			return;
		}
		if ( !this.picked || this.picked.key !== node.key ) return;
		if ( !this.tree ) {
			Icons.showDots( found );
			return;
		}
		if ( !node.parent ) return;
		this.dropDots();
		this.dots = node.addNode( {
			title: I18n.get( "backups.dots" ),
			key: "dots",
			type: "dots",
			colspan: true,
			icon: false,
			classes: "app-row-dots",
			found: found,
		} , "after" );
	},

	// After the tree was filled again, the row that was picked is picked again.
	pickAgain() {
		this.dots = null;
		if ( !this.picked ) return;
		const node = this.tree ? this.tree.findKey( this.picked.key ) : Icons.find( this.picked.key );
		if ( node && node.data.row ) this.show( node , node.data.repo , node.data.row , false );
		else if ( this.picked.here && this.byFolder() && this.query === "" && this.here() ) this.showHere( false );
		else this.close();
	},
};

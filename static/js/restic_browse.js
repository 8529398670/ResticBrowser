// The Browse screen: one tree of everything that is in any snapshot.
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
	// Goes up with each load, so an answer that comes late is dropped.
	turn: 0,
	mostOpened: 60,

	init() {
		this.fillControls();
		Dom.get( "browse-view" ).addEventListener( "change" , ( event ) => this.set( { view: event.target.value } ) );
		Dom.get( "browse-paths" ).addEventListener( "change" , ( event ) => this.set( { paths: event.target.value } ) );
		Dom.get( "browse-missing" ).addEventListener( "change" , ( event ) => this.set( { missing: event.target.value } ) );
		Dom.get( "browse-layout" ).addEventListener( "change" , ( event ) => this.set( { layout: event.target.value } ) );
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
		Repos.onWidth( Dom.get( "browse-tree" ) , () => {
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
			else this.reload();
		});
	},

	// ---- the controls ----

	fillControls() {
		const select = ( id , value ) => { Dom.get( id ).value = value; };
		select( "browse-view" , Repos.view() );
		select( "browse-paths" , Repos.paths() );
		select( "browse-missing" , Repos.missing() );
		select( "browse-layout" , Repos.layout() );
		this.fillRepos();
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
		this.fillRepos();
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
			lazy: isFolder,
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

	// Search answers rows. Their folders are put back around them.
	async found( repo ) {
		const answer = await Repos.all( "/api/search" , { ...this.look( repo ) , q: this.query } , "rows" );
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
		// By path, so a folder that matched comes before what is in it.
		answer.rows.sort( ( a , b ) => a.path.localeCompare( b.path ) );
		for ( const row of answer.rows ) {
			if ( row.kind === "folder" && folders.has( row.path ) ) continue;
			const node = this.node( repo , row );
			inside( Repos.parent( row.path ) ).push( node );
		}
		this.foundCount += answer.rows.length;
		this.foundMore = this.foundMore || answer.rows.length >= 2000;
		return top;
	},

	async source() {
		const budget = { left: this.mostOpened };
		this.foundCount = 0;
		this.foundMore = false;
		const fill = ( repo ) => this.query === "" ? this.children( repo , "/" , 0 , budget ) : this.found( repo );
		const chosen = Repos.chosen();
		if ( Repos.layout() === "merged" || Repos.list.length < 2 ) return fill( null );
		return Promise.all( chosen.map( async ( repo ) => {
			const opened = this.query !== "" || chosen.length === 1 || this.isOpen( repo , "/" );
			const children = opened ? await fill( repo ) : null;
			return {
				title: repo.name,
				key: this.key( repo , "" ),
				type: "repo",
				icon: "bi bi-hdd",
				lazy: !opened,
				expanded: opened && children.length > 0,
				children: children || undefined,
				repo: repo,
				path: "/",
			};
		}));
	},

	// ---- the tree itself ----

	columns() {
		const column = ( id , width , end ) => ( { id: id , title: I18n.get( "backups.column_" + id ) , width: width , classes: end ? "app-column-end" : "" } );
		const name = { id: "*" , title: I18n.get( "backups.column_name" ) , width: "*" , minWidth: "150px" };
		const fit = ( columns ) => Repos.fitting( Dom.get( "browse-tree" ) , columns , [ "size" , "last_seen" , "versions" , "snapshots" , "modified" , "repos" , "first_seen" ] );
		const several = Repos.layout() === "merged" && Repos.chosen().length > 1 ? [ column( "repos" , "120px" ) ] : [];
		// These two views show one copy of each file, so its own date matters more
		// than how often it was backed up.
		if ( [ "newest" , "point" ].includes( Repos.view() ) ) {
			return fit( [ name , column( "size" , "90px" , true ) , column( "modified" , "120px" ) , column( "last_seen" , "120px" ) , ...several ] );
		}
		return fit( [
			name,
			column( "snapshots" , "92px" , true ),
			column( "versions" , "84px" , true ),
			column( "size" , "90px" , true ),
			column( "first_seen" , "120px" ),
			column( "last_seen" , "120px" ),
			...several,
		]);
	},

	shapeOf( columns ) {
		return columns.map( ( column ) => column.id ).join();
	},

	async reload() {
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
		const columns = this.columns();
		const shape = this.shapeOf( columns );
		const scrolled = this.tree ? this.tree.element.scrollTop : 0;
		if ( !this.tree || shape !== this.shape ) this.make( holder , columns , nodes );
		else await this.tree.load( nodes );
		this.shape = shape;
		await this.tree.ready;
		this.tree.element.scrollTop = scrolled;
		this.pickAgain();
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
				if ( ( event.event.key === "Enter" || event.event.key === " " ) && event.node && event.node.data.row ) {
					event.event.preventDefault();
					this.pick( event.node );
					return false;
				}
				return undefined;
			},
			render: ( event ) => this.render( event ),
		});
		this.tree.element.setAttribute( "aria-label" , I18n.get( "nav.browse" ) );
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
			modified: Repos.date( row.modified ),
			first_seen: Repos.date( row.first_seen ),
			last_seen: Repos.date( row.last_seen ),
			repos: row.repos.join( ", " ),
		});
	},

	// ---- picking a row ----

	onClick( event ) {
		const target = event.event.target;
		if ( target.closest( ".app-dots" ) ) return false;
		if ( !event.node || target.closest( ".wb-expander" ) ) return undefined;
		// The arrow alone is a small thing to hit with a finger.
		if ( event.node.type === "repo" || ( event.node.type === "folder" && target.closest( ".wb-icon" ) ) ) {
			event.node.setExpanded( !event.node.isExpanded() );
			return undefined;
		}
		if ( event.node.data.row ) this.pick( event.node );
		return undefined;
	},

	dropDots() {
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
		Panel.close();
	},

	async show( node , repo , row , open ) {
		this.picked = { key: node.key };
		this.dropDots();
		node.setActive( true , { noEvents: true } );
		let found;
		try {
			found = await Panel.show( this.look( repo ) , row , open );
		} catch ( error ) {
			App.showError( error.message );
			return;
		}
		if ( !this.picked || this.picked.key !== node.key || !node.parent ) return;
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
		const node = this.tree.findKey( this.picked.key );
		if ( node && node.data.row ) this.show( node , node.data.repo , node.data.row , false );
		else this.close();
	},
};

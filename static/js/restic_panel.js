// The side panel of the Browse screen: the versions of what was picked, how to
// download each, a preview, and where else it is or was.
//
// Nothing from a backup is ever put on the page as markup. A preview is a
// picture of a fixed list of types, text set as text, or a PDF drawn onto a
// canvas by PDF.js; the server refuses the rest.
const Panel = {
	// What is shown: { row , look , versions , covered }.
	found: null,
	// The place in versions of the one that is picked.
	chosen: 0,
	turn: 0,
	mostPages: 30,

	element() {
		return Dom.get( "browse-side" );
	},

	// On a wide screen the panel is a column; on a narrow one it slides in.
	isColumn() {
		return window.matchMedia( "(min-width: 1200px)" ).matches;
	},

	close() {
		this.found = null;
		this.turn += 1;
		const slide = window.bootstrap && bootstrap.Offcanvas.getInstance( this.element() );
		if ( slide ) slide.hide();
		Dom.swap( Dom.get( "browse-side-body" ) , Dom.el( "p" , { class: "text-body-secondary mb-0" , text: I18n.get( "backups.pick_something" ) } ) );
		Dom.text( Dom.get( "browse-side-title" ) , I18n.get( "backups.side_title" ) );
	},

	async show( look , row , open ) {
		const turn = this.turn += 1;
		// Every version, also in the views that show one of them.
		const wide = { ...look , at: undefined , missing: "grey" , view: look.view === "moved" ? "moved" : "merged" };
		const answer = await Repos.get( "/api/versions" , { ...wide , path: row.path , folder: row.kind === "folder" ? "true" : undefined } );
		const found = { row: row , look: look , ...answer };
		if ( turn !== this.turn ) return found;
		this.found = found;
		const wanted = row.newest || {};
		const at = found.versions.findIndex( ( version ) => version.repo === wanted.repo && version.path === wanted.path && version.snapshots.includes( wanted.snapshot ) );
		this.chosen = Math.max( at , 0 );
		this.render();
		if ( open && !this.isColumn() ) bootstrap.Offcanvas.getOrCreateInstance( this.element() ).show();
		return found;
	},

	pickOf( version , snapshot ) {
		return { repo: version.repo , path: version.path , snapshot: snapshot || version.snapshots[ version.snapshots.length - 1 ] };
	},

	// Contents numbered from the oldest: what people call version 1.
	numbers( versions ) {
		const numbers = new Map();
		[ ...versions ].reverse().forEach( ( version ) => {
			if ( !numbers.has( version.content ) ) numbers.set( version.content , numbers.size + 1 );
		});
		return numbers;
	},

	// ---- the dots ----

	// A snapshot of other folders says nothing about this file.
	covers( snapshot , paths ) {
		return snapshot.tops.some( ( top ) => paths.some( ( path ) => top === "/" || path === top || path.startsWith( top + "/" ) || top.startsWith( path + "/" ) ) );
	},

	fillDots( strip , found ) {
		const repos = found.look.repos.split( "," );
		const numbers = this.numbers( found.versions );
		const paths = found.versions.map( ( version ) => version.path );
		const dots = Repos.snapshots.filter( ( snapshot ) => repos.includes( snapshot.repo ) ).map( ( snapshot ) => {
			const at = found.versions.findIndex( ( version ) => version.repo === snapshot.repo && version.snapshots.includes( snapshot.id ) );
			const when = Repos.snapshotText( snapshot );
			if ( at < 0 ) {
				const other = !this.covers( snapshot , paths );
				return Dom.el( "span" , {
					class: "app-dot" + ( other ? " app-dot-other" : "" ),
					attrs: { role: "img" , "aria-label": Repos.fill( other ? "dot_other" : "dot_off" , { when: when } ) , title: Repos.fill( other ? "dot_other" : "dot_off" , { when: when } ) },
				});
			}
			const number = numbers.get( found.versions[ at ].content );
			const text = Repos.fill( "dot_on" , { when: when , number: number } );
			return Dom.el( "button" , {
				class: "app-dot app-dot-on" + ( number % 2 === 0 ? " app-dot-even" : "" ),
				attrs: { type: "button" , "aria-label": text , title: text , tabindex: "-1" },
				on: { click: () => this.choose( at , true ) },
			});
		});
		strip.replaceChildren( ...dots );
	},

	choose( at , open ) {
		this.chosen = at;
		this.render();
		if ( open && !this.isColumn() ) bootstrap.Offcanvas.getOrCreateInstance( this.element() ).show();
	},

	// ---- the panel ----

	section( key , children ) {
		return Dom.el( "section" , { class: "app-side-section" , children: [ Dom.el( "h4" , { class: "app-side-heading" , text: I18n.get( "backups." + key ) } ) , ...children ] } );
	},

	pathList( paths ) {
		return Dom.el( "ul" , { class: "list-unstyled mb-0 small" , children: paths.map( ( path ) => Dom.el( "li" , { class: "text-break" , text: path } ) ) } );
	},

	render() {
		const { row , versions } = this.found;
		this.stopPreview();
		Dom.text( Dom.get( "browse-side-title" ) , row.name );
		const numbers = this.numbers( versions );
		const parts = [ Dom.el( "p" , { class: "text-body-secondary small text-break" , text: versions[ this.chosen ].path } ) ];
		if ( row.missing ) parts.push( Dom.el( "p" , { children: [ Dom.badge( I18n.get( "backups.gone" ) , "warning" ) ] } ) );
		parts.push( this.section( "versions" , [ Dom.el( "ul" , { class: "list-unstyled app-versions" , children: versions.map( ( version , at ) => this.version( version , at , numbers ) ) } ) ] ) );
		parts.push( Dom.el( "div" , { attrs: { id: "browse-preview" } } ) );
		if ( this.found.moved_from.length > 0 ) parts.push( this.section( "moved_from" , [ this.pathList( this.found.moved_from ) ] ) );
		if ( this.found.moved_to ) parts.push( this.section( "moved_to" , [ this.pathList( [ this.found.moved_to ] ) ] ) );
		if ( versions[ this.chosen ].kind === "file" ) parts.push( Dom.el( "div" , { attrs: { id: "browse-copies" } , children: [ this.copiesButton() ] } ) );
		Dom.swap( Dom.get( "browse-side-body" ) , ...parts );
	},

	version( version , at , numbers ) {
		const chosen = at === this.chosen;
		const times = version.snapshots.map( ( id ) => ( Repos.snapshot( version.repo , id ) || {} ).time ).filter( Boolean );
		const facts = [ Dom.size( version.size ) ];
		if ( version.kind === "folder" ) facts.push( Repos.count( "files" , version.files || 0 ) );
		if ( version.kind === "link" ) facts.splice( 0 , 1 , "→ " + version.target );
		if ( Repos.list.length > 1 ) facts.push( version.repo );
		const seen = times.length > 1
			? Repos.count( "snapshots" , times.length ) + " · " + Repos.date( times[ 0 ] ) + " – " + Repos.date( times[ times.length - 1 ] )
			: Repos.count( "snapshots" , 1 ) + " · " + Repos.date( times[ 0 ] );
		const head = Dom.el( "button" , {
			class: "app-version-head",
			attrs: { type: "button" , "aria-pressed": String( chosen ) },
			on: { click: () => this.choose( at ) },
			children: [
				Dom.el( "span" , { class: "app-version-number" + ( numbers.get( version.content ) % 2 === 1 ? " app-version-odd" : "" ) , text: String( numbers.get( version.content ) ) , attrs: { title: Repos.fill( "version_number" , { number: numbers.get( version.content ) } ) } } ),
				Dom.el( "span" , { class: "app-version-text" , children: [
					Dom.el( "span" , { class: "fw-semibold" , text: version.modified ? Repos.time( version.modified ) : "" } ),
					...( version.created ? [ Dom.el( "span" , { class: "small text-body-secondary" , text: Repos.fill( "created_at" , { time: Repos.time( version.created ) } ) } ) ] : [] ),
					Dom.el( "span" , { class: "small text-body-secondary" , text: facts.join( " · " ) } ),
					Dom.el( "span" , { class: "small text-body-secondary" , text: seen } ),
				].concat(
					version.likely ? [ Dom.el( "span" , { class: "small" , text: I18n.get( "backups.likely" ) , attrs: { title: I18n.get( "backups.likely_why" ) } } ) ] : [],
					this.found.versions.some( ( other ) => other.path !== version.path ) ? [ Dom.el( "span" , { class: "small text-body-secondary text-break" , text: version.path } ) ] : [],
				)}),
			],
		});
		return Dom.el( "li" , { class: "app-version" + ( chosen ? " app-version-chosen" : "" ) , children: chosen ? [ head , this.actions( version ) ] : [ head ] } );
	},

	actions( version ) {
		const pick = this.pickOf( version );
		const buttons = [];
		if ( version.kind === "folder" ) {
			buttons.push( Repos.downloadLink( pick , { archive: "zip" , text: I18n.get( "backups.download_zip" ) , class: "btn btn-sm btn-primary" } ) );
			buttons.push( Repos.downloadLink( pick , { archive: "tar" , text: I18n.get( "backups.download_tar" ) } ) );
			const move = FolderMoves.button( version );
			if ( move ) buttons.push( move );
		} else if ( version.kind === "file" ) {
			buttons.push( Repos.downloadLink( pick , { class: "btn btn-sm btn-primary" } ) );
			buttons.push( Dom.el( "button" , {
				class: "btn btn-sm btn-outline-secondary",
				attrs: { type: "button" },
				children: [ Repos.icon( "eye" ) , Dom.el( "span" , { text: I18n.get( "backups.preview" ) } ) ],
				on: { click: () => this.preview( version ) },
			}));
		}
		return Dom.el( "div" , { class: "row-actions app-version-actions" , children: buttons } );
	},

	// ---- other places ----

	copiesButton() {
		return Dom.el( "button" , {
			class: "btn btn-sm btn-outline-secondary",
			attrs: { type: "button" },
			text: I18n.get( "backups.find_copies" ),
			on: { click: () => this.findCopies() },
		});
	},

	async findCopies() {
		const turn = this.turn;
		const holder = Dom.get( "browse-copies" );
		try {
			const { copies } = await Repos.get( "/api/copies" , this.pickOf( this.found.versions[ this.chosen ] ) );
			if ( turn !== this.turn || !holder.isConnected ) return;
			const lines = copies.map( ( copy ) => {
				const notes = [ Repos.list.length > 1 ? copy.repo : "" , copy.current ? "" : I18n.get( "backups.gone" ) , copy.likely ? I18n.get( "backups.likely" ) : "" ].filter( Boolean );
				return Dom.el( "li" , { class: "mb-1" , children: [
					Dom.el( "div" , { class: "text-break" , text: copy.path } ),
					Dom.el( "div" , { class: "text-body-secondary" , text: notes.join( " · " ) } ),
				]});
			});
			const list = lines.length > 0
				? Dom.el( "ul" , { class: "list-unstyled small mb-0" , children: lines } )
				: Dom.el( "p" , { class: "small mb-0" , text: I18n.get( "backups.no_copies" ) } );
			Dom.swap( holder , this.section( "copies" , [ list ] ) );
		} catch ( error ) {
			App.showError( error.message );
		}
	},

	// ---- the preview ----

	stopPreview() {
		if ( this.abort ) this.abort.abort();
		this.abort = null;
		if ( this.pdf ) this.pdf.destroy();
		this.pdf = null;
	},

	async preview( version ) {
		this.stopPreview();
		const holder = Dom.get( "browse-preview" );
		const abort = this.abort = new AbortController();
		const say = ( key ) => Dom.swap( holder , this.section( "preview" , [ Dom.el( "p" , { class: "text-body-secondary small mb-0" , text: I18n.get( "backups." + key ) } ) ] ) );
		Dom.swap( holder , Dom.el( "div" , { class: "text-center py-3" , children: [ Dom.el( "span" , { class: "spinner-border" , attrs: { role: "status" , "aria-label": I18n.get( "ui.loading" ) } } ) ] } ) );
		try {
			const url = "/api/preview" + Api.query( this.pickOf( version ) );
			const response = await fetch( url , { credentials: "same-origin" , signal: abort.signal } );
			if ( response.status === 401 ) Api.sessionEnded();
			if ( !response.ok ) {
				const known = { 413: "preview_large" , 415: "preview_none" };
				say( known[ response.status ] || "preview_failed" );
				return;
			}
			const kind = response.headers.get( "Content-Type" ) || "";
			if ( kind.startsWith( "image/" ) ) {
				const picture = await this.picture( await response.blob() );
				if ( !abort.signal.aborted ) Dom.swap( holder , this.section( "preview" , [ picture ] ) );
			} else if ( kind === "application/pdf" ) {
				await this.showPdf( holder , new Uint8Array( await response.arrayBuffer() ) , abort.signal );
			} else {
				const text = await response.text();
				if ( abort.signal.aborted ) return;
				const parts = [ Dom.el( "pre" , { class: "app-preview-text" , text: text , attrs: { tabindex: "0" } } ) ];
				if ( version.size > 1 << 20 ) parts.push( Dom.el( "p" , { class: "small text-body-secondary mb-0" , text: I18n.get( "backups.preview_cut" ) } ) );
				Dom.swap( holder , this.section( "preview" , text === "" ? [ Dom.el( "p" , { class: "small text-body-secondary mb-0" , text: I18n.get( "backups.preview_empty" ) } ) ] : parts ) );
			}
		} catch ( error ) {
			if ( !abort.signal.aborted ) say( "preview_failed" );
		}
	},

	// Drawn onto a canvas: the page's policy lets no blob: picture in, and
	// asking the server a second time would run restic twice.
	async picture( blob ) {
		const bitmap = await createImageBitmap( blob );
		const scale = Math.min( 1 , 1600 / Math.max( bitmap.width , bitmap.height ) );
		const canvas = Dom.el( "canvas" , { class: "app-preview-picture" , attrs: { role: "img" , "aria-label": this.found.row.name } } );
		canvas.width = Math.max( 1 , Math.round( bitmap.width * scale ) );
		canvas.height = Math.max( 1 , Math.round( bitmap.height * scale ) );
		canvas.getContext( "2d" ).drawImage( bitmap , 0 , 0 , canvas.width , canvas.height );
		bitmap.close();
		return canvas;
	},

	async showPdf( holder , bytes , signal ) {
		const library = await import( "/vendor/pdfjs/pdf.min.mjs" );
		library.GlobalWorkerOptions.workerSrc = "/vendor/pdfjs/pdf.worker.min.mjs";
		const loading = library.getDocument( { data: bytes , isEvalSupported: false , enableXfa: false } );
		const pdf = await loading.promise;
		if ( signal.aborted ) {
			loading.destroy();
			return;
		}
		this.pdf = loading;
		const pages = Dom.el( "div" , { class: "app-preview-pages" , attrs: { tabindex: "0" } } );
		Dom.swap( holder , this.section( "preview" , [
			Dom.el( "p" , { class: "small text-body-secondary mb-2" , text: Repos.count( "pages" , pdf.numPages ) } ),
			pages,
		]));
		const width = pages.clientWidth || 320;
		for ( let number = 1; number <= Math.min( pdf.numPages , this.mostPages ) && !signal.aborted; number += 1 ) {
			const page = await pdf.getPage( number );
			const size = page.getViewport( { scale: 1 } );
			const viewport = page.getViewport( { scale: Math.min( 3 , width * ( window.devicePixelRatio || 1 ) / size.width ) } );
			const canvas = Dom.el( "canvas" , { class: "app-preview-picture" , attrs: { role: "img" , "aria-label": Repos.fill( "page_number" , { number: number } ) } } );
			canvas.width = Math.floor( viewport.width );
			canvas.height = Math.floor( viewport.height );
			pages.appendChild( canvas );
			await page.render( { canvas: canvas , viewport: viewport } ).promise;
			page.cleanup();
		}
		if ( pdf.numPages > this.mostPages ) pages.appendChild( Dom.el( "p" , { class: "small text-body-secondary mb-0" , text: Repos.fill( "pages_cut" , { count: this.mostPages } ) } ) );
	},
};

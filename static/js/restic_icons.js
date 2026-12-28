// The icons of the Browse screen: one folder as a grid. Wunderbaum draws rows
// only, so this is the one style that is not a tree. Browse (restic_browse.js)
// decides what is shown and what a click does.
//
// A node here looks like a node of the tree as far as Browse reads it:
// { key , type , data }.
const Icons = {
	// The element, while the icons are what is shown.
	box: null,
	grid: null,
	dots: null,
	// key -> { node , button }
	shown: new Map(),

	fill( holder , nodes , afresh ) {
		const scrolled = this.box && !afresh ? this.grid.scrollTop : 0;
		this.shown.clear();
		this.grid = Dom.el( "div" , { class: "app-icons" , attrs: { role: "group" , "aria-label": I18n.get( "nav.browse" ) } } );
		this.grid.addEventListener( "keydown" , ( event ) => this.onKey( event ) );
		this.dots = Dom.el( "div" , { class: "app-icons-dots" } );
		this.dots.hidden = true;
		this.box = Dom.el( "div" , { class: "app-icons-box" , children: [ this.grid , this.dots ] } );
		this.add( nodes );
		Dom.swap( holder , this.box );
		this.grid.scrollTop = scrolled;
	},

	add( nodes ) {
		this.grid.append( ...nodes.map( ( source ) => source.statusNodeType === "paging" ? this.more( source ) : this.icon( source ) ) );
		const buttons = this.buttons();
		// One stop for the Tab key; the arrows go from icon to icon.
		if ( buttons.length > 0 && !buttons.some( ( button ) => button.tabIndex === 0 ) ) buttons[ 0 ].tabIndex = 0;
	},

	icon( source ) {
		const { row , where } = source;
		const node = { key: source.key , type: source.type , data: source };
		const note = where || ( row && row.kind === "file" ? Dom.size( row.size ) : "" );
		const button = Dom.el( "button" , {
			class: "app-icon" + ( row && row.missing ? " app-icon-missing" : "" ),
			attrs: { type: "button" , tabindex: "-1" , title: row ? row.path : source.title },
			children: [
				Dom.el( "i" , { class: source.icon , attrs: { "aria-hidden": "true" } } ),
				Dom.el( "span" , { class: "app-icon-name" , text: source.title } ),
				...( note ? [ Dom.el( "span" , { class: "app-icon-note" , text: note } ) ] : [] ),
			],
			on: { click: ( event ) => { this.onClick( event , node ); } },
		});
		if ( source.type === "file" ) button.setAttribute( "aria-pressed" , "false" );
		this.shown.set( source.key , { node: node , button: button } );
		return button;
	},

	more( source ) {
		const button = Dom.el( "button" , {
			class: "app-icon",
			attrs: { type: "button" , tabindex: "-1" },
			children: [
				Dom.el( "i" , { class: source.icon , attrs: { "aria-hidden": "true" } } ),
				Dom.el( "span" , { class: "app-icon-name" , text: source.title } ),
			],
			on: { click: async () => {
				const grid = this.grid;
				try {
					const nodes = await Browse.children( source.repo , source.path , source.next );
					if ( grid !== this.grid ) return;
					button.remove();
					this.add( nodes );
					if ( nodes.length > 0 ) this.focus( nodes[ 0 ].key );
				} catch ( error ) {
					App.showError( error.message );
				}
			}},
		});
		return button;
	},

	onClick( event , node ) {
		// The second click of a double click would land in the folder just opened.
		// A key press counts as click 0.
		if ( event.detail > 1 ) return;
		if ( node.type === "file" ) Browse.pick( node );
		else Browse.enter( node , event.detail === 0 );
	},

	buttons() {
		return Dom.all( ".app-icon" , this.grid );
	},

	onKey( event ) {
		if ( event.altKey || event.ctrlKey || event.metaKey ) return;
		if ( event.key === "Backspace" ) {
			event.preventDefault();
			Browse.up();
			return;
		}
		const buttons = this.buttons();
		const at = buttons.indexOf( document.activeElement );
		if ( at < 0 ) return;
		const below = buttons.findIndex( ( button ) => button.offsetTop > buttons[ 0 ].offsetTop );
		const across = below < 0 ? buttons.length : below;
		const steps = { ArrowLeft: at - 1 , ArrowRight: at + 1 , ArrowUp: at - across , ArrowDown: at + across , Home: 0 , End: buttons.length - 1 };
		if ( !( event.key in steps ) ) return;
		event.preventDefault();
		this.move( buttons[ steps[ event.key ] ] );
	},

	move( button ) {
		if ( !button ) return;
		this.buttons().forEach( ( each ) => { each.tabIndex = each === button ? 0 : -1; } );
		button.focus();
	},

	focus( key ) {
		const found = this.shown.get( key );
		this.move( found ? found.button : this.buttons()[ 0 ] );
	},

	find( key ) {
		const found = this.shown.get( key );
		return found ? found.node : null;
	},

	// Marks the icon that is picked, or none.
	mark( key ) {
		if ( !this.box ) return;
		this.shown.forEach( ( { node , button } ) => {
			if ( node.type === "file" ) button.setAttribute( "aria-pressed" , String( node.key === key ) );
		});
	},

	// The strip of dots, one for each snapshot, below the icons.
	showDots( found ) {
		if ( !this.box ) return;
		this.dots.hidden = !found;
		if ( !found ) return;
		const strip = Dom.el( "span" , { class: "app-dots" } );
		Panel.fillDots( strip , found );
		this.dots.replaceChildren( strip );
	},
};

// The Compare screen: what differs between two snapshots, of one repo or of
// two. A folder is listed when anything below it differs, and read when it is
// opened.
const Compare = {
	tree: null,
	turn: 0,
	icons: { added: "plus-circle-fill" , removed: "dash-circle-fill" , changed: "pencil-fill" , likely_same: "question-circle" },

	init() {
		this.fill();
		[ "compare-before" , "compare-after" , "compare-paths" ].forEach( ( id ) => Dom.get( id ).addEventListener( "change" , () => this.reload() ) );
		Dom.get( "compare-swap" ).addEventListener( "click" , () => {
			const [ before , after ] = [ Dom.get( "compare-before" ) , Dom.get( "compare-after" ) ];
			[ before.value , after.value ] = [ after.value , before.value ];
			this.reload();
		});
		Repos.onWidth( Dom.get( "compare-panel" ) , () => {
			if ( this.tree && this.columns().length !== this.tree.columns.length ) this.reload();
		});
		window.addEventListener( "repos" , ( event ) => {
			if ( !event.detail.changed ) return;
			this.fill();
			if ( Nav.current() === "compare" ) this.reload();
			else this.stale = true;
		});
		window.addEventListener( "nav" , ( event ) => {
			if ( event.detail.screen !== "compare" ) return;
			if ( !this.tree || this.stale ) this.reload();
			else this.tree.update( "resize" );
		});
	},

	// Newest first. At the start, the newest snapshot against the one before it
	// of the same folders: the last thing that happened.
	fill() {
		const newest = [ ...Repos.snapshots ].reverse();
		const options = () => newest.map( ( snapshot ) => Dom.el( "option" , {
			text: Repos.snapshotText( snapshot ) + " · " + snapshot.paths.map( ( path ) => path.split( "/" ).pop() || "/" ).join( ", " ),
			attrs: { value: snapshot.repo + "\n" + snapshot.id },
		}));
		const same = ( one , other ) => one !== other && one.repo === other.repo && one.host === other.host && one.paths.join( "\n" ) === other.paths.join( "\n" );
		const after = newest.find( ( one ) => newest.some( ( other ) => same( one , other ) ) ) || newest[ 0 ];
		const before = newest.find( ( one ) => after && same( one , after ) && one.time <= after.time ) || newest[ 1 ] || newest[ 0 ];
		const put = ( id , snapshot ) => {
			const select = Dom.get( id );
			const old = select.value;
			select.replaceChildren( ...options() );
			select.value = old;
			if ( select.selectedIndex < 0 && snapshot ) select.value = snapshot.repo + "\n" + snapshot.id;
		};
		put( "compare-before" , before );
		put( "compare-after" , after );
	},

	sides() {
		const [ repo , snapshot ] = Dom.get( "compare-before" ).value.split( "\n" );
		const [ withRepo , withSnapshot ] = Dom.get( "compare-after" ).value.split( "\n" );
		return { repo: repo , snapshot: snapshot , with_repo: withRepo , with_snapshot: withSnapshot , paths: Dom.get( "compare-paths" ).value };
	},

	async children( sides , path ) {
		const { rows , next } = await Repos.all( "/api/compare" , { ...sides , path: path } , "rows" , 5000 );
		const nodes = rows.map( ( row ) => ( {
			title: row.name,
			key: row.path + ( row.kind === "folder" ? "/" : "" ),
			icon: "bi bi-" + Repos.fileIcon( row.name , row.kind ),
			// A folder that is only on one side is not opened row by row: all of it
			// was added or removed.
			lazy: row.kind === "folder",
			type: row.kind === "folder" ? "folder" : "file",
			classes: "app-diff-" + row.status,
			row: row,
			sides: sides,
		}));
		if ( next ) nodes.push( { title: I18n.get( "backups.compare_cut" ) , icon: "bi bi-three-dots" , colspan: true } );
		return nodes;
	},

	columns() {
		const column = ( id , width , end ) => ( { id: id , title: I18n.get( "backups.column_" + id ) , width: width , classes: end ? "app-column-end" : "" } );
		const name = { id: "*" , title: I18n.get( "backups.column_name" ) , width: "*" , minWidth: "150px" };
		return Repos.fitting( Dom.get( "compare-panel" ) , [ name , column( "status" , "130px" ) , column( "size_before" , "100px" , true ) , column( "size_after" , "100px" , true ) , column( "modified_before" , "130px" ) , column( "modified_after" , "130px" ) , column( "get" , "150px" ) ] , [ "status" , "get" , "size_after" , "size_before" , "modified_after" , "modified_before" ] );
	},

	async reload() {
		const text = Dom.get( "compare-text" );
		const say = ( key ) => {
			Dom.text( text , key ? I18n.get( "backups." + key ) : "" );
			Dom.show( text , Boolean( key ) );
		};
		this.stale = false;
		const turn = this.turn += 1;
		const sides = this.sides();
		Dom.show( Dom.get( "compare-tree" ) , false );
		if ( !sides.snapshot || !sides.with_snapshot ) return say( "compare_none" );
		if ( sides.snapshot === sides.with_snapshot && sides.repo === sides.with_repo ) return say( "compare_same" );
		let nodes;
		try {
			nodes = await this.children( sides , "/" );
		} catch ( error ) {
			App.showError( error.message );
			return undefined;
		}
		if ( turn !== this.turn ) return undefined;
		if ( nodes.length === 0 ) return say( "compare_equal" );
		say( null );
		Dom.show( Dom.get( "compare-tree" ) , true );
		if ( this.tree ) this.tree.destroy();
		this.tree = Repos.tree( Dom.get( "compare-tree" ) , {
			id: "compare",
			columns: this.columns(),
			source: nodes,
			types: { folder: {} , file: {} },
			lazyLoad: ( event ) => this.children( event.node.data.sides , event.node.data.row.path ),
			click: ( event ) => {
				if ( event.event.target.closest( "a" ) ) return false;
				if ( event.node && event.node.type === "folder" && !event.event.target.closest( ".wb-expander" ) ) event.node.setExpanded( !event.node.isExpanded() );
				return undefined;
			},
			render: ( event ) => this.render( event ),
		});
		this.tree.element.setAttribute( "aria-label" , I18n.get( "nav.compare" ) );
		return undefined;
	},

	render( event ) {
		const { row } = event.node.data;
		if ( !row ) return;
		event.nodeElem.querySelector( ".wb-title" ).title = row.path;
		const size = ( value ) => value === null || value === undefined ? "" : Dom.size( value );
		const word = I18n.get( "backups.status_" + row.status );
		Repos.fillColumns( event , {
			size_before: size( row.size_before ),
			size_after: size( row.size_after ),
			modified_before: Repos.date( row.modified_before ),
			modified_after: Repos.date( row.modified_after ),
		});
		const status = event.renderColInfosById.status;
		if ( status ) {
			status.elem.replaceChildren( Repos.icon( this.icons[ row.status ] ) , Dom.el( "span" , { text: " " + word } ) );
			status.elem.title = row.status === "likely_same" ? I18n.get( "backups.likely_why" ) : word;
		}
		const get = event.renderColInfosById.get;
		if ( get ) {
			const link = ( pick , key ) => pick && [ "folder" , "file" ].includes( row.kind )
				? Dom.el( "a" , { text: I18n.get( "backups." + key ) , attrs: { href: Repos.downloadPath( pick , "zip" ) , download: "" , tabindex: "-1" } } )
				: null;
			get.elem.replaceChildren( ...[ link( row.before , "get_before" ) , link( row.after , "get_after" ) ].filter( Boolean ) );
			get.elem.title = "";
			get.elem.classList.add( "app-column-links" );
		}
	},
};

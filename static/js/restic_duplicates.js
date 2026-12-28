// The Duplicates screen: files that are in the latest snapshots more than
// once, largest waste first.
const Duplicates = {
	init() {
		Dom.get( "duplicates-repo" ).addEventListener( "change" , () => this.refresh() );
		this.fill();
		window.addEventListener( "repos" , ( event ) => {
			if ( !event.detail.changed ) return;
			this.fill();
			this.loaded = false;
			if ( Nav.current() === "duplicates" ) this.refresh();
		});
		window.addEventListener( "nav" , ( event ) => {
			if ( event.detail.screen === "duplicates" && !this.loaded ) this.refresh();
		});
	},

	fill() {
		const select = Dom.get( "duplicates-repo" );
		const old = select.value;
		select.replaceChildren(
			Dom.el( "option" , { text: I18n.get( "backups.all_repos" ) , attrs: { value: "" } } ),
			...Repos.list.map( ( repo ) => Dom.el( "option" , { text: repo.name , attrs: { value: repo.name } } ) ),
		);
		select.value = old;
		if ( select.selectedIndex < 0 ) select.value = "";
		Dom.show( Dom.get( "duplicates-repo-field" ) , Repos.list.length > 1 );
	},

	async refresh() {
		this.loaded = true;
		const repos = Dom.get( "duplicates-repo" ).value;
		await Pager.load( "duplicates-table" , "rows" , ( offset ) => Repos.get( "/api/duplicates" , { repos: repos || undefined , offset: offset , limit: 100 } ) , ( row ) => this.renderRow( row ) );
	},

	renderRow( row ) {
		const shown = 3;
		const line = ( path ) => Dom.el( "li" , { class: "text-break" , text: path } );
		const places = [ Dom.el( "ul" , { class: "list-unstyled mb-0" , children: row.paths.slice( 0 , shown ).map( line ) } ) ];
		if ( row.count > shown ) {
			const rest = row.paths.slice( shown ).map( line );
			if ( row.count > row.paths.length ) rest.push( line( Repos.fill( "more_places" , { count: ( row.count - row.paths.length ).toLocaleString() } ) ) );
			places.push( Dom.el( "details" , { children: [
				Dom.el( "summary" , { text: Repos.fill( "more_places" , { count: ( row.count - shown ).toLocaleString() } ) } ),
				Dom.el( "ul" , { class: "list-unstyled mb-0" , children: rest } ),
			]}));
		}
		const pick = { repo: row.repo , snapshot: row.snapshot , path: row.paths[ 0 ] };
		Dom.get( "duplicates-table" ).querySelector( "tbody" ).appendChild( Dom.el( "tr" , { children: [
			Dom.el( "td" , { class: "text-nowrap" , text: Dom.size( row.waste ) } ),
			Dom.el( "td" , { class: "text-nowrap" , text: row.count.toLocaleString() + " × " + Dom.size( row.size ) } ),
			Dom.el( "td" , { class: "small" , children: places } ),
			Dom.el( "td" , { text: row.repo } ),
			Dom.el( "td" , { children: row.snapshot ? [ Repos.downloadLink( pick ) ] : [] } ),
		]}));
	},
};

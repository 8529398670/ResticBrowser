// The Repos screen: what is known of each repo, how its scan is doing, and
// every snapshot.
const ReposScreen = {
	init() {
		const button = Dom.get( "repos-refresh" );
		Dom.show( button , Repos.isAdmin );
		Dom.onPress( button , () => this.onRefresh() );
		this.render();
		window.addEventListener( "repos" , ( event ) => {
			this.render();
			if ( event.detail.changed ) this.renderSnapshots();
		});
		window.addEventListener( "nav" , ( event ) => {
			if ( event.detail.screen === "repos" ) this.renderSnapshots();
		});
	},

	async onRefresh() {
		try {
			await Api.post( "/api/refresh" );
			Dom.toast( I18n.get( "backups.refresh_started" ) , "ok" );
		} catch ( error ) {
			App.showError( error.status === 409 ? I18n.get( "backups.refresh_running" ) : error.message );
		}
	},

	status( repo ) {
		if ( repo.scanning ) return Dom.badge( Repos.fill( "status_scanning" , { count: repo.folders_read.toLocaleString() } ) , "primary" );
		if ( !repo.connected ) return Dom.badge( I18n.get( "backups.status_disconnected" ) , "warning" );
		if ( repo.problem ) return Dom.badge( I18n.get( "backups.status_failed" ) , "danger" );
		return Dom.badge( I18n.get( "backups.status_ready" ) , "success" );
	},

	render() {
		const rows = Repos.list.map( ( repo ) => Dom.el( "tr" , { attrs: { "data-key": "repo-" + repo.name } , children: [
			Dom.el( "td" , { class: "fw-semibold" , text: repo.name } ),
			Dom.el( "td" , { children: [ this.status( repo ) ].concat( repo.problem && !repo.scanning ? [ Dom.el( "div" , { class: "small text-break mt-1" , text: repo.problem } ) ] : [] ) } ),
			Dom.el( "td" , { text: repo.snapshots.toLocaleString() } ),
			Dom.el( "td" , { text: repo.files.toLocaleString() } ),
			Dom.el( "td" , { children: [ Dom.when( repo.latest_snapshot , I18n.get( "backups.no_snapshots" ) ) ] } ),
			Dom.el( "td" , { children: [ Dom.when( repo.scanned_at , I18n.get( "backups.never_scanned" ) ) ] } ),
		]}));
		Dom.swap( Dom.get( "repos-table" ).querySelector( "tbody" ) , ...rows );
		if ( rows.length === 0 ) Pager.empty( Dom.get( "repos-table" ) );
		Pager.label( "repos-table" );
	},

	renderSnapshots() {
		return Pager.load( "snapshots-table" , "snapshots" , ( offset ) => Repos.get( "/api/snapshots" , { offset: offset , limit: 100 } ) , ( row ) => {
			Dom.get( "snapshots-table" ).querySelector( "tbody" ).appendChild( Dom.el( "tr" , { children: [
				Dom.el( "td" , { class: "text-nowrap" , text: Repos.time( row.time ) } ),
				Dom.el( "td" , { text: row.repo } ),
				Dom.el( "td" , { text: row.host } ),
				Dom.el( "td" , { class: "text-break small" , text: row.paths.join( ", " ) } ),
				Dom.el( "td" , { text: row.tags.join( ", " ) } ),
				Dom.el( "td" , { children: [ Dom.el( "code" , { text: row.id.slice( 0 , 8 ) } ) ] } ),
			]}));
		});
	},
};

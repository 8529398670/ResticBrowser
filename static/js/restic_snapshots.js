// The Snapshots screen: every snapshot of every repo, newest first.
const SnapshotsScreen = {
	init() {
		Dom.show( Dom.get( "snapshots-panel" ) , true );
		window.addEventListener( "repos" , ( event ) => {
			if ( event.detail.changed && Nav.current() === "snapshots" ) this.render();
		});
		window.addEventListener( "nav" , ( event ) => {
			if ( event.detail.screen === "snapshots" ) this.render();
		});
	},

	render() {
		return Pager.load( "snapshots-table" , "snapshots" , ( offset ) => Repos.get( "/api/snapshots" , { offset: offset , limit: 100 } ) , ( row ) => {
			Dom.get( "snapshots-table" ).querySelector( "tbody" ).appendChild( Dom.el( "tr" , { children: [
				Dom.el( "td" , { class: "text-nowrap" , text: Repos.time( row.time ) } ),
				Dom.el( "td" , { children: [ Dom.el( "div" , { text: row.repo } ) , ...Repos.where( Repos.named( row.repo ) ).slice( 1 ) ] } ),
				Dom.el( "td" , { text: row.host } ),
				Dom.el( "td" , { class: "text-break small" , text: row.paths.join( ", " ) } ),
				Dom.el( "td" , { text: row.tags.join( ", " ) } ),
				Dom.el( "td" , { children: [ Dom.el( "code" , { text: row.id.slice( 0 , 8 ) } ) ] } ),
			]}));
		});
	},
};

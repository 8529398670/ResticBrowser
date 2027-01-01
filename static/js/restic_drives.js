// The Drives screen: what is in each slot, for the owner.
const DrivesScreen = {
	loading: false,

	init() {
		Dom.show( Dom.get( "drives-panel" ) , true );
		window.addEventListener( "repos" , () => {
			// Looking in the slots takes a moment, so not at every step of a scan.
			if ( Nav.current() === "drives" && !Repos.list.some( ( repo ) => repo.scanning ) ) this.load();
		});
		window.addEventListener( "nav" , ( event ) => {
			if ( event.detail.screen === "drives" ) this.load();
		});
		// A move leaves an old copy, or takes one away.
		Changes.watch( "moves" , { screen: "drives" , refresh: () => this.load() } );
	},

	async load() {
		if ( this.loading ) return;
		this.loading = true;
		try {
			const drives = await Repos.get( "/api/owner/drives" );
			Dom.show( Dom.get( "drives-card" ) , drives.enabled );
			Dom.show( Dom.get( "drives-off" ) , !drives.enabled );
			if ( drives.enabled ) this.render( drives );
			Dom.show( Dom.get( "bays-card" ) , drives.bays.length > 0 );
			this.renderBays( drives.bays );
		} catch ( error ) { App.showError( error.message ); } finally { this.loading = false; }
	},

	render( drives ) {
		const small = ( text ) => Dom.el( "div" , { class: "small text-body-secondary text-break" , text: text } );
		const rows = Array.from( { length: drives.count } , ( _ , index ) => index + 1 ).map( ( number ) => {
			const slot = drives.slots.find( ( one ) => one.number === number );
			const cells = slot ? this.cells( drives , slot , small ) : [ [ small( I18n.get( "backups.slot_empty" ) ) ] , [] , [] , [] ];
			return Dom.el( "tr" , { attrs: { "data-key": "slot-" + number } , children: [
				Dom.el( "td" , { class: "fw-semibold" , text: String( number ) } ),
				...cells.map( ( children ) => Dom.el( "td" , { children: children } ) ),
			]});
		});
		Dom.swap( Dom.get( "drives-table" ).querySelector( "tbody" ) , ...rows );
		Pager.label( "drives-table" );
	},

	renderBays( bays ) {
		const t = ( key ) => I18n.get( "bays." + key );
		const small = ( text ) => Dom.el( "div" , { class: "small text-body-secondary text-break" , text: text } );
		const tones = { ok: "success" , not_mounted: "secondary" , empty: "secondary" , not_answering: "danger" , offline: "danger" };
		const facts = ( drive ) => [ drive.serial , Dom.size( drive.bytes ) ].filter( Boolean ).join( " · " );
		const drive = ( bay ) => {
			if ( bay.drive ) return [ Dom.el( "div" , { class: "fw-semibold text-break" , text: bay.drive.model } ) , small( facts( bay.drive ) ) ];
			if ( !bay.last_drive ) return [];
			return [ small( t( "last_seen" ).replace( "{time}" , () => Repos.time( bay.last_seen ) ) ) , small( bay.last_drive.model + " · " + facts( bay.last_drive ) ) ];
		};
		Dom.swap( Dom.get( "bays-table" ).querySelector( "tbody" ) , ...bays.map( ( bay ) => Dom.el( "tr" , { attrs: { "data-key": "bay-" + bay.number } , children: [
			Dom.el( "td" , { class: "fw-semibold" , text: String( bay.number ) } ),
			Dom.el( "td" , { children: [
				Dom.badge( t( "status_" + bay.status ) , tones[ bay.status ] ),
				...( bay.slots.length > 0 ? [ small( t( "in_slot" ).replace( "{slot}" , () => bay.slots.join( ", " ) ) ) ] : [] ),
			]}),
			Dom.el( "td" , { children: drive( bay ) } ),
			Dom.el( "td" , { children: [
				...( bay.kind ? [ Dom.el( "div" , { text: t( "kind_" + bay.kind ) } ) ] : [] ),
				...( bay.recording || bay.rpm ? [ small( [ bay.recording , bay.rpm ? t( "rpm" ).replace( "{count}" , () => bay.rpm.toLocaleString() ) : "" ].filter( Boolean ).join( " · " ) ) ] : [] ),
			]}),
			Dom.el( "td" , { text: bay.usb_speed ? t( "speed" ).replace( "{count}" , () => String( bay.usb_speed / 1000 ) ) : "" } ),
		]})));
		Pager.label( "bays-table" );
	},

	cells( drives , slot , small ) {
		const place = slot.location;
		const inside = drives.repos.filter( ( repo ) => repo.slot === slot.number );
		const space = place.total_bytes ? Repos.fill( "free_of" , { free: Dom.size( place.free_bytes || 0 ) , total: Dom.size( place.total_bytes ) } ) : "";
		return [
			[ Dom.el( "div" , { class: "fw-semibold text-break" , text: Repos.driveName( place ) || Repos.fill( "slot_number" , { slot: slot.number } ) } ) , small( Repos.driveFacts( place ) ) ],
			[ Dom.el( "div" , { class: "small text-break font-monospace app-place" , text: place.path } ) ],
			[ Dom.badge( I18n.get( slot.takes_repos ? "backups.drive_takes" : "backups.drive_read_only" ) , slot.takes_repos ? "success" : "secondary" ) , small( space ) ],
			inside.map( ( repo ) => Dom.el( "div" , { children: [
				Dom.el( "span" , { class: "text-break" , text: repo.added_as || repo.path.split( "/" ).pop() } ),
				...( repo.stored_bytes ? [ Dom.el( "span" , { class: "small text-body-secondary text-nowrap" , text: " " + Dom.size( repo.stored_bytes ) } ) ] : [] ),
				...( repo.added_as ? [] : [ document.createTextNode( " " ) , Dom.badge( I18n.get( "backups.not_added" ) ) ] ),
				...( repo.is_clone ? [ document.createTextNode( " " ) , Dom.badge( I18n.get( "clones.badge" ) , "info" ) ] : [] ),
				...( repo.old_copy && !repo.is_clone ? [
					document.createTextNode( " " ) , Dom.badge( I18n.get( "moves.old_copy" ) , "warning" ) , document.createTextNode( " " ),
					Dom.el( "button" , { class: "btn btn-sm btn-outline-danger my-1" , text: I18n.get( "moves.delete_old" ) , attrs: { type: "button" , "aria-label": I18n.get( "moves.delete_old_label" ).replace( "{name}" , () => repo.added_as ) } , on: { click: () => Moves.onDeleteOld( repo , slot ) } } ),
				] : [] ),
			] , attrs: { title: repo.full_path } } ) ),
		];
	},
};

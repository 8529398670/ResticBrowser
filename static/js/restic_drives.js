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
			this.renderBays( drives );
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

	renderBays( drives ) {
		Dom.swap( Dom.get( "bays-list" ) , ...drives.bays.map( ( bay ) => this.bay( drives , bay ) ) );
	},

	bayText( key , values ) {
		return Object.entries( values || {} ).reduce( ( text , [ name , value ] ) => text.replace( "{" + name + "}" , () => value ) , I18n.get( "bays." + key ) );
	},

	bay( drives , bay ) {
		const t = ( key , values ) => this.bayText( key , values );
		const line = ( parts , tone ) => parts.some( Boolean ) ? [ Dom.el( "div" , { class: "text-break " + ( tone || "" ) , text: parts.filter( Boolean ).join( " · " ) } ) ] : [];
		const tones = { ok: "success" , not_mounted: "secondary" , empty: "secondary" , not_answering: "danger" , offline: "danger" };
		const drive = bay.drive;
		const last = bay.last_drive;
		const facts = drive ? [
			...line( [ Dom.size( drive.bytes ) , bay.table ? t( "table" , { kind: t( "table_" + bay.table ) || bay.table } ) : t( "table_none" ) , bay.usb_speed ? t( "speed" , { count: bay.usb_speed / 1000 } ) : "" ] ),
			...line( [ bay.kind ? t( "kind_" + bay.kind ) : "" , bay.rpm ? t( "rpm" , { count: bay.rpm.toLocaleString() } ) : "" , bay.recording ? t( "recording_" + bay.recording ) : "" , this.sectors( bay ) ] ),
			...line( [ drive.serial ? t( "serial" , { serial: drive.serial } ) : "" , t( "device" , { device: "/dev/" + bay.device } ) , bay.fixed_device ? t( "device_fixed" , { device: bay.fixed_device } ) : "" ] , "small text-body-secondary" ),
		] : last ? [
			...line( [ t( "last_seen" , { time: Repos.time( bay.last_seen ) } ) ] , "small text-body-secondary" ),
			...line( [ last.model , Dom.size( last.bytes ) , last.serial ? t( "serial" , { serial: last.serial } ) : "" ] , "small text-body-secondary" ),
		] : [];
		const repos = drives.repos.filter( ( repo ) => bay.slots.includes( repo.slot ) ).sort( ( one , other ) => ( other.stored_bytes || 0 ) - ( one.stored_bytes || 0 ) );
		const tables = [];
		if ( bay.parts.length > 0 ) tables.push( this.table( "bay-parts-" + bay.number , [ "part" , "label" , "size" , "filesystem" , "mounted" , "space" ] , bay.parts.map( ( part ) => this.part( drives , part ) ) ) );
		if ( repos.length > 0 ) tables.push( this.table( "bay-repos-" + bay.number , [ "repo" , "size" ] , repos.map( ( repo ) => [
			[ document.createTextNode( repo.added_as || repo.path.split( "/" ).pop() ) ],
			[ document.createTextNode( repo.stored_bytes ? Dom.size( repo.stored_bytes ) : t( "not_counted" ) ) ],
		] ) , "app-bay-repos" ) );
		return Dom.el( "section" , { class: "app-bay" , attrs: { "data-key": "bay-" + bay.number , "aria-label": t( "bay" , { number: bay.number } ) } , children: [
			Dom.el( "div" , { class: "app-bay-number" , text: String( bay.number ) } ),
			Dom.el( "div" , { class: "app-bay-body" , children: [
				Dom.el( "div" , { class: "app-job-head" , children: [
					Dom.el( "h4" , { class: "app-job-title h6 fw-semibold mb-0" , text: drive ? drive.model : t( "no_drive" ) } ),
					Dom.badge( t( "status_" + bay.status ) , tones[ bay.status ] ),
				]}),
				...facts , ...tables,
			]}),
		]});
	},

	sectors( bay ) {
		if ( !bay.sector_bytes ) return "";
		const own = bay.own_sector_bytes.toLocaleString();
		if ( bay.sector_bytes === 4096 ) return this.bayText( "sectors_4kn" , { count: own } );
		return this.bayText( bay.own_sector_bytes > bay.sector_bytes ? "sectors_512e" : "sectors" , { count: own } );
	},

	// A table whose cells are lists of elements.
	table( id , heads , rows , extra ) {
		const table = Dom.el( "table" , { class: "table align-middle mb-0" , attrs: { id: id } , children: [
			Dom.el( "thead" , { children: [ Dom.el( "tr" , { children: heads.map( ( head ) => Dom.el( "th" , { text: this.bayText( "table_" + head ) , attrs: { scope: "col" } } ) ) } ) ] } ),
			Dom.el( "tbody" , { children: rows.map( ( cells ) => Dom.el( "tr" , { children: cells.map( ( cell , index ) => Dom.el( "td" , { attrs: { "data-label": this.bayText( "table_" + heads[ index ] ) } , children: cell } ) ) } ) ) } ),
		]});
		return Dom.el( "div" , { class: "table-responsive mt-2 " + ( extra || "" ) , children: [ table ] } );
	},

	part( drives , part ) {
		const t = ( key , values ) => this.bayText( key , values );
		const text = ( words ) => words ? [ document.createTextNode( words ) ] : [];
		const small = ( words ) => Dom.el( "div" , { class: "small text-body-secondary" , text: words } );
		const slots = drives.slots.filter( ( slot ) => part.slots.includes( slot.number ) );
		const place = slots.map( ( slot ) => slot.location ).find( ( one ) => one.total_bytes );
		const space = () => {
			const used = place.total_bytes - ( place.free_bytes || 0 );
			const percent = Math.round( 100 * used / place.total_bytes );
			const bar = Dom.el( "progress" , { class: "merge-bar" , attrs: { max: "100" , "aria-label": t( "table_space" ) } } );
			bar.value = percent;
			return [ bar , Dom.el( "div" , { class: "small" , text: t( "used" , { used: Dom.size( used ) , total: Dom.size( place.total_bytes ) , percent: percent } ) } ) , small( t( "free" , { size: Dom.size( place.free_bytes || 0 ) } ) ) ];
		};
		return [
			[ Dom.el( "code" , { class: "text-body" , text: part.device } ) ],
			text( part.label ),
			text( Dom.size( part.bytes ) ),
			text( part.filesystem || t( "no_filesystem" ) ),
			slots.length > 0 ? slots.flatMap( ( slot ) => [
				Dom.el( "div" , { class: "small text-break font-monospace" , text: slot.location.path } ),
				small( t( "in_slot" , { slot: slot.number } ) + " · " + t( slot.writable ? "writable" : "read_only" ) ),
			] ) : [ small( t( "status_not_mounted" ) ) ],
			place ? space() : [ small( t( "space_unknown" ) ) ],
		];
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

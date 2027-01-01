// The Drives screen: what is in each slot, for the owner.
const DrivesScreen = {
	loading: false,
	// The bays whose details are unfolded.
	open: new Set(),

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

	// The slots. The drives in bays are on their own card, so not again here.
	render( drives ) {
		const small = ( text ) => Dom.el( "div" , { class: "small text-body-secondary text-break" , text: text } );
		const shown = drives.bays.flatMap( ( bay ) => bay.slots );
		const rest = drives.slots.filter( ( slot ) => !shown.includes( slot.number ) ).sort( ( one , other ) => one.number - other.number );
		const rows = rest.map( ( slot ) => Dom.el( "tr" , { attrs: { "data-key": "slot-" + slot.number } , children: [
			Dom.el( "td" , { class: "fw-semibold" , text: String( slot.number ) } ),
			...this.cells( drives , slot , small ).map( ( children ) => Dom.el( "td" , { children: children } ) ),
		]}));
		Dom.swap( Dom.get( "drives-table" ).querySelector( "tbody" ) , ...rows );
		Dom.show( Dom.get( "drives-table" ).parentElement , rows.length > 0 );
		Pager.label( "drives-table" );
		const empty = Array.from( { length: drives.count } , ( _ , index ) => index + 1 ).filter( ( number ) => !drives.slots.some( ( slot ) => slot.number === number ) );
		Dom.get( "drives-empty" ).textContent = empty.length > 0 ? I18n.get( "backups.empty_slots" ).replace( "{slots}" , () => empty.join( ", " ) ) : "";
		Dom.show( Dom.get( "drives-empty" ) , empty.length > 0 );
		Dom.show( Dom.get( "drives-card" ) , rows.length + empty.length > 0 );
		Dom.get( "drives-heading" ).textContent = I18n.get( shown.length > 0 ? "backups.drives_heading_other" : "backups.drives_heading" );
	},

	renderBays( drives ) {
		Dom.swap( Dom.get( "bays-list" ) , ...drives.bays.map( ( bay ) => this.bay( drives , bay ) ) );
	},

	bayText( key , values ) {
		return Object.entries( values || {} ).reduce( ( text , [ name , value ] ) => text.replace( "{" + name + "}" , () => value ) , I18n.get( "bays." + key ) );
	},

	// A tile: what is looked for most, and the rest folded away.
	bay( drives , bay ) {
		const t = ( key , values ) => this.bayText( key , values );
		const small = ( text ) => Dom.el( "div" , { class: "small text-body-secondary text-break" , text: text } );
		const tones = { ok: "success" , not_mounted: "secondary" , empty: "secondary" , not_answering: "danger" , offline: "danger" };
		const drive = bay.drive;
		const last = bay.last_drive;
		const repos = drives.repos.filter( ( repo ) => bay.slots.includes( repo.slot ) ).sort( ( one , other ) => ( other.stored_bytes || 0 ) - ( one.stored_bytes || 0 ) );
		const places = bay.parts.map( ( part ) => ( { part: part , place: this.place( drives , part ) } ) ).filter( ( one ) => one.place );
		const body = drive ? [
			small( [ drive.model , Dom.size( drive.bytes ) ].filter( Boolean ).join( " · " ) ),
			...places.map( ( one ) => this.space( one.place , places.length > 1 ? one.part.label || one.part.device : "" ) ),
			...( repos.length > 0 ? [ Dom.el( "ul" , { class: "app-bay-repos" , children: repos.map( ( repo ) => Dom.el( "li" , { children: [
				Dom.el( "div" , { class: "app-bay-repo" , children: this.repo( drives , repo ) } ),
				Dom.el( "span" , { class: "text-body-secondary text-nowrap" , text: repo.stored_bytes ? Dom.size( repo.stored_bytes ) : t( "not_counted" ) } ),
			] , attrs: { title: repo.full_path } } ) ) } ) ] : [] ),
			this.details( drives , bay ),
		] : last ? [ small( t( "last_seen" , { time: Repos.time( bay.last_seen ) } ) ) , small( [ last.model , Dom.size( last.bytes ) , last.serial ].filter( Boolean ).join( " · " ) ) ] : [];
		return Dom.el( "section" , { class: "app-bay" , attrs: { "data-key": "bay-" + bay.number , "aria-label": t( "bay" , { number: bay.number } ) } , children: [
			Dom.el( "div" , { class: "app-bay-head" , children: [
				Dom.el( "h4" , { class: "h6 fw-semibold mb-0" , text: t( "bay" , { number: bay.number } ) } ),
				Dom.badge( t( "status_" + bay.status ) , tones[ bay.status ] ),
			]}),
			...body,
		]});
	},

	// Where a partition can be read, with its free space.
	place( drives , part ) {
		return drives.slots.filter( ( slot ) => part.slots.includes( slot.number ) ).map( ( slot ) => slot.location ).find( ( one ) => one.total_bytes );
	},

	space( place , name ) {
		const free = place.free_bytes || 0;
		const used = place.total_bytes - free;
		const percent = Math.round( 100 * used / place.total_bytes );
		const bar = Dom.el( "progress" , { class: "merge-bar" , attrs: { max: "100" , "aria-label": this.bayText( "space" ) + ( name ? " " + name : "" ) } } );
		bar.value = percent;
		return Dom.el( "div" , { class: "app-bay-space" , children: [
			...( name ? [ Dom.el( "div" , { class: "small" , text: name } ) ] : [] ),
			bar,
			Dom.el( "div" , { class: "app-bay-row" , children: [
				Dom.el( "span" , { class: "fw-semibold" , text: this.bayText( "free" , { size: Dom.size( free ) } ) } ),
				Dom.el( "span" , { class: "small text-body-secondary" , text: this.bayText( "used" , { used: Dom.size( used ) , total: Dom.size( place.total_bytes ) , percent: percent } ) } ),
			]}),
		]});
	},

	details( drives , bay ) {
		const t = ( key , values ) => this.bayText( key , values );
		const row = ( name , lines ) => lines.some( Boolean ) ? [
			Dom.el( "dt" , { text: name } ),
			Dom.el( "dd" , { children: lines.filter( Boolean ).map( ( line ) => Dom.el( "div" , { text: line } ) ) } ),
		] : [];
		const box = Dom.el( "details" , { class: "app-job-fold app-bay-details" , children: [
			Dom.el( "summary" , { class: "small" , text: t( "details" ) , attrs: { "aria-label": t( "details_of" , { number: bay.number } ) } } ),
			Dom.el( "dl" , { class: "small" , children: [
				...row( t( "row_type" ) , [ [ bay.kind ? t( "kind_" + bay.kind ) : "" , bay.rpm ? t( "rpm" , { count: bay.rpm.toLocaleString() } ) : "" ].filter( Boolean ).join( ", " ) ] ),
				...row( t( "row_recording" ) , [ bay.recording ? t( "recording_" + bay.recording ) : "" ] ),
				...row( t( "row_sectors" ) , [ this.sectors( bay ) ] ),
				...row( t( "row_connection" ) , [ bay.usb_speed ? t( "speed" , { count: bay.usb_speed / 1000 } ) : "" ] ),
				...row( t( "row_serial" ) , [ bay.drive.serial ] ),
				...row( t( "row_device" ) , [ t( "device" , { device: "/dev/" + bay.device } ) , bay.fixed_device ? t( "device_fixed" , { device: bay.fixed_device } ) : "" ] ),
				...row( t( "row_table" ) , [ bay.table ? t( "table_" + bay.table ) || bay.table : t( "table_none" ) ] ),
				...bay.parts.flatMap( ( part ) => row( part.device , this.part( drives , part ) ) ),
			]}),
		]});
		box.open = this.open.has( bay.number );
		box.addEventListener( "toggle" , () => box.open ? this.open.add( bay.number ) : this.open.delete( bay.number ) );
		return box;
	},

	sectors( bay ) {
		if ( !bay.sector_bytes ) return "";
		const own = bay.own_sector_bytes.toLocaleString();
		if ( bay.sector_bytes === 4096 ) return this.bayText( "sectors_4kn" , { count: own } );
		return this.bayText( bay.own_sector_bytes > bay.sector_bytes ? "sectors_512e" : "sectors" , { count: own } );
	},

	part( drives , part ) {
		const t = ( key , values ) => this.bayText( key , values );
		const slots = drives.slots.filter( ( slot ) => part.slots.includes( slot.number ) );
		return [
			[ part.label , Dom.size( part.bytes ) , part.filesystem || t( "no_filesystem" ) ].filter( Boolean ).join( ", " ),
			...slots.map( ( slot ) => t( "in_slot" , { slot: slot.number , path: slot.location.path } ) + ", " + t( slot.writable ? "writable" : "read_only" ) ),
			slots.length > 0 ? "" : t( "status_not_mounted" ),
		];
	},

	// A repo's name, and what there is to say or do about it.
	repo( drives , repo ) {
		const slot = drives.slots.find( ( one ) => one.number === repo.slot );
		const space = () => document.createTextNode( " " );
		return [
			Dom.el( "span" , { class: "text-break" , text: repo.added_as || repo.path.split( "/" ).pop() } ),
			...( repo.added_as ? [] : [ space() , Dom.badge( I18n.get( "backups.not_added" ) ) ] ),
			...( repo.is_clone ? [ space() , Dom.badge( I18n.get( "clones.badge" ) , "info" ) ] : [] ),
			...( repo.old_copy && !repo.is_clone ? [
				space() , Dom.badge( I18n.get( "moves.old_copy" ) , "warning" ) , space(),
				Dom.el( "button" , { class: "btn btn-sm btn-outline-danger my-1" , text: I18n.get( "moves.delete_old" ) , attrs: { type: "button" , "aria-label": I18n.get( "moves.delete_old_label" ).replace( "{name}" , () => repo.added_as ) } , on: { click: () => Moves.onDeleteOld( repo , slot ) } } ),
			] : [] ),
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
				...this.repo( drives , repo ),
				...( repo.stored_bytes ? [ Dom.el( "span" , { class: "small text-body-secondary text-nowrap" , text: " " + Dom.size( repo.stored_bytes ) } ) ] : [] ),
			] , attrs: { title: repo.full_path } } ) ),
		];
	},
};

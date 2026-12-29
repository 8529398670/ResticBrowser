// The Servers screen: other servers of this app that this one is linked with.
// The owner only.
//
// One server makes a code, and the code is pasted on the other one. After that
// each says which of its repos the other may use, and a repo that is shared can
// be added to Repos here, to browse it and to copy, clone and merge it.
const Servers = {
	answer: { name: "" , servers: [] , repos: [] , addresses: [] , url: "" , link_port: false },
	turn: 0,

	async init() {
		Dom.show( Dom.get( "servers-panel" ) , true );
		Dom.onPress( Dom.get( "servers-link" ) , () => this.onLink( "" ) );
		Dom.onPress( Dom.get( "servers-code" ) , () => this.onCode() );
		Dom.onPress( Dom.get( "servers-find" ) , () => this.onFind() );
		Dom.onPress( Dom.get( "servers-rename" ) , () => this.onRename() );
		Dom.onPress( Dom.get( "servers-code-copy" ) , () => Dom.copy( Dom.get( "servers-code-value" ) ) );
		try { await this.load(); } catch ( error ) { App.showError( error.message ); }
		window.addEventListener( "nav" , ( event ) => {
			if ( event.detail.screen === "servers" ) this.load().catch( ( error ) => App.showError( error.message ) );
		});
		// A redraw would take an open menu away.
		const hold = () => Boolean( Dom.get( "servers-panel" ).querySelector( ".dropdown-menu.show" ) );
		[ "servers" , "repos" ].forEach( ( topic ) => Changes.watch( topic , { screen: "servers" , refresh: () => this.load() , hold: hold } ) );
	},

	t( key , values ) {
		return Object.entries( values || {} ).reduce( ( text , [ name , value ] ) => text.replace( "{" + name + "}" , () => value ) , I18n.get( "servers." + key ) );
	},

	async load() {
		const turn = ++this.turn;
		const answer = await Repos.get( "/api/owner/servers" );
		if ( turn !== this.turn ) return;
		this.answer = answer;
		this.renderOwn();
		Dom.show( Dom.get( "servers-none" ) , answer.servers.length === 0 );
		const sig = JSON.stringify( answer.servers );
		if ( sig === this.sig ) return;
		// A code that was used has nothing more to show.
		if ( this.sig && answer.servers.length > this.count ) Dom.show( Dom.get( "servers-code-box" ) , false );
		( { sig: this.sig , count: this.count } = { sig: sig , count: answer.servers.length } );
		Dom.swap( Dom.get( "servers-list" ) , ...answer.servers.map( ( server ) => this.card( server ) ) );
	},

	renderOwn() {
		const own = this.answer;
		Dom.text( Dom.get( "servers-own-name" ) , own.name );
		const lines = own.link_port && own.addresses.length > 0 ? [ this.t( "own_direct" , { addresses: own.addresses.join( ", " ) } ) ]
			: own.link_port ? [ this.t( "own_no_address" ) ] : [ this.t( "own_no_port" ) ];
		lines.push( own.url ? this.t( "own_public" , { url: own.url } ) : this.t( "own_no_public" ) );
		Dom.swap( Dom.get( "servers-own" ) , ...lines.map( ( line ) => Dom.el( "li" , { class: "text-break" , text: line } ) ) );
	},

	// ---- a linked server ----

	button( key , tone , run , describedBy ) {
		return Dom.el( "button" , { class: "btn btn-sm btn-" + tone , text: this.t( key ) , attrs: { type: "button" , "aria-describedby": describedBy } , on: { click: run } } );
	},

	fact( key , ...children ) {
		return Dom.el( "div" , { class: "merge-fact" , children: [
			Dom.el( "dt" , { class: "fw-normal text-body-secondary" , text: this.t( key ) } ),
			Dom.el( "dd" , { class: "mb-0 text-break small" , children: children } ),
		] } );
	},

	card( server ) {
		const id = "server-" + server.id;
		const text = ( words ) => document.createTextNode( words );
		const shares = server.shares.map( ( share ) => share.repo + " (" + this.t( share.can_add ? "may_add" : "may_read" ) + ")" ).join( ", " );
		const reached = server.through ? this.t( "through_" + server.through ) : this.t( "not_reached" );
		return Dom.el( "section" , { class: "merge-done" , attrs: { "data-key": id , "aria-labelledby": id } , children: [
			Dom.el( "div" , { class: "merge-head" , children: [
				Dom.el( "h4" , { class: "fs-6 mb-0 text-break" , text: server.name , attrs: { id: id } } ),
				Dom.badge( reached , server.through ? "success" : "warning" ),
			] } ),
			Dom.el( "dl" , { class: "merge-facts my-2" , children: [
				...( server.address ? [ this.fact( "address" , Dom.el( "span" , { class: "font-monospace" , text: server.address } ) ) ] : [] ),
				this.fact( "last_seen" , Dom.when( server.last_seen , "" ) ),
				this.fact( "shares" , text( shares || this.t( "shares_none" ) ) ),
			] } ),
			...( server.problem ? [ Dom.el( "div" , { class: "alert alert-warning text-break my-2" , text: server.problem } ) ] : [] ),
			Dom.el( "h5" , { class: "small fw-semibold mt-3 mb-1" , text: this.t( "offers" ) } ),
			server.offers.length === 0
				? Dom.el( "p" , { class: "small text-body-secondary mb-2" , text: this.t( server.through ? "offers_none" : "offers_unknown" ) } )
				: Dom.el( "ul" , { class: "list-unstyled mb-2" , children: server.offers.map( ( offer ) => this.offer( server , offer ) ) } ),
			Dom.el( "div" , { class: "merge-actions" , children: [
				this.button( "share" , "primary" , () => this.onShare( server ) , id ),
				this.button( "check" , "outline-secondary" , () => this.send( server , "/check" ) , id ),
				this.button( "unlink" , "outline-danger" , () => this.onUnlink( server ) , id ),
			] } ),
		] } );
	},

	offer( server , offer ) {
		const id = "offer-" + server.id + "-" + offer.repo;
		const known = offer.free_bytes !== null && offer.free_bytes !== undefined;
		const facts = [ this.t( offer.can_add ? "may_add" : "may_read" ) , offer.connected ? "" : this.t( "offer_away" ) , known ? Remotes.t( "free" , { free: Dom.size( offer.free_bytes ) } ) : "" ];
		return Dom.el( "li" , { class: "d-flex flex-wrap align-items-center gap-2 py-1" , children: [
			Dom.el( "span" , { class: "text-break" , text: offer.repo , attrs: { id: id } } ),
			Dom.el( "span" , { class: "small text-body-secondary" , text: facts.filter( Boolean ).join( " · " ) } ),
			offer.added_as
				? Dom.el( "span" , { class: "small" , text: this.t( "offer_added" , { name: offer.added_as } ) } )
				: this.button( "offer_add" , "outline-secondary" , () => this.onAdd( server , offer ) , id ),
		] } );
	},

	path( server , rest ) {
		return "/api/owner/servers/" + encodeURIComponent( server.id ) + rest;
	},

	async send( server , what , body ) {
		try {
			await Api.post( this.path( server , what ) , body );
			await this.load();
		} catch ( error ) { App.showError( error.message ); }
	},

	async onShare( server ) {
		const repos = this.answer.repos;
		if ( repos.length === 0 ) return App.showError( this.t( "share_no_repo" ) );
		const now = ( repo ) => {
			const share = server.shares.find( ( one ) => one.repo === repo );
			return share ? ( share.can_add ? "add" : "read" ) : "";
		};
		const saved = await Dom.form( {
			title: this.t( "share_heading" , { name: server.name } ),
			fields: repos.map( ( repo , index ) => ( {
				name: "repo" + index,
				label: repo.repo,
				type: "select",
				value: now( repo.repo ),
				options: [ [ "" , "may_nothing" ] , [ "read" , "may_read" ] , ...( repo.can_add ? [ [ "add" , "may_add" ] ] : [] ) ].map( ( [ value , key ] ) => ( { value: value , label: this.t( key ) } ) ),
			} ) ),
			note: () => [ Dom.el( "div" , { class: "alert alert-warning mt-3 mb-0" , text: this.t( "share_note" , { name: server.name } ) } ) ],
			save: ( values ) => {
				const those = ( wanted ) => repos.filter( ( repo , index ) => values[ "repo" + index ] === wanted ).map( ( repo ) => repo.repo );
				return Api.post( this.path( server , "/shares" ) , { read: those( "read" ) , add: those( "add" ) } );
			},
		});
		if ( saved ) await this.load();
	},

	async onUnlink( server ) {
		if ( await Dom.confirm( this.t( "unlink_confirm" , { name: server.name } ) ) ) await this.send( server , "/delete" );
	},

	async onAdd( server , offer ) {
		const taken = Repos.list.some( ( repo ) => repo.name.toLowerCase() === offer.repo.toLowerCase() );
		const mark = server.name.replace( /[^A-Za-z0-9_-]+/g , "-" ).replace( /^[-_]+|[-_]+$/g , "" );
		const saved = await Dom.form( {
			title: this.t( "add_heading" , { repo: offer.repo , name: server.name } ),
			submit: this.t( "offer_add" ),
			fields: [ { name: "name" , label: this.t( "add_name" ) , value: ( taken ? offer.repo + "-" + ( mark || "2" ) : offer.repo ).slice( 0 , 40 ) , required: true , maxLength: 40 , help: this.t( "add_name_help" ) } ],
			save: ( values ) => Api.post( this.path( server , "/repos" ) , { repo: offer.repo , name: values.name } ),
		});
		if ( !saved ) return;
		await Repos.refresh();
		await this.load();
		Dom.toast( this.t( "add_done" ) , "ok" );
	},

	// ---- linking ----

	async onCode() {
		try {
			const made = await Api.post( "/api/owner/servers/code" );
			Dom.text( Dom.get( "servers-code-value" ) , made.code );
			Dom.text( Dom.get( "servers-code-until" ) , this.t( "code_until" , { time: new Date( made.expires_at ).toLocaleTimeString( undefined , { timeStyle: "short" } ) } ) );
			Dom.show( Dom.get( "servers-code-box" ) , true );
			Dom.reveal( Dom.get( "servers-code-box" ) );
		} catch ( error ) { App.showError( error.message ); }
	},

	async onLink( address , name ) {
		const saved = await Dom.form( {
			title: name ? this.t( "link_heading_named" , { name: name } ) : this.t( "link_heading" ),
			submit: this.t( "link_submit" ),
			fields: [
				{ name: "code" , label: this.t( "link_code" ) , type: "textarea" , required: true , help: this.t( "link_code_help" ) },
				{ name: "address" , label: this.t( "link_address" ) , value: address , maxLength: 100 , help: this.t( "link_address_help" ) },
			],
			save: ( values ) => Api.post( "/api/owner/servers/link" , { code: values.code.replace( /\s+/g , "" ) , address: values.address } ),
		});
		if ( !saved ) return;
		await this.load();
		Dom.toast( this.t( "link_done" ) , "ok" );
	},

	async onFind() {
		const holder = Dom.get( "servers-found" );
		Dom.swap( holder , Dom.el( "p" , { class: "mb-0" , text: this.t( "finding" ) } ) );
		let found;
		try {
			found = ( await Api.post( "/api/owner/servers/find" ) ).servers;
		} catch ( error ) {
			Dom.swap( holder );
			return App.showError( error.message );
		}
		if ( found.length === 0 ) return Dom.swap( holder , Dom.el( "p" , { class: "mb-0" , text: this.t( "found_none" ) } ) );
		Dom.swap( holder , Dom.el( "ul" , { class: "list-unstyled mb-0" , children: found.map( ( one , index ) => Dom.el( "li" , { class: "d-flex flex-wrap align-items-center gap-2 py-1" , children: [
			Dom.el( "span" , { class: "text-break" , text: one.name , attrs: { id: "found-" + index } } ),
			Dom.el( "span" , { class: "small text-body-secondary font-monospace" , text: one.address } ),
			one.linked ? Dom.badge( this.t( "found_linked" ) , "success" ) : this.button( "found_link" , "outline-primary" , () => this.onLink( one.address , one.name ) , "found-" + index ),
		] } ) ) } ) );
	},

	async onRename() {
		const saved = await Dom.form( {
			title: this.t( "rename_heading" ),
			fields: [ { name: "name" , label: this.t( "rename_name" ) , value: this.answer.name , maxLength: 60 , help: this.t( "rename_help" ) } ],
			save: ( values ) => Api.post( "/api/owner/servers/name" , values ),
		});
		if ( saved ) await this.load();
	},
};

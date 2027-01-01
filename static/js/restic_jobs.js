// The Restic jobs screen: restic jobs that run on the server beside this app,
// and how much room the backups take, for the owner. Only to look at.
//
// The jobs write files and do not tell this app, so the screen asks again
// every few seconds, and only while it is open.
const ResticJobs = {
	every: 3000,
	timer: null,
	loading: false,
	// What was drawn last, so that nothing is drawn again without a change.
	drawn: {},
	// The jobs and steps that are unfolded.
	open: new Set(),

	async init() {
		let first;
		try { first = await Repos.get( "/api/owner/restic-jobs" ); } catch ( error ) { return App.showError( error.message ); }
		if ( !first.enabled ) return;
		Dom.show( Dom.get( "restic-jobs-panel" ) , true );
		this.render( first );
		window.addEventListener( "nav" , () => this.follow() );
		document.addEventListener( "visibilitychange" , () => this.follow() );
	},

	t( key , values ) {
		return Object.entries( values || {} ).reduce( ( text , [ name , value ] ) => text.replace( "{" + name + "}" , () => value ) , I18n.get( "restic_jobs." + key ) );
	},

	isOpen() {
		return Nav.current() === "restic-jobs" && !document.hidden;
	},

	follow() {
		window.clearTimeout( this.timer );
		if ( this.isOpen() ) this.load();
	},

	async load() {
		if ( this.loading ) return;
		this.loading = true;
		let problem = "";
		try { this.render( await Repos.get( "/api/owner/restic-jobs" ) ); } catch ( error ) { problem = this.t( "unreachable" ); } finally { this.loading = false; }
		// Not App.showError: it would say so again every few seconds.
		const line = Dom.get( "restic-jobs-problem" );
		if ( line.textContent !== problem ) Dom.text( line , problem );
		Dom.show( line , problem !== "" );
		window.clearTimeout( this.timer );
		if ( this.isOpen() ) this.timer = window.setTimeout( () => this.load() , this.every );
	},

	render( answer ) {
		const now = answer.jobs.filter( ( job ) => job.status !== "done" );
		const done = answer.jobs.filter( ( job ) => job.status === "done" );
		const idle = now.some( ( job ) => job.status === "running" ) ? "" : this.t( now.length > 0 ? "idle" : "all_done" );
		// Times left are worked out from the clock, so those rows change with it.
		const clock = now.some( ( job ) => job.status === "running" ) ? Math.floor( Date.now() / 60000 ) : 0;
		this.draw( "now" , [ now , clock ] , () => [
			...( idle ? [ Dom.el( "p" , { class: "text-body-secondary mb-0" , text: idle } ) ] : [] ),
			...now.map( ( job ) => this.job( job ) ),
		]);
		this.draw( "done" , done , () => done.map( ( job ) => this.fold( job.name , this.head( job.title , this.hasWarning( job ) , Dom.el( "span" , { class: "small text-body-secondary" , text: Repos.time( this.ended( job ) ) } ) ) , [ this.steps( job ) ] ) ) );
		Dom.show( Dom.get( "restic-jobs-done-card" ) , done.length > 0 );
		this.draw( "repos" , answer.repos , () => answer.repos.map( ( repo ) => this.repo( repo ) ) );
		Dom.show( Dom.get( "restic-jobs-repos-card" ) , answer.repos.length > 0 );
		Pager.label( "restic-jobs-repos-table" );
	},

	// Fills one part of the screen if it changed. What had the keyboard gets it back.
	draw( part , facts , make ) {
		const text = JSON.stringify( facts );
		if ( this.drawn[ part ] === text ) return;
		this.drawn[ part ] = text;
		const holder = Dom.get( "restic-jobs-" + part );
		const active = holder.contains( document.activeElement ) ? document.activeElement.closest( "details" ) : null;
		const key = active && active.dataset.key;
		Dom.swap( holder , ...make() );
		const again = key && Array.from( holder.querySelectorAll( "details" ) ).find( ( one ) => one.dataset.key === key );
		if ( again ) again.querySelector( "summary" ).focus( { preventScroll: true } );
	},

	ended( job ) {
		return job.steps.map( ( step ) => step.ended ).filter( Boolean ).sort().pop() || job.updated;
	},

	hasWarning( job ) {
		return job.steps.some( ( step ) => step.warning );
	},

	badge( status ) {
		const tones = { running: "primary" , waiting: "warning" , stopped: "warning" , interrupted: "warning" , silent: "danger" , failed: "danger" , done: "success" };
		return Dom.badge( I18n.get( "restic_jobs.status_" + status ) || status , tones[ status ] );
	},

	head( title , warned , ...rest ) {
		return [
			Dom.el( "span" , { class: "app-job-title" , text: title } ),
			...( warned ? [ Dom.badge( this.t( "not_all_read" ) , "warning" ) ] : [] ),
			...rest,
		];
	},

	fold( key , head , children ) {
		const box = Dom.el( "details" , { class: "app-job-fold" , attrs: { "data-key": key } , children: [
			Dom.el( "summary" , { children: head } ),
			...children,
		]});
		box.open = this.open.has( key );
		box.addEventListener( "toggle" , () => {
			if ( box.open ) this.open.add( key );
			else this.open.delete( key );
		});
		return box;
	},

	job( job ) {
		const hint = [ "silent" , "stopped" , "failed" ].includes( job.status );
		return Dom.el( "section" , { class: "app-job" , attrs: { "aria-label": job.title } , children: [
			Dom.el( "div" , { class: "app-job-head" , children: [ Dom.el( "h4" , { class: "app-job-title h6 mb-0" , text: job.title } ) , this.badge( job.status ) ] } ),
			...( job.message ? [ Dom.el( "p" , { class: "app-job-message mb-0" , text: job.message } ) ] : [] ),
			...( hint ? [ Dom.el( "p" , { class: "small mb-0" , children: [ document.createTextNode( this.t( "resume" ) + " " ) , Dom.el( "code" , { text: "systemctl --user restart job@" + job.name } ) ] } ) ] : [] ),
			this.steps( job ),
		]});
	},

	steps( job ) {
		return Dom.el( "ol" , { class: "app-job-steps" , children: job.steps.map( ( step ) => Dom.el( "li" , { children: this.step( job , step ) } ) ) } );
	},

	step( job , step ) {
		const head = this.head( step.title , Boolean( step.warning ) , this.badge( step.status ) );
		if ( step.status === "done" && job.status !== "done" ) return [ this.fold( job.name + "/" + step.id , head , this.result( step ) ) ];
		const body = step.status === "done" ? this.result( step ) : step.status === "running" ? this.progress( step ) : [];
		return [ Dom.el( "div" , { class: "app-job-head" , children: head } ) , ...body ];
	},

	line( text , tone ) {
		return Dom.el( "div" , { class: "small " + ( tone || "text-body-secondary" ) , text: text } );
	},

	span( milliseconds ) {
		const minutes = Math.round( milliseconds / 60000 );
		if ( minutes < 1 ) return this.t( "under_a_minute" );
		return minutes < 60 ? this.t( "minutes" , { count: minutes } ) : this.t( "hours" , { hours: Math.floor( minutes / 60 ) , minutes: minutes % 60 } );
	},

	progress( step ) {
		const known = step.percent !== null && step.percent !== undefined;
		const bar = Dom.el( "progress" , { class: "merge-bar" , attrs: { max: "100" , "aria-label": step.title } } );
		if ( known ) bar.value = step.percent;
		const left = step.finish
			? this.t( step.part ? "left_part" : "left" , { time: this.span( new Date( step.finish ) - Date.now() ) , clock: new Date( step.finish ).toLocaleTimeString( undefined , { timeStyle: "short" } ) } )
			: this.t( "left_unknown" );
		const facts = [];
		if ( step.part ) facts.push( this.t( "part" , { at: step.part , all: step.parts } ) );
		if ( step.count_total ) facts.push( this.t( "of" , { done: step.count_done.toLocaleString() , all: step.count_total.toLocaleString() } ) + " " + step.count_of );
		if ( step.bytes_total ) facts.push( this.t( "of" , { done: Dom.size( step.bytes_done ) , all: Dom.size( step.bytes_total ) } ) );
		return [
			bar,
			Dom.el( "div" , { class: "app-job-head" , children: [ Dom.el( "strong" , { text: known ? step.percent.toFixed( 1 ) + "%" : this.t( "getting_ready" ) } ) , Dom.el( "span" , { class: "small" , text: left } ) ] } ),
			this.line( facts.join( " · " ) ),
			...( step.errors > 0 ? [ this.line( this.t( "errors" , { count: step.errors.toLocaleString() } ) , "text-danger" ) ] : [] ),
		];
	},

	result( step ) {
		const lines = [];
		if ( step.started && step.ended ) lines.push( this.line( this.t( "took" , { time: this.span( new Date( step.ended ) - new Date( step.started ) ) , when: Repos.time( step.ended ) } ) ) );
		if ( step.files !== null && step.files !== undefined ) lines.push( this.line( this.t( "summary" , { files: step.files.toLocaleString() , read: Dom.size( step.bytes_read ) , added: Dom.size( step.bytes_added ) } ) ) );
		if ( step.bytes_saved ) lines.push( this.line( this.t( "saved" , { size: Dom.size( step.bytes_saved ) } ) ) );
		if ( step.warning ) lines.push( this.line( step.warning , "text-danger" ) );
		return lines;
	},

	repo( repo ) {
		const stored = repo.stored_bytes;
		const saved = stored && repo.held_bytes > stored ? repo.held_bytes - stored : 0;
		return Dom.el( "tr" , { attrs: { "data-key": "stored-" + repo.name } , children: [
			Dom.el( "td" , { class: "fw-semibold text-break" , text: repo.name } ),
			Dom.el( "td" , { text: repo.backups.toLocaleString() } ),
			Dom.el( "td" , { text: repo.held_bytes ? Dom.size( repo.held_bytes ) : "" } ),
			Dom.el( "td" , { text: stored ? Dom.size( stored ) : this.t( "not_counted" ) } ),
			Dom.el( "td" , { text: saved ? Dom.size( saved ) + " (" + Math.floor( 100 * saved / repo.held_bytes ) + "%)" : "" } ),
		]});
	},
};

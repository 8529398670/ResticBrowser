// The Merge screen: several repos into a new one. The owner only.
//
// Three parts: the merges that are not finished, a form for a new one with a
// live preview, and the finished ones. The server does the work and keeps
// count; this reads the list again whenever the "merges" topic changes.
//
// Nothing here redraws what someone may be typing in. The form is in
// index.html and only its lists of repos and drives are kept up to date, row by
// row. A card of a running merge is made once and its parts are updated in
// place, so a button keeps its focus while the numbers move.
//
// The Copy screen (restic_copy.js) is built on this object.
const MergeScreen = {
	// What the ids of the parts of the screen begin with.
	base: "merge",
	merges: [],
	// A copy runs, so no merge can start.
	otherRuns: false,
	// The cards of merges that are not finished, by merge id.
	cards: new Map(),
	// The cards of finished merges, by merge id: { sig , element }.
	finished: new Map(),
	// The rows of the repo list in the new merge form, by repo name.
	picks: new Map(),
	// The drives a repo can be made on.
	slots: [],
	slotsSig: null,
	// What the preview said last, or the words for why it did not.
	preview: null,
	previewError: "",
	previewTimer: null,
	// Goes up with each request, so an answer that comes late is dropped.
	turn: 0,
	listTurn: 0,
	// How many entries of a folder the preview lists before "and n more".
	mostEntries: 12,
	mostDamaged: 20,
	mostLeftOut: 100,

	async init() {
		try {
			await this.load();
		} catch ( error ) {
			// Without slots or a library the routes answer 404 or 403: no screen then.
			if ( error.status === 404 || error.status === 403 ) return;
			App.showError( error.message );
		}
		Dom.show( Dom.get( "merge-panel" ) , true );
		const form = Dom.get( "merge-form" );
		Dom.onSubmit( form , async ( event ) => {
			event.preventDefault();
			await this.onStart();
		});
		Dom.all( 'input[name="merge-layout"]' ).forEach( ( radio ) => radio.addEventListener( "change" , () => this.onLayout() ) );
		Dom.get( "merge-picks" ).addEventListener( "input" , ( event ) => this.onPickInput( event ) );
		Dom.get( "merge-drive" ).addEventListener( "change" , () => this.showRoom() );
		[ "merge-name" , "merge-folder" ].forEach( ( id ) => Dom.get( id ).addEventListener( "input" , () => this.showPlace() ) );
		this.syncPicks();
		this.onLayout( true );
		this.renderPreview();
		window.addEventListener( "repos" , () => this.syncPicks() );
		window.addEventListener( "nav" , ( event ) => {
			if ( event.detail.screen !== "merge" ) return;
			this.loadSlots();
		});
		// Only while the screen is showing; opening it reads the list again.
		Changes.watch( "merges" , { screen: "merge" , refresh: () => this.load() } );
		await this.loadSlots();
	},

	t( key , values ) {
		return Object.entries( values || {} ).reduce( ( text , [ name , value ] ) => text.replace( "{" + name + "}" , () => value ) , I18n.get( "merge." + key ) );
	},

	// A number with its word: one and many are two keys.
	count( key , number ) {
		return this.t( key + ( number === 1 ? "_one" : "_many" ) , { count: number.toLocaleString() } );
	},

	// Sets text only when it is different, so a number that did not change does
	// not disturb a selection or a screen reader.
	set( node , text ) {
		if ( node.textContent !== text ) node.textContent = text;
	},

	path( merge , rest ) {
		return "/api/owner/merges/" + encodeURIComponent( merge.id ) + rest;
	},

	percent( done , total ) {
		return total > 0 ? Math.min( 100 , Math.floor( done * 100 / total ) ) : 0;
	},

	duration( seconds ) {
		if ( seconds < 90 ) return this.t( "time_seconds" , { count: String( seconds ) } );
		const minutes = Math.round( seconds / 60 );
		if ( minutes < 90 ) return this.t( "time_minutes" , { count: String( minutes ) } );
		return this.t( "time_hours" , { hours: String( Math.floor( minutes / 60 ) ) , minutes: String( minutes % 60 ) } );
	},

	// A long path keeps its start and its end; the whole is the tooltip.
	short( path ) {
		return path.length <= 90 ? path : path.slice( 0 , 30 ) + "…" + path.slice( -59 );
	},

	// A bar that either shows how far it is or, with nothing to count yet, only
	// that it is busy.
	bar( element , done , total , busy , text ) {
		if ( busy ) {
			if ( element.hasAttribute( "value" ) ) element.removeAttribute( "value" );
			element.removeAttribute( "aria-valuetext" );
			return;
		}
		element.max = Math.max( total , 1 );
		element.value = Math.min( done , Math.max( total , 1 ) );
		element.setAttribute( "aria-valuetext" , text );
	},

	// ---- the list ----

	async load() {
		const turn = ++this.listTurn;
		const answer = await Repos.get( "/api/owner/merges" );
		if ( turn !== this.listTurn ) return;
		this.merges = answer.merges;
		this.otherRuns = answer.other_runs;
		this.renderList( this.merges );
	},

	renderList( all ) {
		const open = all.filter( ( merge ) => merge.state !== "done" );
		this.renderOpen( open );
		this.renderFinished( all.filter( ( merge ) => merge.state === "done" ) );
		const busy = this.otherRuns || open.some( ( merge ) => merge.state === "running" || merge.state === "waiting" );
		Dom.show( Dom.get( this.base + "-form" ) , !busy );
		Dom.show( Dom.get( this.base + "-one-at-a-time" ) , busy );
	},

	// Puts nodes in holder in this order, moving only what is out of place.
	order( holder , nodes ) {
		Array.from( holder.children ).filter( ( child ) => !nodes.includes( child ) ).forEach( ( child ) => child.remove() );
		nodes.forEach( ( node , index ) => {
			if ( holder.children[ index ] !== node ) holder.insertBefore( node , holder.children[ index ] || null );
		});
	},

	// ---- merges that are not finished ----

	renderOpen( open ) {
		const holder = Dom.get( this.base + "-running" );
		const ids = open.map( ( merge ) => merge.id );
		Array.from( this.cards.keys() ).filter( ( id ) => !ids.includes( id ) ).forEach( ( id ) => this.cards.delete( id ) );
		const nodes = open.map( ( merge ) => {
			if ( !this.cards.has( merge.id ) ) this.cards.set( merge.id , this.makeCard( merge ) );
			const card = this.cards.get( merge.id );
			this.updateCard( card , merge );
			return card.element;
		});
		this.order( holder , nodes );
		Dom.show( holder , nodes.length > 0 );
	},

	makeFact( key ) {
		const value = Dom.el( "dd" , { class: "mb-0 text-break" } );
		const row = Dom.el( "div" , { class: "merge-fact" , children: [ Dom.el( "dt" , { class: "fw-normal text-body-secondary" , text: this.t( "fact_" + key ) } ) , value ] } );
		return { row: row , value: value };
	},

	makeCard( merge ) {
		const ref = { merge: merge , partsSig: null , damagedSig: null };
		const id = "merge-card-" + merge.id;
		ref.heading = Dom.el( "h3" , { class: "card-title mb-0 text-break" , attrs: { id: id + "-heading" } } );
		ref.badge = Dom.el( "span" , { class: "badge" } );
		ref.phase = Dom.el( "p" , { class: "mb-2" } );
		ref.problem = Dom.el( "div" , { class: "alert alert-warning text-break mb-3" } );
		ref.waiting = Dom.el( "p" , { class: "mb-3" , text: this.t( "waiting_note" ) } );
		ref.overall = Dom.el( "progress" , { class: "merge-bar" , attrs: { max: "1" , value: "0" , "aria-label": this.t( "progress_overall" ) } } );
		ref.percent = Dom.el( "div" , { class: "small text-body-secondary mt-1" } );
		ref.parts = Dom.el( "ul" , { class: "list-unstyled merge-parts mt-3 mb-3" } );
		ref.facts = {};
		const facts = [ "file" , "speed" , "left" , "written" , "saved" ].map( ( key ) => {
			ref.facts[ key ] = this.makeFact( key );
			return ref.facts[ key ].row;
		});
		ref.factList = Dom.el( "dl" , { class: "merge-facts mb-3" , children: facts } );
		ref.damagedHeading = Dom.el( "h4" , { class: "fs-6" } );
		ref.damagedList = Dom.el( "ul" , { class: "list-unstyled merge-files mb-0" } );
		ref.damaged = Dom.el( "div" , { class: "mb-3" , children: [ ref.damagedHeading , ref.damagedList ] } );
		const button = ( key , tone , run ) => Dom.el( "button" , { class: "btn btn-sm btn-" + tone , text: this.t( key ) , attrs: { type: "button" } , on: { click: run } } );
		ref.stop = button( "stop" , "outline-secondary" , () => this.onStop( ref.merge ) );
		ref.continue = button( "continue" , "primary" , () => this.onContinue( ref.merge , false ) );
		ref.retry = button( "try_again" , "primary" , () => this.onContinue( ref.merge , false ) );
		ref.skip = button( "skip_damaged" , "outline-secondary" , () => this.onSkip( ref.merge ) );
		ref.remove = button( "remove" , "outline-danger" , () => this.onRemove( ref.merge ) );
		ref.actions = Dom.el( "div" , { class: "merge-actions" , children: [ ref.stop , ref.continue , ref.retry , ref.skip , ref.remove ] } );
		ref.element = Dom.el( "section" , { class: "card" , attrs: { "data-key": id , "aria-labelledby": id + "-heading" } , children: [
			Dom.el( "div" , { class: "card-body" , children: [
				Dom.el( "div" , { class: "merge-head mb-2" , children: [ ref.heading , ref.badge ] } ),
				ref.phase,
				ref.problem,
				ref.waiting,
				ref.overall,
				ref.percent,
				ref.parts,
				ref.factList,
				ref.damaged,
				ref.actions,
			] } ),
		] } );
		return ref;
	},

	headingOf( merge ) {
		return this.t( "running_heading" , { into: merge.into } );
	},

	updateCard( ref , merge ) {
		ref.merge = merge;
		const state = merge.state;
		const tones = { running: "primary" , waiting: "warning" , stopped: "secondary" , failed: "danger" };
		this.set( ref.heading , this.headingOf( merge ) );
		this.set( ref.badge , this.t( "state_" + state ) || state );
		ref.badge.className = "badge text-bg-" + ( tones[ state ] || "secondary" );

		const reading = state === "running" && merge.phase === "reading";
		const phaseText = state !== "running" || !merge.phase ? "" : this.t( "phase_" + merge.phase , { count: merge.folders.toLocaleString() } );
		this.set( ref.phase , phaseText );
		Dom.show( ref.phase , phaseText !== "" );

		const problem = state === "waiting" || state === "failed" ? merge.problem : "";
		this.set( ref.problem , problem );
		Dom.show( ref.problem , problem !== "" );
		Dom.show( ref.waiting , state === "waiting" );

		// While it still counts the folders, the size of it all is not known.
		const unknown = reading || ( state === "running" && merge.total_bytes === 0 );
		const percent = this.percent( merge.done_bytes , merge.total_bytes ) + "%";
		this.bar( ref.overall , merge.done_bytes , merge.total_bytes , unknown , percent );
		this.set( ref.percent , unknown ? "" : percent );
		Dom.show( ref.percent , !unknown );

		this.updateParts( ref , merge );
		this.updateFacts( ref , merge );
		this.updateDamaged( ref , merge );

		const ended = state === "stopped" || state === "failed";
		const damaged = this.damagedOf( merge ).length;
		Dom.show( ref.stop , state === "running" || state === "waiting" );
		this.set( ref.stop , merge.stopping ? this.t( "stopping" ) : this.t( "stop" ) );
		// Not the disabled attribute: that would take the focus away from it.
		ref.stop.classList.toggle( "disabled" , merge.stopping );
		if ( merge.stopping ) ref.stop.setAttribute( "aria-disabled" , "true" );
		else if ( ref.stop.getAttribute( "aria-busy" ) !== "true" ) ref.stop.removeAttribute( "aria-disabled" );
		Dom.show( ref.continue , ended && damaged === 0 );
		Dom.show( ref.retry , ended && damaged > 0 );
		Dom.show( ref.skip , ended && damaged > 0 );
		Dom.show( ref.remove , ended );
	},

	partName( part ) {
		return part.volume && part.volume !== part.repo ? this.t( "part_into" , { repo: part.repo , volume: part.volume } ) : part.repo;
	},

	makePart( part ) {
		const name = this.partName( part );
		const ref = {
			title: Dom.el( "span" , { class: "fw-semibold text-break" , text: name } ),
			badge: Dom.el( "span" , { class: "badge text-bg-secondary" } ),
			bar: Dom.el( "progress" , { class: "merge-bar" , attrs: { max: "1" , value: "0" , "aria-label": this.t( "progress_part" , { name: name } ) } } ),
			text: Dom.el( "div" , { class: "small text-body-secondary" } ),
		};
		ref.element = Dom.el( "li" , { class: "merge-part" , children: [
			Dom.el( "div" , { class: "merge-head" , children: [ ref.title , ref.badge ] } ),
			ref.bar,
			ref.text,
		] } );
		return ref;
	},

	updateParts( ref , merge ) {
		const sig = merge.parts.map( ( part ) => part.repo + "\n" + part.volume ).join( "\n\n" );
		if ( sig !== ref.partsSig ) {
			ref.partsSig = sig;
			ref.partRefs = merge.parts.map( ( part ) => this.makePart( part ) );
			Dom.swap( ref.parts , ...ref.partRefs.map( ( one ) => one.element ) );
		}
		const tones = { queued: "secondary" , reading: "primary" , copying: "primary" , checking: "info" , done: "success" };
		merge.parts.forEach( ( part , index ) => {
			const one = ref.partRefs[ index ];
			this.set( one.badge , this.t( "part_" + part.state ) || part.state );
			one.badge.className = "badge text-bg-" + ( tones[ part.state ] || "secondary" );
			const busy = part.state === "reading" || ( ( part.state === "copying" || part.state === "checking" ) && part.total_bytes === 0 );
			const full = part.state === "done";
			this.bar( one.bar , full ? 1 : part.done_bytes , full ? 1 : part.total_bytes , busy , this.percent( part.done_bytes , part.total_bytes ) + "%" );
			const made = part.state === "checking" ? part.checked : part.copied;
			const words = [ this.t( "part_snapshots" , { done: made.toLocaleString() , total: part.snapshots.toLocaleString() } ) ];
			if ( part.total_bytes > 0 && part.state !== "reading" ) words.push( this.t( merge.check ? "part_size_twice" : "part_size" , { done: Dom.size( part.done_bytes ) , total: Dom.size( part.total_bytes ) } ) );
			this.set( one.text , words.join( " · " ) );
		});
	},

	updateFacts( ref , merge ) {
		const moving = merge.state === "running";
		const show = ( key , text ) => {
			this.set( ref.facts[ key ].value , text || "" );
			Dom.show( ref.facts[ key ].row , Boolean( text ) );
		};
		const file = moving ? merge.file : "";
		show( "file" , this.short( file ) );
		ref.facts.file.value.title = file;
		show( "speed" , merge.bytes_per_second ? this.t( "per_second" , { size: Dom.size( merge.bytes_per_second ) } ) : "" );
		show( "left" , merge.seconds_left !== null && merge.seconds_left !== undefined && moving ? this.duration( merge.seconds_left ) : "" );
		show( "written" , Dom.size( merge.written_bytes ) );
		show( "saved" , Dom.size( merge.saved_bytes ) );
	},

	// Every file that could not be read, with the folder of its part.
	damagedOf( merge ) {
		return merge.parts.flatMap( ( part ) => part.damaged );
	},

	updateDamaged( ref , merge ) {
		const files = this.damagedOf( merge );
		Dom.show( ref.damaged , files.length > 0 );
		if ( files.length === 0 ) {
			ref.damagedSig = null;
			return;
		}
		const shown = files.slice( 0 , this.mostDamaged );
		const sig = files.length + "\n" + shown.map( ( file ) => file.path + "\t" + file.problem ).join( "\n" );
		if ( sig === ref.damagedSig ) return;
		ref.damagedSig = sig;
		this.set( ref.damagedHeading , this.count( "damaged" , files.length ) );
		const rows = shown.map( ( file ) => this.fileRow( file ) );
		if ( files.length > shown.length ) rows.push( Dom.el( "li" , { class: "small text-body-secondary" , text: this.t( "damaged_more" , { count: ( files.length - shown.length ).toLocaleString() } ) } ) );
		Dom.swap( ref.damagedList , ...rows );
	},

	fileRow( file ) {
		return Dom.el( "li" , { class: "merge-file" , children: [
			Dom.el( "div" , { class: "text-break font-monospace small" , text: file.path } ),
			Dom.el( "div" , { class: "text-break small text-body-secondary" , text: file.problem } ),
		] } );
	},

	async onStop( merge ) {
		if ( merge.stopping ) return;
		try {
			await Api.post( this.path( merge , "/stop" ) );
			await this.load();
		} catch ( error ) { App.showError( error.message ); }
	},

	async onContinue( merge , leaveOut ) {
		try {
			await Api.post( this.path( merge , "/continue" ) , { leave_out_damaged: leaveOut } );
			await this.load();
		} catch ( error ) { App.showError( error.message ); }
	},

	async onSkip( merge ) {
		const count = this.damagedOf( merge ).length;
		if ( !( await Dom.confirm( this.count( "skip_confirm" , count ) ) ) ) return;
		await this.onContinue( merge , true );
	},

	async onRemove( merge ) {
		if ( !( await Dom.confirm( this.t( "remove_confirm" , { into: merge.into } ) ) ) ) return;
		try {
			await Api.post( this.path( merge , "/delete" ) );
			await this.load();
			Dom.toast( this.t( "removed" ) , "ok" );
		} catch ( error ) { App.showError( error.message ); }
	},

	// ---- the form: which repos ----

	reasonOf( repo ) {
		if ( !repo.connected ) return this.t( "reason_disconnected" );
		if ( repo.scanning ) return this.t( "reason_scanning" );
		if ( repo.snapshots === 0 ) return this.t( "reason_empty" );
		return "";
	},

	// One repo of a list: a box, why it cannot be ticked, and where its folder
	// in the new repo is named. help is the id of the text that explains that.
	makePick( repo , base , help ) {
		const id = base + "-" + repo.name;
		const box = Dom.el( "input" , { class: "form-check-input" , attrs: { type: "checkbox" , id: id } } );
		const reason = Dom.el( "span" , { class: "small text-body-secondary ms-2" , attrs: { id: id + "-reason" } } );
		const volume = Dom.el( "input" , { class: "form-control form-control-sm" , attrs: {
			type: "text", id: id + "-volume", maxlength: "450", autocomplete: "off", spellcheck: "false", "aria-describedby": help,
		} } );
		volume.value = repo.name;
		const field = Dom.el( "div" , { class: "merge-volume" , children: [
			Dom.el( "label" , { class: "form-label small mb-1" , text: this.t( "volume_label" , { name: repo.name } ) , attrs: { for: id + "-volume" } } ),
			volume,
		] } );
		field.hidden = true;
		const place = Dom.el( "div" , { class: "ms-4" } );
		const pick = {
			name: repo.name,
			box: box,
			volume: volume,
			field: field,
			reason: reason,
			element: Dom.el( "div" , { class: "merge-pick" , attrs: { "data-key": id } , children: [
				Dom.el( "div" , { class: "form-check" , children: [
					box,
					Dom.el( "label" , { class: "form-check-label text-break" , text: repo.name , attrs: { for: id } } ),
					reason,
				] } ),
				place,
				field,
			] } ),
			place: place,
		};
		this.updatePick( pick , repo );
		return pick;
	},

	// True when this unticked the repo.
	updatePick( pick , repo ) {
		const why = this.reasonOf( repo );
		let unticked = false;
		if ( why && pick.box.checked ) {
			pick.box.checked = false;
			unticked = true;
		}
		pick.box.disabled = Boolean( why );
		if ( why ) pick.box.setAttribute( "aria-describedby" , pick.reason.id );
		else pick.box.removeAttribute( "aria-describedby" );
		this.set( pick.reason , why );
		Dom.swap( pick.place , ...Repos.where( repo ) );
		return unticked;
	},

	// The volume field shows for a ticked repo, unless everything goes in one tree.
	showVolume( pick , layout ) {
		Dom.show( pick.field , pick.box.checked && layout !== "blended" );
	},

	// Keeps the rows of the form in step with the repos, without touching a row
	// that is only unchanged.
	syncPicks() {
		const holder = Dom.get( "merge-picks" );
		const layout = this.layout();
		let changed = false;
		const names = Repos.list.map( ( repo ) => repo.name );
		Array.from( this.picks.keys() ).filter( ( name ) => !names.includes( name ) ).forEach( ( name ) => {
			if ( this.picks.get( name ).box.checked ) changed = true;
			this.picks.delete( name );
		});
		const rows = Repos.list.map( ( repo ) => {
			let pick = this.picks.get( repo.name );
			if ( pick ) {
				if ( this.updatePick( pick , repo ) ) changed = true;
			} else {
				pick = this.makePick( repo , "merge-pick" , "merge-volume-help" );
				this.picks.set( repo.name , pick );
			}
			this.showVolume( pick , layout );
			return pick.element;
		});
		this.order( holder , rows );
		Dom.show( Dom.get( "merge-picks-empty" ) , rows.length === 0 );
		if ( changed ) this.schedulePreview();
	},

	onPickInput( event ) {
		const layout = this.layout();
		if ( event.target.type === "checkbox" ) {
			const pick = Array.from( this.picks.values() ).find( ( one ) => one.box === event.target );
			if ( pick ) this.showVolume( pick , layout );
		}
		this.schedulePreview();
	},

	layout() {
		const chosen = document.querySelector( 'input[name="merge-layout"]:checked' );
		return chosen ? chosen.value : "clean";
	},

	onLayout( quiet ) {
		const layout = this.layout();
		this.picks.forEach( ( pick ) => this.showVolume( pick , layout ) );
		Dom.show( Dom.get( "merge-volume-help" ) , layout !== "blended" );
		if ( !quiet ) this.schedulePreview();
	},

	// The repos that are ticked, as the server wants them.
	picked() {
		const blended = this.layout() === "blended";
		return Array.from( this.picks.values() ).filter( ( pick ) => pick.box.checked ).map( ( pick ) => (
			blended ? { repo: pick.name } : { repo: pick.name , volume: pick.volume.value.trim() }
		));
	},

	// ---- the form: the preview ----

	schedulePreview() {
		window.clearTimeout( this.previewTimer );
		const body = Dom.get( "merge-preview" );
		// What is shown stays, but dimmed, until the new answer is there.
		const any = this.picked().length > 0;
		body.classList.toggle( "merge-dim" , any );
		body.setAttribute( "aria-busy" , String( any ) );
		this.turn += 1;
		this.updateStart();
		this.previewTimer = window.setTimeout( () => this.loadPreview() , 300 );
	},

	async loadPreview() {
		const picks = this.picked();
		const layout = this.layout();
		const turn = ++this.turn;
		const body = Dom.get( "merge-preview" );
		if ( picks.length === 0 ) {
			this.preview = null;
			this.previewError = "";
		} else {
			try {
				const answer = await Api.post( "/api/owner/merges/preview" , { layout: layout , repos: picks } );
				if ( turn !== this.turn ) return;
				this.preview = Object.assign( {} , answer , { layout: layout } );
				this.previewError = "";
			} catch ( error ) {
				if ( turn !== this.turn ) return;
				this.preview = null;
				this.previewError = Dom.worded( error );
			}
		}
		body.classList.remove( "merge-dim" );
		body.setAttribute( "aria-busy" , "false" );
		this.renderPreview();
		this.showRoom();
	},

	renderPreview() {
		const nodes = [];
		const picks = this.picked();
		if ( this.previewError ) nodes.push( Dom.el( "div" , { class: "alert alert-danger text-break mb-0" , text: this.previewError } ) );
		else if ( !this.preview || picks.length === 0 ) nodes.push( Dom.el( "p" , { class: "text-body-secondary mb-0" , text: this.t( "preview_none" ) } ) );
		else nodes.push( ...this.previewNodes( this.preview ) );
		Dom.swap( Dom.get( "merge-preview-body" ) , ...nodes );
	},

	previewNodes( preview ) {
		const nodes = [];
		const blended = preview.layout === "blended";
		const size = ( volume ) => this.t( "preview_repo_size" , { snapshots: Repos.count( "snapshots" , volume.snapshots ) , size: Dom.size( volume.bytes ) } );
		if ( blended ) {
			// One tree: what is at the top of all of them, side by side.
			const merged = new Map();
			let more = 0;
			preview.volumes.forEach( ( volume ) => {
				more += volume.more;
				volume.inside.forEach( ( entry ) => {
					const found = merged.get( entry.name ) || { name: entry.name , folder: false , files: 0 , bytes: 0 , shared: false };
					// How much of it is the same in both is not known.
					if ( merged.has( entry.name ) ) found.shared = true;
					found.folder = found.folder || entry.folder;
					found.files += entry.files;
					found.bytes += entry.bytes;
					merged.set( entry.name , found );
				});
			});
			nodes.push( this.treeBlock( "/" , [ ...merged.values() ] , more , this.t( "preview_root" ) ) );
			preview.volumes.forEach( ( volume ) => {
				if ( volume.problem ) nodes.push( this.problemLine( volume ) );
				else nodes.push( Dom.el( "div" , { class: "small text-body-secondary text-break" , text: this.t( "preview_taken_repo" , { repo: volume.repo , paths: volume.taken_from.join( ", " ) } ) + " · " + size( volume ) } ) );
			});
			if ( preview.clashes > 0 ) {
				nodes.push( Dom.el( "div" , { class: "alert alert-warning mb-0" , text: this.t( preview.clashes_cut ? "clashes_least" : "clashes" , { count: preview.clashes.toLocaleString() } ) } ) );
			}
			return nodes;
		}
		preview.volumes.forEach( ( volume ) => {
			if ( volume.problem ) {
				nodes.push( this.problemLine( volume ) );
				return;
			}
			const notes = [];
			if ( volume.taken_from.length > 0 ) notes.push( this.t( "preview_taken" , { paths: volume.taken_from.join( ", " ) } ) );
			notes.push( volume.repo + " · " + size( volume ) );
			nodes.push( this.treeBlock( "/" + volume.volume , volume.inside , volume.more , notes.join( " · " ) ) );
		});
		return nodes;
	},

	problemLine( volume ) {
		const words = this.t( "problem_" + volume.problem , { repo: volume.repo } ) || volume.repo + ": " + volume.problem;
		return Dom.el( "div" , { class: "text-danger text-break" , children: [ Repos.icon( "exclamation-triangle" ) , Dom.el( "span" , { class: "ms-2" , text: words } ) ] } );
	},

	// A folder of the new repo and what is right in it: folders first.
	treeBlock( name , entries , more , note ) {
		const sorted = entries.slice().sort( ( a , b ) => ( Number( b.folder ) - Number( a.folder ) ) || a.name.localeCompare( b.name ) );
		const rows = sorted.slice( 0 , this.mostEntries ).map( ( entry ) => {
			const meta = entry.shared ? "" : entry.folder
				? this.t( "preview_entry_folder" , { files: Repos.count( "files" , entry.files ) , size: Dom.size( entry.bytes ) } )
				: Dom.size( entry.bytes );
			return Dom.el( "li" , { class: "merge-entry" , children: [
				Repos.icon( Repos.fileIcon( entry.name , entry.folder ? "folder" : "file" ) ),
				Dom.el( "span" , { class: "text-break ms-2" , text: entry.name } ),
				Dom.el( "span" , { class: "small text-body-secondary ms-2" , text: meta } ),
			] } );
		});
		const left = Math.max( 0 , sorted.length - this.mostEntries ) + more;
		if ( left > 0 ) rows.push( Dom.el( "li" , { class: "small text-body-secondary" , text: this.t( "preview_more" , { count: left.toLocaleString() } ) } ) );
		return Dom.el( "div" , { class: "merge-tree" , children: [
			Dom.el( "div" , { class: "fw-semibold text-break" , children: [ Repos.icon( "folder2" ) , Dom.el( "span" , { class: "ms-2" , text: name } ) ] } ),
			Dom.el( "div" , { class: "small text-body-secondary text-break" , text: note } ),
			Dom.el( "ul" , { class: "list-unstyled merge-inside mb-0" , children: rows } ),
		] } );
	},

	// ---- the form: the new repo ----

	// The drives a repo can be made on, as ReposScreen.places() has it, with
	// their free room kept for the check below.
	async loadSlots() {
		const none = Dom.get( "merge-no-drive" );
		let drives;
		try {
			drives = await Repos.get( "/api/owner/drives" );
		} catch ( error ) {
			this.slots = [];
			this.set( none , error.message );
			Dom.show( none , true );
			this.fillSlots();
			return;
		}
		this.slots = drives.slots.filter( ( slot ) => slot.takes_repos );
		this.set( none , I18n.get( "backups.no_writable" ) );
		Dom.show( none , this.slots.length === 0 );
		this.fillSlots();
	},

	fillSlots() {
		const select = Dom.get( "merge-drive" );
		const options = this.slots.map( ( slot ) => ( {
			value: String( slot.number ),
			label: Repos.slotOption( slot ),
		} ) );
		const sig = options.map( ( option ) => option.value + "\t" + option.label ).join( "\n" );
		if ( sig !== this.slotsSig ) {
			this.slotsSig = sig;
			const was = select.value;
			select.replaceChildren( ...options.map( ( option ) => Dom.el( "option" , { text: option.label , attrs: { value: option.value } } ) ) );
			if ( options.some( ( option ) => option.value === was ) ) select.value = was;
		}
		Dom.show( Dom.get( "merge-drive-field" ) , options.length > 0 );
		this.showRoom();
	},

	// The drive in full, and the folder the new repo gets.
	showPlace() {
		const slot = this.slots.find( ( one ) => String( one.number ) === Dom.get( "merge-drive" ).value );
		Dom.swap( Dom.get( "merge-drive-note" ) , ...Repos.slotNote( slot , Dom.get( "merge-folder" ).value , Dom.get( "merge-name" ).value ) );
	},

	// How much room it needs against what the drive has.
	fits() {
		const slot = this.slots.find( ( one ) => String( one.number ) === Dom.get( "merge-drive" ).value );
		const needed = this.preview ? this.preview.needed_bytes : null;
		const free = slot && slot.free_bytes !== null && slot.free_bytes !== undefined ? slot.free_bytes : null;
		return { needed: needed , free: free , short: needed !== null && free !== null && needed > free };
	},

	showRoom() {
		this.showPlace();
		const line = Dom.get( "merge-room" );
		const room = this.fits();
		if ( room.needed === null ) {
			Dom.show( line , false );
		} else {
			const values = { needed: Dom.size( room.needed ) , free: room.free === null ? "" : Dom.size( room.free ) };
			this.set( line , this.t( room.short ? "room_short" : room.free === null ? "room_unknown" : "room_fits" , values ) );
			line.classList.toggle( "text-danger" , room.short );
			line.classList.toggle( "text-body-secondary" , !room.short );
			Dom.show( line , true );
		}
		this.updateStart();
	},

	// Start waits for something that can work: a repo, a drive, room, and a
	// preview that found nothing wrong.
	updateStart() {
		const room = this.fits();
		const problems = this.preview ? this.preview.volumes.some( ( volume ) => volume.problem ) : false;
		const none = this.picked().length === 0 || this.slots.length === 0;
		Dom.get( "merge-start" ).disabled = none || room.short || problems || Boolean( this.previewError );
	},

	async onStart() {
		const picks = this.picked();
		const name = Dom.get( "merge-name" ).value.trim();
		const password = Repos.newPassword();
		const body = {
			name: name,
			slot: Number( Dom.get( "merge-drive" ).value ),
			folder: Dom.get( "merge-folder" ).value.trim(),
			password: password,
			layout: this.layout(),
			check: Dom.get( "merge-check" ).checked,
			repos: picks,
		};
		// The password is made here, so it is known even if the answer never
		// comes. Only a plain refusal means there is no new repo; after anything
		// else there may be one, and the password is shown with what went wrong.
		const made = { name: name , password: password , problem: "" };
		try {
			await Api.post( "/api/owner/merges" , body );
		} catch ( error ) {
			if ( error.status >= 400 && error.status < 500 ) {
				App.showError( error.message );
				return;
			}
			made.problem = error.message;
		}
		this.reset();
		try { await this.load(); } catch ( error ) { /* the screen reads it again when it changes */ }
		if ( made.problem ) App.showError( made.problem );
		else Dom.toast( this.t( "started" ) , "ok" );
		await ReposScreen.showPassword( made );
	},

	// A new merge starts from nothing: what was asked for is on its way.
	reset() {
		Dom.get( "merge-name" ).value = "";
		Dom.get( "merge-folder" ).value = "";
		this.picks.forEach( ( pick ) => {
			pick.box.checked = false;
			pick.volume.value = pick.name;
			this.showVolume( pick , this.layout() );
		});
		window.clearTimeout( this.previewTimer );
		this.turn += 1;
		this.preview = null;
		this.previewError = "";
		Dom.get( "merge-preview" ).classList.remove( "merge-dim" );
		this.renderPreview();
		this.showRoom();
	},

	// ---- finished merges ----

	renderFinished( done ) {
		const holder = Dom.get( this.base + "-done-list" );
		const ids = done.map( ( merge ) => merge.id );
		Array.from( this.finished.keys() ).filter( ( id ) => !ids.includes( id ) ).forEach( ( id ) => this.finished.delete( id ) );
		const nodes = done.map( ( merge ) => {
			// What decides the Browse link is part of what it was drawn from.
			const sig = JSON.stringify( merge ) + String( Boolean( Repos.named( merge.into ) ) );
			const known = this.finished.get( merge.id );
			if ( known && known.sig === sig ) return known.element;
			// Someone is working in it (the form to add repos): it is not redrawn
			// under them. It is the next time, once they have left it.
			if ( known && known.element.contains( document.activeElement ) ) return known.element;
			const element = this.makeFinished( merge );
			this.finished.set( merge.id , { sig: sig , element: element } );
			return element;
		});
		this.order( holder , nodes );
		Dom.show( Dom.get( this.base + "-done-empty" ) , nodes.length === 0 );
		Dom.show( holder , nodes.length > 0 );
	},

	makeFinished( merge ) {
		const parts = merge.parts.map( ( part ) => this.finishedPart( merge , part ) );
		const dates = merge.started_at && merge.ended_at
			? this.t( "done_dates" , { from: Repos.time( merge.started_at ) , to: Repos.time( merge.ended_at ) } )
			: merge.ended_at ? this.t( "done_ended" , { to: Repos.time( merge.ended_at ) } ) : "";
		const id = "merge-done-" + merge.id;
		const form = Dom.el( "div" , { class: "merge-add" } );
		form.hidden = true;
		const add = Dom.el( "button" , { class: "btn btn-sm btn-outline-secondary" , text: this.t( "add_more" ) , attrs: { type: "button" , "aria-expanded": "false" } } );
		add.addEventListener( "click" , () => this.toggleAdd( merge , form , add ) );
		const known = Repos.named( merge.into );
		const browse = Dom.el( "a" , {
			class: "btn btn-sm btn-outline-secondary",
			text: this.t( known ? "browse" : "browse_repos" ),
			attrs: { href: known ? "/browse" : "/repos" },
		} );
		if ( known ) browse.addEventListener( "click" , ( event ) => this.onBrowse( event , merge.into ) );
		const remove = Dom.el( "button" , { class: "btn btn-sm btn-outline-danger" , text: this.t( "remove" ) , attrs: { type: "button" } , on: { click: () => this.onRemove( merge ) } } );
		return Dom.el( "article" , { class: "merge-done" , attrs: { "data-key": id , "aria-labelledby": id + "-heading" } , children: [
			Dom.el( "div" , { class: "merge-head" , children: [
				Dom.el( "h4" , { class: "h6 mb-0 text-break" , text: merge.into , attrs: { id: id + "-heading" } } ),
				Dom.badge( this.t( "state_done" ) , "success" ),
			] } ),
			Dom.el( "p" , { class: "small text-body-secondary mb-2" , text: dates } ),
			Dom.el( "ul" , { class: "list-unstyled merge-parts mb-2" , children: parts } ),
			Dom.el( "p" , { class: "small mb-3" , text: this.t( "written_saved" , { written: Dom.size( merge.written_bytes ) , saved: Dom.size( merge.saved_bytes ) } ) } ),
			Dom.el( "div" , { class: "merge-actions" , children: [ browse , add , remove ] } ),
			form,
		] } );
	},

	finishedPart( merge , part ) {
		const name = this.partName( part );
		const size = merge.check ? Math.floor( part.total_bytes / 2 ) : part.total_bytes;
		const children = [
			Dom.el( "div" , { class: "fw-semibold text-break" , text: name } ),
			Dom.el( "div" , { class: "small text-body-secondary" , text: this.t( "done_part" , { snapshots: Repos.count( "snapshots" , part.snapshots ) , files: Repos.count( "files" , part.files ) , size: Dom.size( size ) } ) } ),
		];
		if ( part.left_out.length > 0 ) {
			const shown = part.left_out.slice( 0 , this.mostLeftOut );
			const rows = shown.map( ( file ) => this.fileRow( file ) );
			if ( part.left_out.length > shown.length ) rows.push( Dom.el( "li" , { class: "small text-body-secondary" , text: this.t( "damaged_more" , { count: ( part.left_out.length - shown.length ).toLocaleString() } ) } ) );
			children.push( Dom.el( "details" , { class: "merge-left-out mt-1" , children: [
				Dom.el( "summary" , { class: "small" , text: this.count( "left_out" , part.left_out.length ) } ),
				Dom.el( "ul" , { class: "list-unstyled merge-files mt-1 mb-0" , children: rows } ),
			] } ) );
		}
		return Dom.el( "li" , { class: "merge-part" , children: children } );
	},

	// Browse on its own screen with just the new repo. The screen is opened
	// first: a tree made while it is hidden has no height to draw into.
	onBrowse( event , name ) {
		event.preventDefault();
		Nav.go( "/browse" );
		Browse.set( { repos: [ name ] } );
	},

	// ---- finished merges: more repos ----

	toggleAdd( merge , holder , button ) {
		const opening = holder.hidden;
		button.setAttribute( "aria-expanded" , String( opening ) );
		if ( !opening ) {
			Dom.show( holder , false );
			Dom.clear( holder );
			return;
		}
		this.openAdd( merge , holder , button );
	},

	openAdd( merge , holder , button ) {
		const inside = merge.parts.map( ( part ) => part.repo );
		const blended = merge.layout === "blended";
		const id = "merge-add-" + merge.id;
		const help = id + "-help";
		const rows = Repos.list.filter( ( repo ) => repo.name !== merge.into && !inside.includes( repo.name ) )
			.map( ( repo ) => this.makePick( repo , id , help ) );
		const problem = Dom.el( "div" , { class: "alert alert-danger text-break" } );
		problem.hidden = true;
		const children = [];
		if ( rows.length === 0 ) {
			children.push( Dom.el( "p" , { class: "text-body-secondary mb-0" , text: this.t( "add_none" ) } ) );
		} else {
			rows.forEach( ( pick ) => {
				pick.box.addEventListener( "input" , () => Dom.show( pick.field , pick.box.checked && !blended ) );
			});
			children.push( Dom.el( "fieldset" , { class: "mb-3" , children: [
				Dom.el( "legend" , { class: "fs-6 fw-semibold" , text: this.t( "add_legend" , { into: merge.into } ) } ),
				Dom.el( "p" , { class: "form-text mt-0" , text: this.t( "pick_help" ) , attrs: { id: help } } ),
				...rows.map( ( pick ) => pick.element ),
			] } ) );
			children.push( problem );
			children.push( Dom.el( "button" , { class: "btn btn-sm btn-primary" , text: this.t( "add_submit" ) , attrs: { type: "submit" } } ) );
		}
		const close = Dom.el( "button" , { class: "btn btn-sm btn-outline-secondary ms-2" , text: this.t( "add_cancel" ) , attrs: { type: "button" } , on: { click: () => this.toggleAdd( merge , holder , button ) } } );
		children.push( close );
		const form = Dom.el( "form" , { class: "mt-3" , children: children } );
		Dom.onSubmit( form , async ( event ) => {
			event.preventDefault();
			const repos = rows.filter( ( pick ) => pick.box.checked ).map( ( pick ) => (
				blended ? { repo: pick.name } : { repo: pick.name , volume: pick.volume.value.trim() }
			));
			if ( repos.length === 0 ) return;
			problem.hidden = true;
			try {
				await Api.post( this.path( merge , "/add" ) , { repos: repos } );
			} catch ( error ) {
				// Why it was refused is said here, next to what was asked.
				this.set( problem , Dom.worded( error ) );
				problem.hidden = false;
				return;
			}
			Dom.toast( this.t( "add_done" ) , "ok" );
			Dom.show( holder , false );
			Dom.clear( holder );
			button.setAttribute( "aria-expanded" , "false" );
			await this.load();
		});
		Dom.swap( holder , form );
		Dom.show( holder , true );
		const first = form.querySelector( "input:not(:disabled)" );
		if ( first ) first.focus();
	},
};

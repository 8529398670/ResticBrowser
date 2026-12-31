// The groups of usual junk to leave out, as checkboxes in the dialogs of a
// backup (clients.js) and an import (restic_remotes.js). The server knows what
// is in each group (src/restic/junk.rs).
const Junk = {
	groups: null,

	t( key ) {
		return I18n.get( "junk." + key );
	},

	async load() {
		if ( !this.groups ) this.groups = ( await Repos.get( "/api/owner/junk" ) ).groups;
	},

	// Draws them into `<prefix>-junk`. Without `picked`, the usual ones are.
	show( prefix , picked ) {
		const boxes = this.groups.map( ( group ) => {
			const id = prefix + "-junk-" + group.id;
			const box = Dom.el( "input" , { class: "form-check-input" , attrs: { type: "checkbox" , id: id , value: group.id , "aria-describedby": id + "-help" } } );
			box.checked = picked ? picked.includes( group.id ) : group.usual;
			return Dom.el( "div" , { class: "form-check" , children: [
				box,
				Dom.el( "label" , { class: "form-check-label" , text: this.t( group.id ) , attrs: { for: id } } ),
				Dom.el( "div" , { class: "small text-body-secondary" , text: this.t( group.id + "_help" ) , attrs: { id: id + "-help" } } ),
			] } );
		});
		const lists = this.groups.map( ( group ) => Dom.el( "div" , { class: "mt-2" , children: [
			Dom.el( "div" , { class: "fw-semibold" , text: this.t( group.id ) } ),
			Dom.el( "div" , { class: "font-monospace text-break" , text: group.patterns.join( ", " ) } ),
		] } ) );
		Dom.get( prefix + "-junk" ).replaceChildren( ...boxes , Dom.el( "details" , { class: "small mt-2" , children: [
			Dom.el( "summary" , { text: this.t( "show" ) } ) , ...lists,
		] } ) );
	},

	picked( prefix ) {
		return [ ...Dom.get( prefix + "-junk" ).querySelectorAll( "input:checked" ) ].map( ( box ) => box.value );
	},
};

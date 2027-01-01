//! How an account likes to look at the repos. What it never chose is empty,
//! and the page then uses what `restic.repos` says.

use macros::schema;
use serde_json::{ Value , json };

use super::User;
use super::user_data::{ Context , Custom , Mirroring , Part , PartReader , PartReport , PartWriter };
use crate::db::{ Tx , VIEW_SETTINGS };
use crate::errors::{ Result , invalid_field , not_found };
use crate::restic::settings::{ MISSING , VIEWS };

const MOST_REPOS: usize = 200;
const LONGEST_NAME: usize = 64;
/// The columns of the tree and the list that can be switched off.
const COLUMNS: &[ &str ] = &[ "snapshots" , "versions" , "size" , "created" , "modified" , "first_seen" , "last_seen" , "repos" ];
/// What `columns` has when every column is off, as an empty list is the usual ones.
const NO_COLUMNS: &str = "none";

#[schema]
#[derive( Default )]
pub struct ViewSettings {
	/// The repos shown, by name. Empty means all of them.
	#[field( max_items = 200 )]
	pub repos: Vec<String>,
	/// separate shows one top folder for each repo, merged one tree of them all.
	#[field( one_of = [ "" , "separate" , "merged" ] )]
	pub layout: String,
	#[field( one_of = [ "" , "merged" , "moved" , "newest" , "point" ] )]
	pub view: String,
	/// backup starts at the folder that was backed up, full at the top of the disk.
	#[field( one_of = [ "" , "backup" , "full" ] )]
	pub paths: String,
	/// What to do with files that are not in the latest snapshot.
	#[field( one_of = [ "" , "grey" , "hidden" ] )]
	pub missing: String,
	/// How the files are laid out: tree opens folders in place, list and icons
	/// show one folder at a time.
	#[field( default = "" , one_of = [ "" , "tree" , "list" , "icons" ] )]
	pub style: String,
	/// The columns shown beside the name: snapshots, versions, size, created, modified, first_seen,
	/// last_seen and repos, or only none. Empty means the usual ones.
	#[field( default = [] , max_items = 8 )]
	pub columns: Vec<String>,
}

fn check( settings: &ViewSettings ) -> Result<()> {
	let known = |field: &str , value: &str , words: &[ &str ]| -> Result<()> {
		if value.is_empty() || words.contains( &value ) {
			return Ok( () );
		}
		Err( invalid_field( field , format!( "{field} must be one of {}" , words.join( ", " ) ) ).into() )
	};
	known( "layout" , &settings.layout , &[ "separate" , "merged" ] )?;
	known( "view" , &settings.view , VIEWS )?;
	known( "paths" , &settings.paths , &[ "backup" , "full" ] )?;
	known( "missing" , &settings.missing , MISSING )?;
	known( "style" , &settings.style , &[ "tree" , "list" , "icons" ] )?;
	let only_none = settings.columns.len() == 1 && settings.columns[ 0 ] == NO_COLUMNS;
	let fine = settings.columns.iter().enumerate().all( |( at , name )| COLUMNS.contains( &name.as_str() ) && !settings.columns[ ..at ].contains( name ) );
	if !only_none && !fine {
		return Err( invalid_field( "columns" , format!( "columns must be different ones of {}, or only {NO_COLUMNS}" , COLUMNS.join( ", " ) ) ).into() );
	}
	if settings.repos.len() > MOST_REPOS || settings.repos.iter().any( |name| name.len() > LONGEST_NAME ) {
		return Err( invalid_field( "repos" , "too many repos, or a name is too long" ).into() );
	}
	Ok( () )
}

pub fn get( tx: &Tx , user_id: u64 ) -> Result<ViewSettings> {
	Ok( tx.get( VIEW_SETTINGS , user_id )?.unwrap_or_default() )
}

pub fn set( tx: &Tx , user_id: u64 , settings: &ViewSettings ) -> Result<()> {
	check( settings )?;
	if tx.get::<User>( crate::db::USERS , user_id )?.is_none() {
		return Err( not_found( "no such user" ).into() );
	}
	tx.put( VIEW_SETTINGS , user_id , settings )
}

/// How these follow an account that is copied, moved or closed.
pub fn part() -> Part {
	Part::custom(
		"view_settings",
		Custom {
			copy,
			export: Some( export ),
			import: Some( import ),
			left: Some( |tx , _ , user| tx.delete( VIEW_SETTINGS , user.id ).map( |_| () ) ),
			mirror: Mirroring::No( "each account keeps its own settings" ),
		},
	)
}

/// Settings go only to an account with none of its own.
fn give( tx: &Tx , ctx: &Context , settings: Option<Value> ) -> Result<PartReport> {
	let mut report = PartReport::new( "view_settings" );
	let Some( settings ) = settings else { return Ok( report ) };
	if tx.get::<ViewSettings>( VIEW_SETTINGS , ctx.target.id )?.is_some() {
		report.skipped += 1;
		return Ok( report );
	}
	let Ok( settings ) = serde_json::from_value::<ViewSettings>( settings ) else {
		report.skipped += 1;
		return Ok( report );
	};
	check( &settings )?;
	if !ctx.dry_run {
		tx.put( VIEW_SETTINGS , ctx.target.id , &settings )?;
	}
	report.done += 1;
	Ok( report )
}

fn copy( tx: &Tx , ctx: &mut Context ) -> Result<PartReport> {
	let settings = tx.get::<ViewSettings>( VIEW_SETTINGS , ctx.source.id )?;
	give( tx , ctx , settings.map( |settings| json!( settings ) ) )
}

fn export( tx: &Tx , user: &User , out: &mut PartWriter ) -> Result<()> {
	match tx.get::<ViewSettings>( VIEW_SETTINGS , user.id )? {
		Some( settings ) => out.write( &json!( settings ) ),
		None => Ok( () ),
	}
}

fn import( tx: &Tx , ctx: &mut Context , input: &mut PartReader ) -> Result<PartReport> {
	let settings = input.next_value();
	give( tx , ctx , settings )
}

#[cfg( test )]
mod tests {
	use super::*;

	#[test]
	fn settings_saved_before_there_were_styles_still_load() {
		let old = json!( { "repos": [] , "layout": "merged" , "view": "" , "paths": "" , "missing": "" } );
		let mut settings: ViewSettings = serde_json::from_value( old ).unwrap();
		assert_eq!( settings.style , "" );
		assert!( settings.columns.is_empty() );
		for ( style , fine ) in [ ( "" , true ) , ( "tree" , true ) , ( "list" , true ) , ( "icons" , true ) , ( "tiles" , false ) ] {
			settings.style = style.to_string();
			assert_eq!( check( &settings ).is_ok() , fine , "{style:?}" );
		}
	}

	#[test]
	fn only_known_columns_are_kept() {
		let cases: &[ ( &[ &str ] , bool ) ] = &[
			( &[] , true ),
			( &[ "none" ] , true ),
			( &[ "size" , "created" ] , true ),
			( COLUMNS , true ),
			( &[ "size" , "size" ] , false ),
			( &[ "none" , "size" ] , false ),
			( &[ "color" ] , false ),
		];
		for ( columns , fine ) in cases {
			let columns = columns.iter().map( |name| name.to_string() ).collect();
			let settings = ViewSettings { columns , ..ViewSettings::default() };
			assert_eq!( check( &settings ).is_ok() , *fine , "{:?}" , settings.columns );
		}
	}
}

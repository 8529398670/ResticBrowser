//! The entries of `restic.repos`: read, checked, and turned into the paths
//! this process uses.

use std::collections::HashSet;
use std::path::{ Path , PathBuf };

use serde::Deserialize;

use crate::config::IN_CONTAINER;

/// Where docker/run.sh mounts the repos and their password files.
pub const CONTAINER_REPOS: &str = "/repos";
pub const CONTAINER_PASSWORDS: &str = "/run/restic";

pub const VIEWS: &[ &str ] = &[ "merged" , "moved" , "newest" , "point" ];
pub const MISSING: &[ &str ] = &[ "grey" , "hidden" ];

#[derive( Debug , Clone , PartialEq , Deserialize )]
#[serde( deny_unknown_fields )]
pub struct RepoEntry {
	pub name: String,
	/// The repo's folder on the host.
	pub path: String,
	/// The file on the host that holds the repo's password.
	pub password_file: String,
	#[serde( default = "default_view" )]
	pub view: String,
	#[serde( default = "default_missing" )]
	pub missing_files: String,
}

fn default_view() -> String {
	VIEWS[ 0 ].into()
}

fn default_missing() -> String {
	MISSING[ 0 ].into()
}

impl RepoEntry {
	/// The repo's folder as this process sees it.
	pub fn folder( &self ) -> PathBuf {
		if IN_CONTAINER { Path::new( CONTAINER_REPOS ).join( &self.name ) } else { self.path.clone().into() }
	}

	/// The password file as this process sees it.
	pub fn password( &self ) -> PathBuf {
		if IN_CONTAINER {
			Path::new( CONTAINER_PASSWORDS ).join( format!( "{}.pass" , self.name ) )
		} else {
			self.password_file.clone().into()
		}
	}
}

/// Reads every entry, or answers everything that is wrong with them.
pub fn read( entries: &[ String ] ) -> Result<Vec<RepoEntry> , Vec<String>> {
	let mut repos: Vec<RepoEntry> = Vec::new();
	let mut problems = Vec::new();
	let mut names = HashSet::new();
	for ( at , text ) in entries.iter().enumerate() {
		let place = at + 1;
		let repo = match serde_json::from_str::<RepoEntry>( text ) {
			Ok( repo ) => repo,
			Err( err ) => {
				let why = err.to_string();
				let why = why.split( " at line " ).next().unwrap_or_default();
				problems.push( format!(
					"entry {place} needs name, path and password_file, and may have view and missing_files: {why}"
				));
				continue;
			}
		};
		if !valid_name( &repo.name ) {
			problems.push( format!(
				"entry {place}: name must be 1 to 40 letters, digits, - or _, starting with a letter or digit"
			));
		}
		// A name is a folder on disk, and some disks do not tell case apart.
		if !names.insert( repo.name.to_lowercase() ) {
			problems.push( format!( "entry {place}: the name {} is used twice" , repo.name ) );
		}
		for ( key , value ) in [ ( "path" , &repo.path ) , ( "password_file" , &repo.password_file ) ] {
			if !valid_path( value ) {
				problems.push( format!(
					"entry {place}: {key} must be an absolute path without : or a line break"
				));
			}
		}
		if !VIEWS.contains( &repo.view.as_str() ) {
			problems.push( format!( "entry {place}: view must be {}" , VIEWS.join( ", " ) ) );
		}
		if !MISSING.contains( &repo.missing_files.as_str() ) {
			problems.push( format!( "entry {place}: missing_files must be {}" , MISSING.join( " or " ) ) );
		}
		repos.push( repo );
	}
	if problems.is_empty() { Ok( repos ) } else { Err( problems ) }
}

pub fn valid_name( name: &str ) -> bool {
	( 1..=40 ).contains( &name.len() )
		&& name.starts_with( |first: char| first.is_ascii_alphanumeric() )
		&& name.chars().all( |each| each.is_ascii_alphanumeric() || matches!( each , '-' | '_' ) )
}

/// These become `docker run -v` arguments, where a colon separates the parts.
fn valid_path( path: &str ) -> bool {
	Path::new( path ).is_absolute() && !path.contains( [ ':' , '\n' , '\r' , '\t' ] )
}

#[cfg( test )]
mod tests {
	use super::*;

	fn entry( name: &str , path: &str ) -> String {
		serde_json::json!( { "name": name , "path": path , "password_file": "/p" } ).to_string()
	}

	#[test]
	fn an_entry_needs_only_three_keys() {
		let repos = read( &[ entry( "School" , "/mnt/school" ) ] ).unwrap();
		assert_eq!( repos[ 0 ].view , "merged" );
		assert_eq!( repos[ 0 ].missing_files , "grey" );
	}

	#[test]
	fn what_is_wrong_is_said() {
		let wrong = |entries: &[ String ]| read( entries ).unwrap_err().join( "\n" );
		assert!( wrong( &[ entry( "../up" , "/a" ) ] ).contains( "name must be" ) );
		assert!( wrong( &[ entry( "a" , "/a" ) , entry( "A" , "/b" ) ] ).contains( "used twice" ) );
		assert!( wrong( &[ entry( "a" , "relative" ) ] ).contains( "absolute path" ) );
		assert!( wrong( &[ entry( "a" , "/a:/etc" ) ] ).contains( "absolute path" ) );
		assert!( wrong( &[ "{\"name\":\"a\"}".into() ] ).contains( "missing field" ) );
		assert!( wrong( &[ "{\"nam\":\"a\"}".into() ] ).contains( "unknown field" ) );
	}

	#[test]
	fn the_config_file_holds_them_as_a_list() {
		let text = "restic:\n  repos:\n    - name: A\n      path: /a\n      password_file: /p\n      view: newest\n";
		let config = crate::config::decode( text ).unwrap().config;
		assert_eq!( read( &config.restic.repos ).unwrap()[ 0 ].view , "newest" );
		let wrong = text.replace( "newest" , "sideways" );
		assert!( crate::config::decode( &wrong ).unwrap_err()[ 0 ].starts_with( "restic.repos entry 1: view" ) );
	}
}

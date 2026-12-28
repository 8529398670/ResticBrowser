//! A set of snapshot numbers, kept as ranges: a file that never changes is in
//! hundreds of snapshots in a row, and is one range.

use serde::{ Deserialize , Serialize };

#[derive( Debug , Clone , Default , PartialEq , Eq , Serialize , Deserialize )]
#[serde( transparent )]
pub struct Runs( Vec<( u32 , u32 )> );

impl Runs {
	pub fn one( number: u32 ) -> Runs {
		Runs( vec![ ( number , number ) ] )
	}

	pub fn is_empty( &self ) -> bool {
		self.0.is_empty()
	}

	pub fn iter( &self ) -> impl Iterator<Item = u32> + '_ {
		self.0.iter().flat_map( |( first , last )| *first..=*last )
	}

	pub fn add( &mut self , other: &Runs ) {
		self.0.extend_from_slice( &other.0 );
		self.0.sort_unstable();
		let mut joined: Vec<( u32 , u32 )> = Vec::with_capacity( self.0.len() );
		for ( first , last ) in self.0.drain( .. ) {
			match joined.last_mut() {
				Some( before ) if first <= before.1.saturating_add( 1 ) => before.1 = before.1.max( last ),
				_ => joined.push( ( first , last ) ),
			}
		}
		self.0 = joined;
	}

	/// Keeps only the numbers `wanted` accepts.
	pub fn keep( &mut self , wanted: impl Fn( u32 ) -> bool ) {
		let mut kept = Runs::default();
		for number in self.iter().filter( |number| wanted( *number ) ) {
			match kept.0.last_mut() {
				Some( before ) if before.1 + 1 == number => before.1 = number,
				_ => kept.0.push( ( number , number ) ),
			}
		}
		*self = kept;
	}
}

#[cfg( test )]
mod tests {
	use super::*;

	#[test]
	fn neighbours_join() {
		let mut runs = Runs::one( 3 );
		runs.add( &Runs::one( 1 ) );
		assert_eq!( runs.0 , [ ( 1 , 1 ) , ( 3 , 3 ) ] );
		runs.add( &Runs::one( 2 ) );
		runs.add( &Runs::one( 2 ) );
		assert_eq!( runs.0 , [ ( 1 , 3 ) ] );
		runs.keep( |number| number != 2 );
		assert_eq!( runs.iter().collect::<Vec<_>>() , [ 1 , 3 ] );
	}
}

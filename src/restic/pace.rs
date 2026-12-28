//! How fast something goes, and when to tell the pages of it.

use std::collections::VecDeque;
use std::sync::atomic::{ AtomicU64 , Ordering };
use std::sync::{ Mutex , MutexGuard };
use std::time::{ Duration , Instant };

const TELL_EVERY: Duration = Duration::from_secs( 1 );
/// Speed is how fast it went this long.
const SPEED_OVER: Duration = Duration::from_secs( 60 );

#[derive( Default )]
pub struct Pace {
	bytes: AtomicU64,
	speeds: Mutex<VecDeque<( Instant , u64 )>>,
	told: Mutex<Option<Instant>>,
}

fn lock<T>( mutex: &Mutex<T> ) -> MutexGuard<'_ , T> {
	mutex.lock().unwrap_or_else( |err| err.into_inner() )
}

impl Pace {
	pub fn add( &self , bytes: u64 ) {
		self.bytes.fetch_add( bytes , Ordering::Relaxed );
	}

	/// Whether it is time to tell the pages, which is not at every file.
	pub fn is_due( &self ) -> bool {
		let mut told = lock( &self.told );
		if told.is_some_and( |at| at.elapsed() < TELL_EVERY ) {
			return false;
		}
		*told = Some( Instant::now() );
		drop( told );
		let mut speeds = lock( &self.speeds );
		speeds.push_back( ( Instant::now() , self.bytes.load( Ordering::Relaxed ) ) );
		while speeds.len() > 2 && speeds.front().is_some_and( |( at , _ )| at.elapsed() > SPEED_OVER ) {
			speeds.pop_front();
		}
		true
	}

	/// Something else begins, at a speed of its own.
	pub fn restart( &self ) {
		lock( &self.speeds ).clear();
	}

	/// Bytes in a second.
	pub fn speed( &self ) -> Option<u64> {
		let speeds = lock( &self.speeds );
		let ( ( first , before ) , ( last , after ) ) = ( speeds.front()? , speeds.back()? );
		let seconds = last.duration_since( *first ).as_secs_f64();
		( seconds >= 1.0 ).then( || ( ( after - before ) as f64 / seconds ) as u64 )
	}
}

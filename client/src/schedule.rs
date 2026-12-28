//! When a backup is due. A daily one that was missed, because the computer
//! slept or its drive was away, is due as soon as it can run.

use jiff::civil::Date;
use jiff::tz::TimeZone;
use jiff::Timestamp;
use wire::Task;

/// A run that went wrong is tried again after this long.
const AGAIN: i64 = 60 * 60;

/// When a task should run next, by the clock of `zone`: now or earlier when it
/// is due.
pub fn next( task: &Task , now: i64 , zone: &TimeZone ) -> Option<i64> {
	if task.wanted {
		return Some( now );
	}
	let ( hour , minute ) = wire::clock( task.at.as_deref()? )?;
	let today = Timestamp::from_second( now ).ok()?.to_zoned_datetime( zone.clone() ).date();
	let on = |day: Date| Some( day.at( hour , minute , 0 , 0 ).to_zoned_datetime( zone.clone() ).ok()?.timestamp().as_second() );
	let days = [ today.yesterday().ok()? , today , today.tomorrow().ok()? ];
	let times: Vec<i64> = days.into_iter().filter_map( on ).collect();
	let last = times.iter().copied().rfind( |at| *at <= now )?;
	let coming = times.iter().copied().find( |at| *at > now )?;
	let is_done = last <= task.made_at || task.last_success.is_some_and( |at| at >= last );
	if is_done {
		return Some( coming );
	}
	match task.last_start {
		Some( start ) if start >= last => Some( ( start + AGAIN ).min( coming ) ),
		_ => Some( last ),
	}
}

#[cfg( test )]
mod tests {
	use super::*;

	const DAY: i64 = 24 * 60 * 60;
	/// 2026-03-02T00:00:00Z.
	const MIDNIGHT: i64 = 1_772_409_600;
	const AT: i64 = MIDNIGHT + 3 * 3600;

	fn daily() -> Task {
		Task { at: Some( "03:00".into() ) , made_at: MIDNIGHT - 10 * DAY , ..Task::default() }
	}

	fn next( task: &Task , now: i64 ) -> Option<i64> {
		super::next( task , now , &TimeZone::UTC )
	}

	#[test]
	fn a_daily_backup_waits_for_its_time() {
		let task = Task { last_start: Some( AT - DAY ) , last_success: Some( AT - DAY + 60 ) , ..daily() };
		assert_eq!( next( &task , AT - 1 ) , Some( AT ) );
		assert_eq!( next( &task , AT ) , Some( AT ) );
		let done = Task { last_start: Some( AT ) , last_success: Some( AT + 60 ) , ..daily() };
		assert_eq!( next( &done , AT + 61 ) , Some( AT + DAY ) );
	}

	#[test]
	fn a_missed_one_is_due_at_once_and_runs_only_once() {
		let task = Task { last_start: Some( AT - 5 * DAY ) , last_success: Some( AT - 5 * DAY + 60 ) , ..daily() };
		assert_eq!( next( &task , AT + 5000 ) , Some( AT ) );
		let caught_up = Task { last_start: Some( AT + 5000 ) , last_success: Some( AT + 5060 ) , ..daily() };
		assert_eq!( next( &caught_up , AT + 5061 ) , Some( AT + DAY ) );
	}

	#[test]
	fn one_that_went_wrong_is_tried_again_in_an_hour() {
		let task = Task { last_start: Some( AT + 10 ) , last_success: Some( AT - DAY ) , ..daily() };
		assert_eq!( next( &task , AT + 20 ) , Some( AT + 10 + AGAIN ) );
	}

	#[test]
	fn a_new_one_does_not_run_for_the_time_before_it_was_made() {
		let task = Task { made_at: AT + 100 , ..daily() };
		assert_eq!( next( &task , AT + 200 ) , Some( AT + DAY ) );
	}

	#[test]
	fn one_without_a_time_runs_only_when_asked() {
		assert_eq!( next( &Task::default() , AT ) , None );
		assert_eq!( next( &Task { wanted: true , ..Task::default() } , AT ) , Some( AT ) );
	}

	#[test]
	fn a_night_without_that_hour_still_has_its_backup() {
		// In New York 2026-03-08 has no 02:30.
		let zone = TimeZone::get( "America/New_York" ).unwrap();
		let task = Task { at: Some( "02:30".into() ) , ..Task::default() };
		let noon = "2026-03-08T16:00:00Z".parse::<Timestamp>().unwrap().as_second();
		let due = super::next( &task , noon , &zone ).unwrap();
		assert!( due < noon && due > noon - 12 * 3600 );
	}
}

//! Every route, one file per area. A route is a function with `#[route(...)]`
//! above it; that is all it takes to exist.

mod account;
mod account_move;
mod admin;
mod api_keys;
mod appearance;
mod changes;
mod client;
mod clients;
mod files;
mod instances;
mod invite_links;
mod jobs;
mod join;
pub mod live_reload;
mod logs;
mod merges;
mod moves;
mod meta;
mod metrics;
mod mirrors;
mod paging;
mod passwords;
mod portal;
mod references;
mod repos;
mod restic;
mod sessions;
mod settings;
mod shortcuts;
mod sign_in;
mod transfer;
mod two_factor;
mod types;
mod user_data;
mod view_links;
mod webhooks;

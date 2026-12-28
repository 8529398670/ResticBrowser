//! Everything that touches a restic repo. Only `store` can add to one, for
//! repos the owner lets linked computers back up to.

pub mod backend;
pub mod library;
pub mod map;
pub mod map_command;
pub mod names;
pub mod reader;
pub mod runner;
pub mod settings;
pub mod slots;
pub mod store;

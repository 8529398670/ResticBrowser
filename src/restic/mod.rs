//! Everything that touches a restic repo. Only `store` can add to one: for
//! repos the owner lets linked computers back up to, for the new repo of a merge
//! and for the copy a move makes. Only a move deletes: the old copy, once every
//! file of the new one was read back. Only `cleanup` takes a snapshot off a
//! repo's list, and keeps it to be put back; `rearrange` has it do so with the
//! snapshots it made anew.

pub mod backend;
pub mod bays;
pub mod cleanup;
pub mod cloning;
pub mod copying;
pub mod far;
pub mod files;
pub mod library;
pub mod map;
pub mod map_command;
pub mod merge;
pub mod importing;
pub mod junk;
pub mod moving;
pub mod names;
pub mod outside_jobs;
pub mod pace;
pub mod places;
pub mod reader;
pub mod rearrange;
pub mod runner;
pub mod settings;
pub mod sizes;
pub mod slots;
pub mod store;

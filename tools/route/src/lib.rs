//! Optional Sum routing helper: chooses an approved HC template for a native
//! assignment and explains why. It never launches or reads provider credentials;
//! HC owns terminals and Sum procedures own the lifecycle. Reservation records
//! coordinate local admission only when the caller explicitly uses them.

pub mod admission;
pub mod codex_config;
pub mod contract;
pub mod digest;
pub mod policy;
pub mod recovery;
pub mod remainder;
pub mod select;
pub mod template;

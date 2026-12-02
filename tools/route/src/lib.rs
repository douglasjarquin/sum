//! Optional Sum routing helper: chooses an approved HC template for a native
//! assignment and explains why. It never launches, reserves capacity, or reads
//! provider credentials; HC owns terminals and Sum procedures own the lifecycle.

pub mod digest;
pub mod policy;
pub mod select;
pub mod template;

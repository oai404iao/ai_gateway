//! Priority-aware channel selection, process-local session affinity, and
//! snapshot-independent passive health.

use std::{
    collections::{HashMap, HashSet, VecDeque},
    hash::{Hash, Hasher},
    sync::{
        Arc, Mutex, RwLock,
        atomic::{AtomicBool, AtomicU32, AtomicU64, Ordering},
    },
    time::{Duration, Instant},
};

use crate::domain::{
    ApiOperation, CompiledApiKey, CompiledCandidate, CompiledChannel, CompiledModelRule,
    CompiledRouteTier, CompiledRuntimeConfig, OutboundNetworkPolicyFingerprint, SelectionStrategy,
};
use serde::Serialize;
use uuid::Uuid;

/// Process-wide policy for passive connection health. These values apply to all
/// channels.
mod runtime;
#[cfg(test)]
mod tests;
mod types;

pub use runtime::*;
pub use types::*;

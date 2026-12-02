//! Compilation of the closed, versioned transform DSL.
//!
//! This module deliberately contains plans only. Applying a plan belongs to the
//! data plane and is introduced separately so a malformed control-plane record
//! can never reach request execution.

use std::{collections::HashSet, fmt, sync::Arc};

use axum::body::Bytes;
use bytes::BytesMut;
use json_patch::jsonptr::PointerBuf;
use json_patch::{AddOperation, PatchOperation, RemoveOperation, ReplaceOperation};
use reqwest::header::{HeaderMap, HeaderName, HeaderValue};
use serde_json::{Map, Value};
use thiserror::Error;

use crate::domain::ApiFormat;

mod compiler;
mod plan;
mod sse;
#[cfg(test)]
mod tests;

pub use compiler::*;
pub use plan::*;
pub use sse::*;

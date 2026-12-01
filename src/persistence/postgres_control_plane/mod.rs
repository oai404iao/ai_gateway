//! PostgreSQL repositories and shared persistence records; public dispatch lives in the facades.

use super::metering::{MeteringWriteOutcome, PostgresMeteringRepository};
use super::storage_error::StorageError;
use super::upstream_topology::authorization::{self, GrantOwner};
use std::{
    collections::{BTreeMap, HashMap, HashSet},
    fmt,
};

use chrono::{DateTime, Datelike, NaiveDate, Timelike, Utc, Weekday};
use futures_util::TryStreamExt;
use regex::Regex;
use reqwest::header::HeaderName;
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use sqlx::{FromRow, PgPool, Postgres, QueryBuilder, Row, Transaction, ValueRef};
use thiserror::Error;
use uuid::Uuid;

use crate::{
    domain::{
        ApiFormat, ApiOperation, AutomaticDisableTrigger,
        DEFAULT_IMAGES_RESPONSE_HEADER_TIMEOUT_SECONDS,
        DEFAULT_STANDALONE_WEB_SEARCH_RESPONSE_HEADER_TIMEOUT_SECONDS, MAX_REQUEST_RETRIES,
        RequestLogEvent,
    },
    models_dev::ModelsDevModel,
    request_log_journal::EncodedRequestLog,
};

use super::{ApiKeyListFilter, PageOptions, PageResult, UserListFilter, pagination::KeysetPage};

mod error;
mod ingest_types;
mod mutations;
mod report_builders;
mod report_types;
mod repository;
mod request_log;
mod system_settings;
mod types;

pub use error::*;
pub use ingest_types::*;
pub(crate) use mutations::*;
pub(super) use report_builders::*;
pub use report_types::*;
pub(super) use request_log::*;
pub use system_settings::*;
pub use types::*;

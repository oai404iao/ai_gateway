//! SQLite persistence for the ordinary control plane: runtime snapshots, Console
//! lists and details, audit reads, self-service API-key options, catalog
//! synchronization, and prepared administrative changes.
//!
//! Writes run on the single shared `BEGIN IMMEDIATE` writer. SQLite cannot
//! re-derive `updated_at` in a trigger the way PostgreSQL's `set_updated_at`
//! does, so every update to a timestamp-guarded table sets `updated_at=ag_now()`
//! explicitly; the connection clock installed by `SqliteDatabase` supplies
//! transaction time. Audit payloads are projected in Rust and mirror the fields
//! PostgreSQL builds in SQL, including decimal amounts as JSON numbers. Codex
//! credential and token lifecycle operations live in the Codex repository;
//! canonical topology writes are shared with PostgreSQL.
//!
//! Multi-query snapshot reads run inside a transaction. Each ordinary admin
//! list or detail read projects only the requested resource.
//! Prepared-change ordering and mutation results match
//! the PostgreSQL repository's neutral contracts.

use std::{collections::HashSet, sync::Arc};

use chrono::{DateTime, Utc};
use regex::Regex;
use rust_decimal::{Decimal, RoundingStrategy};
use serde_json::{Value, json};
use sqlx::{Connection, FromRow, QueryBuilder, Sqlite, Transaction, pool::PoolConnection};
use uuid::Uuid;

use crate::{
    domain::AutomaticDisableTrigger,
    models_dev::ModelsDevModel,
    persistence::{
        ApiKeyListFilter, ApiKeyPolicyInput, ChannelBatchUpdateInput, ConfigTemplateMutationInput,
        ConsoleApiKey, ConsoleAuditLog, ControlPlaneApiKey, ControlPlaneApiKeyPolicy,
        ControlPlaneConfigTemplate, ControlPlaneConfigTemplateDetail, ControlPlaneModel,
        ControlPlaneMutation, ControlPlaneProxy, ControlPlaneRecords, ControlPlaneUser,
        ControlPlaneUserGroup, DEFAULT_ADMIN_GROUP_ID, DEFAULT_USER_GROUP_ID,
        FORWARDING_SETTINGS_KEY, ModelInput, ModelRuleCreateInput, ModelSourceVersions,
        MutationResult, PageOptions, PageResult, ProxyCreateInput, ProxyInput, ProxyRecord,
        RepositoryError, RuntimeConfigRecords, SYSTEM_PROBE_API_KEY_ID, SYSTEM_PROBE_API_KEY_NAME,
        SYSTEM_PROBE_DISPLAY_NAME, SYSTEM_PROBE_USER_ID, SelfApiKeyCreate, SelfApiKeyCurrent,
        SelfApiKeyOptions, SelfApiKeyPolicy, SelfApiKeyUpdate, SystemProbeIdentity,
        SystemSettingsInput, SystemSettingsRecord, SystemSettingsView, UserBatchUpdateInput,
        UserGroupInput, UserInput, UserListFilter, UserSettingsInput, UserSettingsView,
        UserUpdateInput, deleted_api_key_secret, generate_api_key_secret,
        system_settings_audit_value, system_settings_view,
        upstream_topology::authorization::{self, GrantOwner},
        validate_system_settings_input,
    },
};

use crate::persistence::sqlite::{
    SqliteAmount, SqliteDatabase, SqliteOpenError, SqliteTimestamp, SqliteUnitPrice, SqliteUuid,
};

/// SQLite implementation of the ordinary control-plane repository. The parent
/// backend facade dispatches to this type; it is also directly constructible so
/// backend contract tests exercise the same neutral DTOs.
#[derive(Clone)]
pub struct SqliteControlPlaneRepository {
    pub(in crate::persistence::sqlite) database: Arc<SqliteDatabase>,
}

mod audit;
#[macro_use]
mod load;
mod mutations_access;
mod mutations_resources;
mod prepare;
mod queries;

use audit::*;
use load::*;
use mutations_access::*;
use mutations_resources::*;
pub use prepare::SqlitePreparedControlPlaneChange;
pub(in crate::persistence::sqlite) use prepare::*;
use queries::*;

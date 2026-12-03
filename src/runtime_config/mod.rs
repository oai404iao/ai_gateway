//! Bootstrap TOML validation and database control-plane snapshot compilation.

use std::{
    collections::{HashMap, HashSet},
    fs, io,
    net::SocketAddr,
    path::{Path, PathBuf},
    sync::Arc,
};

use ai_gateway_connector_host::{ConnectorPlugins, DirectoryPluginCatalog};
use arc_swap::ArcSwap;
use regex::Regex;
use reqwest::{Url, header::HeaderName};
use serde::Deserialize;
use sha2::{Digest, Sha256};
use sqlx::postgres::PgConnectOptions;
use thiserror::Error;
use uuid::Uuid;
use zeroize::Zeroizing;

use crate::{
    domain::{
        AdvancedBilling, ApiFormat, ApiKeyHash, ApiKeyPermission, ApiOperation,
        AuthorizationProfile, AutomaticDisableSettings, ChannelIdentity, ChannelTimeoutPolicy,
        CompiledApiKey, CompiledCandidate, CompiledChannel, CompiledChannelUpstreamPolicy,
        CompiledConfigTemplate, CompiledModelRule, CompiledProxy, CompiledRouteTier,
        CompiledRuntimeConfig, CompiledScheduledTestModel, ConnectorKind,
        DEFAULT_IMAGES_RESPONSE_HEADER_TIMEOUT_SECONDS,
        DEFAULT_STANDALONE_WEB_SEARCH_RESPONSE_HEADER_TIMEOUT_SECONDS, DiagnosticsSettings,
        MAX_REQUEST_RETRIES, ModelPriceSnapshot, ModelRouteKey, NoProxyHost, PassiveHealthSettings,
        RequestRetrySettings, ResponsesWebSocketSettings, ScheduledTestingMode,
        ScheduledTestingSettings, SelectionStrategy, SessionAffinityKeySource, SessionAffinityRule,
        SessionAffinitySettings, SystemRuntimeSettings, UpstreamAuth, UpstreamTimeoutDefaults,
    },
    persistence::{
        ApiKeyRecord, ChannelGroupRecord, ChannelRecord, ConfigTemplateRecord, ControlPlaneRecords,
        FORWARDING_SETTINGS_KEY, ModelRecord, ModelRuleRecord, ProxyRecord, RuntimeConfigRecords,
        SystemSessionAffinityKeySourceInput, SystemSessionAffinityRuleInput,
        SystemSessionAffinitySettingsInput, SystemSettingsInput, SystemSettingsRecord,
        valid_api_hosts,
    },
    request_policy::client_header_allowed,
    transforms::{TransformCompileError, TransformPlan, compile_document, declared_api_format},
};

mod compiler;
mod file_config;
mod rules;
#[cfg(test)]
mod tests;

pub use compiler::*;
pub use file_config::*;
use rules::*;

#[derive(Debug, Error)]
pub enum ConfigError {
    #[error("failed to read configuration file {path}")]
    Read {
        path: PathBuf,
        #[source]
        source: io::Error,
    },
    #[error("failed to parse TOML configuration file {path} (line {line:?}, column {column:?})")]
    Parse {
        path: PathBuf,
        line: Option<usize>,
        column: Option<usize>,
    },
    #[error("failed to read database password file {path}")]
    DatabasePasswordRead {
        path: PathBuf,
        #[source]
        source: io::Error,
    },
    #[error("invalid runtime configuration: {0}")]
    Compile(String),
}

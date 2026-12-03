use super::*;

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub struct AppConfig {
    #[serde(default)]
    pub plugins: PluginsConfig,
    pub server: ServerConfig,
    pub database: DatabaseConfig,
    pub upstream: UpstreamConfig,
    #[serde(default)]
    pub request_retry: RequestRetryConfig,
    pub runtime_config: RuntimeConfigSettings,
    #[serde(default)]
    pub request_logging: RequestLoggingConfig,
    #[serde(default)]
    pub passive_health: PassiveHealthConfig,
    #[serde(default)]
    pub automatic_disable: AutomaticDisableConfig,
    #[serde(default)]
    pub scheduled_testing: ScheduledTestingConfig,
    #[serde(default)]
    pub session_affinity: SessionAffinityConfig,
    #[serde(default)]
    pub models_sync: ModelsSyncConfig,
    #[serde(default)]
    pub request_limits: RequestLimitsFileConfig,
    #[serde(default)]
    pub console: ConsoleFileConfig,
    #[serde(default)]
    pub auth: AuthFileConfig,
    #[serde(default)]
    pub diagnostics: DiagnosticsFileConfig,
    pub observability: ObservabilityConfig,
}
impl AppConfig {
    pub fn load(path: impl AsRef<Path>) -> Result<Self, ConfigError> {
        let path = path.as_ref();
        let contents =
            Zeroizing::new(
                fs::read_to_string(path).map_err(|source| ConfigError::Read {
                    path: path.to_path_buf(),
                    source,
                })?,
            );
        toml::from_str(&contents).map_err(|source| ConfigError::Parse {
            path: path.to_path_buf(),
            line: source
                .span()
                .and_then(|span| contents[..span.start].lines().count().checked_add(1)),
            column: source.span().and_then(|span| {
                contents[..span.start]
                    .rsplit_once('\n')
                    .map_or(Some(span.start + 1), |(_, line)| line.len().checked_add(1))
            }),
        })
    }
    pub fn validate(self) -> Result<BootstrapConfig, ConfigError> {
        if !self.plugins.directory.is_absolute()
            || self.plugins.directory.components().any(|part| {
                matches!(
                    part,
                    std::path::Component::ParentDir | std::path::Component::CurDir
                )
            })
        {
            return Err(ConfigError::Compile(
                "plugins.directory must be an absolute normalized directory".into(),
            ));
        }
        validate_server(&self.server)?;
        validate_database(&self.database)?;
        validate_upstream(&self.upstream)?;
        validate_request_retry_config(&self.request_retry)?;
        validate_models_sync(&self.models_sync)?;
        let request_limits = RequestLimitsConfig::resolve(self.request_limits)?;
        let console = validate_console(self.console, self.auth)?;
        if self.runtime_config.reload_interval_seconds == 0 {
            return Err(ConfigError::Compile(
                "runtime_config reload_interval_seconds must be greater than zero".into(),
            ));
        }
        if self.request_logging.queue_capacity == 0
            || self.request_logging.database_max_connections == 0
            || self.request_logging.ingest_batch_size == 0
            || self.request_logging.ingest_batch_size > 10_000
            || self.request_logging.projection_batch_size == 0
            || self.request_logging.projection_batch_size > 10_000
            || self.request_logging.settlement_batch_size <= 0
            || self.request_logging.settlement_batch_size > 10_000
            || self.request_logging.settlement_interval_milliseconds == 0
            || self.request_logging.spool_sync_interval_milliseconds == 0
            || self.request_logging.spool_compaction_threshold_bytes == 0
            || self.request_logging.spool_max_bytes
                < 2 * crate::request_log_admission::RESERVATION_BYTES
            || self.request_logging.spool_compaction_threshold_bytes
                > self.request_logging.spool_max_bytes
            || self.request_logging.shutdown_drain_seconds == 0
            || self.request_logging.spool_directory.as_os_str().is_empty()
        {
            return Err(ConfigError::Compile(
                "request_logging limits and spool_directory must be nonzero and nonempty".into(),
            ));
        }
        if self.request_logging.metrics_interval_seconds > 0
            && self.request_logging.metrics_interval_seconds < 10
        {
            return Err(ConfigError::Compile(
                "request_logging metrics_interval_seconds must be zero or at least 10".into(),
            ));
        }
        if self.passive_health.connection_failure_threshold == 0
            || self.passive_health.cooldown_seconds == 0
        {
            return Err(ConfigError::Compile(
                "passive_health threshold and cooldown must be greater than zero".into(),
            ));
        }
        validate_automatic_disable_config(&self.automatic_disable)?;
        validate_scheduled_testing_config(&self.scheduled_testing)?;
        validate_session_affinity_config(&self.session_affinity)?;
        if self
            .diagnostics
            .directory
            .as_ref()
            .is_some_and(|dir| dir.as_os_str().is_empty())
            || self.diagnostics.queue_capacity == 0
            || self.diagnostics.retention_days == 0
            || self.diagnostics.max_total_bytes == 0
        {
            return Err(ConfigError::Compile(
                "diagnostics limits must be nonzero and directory, if set, must be nonempty".into(),
            ));
        }
        require("observability filter", &self.observability.filter)?;
        Ok(BootstrapConfig {
            plugins: self.plugins,
            server: self.server,
            database: self.database,
            upstream: self.upstream,
            request_retry: self.request_retry,
            runtime_config: self.runtime_config,
            request_logging: self.request_logging,
            passive_health: self.passive_health,
            automatic_disable: self.automatic_disable,
            scheduled_testing: self.scheduled_testing,
            session_affinity: self.session_affinity,
            models_sync: self.models_sync,
            request_limits,
            console,
            diagnostics: self.diagnostics,
            observability: self.observability,
        })
    }
}

pub struct BootstrapConfig {
    pub plugins: PluginsConfig,
    pub server: ServerConfig,
    pub database: DatabaseConfig,
    pub upstream: UpstreamConfig,
    pub request_retry: RequestRetryConfig,
    pub runtime_config: RuntimeConfigSettings,
    pub request_logging: RequestLoggingConfig,
    pub passive_health: PassiveHealthConfig,
    pub automatic_disable: AutomaticDisableConfig,
    pub scheduled_testing: ScheduledTestingConfig,
    pub session_affinity: SessionAffinityConfig,
    pub models_sync: ModelsSyncConfig,
    pub request_limits: RequestLimitsConfig,
    pub console: Option<ConsoleListenerConfig>,
    pub diagnostics: DiagnosticsFileConfig,
    pub observability: ObservabilityConfig,
}

#[derive(Clone, Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct DiagnosticsFileConfig {
    #[serde(default)]
    pub directory: Option<PathBuf>,
    #[serde(default = "default_diagnostics_queue_capacity")]
    pub queue_capacity: usize,
    #[serde(default = "default_diagnostics_retention_days")]
    pub retention_days: u32,
    #[serde(default = "default_diagnostics_max_total_bytes")]
    pub max_total_bytes: u64,
}

impl Default for DiagnosticsFileConfig {
    fn default() -> Self {
        Self {
            directory: None,
            queue_capacity: default_diagnostics_queue_capacity(),
            retention_days: default_diagnostics_retention_days(),
            max_total_bytes: default_diagnostics_max_total_bytes(),
        }
    }
}
#[derive(Clone, Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct PluginsConfig {
    pub directory: PathBuf,
}

impl Default for PluginsConfig {
    fn default() -> Self {
        Self {
            directory: PathBuf::from("/var/lib/ai-gateway/plugins"),
        }
    }
}
#[derive(Clone, Debug, Default, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ServerConfig {
    pub host: String,
    pub port: u16,
    #[serde(default = "default_shutdown_grace_period_seconds")]
    pub shutdown_grace_period_seconds: u64,
}
#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct DatabaseConfig {
    pub url: String,
    /// Preferred production password source. When set, the URL must not also
    /// contain a password.
    #[serde(default)]
    pub password_file: Option<PathBuf>,
    pub max_connections: u32,
    pub connect_timeout_seconds: u64,
}
impl DatabaseConfig {
    pub fn sqlite_path(&self) -> Result<Option<PathBuf>, ConfigError> {
        let url = Url::parse(&self.url)
            .map_err(|_| ConfigError::Compile("database URL is invalid".into()))?;
        if url.scheme() != "sqlite" {
            return Ok(None);
        }
        if !cfg!(all(feature = "sqlite-backend", target_os = "linux")) {
            return Err(ConfigError::Compile(
                "SQLite requires a Linux build with sqlite-backend".into(),
            ));
        }
        let path = self
            .url
            .strip_prefix("sqlite://")
            .filter(|path| path.starts_with('/') && !path.starts_with("//"))
            .ok_or_else(|| {
                ConfigError::Compile("SQLite URL must be sqlite:///absolute/path".into())
            })?;
        let path = urlencoding::decode(path)
            .map_err(|_| ConfigError::Compile("SQLite path encoding is invalid".into()))?;
        if url.host_str().is_some()
            || url.query().is_some()
            || url.fragment().is_some()
            || self.password_file.is_some()
            || path.contains(['\0', '\\', '?', '#'])
            || path
                .split('/')
                .any(|part| part == "." || part == ".." || part == ":memory:")
            || path.ends_with('/')
            || self.max_connections < 2
        {
            return Err(ConfigError::Compile("SQLite requires an absolute file path, no password/URL options, and at least two connections".into()));
        }
        Ok(Some(PathBuf::from(path.as_ref())))
    }

    pub fn connect_options(&self) -> Result<PgConnectOptions, ConfigError> {
        if self.sqlite_path()?.is_some() {
            return Err(ConfigError::Compile(
                "PostgreSQL connection options cannot be used for SQLite".into(),
            ));
        }
        let mut options = self
            .url
            .parse::<PgConnectOptions>()
            .map_err(|_| ConfigError::Compile("database URL is invalid".into()))?;
        let Some(path) = self.password_file.as_ref() else {
            return Ok(options);
        };
        let mut password = Zeroizing::new(fs::read_to_string(path).map_err(|source| {
            ConfigError::DatabasePasswordRead {
                path: path.clone(),
                source,
            }
        })?);
        while matches!(password.as_bytes().last(), Some(b'\n' | b'\r')) {
            password.pop();
        }
        if password.is_empty() {
            return Err(ConfigError::Compile(
                "database password_file must not be empty".into(),
            ));
        }
        options = options.password(password.as_str());
        Ok(options)
    }
}
#[derive(Clone, Debug, Deserialize)]
#[serde(deny_unknown_fields)]
/// One-time bootstrap source for the database-backed forwarding timeout
/// policy. It is inserted only while the `system_settings` row is absent.
pub struct UpstreamConfig {
    pub connect_timeout_seconds: u64,
    pub response_header_timeout_seconds: u64,
    #[serde(default = "default_images_response_header_timeout_seconds")]
    pub images_response_header_timeout_seconds: u64,
    #[serde(default = "default_standalone_web_search_response_header_timeout_seconds")]
    pub standalone_web_search_response_header_timeout_seconds: u64,
    pub stream_idle_timeout_seconds: u64,
}
/// One-time bootstrap source for failover before downstream response bytes.
#[derive(Clone, Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct RequestRetryConfig {
    #[serde(default = "default_request_retry_enabled")]
    pub enabled: bool,
    #[serde(default = "default_request_retry_max_retries")]
    pub max_retries: u32,
    #[serde(default)]
    pub retryable_status_codes: Vec<u16>,
}
#[derive(Clone, Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct RuntimeConfigSettings {
    pub reload_interval_seconds: u64,
}
#[derive(Clone, Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct RequestLoggingConfig {
    #[serde(default = "default_request_log_queue_capacity")]
    pub queue_capacity: usize,
    #[serde(default = "default_request_log_database_max_connections")]
    pub database_max_connections: u32,
    #[serde(default = "default_request_log_ingest_batch_size")]
    pub ingest_batch_size: usize,
    #[serde(default = "default_request_log_projection_batch_size")]
    pub projection_batch_size: usize,
    #[serde(default = "default_request_log_settlement_batch_size")]
    pub settlement_batch_size: i64,
    #[serde(default = "default_request_log_settlement_interval_milliseconds")]
    pub settlement_interval_milliseconds: u64,
    #[serde(default = "default_request_log_spool_directory")]
    pub spool_directory: PathBuf,
    #[serde(default = "default_request_log_spool_sync_interval_milliseconds")]
    pub spool_sync_interval_milliseconds: u64,
    #[serde(default = "default_request_log_spool_compaction_threshold_bytes")]
    pub spool_compaction_threshold_bytes: u64,
    #[serde(default = "default_request_log_spool_max_bytes")]
    pub spool_max_bytes: u64,
    #[serde(default = "default_request_log_spool_min_free_bytes")]
    pub spool_min_free_bytes: u64,
    /// Optional structured INFO heartbeat interval. Zero disables periodic
    /// snapshots; nonzero values must be at least ten seconds. Transition-
    /// based request-log health events remain active.
    #[serde(default = "default_request_log_metrics_interval_seconds")]
    pub metrics_interval_seconds: u64,
    #[serde(default = "default_request_log_shutdown_drain_seconds")]
    pub shutdown_drain_seconds: u64,
}
/// One-time bootstrap source for database-backed passive connectivity policy.
/// Defaults are three connection failures and a 30 second cooldown.
#[derive(Clone, Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct PassiveHealthConfig {
    #[serde(default = "default_connection_failure_threshold")]
    pub connection_failure_threshold: u32,
    #[serde(default = "default_passive_health_cooldown_seconds")]
    pub cooldown_seconds: u64,
}
/// Bounds explicit administrator-triggered catalog fetches. This is process
/// configuration rather than control-plane state, so changing it requires a
/// restart just like the database connection settings.
#[derive(Clone, Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ModelsSyncConfig {
    #[serde(default = "default_models_dev_api_url")]
    pub api_url: String,
    #[serde(default = "default_models_sync_timeout_seconds")]
    pub request_timeout_seconds: u64,
    #[serde(default = "default_models_sync_max_response_bytes")]
    pub max_response_bytes: usize,
    #[serde(default = "default_models_sync_max_metadata_bytes")]
    pub max_model_metadata_bytes: usize,
    #[serde(default = "default_models_sync_max_selections")]
    pub max_selections: usize,
}
impl Default for ModelsSyncConfig {
    fn default() -> Self {
        Self {
            api_url: default_models_dev_api_url(),
            request_timeout_seconds: default_models_sync_timeout_seconds(),
            max_response_bytes: default_models_sync_max_response_bytes(),
            max_model_metadata_bytes: default_models_sync_max_metadata_bytes(),
            max_selections: default_models_sync_max_selections(),
        }
    }
}
impl Default for PassiveHealthConfig {
    fn default() -> Self {
        Self {
            connection_failure_threshold: default_connection_failure_threshold(),
            cooldown_seconds: default_passive_health_cooldown_seconds(),
        }
    }
}

impl Default for RequestRetryConfig {
    fn default() -> Self {
        Self {
            enabled: default_request_retry_enabled(),
            max_retries: default_request_retry_max_retries(),
            retryable_status_codes: Vec::new(),
        }
    }
}

/// One-time bootstrap source for database-backed automatic-disable policy.
#[derive(Clone, Debug, Default, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct AutomaticDisableConfig {
    #[serde(default)]
    pub enabled: bool,
    #[serde(default)]
    pub error_status_codes: Vec<u16>,
    #[serde(default)]
    pub error_message_keywords: Vec<String>,
}

/// One-time bootstrap source for database-backed periodic channel tests.
#[derive(Clone, Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ScheduledTestingConfig {
    #[serde(default = "default_scheduled_testing_mode")]
    pub mode: String,
    #[serde(default = "default_scheduled_testing_auto_recover")]
    pub auto_recover: bool,
    #[serde(default = "default_scheduled_testing_interval_minutes")]
    pub interval_minutes: u64,
    #[serde(default = "default_scheduled_testing_prompt")]
    pub prompt: String,
}

/// One-time bootstrap source for database-backed session-affinity rules.
#[derive(Clone, Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct SessionAffinityConfig {
    #[serde(default)]
    pub enabled: bool,
    #[serde(default = "default_session_affinity_max_entries")]
    pub max_entries: usize,
    #[serde(default = "default_session_affinity_ttl_seconds")]
    pub default_ttl_seconds: u64,
    #[serde(default)]
    pub rules: Vec<SystemSessionAffinityRuleInput>,
}

impl Default for SessionAffinityConfig {
    fn default() -> Self {
        Self {
            enabled: false,
            max_entries: default_session_affinity_max_entries(),
            default_ttl_seconds: default_session_affinity_ttl_seconds(),
            rules: Vec::new(),
        }
    }
}

impl Default for ScheduledTestingConfig {
    fn default() -> Self {
        Self {
            mode: default_scheduled_testing_mode(),
            auto_recover: default_scheduled_testing_auto_recover(),
            interval_minutes: default_scheduled_testing_interval_minutes(),
            prompt: default_scheduled_testing_prompt(),
        }
    }
}
impl Default for RequestLoggingConfig {
    fn default() -> Self {
        Self {
            queue_capacity: default_request_log_queue_capacity(),
            database_max_connections: default_request_log_database_max_connections(),
            ingest_batch_size: default_request_log_ingest_batch_size(),
            projection_batch_size: default_request_log_projection_batch_size(),
            settlement_batch_size: default_request_log_settlement_batch_size(),
            settlement_interval_milliseconds: default_request_log_settlement_interval_milliseconds(
            ),
            spool_directory: default_request_log_spool_directory(),
            spool_sync_interval_milliseconds: default_request_log_spool_sync_interval_milliseconds(
            ),
            spool_compaction_threshold_bytes: default_request_log_spool_compaction_threshold_bytes(
            ),
            spool_max_bytes: default_request_log_spool_max_bytes(),
            spool_min_free_bytes: default_request_log_spool_min_free_bytes(),
            metrics_interval_seconds: default_request_log_metrics_interval_seconds(),
            shutdown_drain_seconds: default_request_log_shutdown_drain_seconds(),
        }
    }
}
#[derive(Clone, Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ObservabilityConfig {
    pub filter: String,
}

/// File-only request-size settings. The public proxy and authenticated Console
/// traffic intentionally use independent limits because their payload shapes
/// and abuse profiles differ.
#[derive(Clone, Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct RequestLimitsFileConfig {
    #[serde(default)]
    pub proxy_body_bytes: Option<usize>,
    #[serde(default = "default_image_edit_body_bytes")]
    pub image_edit_body_bytes: usize,
    #[serde(default = "default_image_edit_file_bytes")]
    pub image_edit_file_bytes: usize,
    #[serde(default = "default_image_edit_memory_bytes")]
    pub image_edit_memory_bytes: usize,
    #[serde(default = "default_image_edit_spool_directory")]
    pub image_edit_spool_directory: PathBuf,
    #[serde(default = "default_console_body_bytes")]
    pub console_body_bytes: usize,
    #[serde(default = "default_auth_body_bytes")]
    pub auth_body_bytes: usize,
}
impl Default for RequestLimitsFileConfig {
    fn default() -> Self {
        Self {
            proxy_body_bytes: None,
            image_edit_body_bytes: default_image_edit_body_bytes(),
            image_edit_file_bytes: default_image_edit_file_bytes(),
            image_edit_memory_bytes: default_image_edit_memory_bytes(),
            image_edit_spool_directory: default_image_edit_spool_directory(),
            console_body_bytes: default_console_body_bytes(),
            auth_body_bytes: default_auth_body_bytes(),
        }
    }
}

#[derive(Clone, Debug)]
pub struct RequestLimitsConfig {
    pub proxy_body_bytes: usize,
    pub image_edit_body_bytes: usize,
    pub image_edit_file_bytes: usize,
    pub image_edit_memory_bytes: usize,
    pub image_edit_spool_directory: PathBuf,
    pub console_body_bytes: usize,
    pub auth_body_bytes: usize,
}
impl RequestLimitsConfig {
    pub(super) fn resolve(file: RequestLimitsFileConfig) -> Result<Self, ConfigError> {
        let proxy_body_bytes = file
            .proxy_body_bytes
            .unwrap_or_else(default_proxy_body_bytes);
        if proxy_body_bytes == 0
            || file.image_edit_body_bytes == 0
            || file.image_edit_file_bytes == 0
            || file.image_edit_memory_bytes == 0
            || file.console_body_bytes == 0
            || file.auth_body_bytes == 0
            || file.image_edit_spool_directory.as_os_str().is_empty()
        {
            return Err(ConfigError::Compile(
                "request body limits must be greater than zero and the Images edit spool directory must be nonempty"
                    .into(),
            ));
        }
        if file.image_edit_memory_bytes > file.image_edit_body_bytes {
            return Err(ConfigError::Compile(
                "image_edit_memory_bytes must not exceed image_edit_body_bytes".into(),
            ));
        }
        if file.image_edit_file_bytes > file.image_edit_body_bytes {
            return Err(ConfigError::Compile(
                "image_edit_file_bytes must not exceed image_edit_body_bytes".into(),
            ));
        }
        Ok(Self {
            proxy_body_bytes,
            image_edit_body_bytes: file.image_edit_body_bytes,
            image_edit_file_bytes: file.image_edit_file_bytes,
            image_edit_memory_bytes: file.image_edit_memory_bytes,
            image_edit_spool_directory: file.image_edit_spool_directory,
            console_body_bytes: file.console_body_bytes,
            auth_body_bytes: file.auth_body_bytes,
        })
    }
}

/// The separate browser/control-plane listener. It is deliberately named
/// Console rather than Admin: administrator is a user role, not an API type.
#[derive(Default, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ConsoleFileConfig {
    #[serde(default)]
    pub enabled: bool,
    pub host: Option<String>,
    pub port: Option<u16>,
    #[serde(default)]
    pub allowed_origins: Vec<String>,
    /// Serves the embedded Console web UI from this listener. Requires the
    /// `embedded-console-ui` cargo feature and a populated `web/console/dist`.
    #[serde(default)]
    pub ui_enabled: bool,
}

/// File-only JWT setup. Private key material remains in a separate protected
/// file, never in TOML.
#[derive(Default, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct AuthFileConfig {
    pub issuer: Option<String>,
    pub audience: Option<String>,
    pub access_token_ttl_seconds: Option<u64>,
    pub refresh_token_ttl_seconds: Option<u64>,
    pub key_id: Option<String>,
    pub signing_key_path: Option<PathBuf>,
    pub verification_key_path: Option<PathBuf>,
}

#[derive(Clone, Debug)]
pub struct ConsoleListenerConfig {
    pub address: SocketAddr,
    pub allowed_origins: Vec<String>,
    pub auth: AuthConfig,
    pub ui_enabled: bool,
}

#[derive(Clone, Debug)]
pub struct AuthConfig {
    pub issuer: String,
    pub audience: String,
    pub access_token_ttl_seconds: u64,
    pub refresh_token_ttl_seconds: u64,
    pub key_id: String,
    pub signing_key_path: PathBuf,
    pub verification_key_path: PathBuf,
}

pub(super) const fn default_shutdown_grace_period_seconds() -> u64 {
    60
}
pub(super) const fn default_proxy_body_bytes() -> usize {
    1_048_576
}
pub(super) const fn default_image_edit_body_bytes() -> usize {
    64 * 1_024 * 1_024
}
pub(super) const fn default_image_edit_file_bytes() -> usize {
    50 * 1_024 * 1_024
}
pub(super) const fn default_image_edit_memory_bytes() -> usize {
    1_048_576
}
pub(super) fn default_image_edit_spool_directory() -> PathBuf {
    PathBuf::from("./data/image-edit-spool")
}
pub(super) const fn default_console_body_bytes() -> usize {
    262_144
}
pub(super) const fn default_auth_body_bytes() -> usize {
    16_384
}
pub(super) const fn default_request_log_queue_capacity() -> usize {
    1_024
}
pub(super) const fn default_request_log_database_max_connections() -> u32 {
    4
}
pub(super) const fn default_request_log_ingest_batch_size() -> usize {
    4_096
}
pub(super) const fn default_request_log_projection_batch_size() -> usize {
    2_048
}
pub(super) const fn default_request_log_settlement_batch_size() -> i64 {
    4_096
}
pub(super) const fn default_request_log_settlement_interval_milliseconds() -> u64 {
    500
}
pub(super) fn default_request_log_spool_directory() -> PathBuf {
    PathBuf::from("./data/request-log-spool")
}
pub(super) const fn default_request_log_spool_max_bytes() -> u64 {
    1_073_741_824
}
pub(super) const fn default_request_log_spool_min_free_bytes() -> u64 {
    67_108_864
}
pub(super) const fn default_request_log_spool_sync_interval_milliseconds() -> u64 {
    10
}
pub(super) const fn default_request_log_spool_compaction_threshold_bytes() -> u64 {
    256 * 1_024 * 1_024
}
pub(super) const fn default_request_log_metrics_interval_seconds() -> u64 {
    0
}
pub(super) const fn default_request_log_shutdown_drain_seconds() -> u64 {
    60
}
pub(super) const fn default_connection_failure_threshold() -> u32 {
    3
}
pub(super) const fn default_request_retry_enabled() -> bool {
    true
}
pub(super) const fn default_images_response_header_timeout_seconds() -> u64 {
    DEFAULT_IMAGES_RESPONSE_HEADER_TIMEOUT_SECONDS
}
pub(super) const fn default_standalone_web_search_response_header_timeout_seconds() -> u64 {
    DEFAULT_STANDALONE_WEB_SEARCH_RESPONSE_HEADER_TIMEOUT_SECONDS
}
pub(super) const fn default_request_retry_max_retries() -> u32 {
    1
}
pub(super) const fn default_passive_health_cooldown_seconds() -> u64 {
    30
}
pub(super) fn default_scheduled_testing_mode() -> String {
    "global".into()
}
pub(super) const fn default_scheduled_testing_auto_recover() -> bool {
    true
}
pub(super) const fn default_scheduled_testing_interval_minutes() -> u64 {
    5
}
pub(super) fn default_scheduled_testing_prompt() -> String {
    "reply '1'".into()
}
pub(super) const fn default_session_affinity_max_entries() -> usize {
    100_000
}
pub(super) const fn default_session_affinity_ttl_seconds() -> u64 {
    3_600
}
pub(super) fn default_models_dev_api_url() -> String {
    "https://models.dev/api.json".into()
}
pub(super) const fn default_models_sync_timeout_seconds() -> u64 {
    15
}
pub(super) const fn default_models_sync_max_response_bytes() -> usize {
    10 * 1_024 * 1_024
}
pub(super) const fn default_models_sync_max_metadata_bytes() -> usize {
    64 * 1_024
}
pub(super) const fn default_models_sync_max_selections() -> usize {
    100
}
pub(super) const fn default_diagnostics_queue_capacity() -> usize {
    512
}
pub(super) const fn default_diagnostics_retention_days() -> u32 {
    7
}
pub(super) const fn default_diagnostics_max_total_bytes() -> u64 {
    4_294_967_296
}

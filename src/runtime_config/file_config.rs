use super::*;

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub struct AppConfig {
    #[serde(default)]
    pub plugins: PluginsConfig,
    pub server: ServerConfig,
    pub database: DatabaseConfig,
    pub runtime_config: RuntimeConfigSettings,
    #[serde(default)]
    pub request_logging: RequestLoggingConfig,
    #[serde(default)]
    pub request_limits: RequestLimitsConfig,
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
                .and_then(|span| contents[..span.start].matches('\n').count().checked_add(1)),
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
        self.request_limits.validate()?;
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
        if self
            .diagnostics
            .directory
            .as_ref()
            .is_some_and(|dir| dir.as_os_str().is_empty())
            || self.diagnostics.queue_capacity == 0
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
            runtime_config: self.runtime_config,
            request_logging: self.request_logging,
            request_limits: self.request_limits,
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
    pub runtime_config: RuntimeConfigSettings,
    pub request_logging: RequestLoggingConfig,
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
    #[serde(default = "default_diagnostics_max_total_bytes")]
    pub max_total_bytes: u64,
}

impl Default for DiagnosticsFileConfig {
    fn default() -> Self {
        Self {
            directory: None,
            queue_capacity: default_diagnostics_queue_capacity(),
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

#[derive(Clone, Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct RequestLimitsConfig {
    #[serde(default = "default_image_edit_memory_bytes")]
    pub image_edit_memory_bytes: usize,
    #[serde(default = "default_image_edit_spool_directory")]
    pub image_edit_spool_directory: PathBuf,
    #[serde(default = "default_console_body_bytes")]
    pub console_body_bytes: usize,
    #[serde(default = "default_auth_body_bytes")]
    pub auth_body_bytes: usize,
}
impl Default for RequestLimitsConfig {
    fn default() -> Self {
        Self {
            image_edit_memory_bytes: default_image_edit_memory_bytes(),
            image_edit_spool_directory: default_image_edit_spool_directory(),
            console_body_bytes: default_console_body_bytes(),
            auth_body_bytes: default_auth_body_bytes(),
        }
    }
}

impl RequestLimitsConfig {
    pub(super) fn validate(&self) -> Result<(), ConfigError> {
        if self.image_edit_memory_bytes == 0
            || self.console_body_bytes == 0
            || self.auth_body_bytes == 0
            || self.image_edit_spool_directory.as_os_str().is_empty()
        {
            return Err(ConfigError::Compile(
                "request body limits must be greater than zero and the Images edit spool directory must be nonempty"
                    .into(),
            ));
        }
        Ok(())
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
pub(super) const fn default_diagnostics_queue_capacity() -> usize {
    512
}
pub(super) const fn default_diagnostics_max_total_bytes() -> u64 {
    4_294_967_296
}

use super::*;

/// Singleton row that supplies database-backed process-wide runtime settings.
pub const FORWARDING_SETTINGS_KEY: &str = "forwarding_policy";
pub const SYSTEM_PROBE_USER_ID: Uuid = Uuid::from_u128(0x2c2e_3fd5_07e6_4c44_b5c7_cfe4_7bda_2b10);
pub const SYSTEM_PROBE_API_KEY_ID: Uuid =
    Uuid::from_u128(0x729d_37d8_2ad3_44ef_9e65_bf7e_410b_0f2f);
pub const DEFAULT_USER_GROUP_ID: Uuid = Uuid::from_u128(0x101);
pub const DEFAULT_ADMIN_GROUP_ID: Uuid = Uuid::from_u128(0x102);
pub(crate) const SYSTEM_PROBE_DISPLAY_NAME: &str = "ai-gateway-system-scheduled-tests-2c2e3fd5";
pub(crate) const SYSTEM_PROBE_API_KEY_NAME: &str = "system-scheduled-tests";
pub(super) const SPEND_LEADERBOARD_REFRESH_LOCK: i64 = 0x5350_454E_445F_4C42;

pub(super) fn forwarding_settings_object_id() -> Uuid {
    Uuid::from_u128(0x6ed3_d02b_bda1_4d85_85b9_3f9d_7362_5001)
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct SystemProbeIdentity {
    pub user_id: Uuid,
    pub api_key_id: Uuid,
}

#[derive(Debug, Default)]
pub struct ControlPlaneRecords {
    pub api_keys: Vec<ApiKeyRecord>,
    pub models: Vec<ModelRecord>,
    pub model_rules: Vec<ModelRuleRecord>,
    pub groups: Vec<ChannelGroupRecord>,
    pub channels: Vec<ChannelRecord>,
    pub proxies: Vec<ProxyRecord>,
    pub templates: Vec<ConfigTemplateRecord>,
}

/// Coherent database input for one complete runtime snapshot.
#[derive(Debug)]
pub struct RuntimeConfigRecords {
    pub control_plane: ControlPlaneRecords,
    pub system_settings: SystemSettingsRecord,
    pub plugin_records: crate::persistence::PluginRuntimeRecords,
}

#[derive(Debug, FromRow)]
pub struct SystemSettingsRecord {
    pub setting_key: String,
    pub value: Value,
    pub updated_at: DateTime<Utc>,
}

/// JSON value persisted under [`FORWARDING_SETTINGS_KEY`].
#[derive(Clone, Debug, Deserialize, Serialize)]
pub struct SystemSettingsInput {
    /// User-facing HTTP(S) base URLs for the OpenAI-compatible data plane.
    #[serde(default)]
    pub api_hosts: Vec<String>,
    pub upstream: SystemUpstreamSettingsInput,
    #[serde(default)]
    pub request_retry: SystemRequestRetrySettingsInput,
    pub passive_health: SystemPassiveHealthSettingsInput,
    #[serde(default)]
    pub automatic_disable: SystemAutomaticDisableSettingsInput,
    #[serde(default)]
    pub scheduled_testing: SystemScheduledTestingSettingsInput,
    pub session_affinity: SystemSessionAffinitySettingsInput,
    #[serde(default)]
    pub websocket: SystemWebSocketSettingsInput,
    #[serde(default)]
    pub diagnostics: SystemDiagnosticsSettingsInput,
}

#[derive(Clone, Debug, Deserialize, Serialize)]
pub struct SystemDiagnosticsSettingsInput {
    #[serde(default = "default_diagnostics_capture_anomalies")]
    pub capture_anomalies: bool,
    #[serde(default)]
    pub capture_upstream_response: bool,
    #[serde(default = "default_diagnostics_skip_image_operations")]
    pub skip_image_operations: bool,
    #[serde(default = "default_diagnostics_max_response_body_bytes")]
    pub max_response_body_bytes: usize,
    #[serde(default = "default_diagnostics_stream_tail_bytes")]
    pub stream_tail_bytes: usize,
}

impl Default for SystemDiagnosticsSettingsInput {
    fn default() -> Self {
        Self {
            capture_anomalies: default_diagnostics_capture_anomalies(),
            capture_upstream_response: false,
            skip_image_operations: default_diagnostics_skip_image_operations(),
            max_response_body_bytes: default_diagnostics_max_response_body_bytes(),
            stream_tail_bytes: default_diagnostics_stream_tail_bytes(),
        }
    }
}

#[derive(Clone, Debug, Deserialize, Serialize)]
pub struct SystemUpstreamSettingsInput {
    pub connect_timeout_seconds: u64,
    pub response_header_timeout_seconds: u64,
    #[serde(default = "default_images_response_header_timeout_seconds")]
    pub images_response_header_timeout_seconds: u64,
    #[serde(default = "default_standalone_web_search_response_header_timeout_seconds")]
    pub standalone_web_search_response_header_timeout_seconds: u64,
    pub stream_idle_timeout_seconds: u64,
}

#[derive(Clone, Debug, Deserialize, Serialize)]
pub struct SystemRequestRetrySettingsInput {
    #[serde(default = "default_request_retry_enabled")]
    pub enabled: bool,
    #[serde(default = "default_request_retry_max_retries")]
    pub max_retries: u32,
    #[serde(default)]
    pub retryable_status_codes: Vec<u16>,
}

impl Default for SystemRequestRetrySettingsInput {
    fn default() -> Self {
        Self {
            enabled: default_request_retry_enabled(),
            max_retries: default_request_retry_max_retries(),
            retryable_status_codes: Vec::new(),
        }
    }
}

#[derive(Clone, Debug, Deserialize, Serialize)]
pub struct SystemPassiveHealthSettingsInput {
    pub connection_failure_threshold: u32,
    pub cooldown_seconds: u64,
}

#[derive(Clone, Debug, Default, Deserialize, Serialize)]
pub struct SystemAutomaticDisableSettingsInput {
    #[serde(default)]
    pub enabled: bool,
    #[serde(default)]
    pub error_status_codes: Vec<u16>,
    #[serde(default)]
    pub error_message_keywords: Vec<String>,
}

#[derive(Clone, Debug, Deserialize, Serialize)]
pub struct SystemScheduledTestingSettingsInput {
    #[serde(default = "default_scheduled_testing_mode")]
    pub mode: String,
    #[serde(default = "default_scheduled_testing_auto_recover")]
    pub auto_recover: bool,
    #[serde(default = "default_scheduled_testing_interval_minutes")]
    pub interval_minutes: u64,
    #[serde(default = "default_scheduled_testing_prompt")]
    pub prompt: String,
}

impl Default for SystemScheduledTestingSettingsInput {
    fn default() -> Self {
        Self {
            mode: default_scheduled_testing_mode(),
            auto_recover: default_scheduled_testing_auto_recover(),
            interval_minutes: default_scheduled_testing_interval_minutes(),
            prompt: default_scheduled_testing_prompt(),
        }
    }
}

#[derive(Clone, Debug, Deserialize, Serialize)]
pub struct SystemSessionAffinitySettingsInput {
    pub enabled: bool,
    pub max_entries: usize,
    pub default_ttl_seconds: u64,
    pub rules: Vec<SystemSessionAffinityRuleInput>,
}

impl Default for SystemSessionAffinitySettingsInput {
    fn default() -> Self {
        Self {
            enabled: false,
            max_entries: 100_000,
            default_ttl_seconds: 3_600,
            rules: Vec::new(),
        }
    }
}

#[derive(Clone, Debug, Deserialize, Serialize)]
pub struct SystemWebSocketSettingsInput {
    #[serde(default)]
    pub enabled: bool,
    #[serde(default = "default_websocket_max_idle_connections")]
    pub max_idle_connections: usize,
    #[serde(default = "default_websocket_idle_timeout_seconds")]
    pub idle_timeout_seconds: u64,
    #[serde(default = "default_websocket_max_connection_age_seconds")]
    pub max_connection_age_seconds: u64,
}

impl Default for SystemWebSocketSettingsInput {
    fn default() -> Self {
        Self {
            enabled: false,
            max_idle_connections: default_websocket_max_idle_connections(),
            idle_timeout_seconds: default_websocket_idle_timeout_seconds(),
            max_connection_age_seconds: default_websocket_max_connection_age_seconds(),
        }
    }
}

#[derive(Clone, Debug, Deserialize, Serialize)]
pub struct SystemSessionAffinityRuleInput {
    pub name: String,
    pub enabled: bool,
    pub api_formats: Vec<String>,
    pub model_regex: Vec<String>,
    pub key_sources: Vec<SystemSessionAffinityKeySourceInput>,
    pub value_regex: Option<String>,
    pub ttl_seconds: Option<u64>,
}

#[derive(Clone, Debug, Deserialize, Serialize)]
#[serde(tag = "type", rename_all = "snake_case")]
pub enum SystemSessionAffinityKeySourceInput {
    RequestHeader { name: String },
    JsonPointer { pointer: String },
}

pub(super) fn default_scheduled_testing_mode() -> String {
    "global".into()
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

pub(super) const fn default_scheduled_testing_auto_recover() -> bool {
    true
}

pub(super) const fn default_scheduled_testing_interval_minutes() -> u64 {
    5
}

pub(super) fn default_scheduled_testing_prompt() -> String {
    "reply '1'".into()
}

pub(super) const fn default_websocket_max_idle_connections() -> usize {
    128
}

pub(super) const fn default_websocket_idle_timeout_seconds() -> u64 {
    5 * 60
}

pub(super) const fn default_websocket_max_connection_age_seconds() -> u64 {
    55 * 60
}

pub(super) const fn default_diagnostics_capture_anomalies() -> bool {
    true
}

pub(super) const fn default_diagnostics_skip_image_operations() -> bool {
    true
}

pub(super) const fn default_diagnostics_max_response_body_bytes() -> usize {
    4 * 1_024 * 1_024
}

pub(super) const fn default_diagnostics_stream_tail_bytes() -> usize {
    64 * 1_024
}

#[derive(Clone, Debug, Serialize)]
pub struct SystemSettingsView {
    #[serde(flatten)]
    pub settings: SystemSettingsInput,
    pub updated_at: DateTime<Utc>,
}

#[derive(Clone, Serialize)]
pub struct ApiHostsView {
    pub api_hosts: Vec<String>,
}

#[derive(Clone, Debug, Serialize, FromRow)]
pub struct UserSettingsView {
    pub websocket_enabled: bool,
    pub updated_at: DateTime<Utc>,
}

#[derive(Clone, Copy, Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct UserSettingsInput {
    pub websocket_enabled: bool,
}

#[derive(Deserialize, FromRow)]
pub struct ApiKeyRecord {
    pub id: Uuid,
    pub user_id: Uuid,
    pub user_status: String,
    pub user_websocket_enabled: bool,
    pub user_filter_fast_mode: bool,
    pub secret_value: String,
    pub status: String,
    pub expires_at: Option<DateTime<Utc>>,
    pub permissions: Vec<String>,
    pub allowed_group_ids: Vec<Uuid>,
    pub allowed_channel_ids: Vec<Uuid>,
    pub requests_per_minute: Option<i32>,
    pub max_concurrent_requests: Option<i32>,
    pub quota_limit_amount: Option<rust_decimal::Decimal>,
    pub quota_used_amount: rust_decimal::Decimal,
}
impl fmt::Debug for ApiKeyRecord {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("ApiKeyRecord")
            .field("id", &self.id)
            .field("user_id", &self.user_id)
            .field("user_status", &self.user_status)
            .field("user_websocket_enabled", &self.user_websocket_enabled)
            .field("user_filter_fast_mode", &self.user_filter_fast_mode)
            .field("secret_value", &"REDACTED")
            .field("status", &self.status)
            .field("expires_at", &self.expires_at)
            .field("permissions", &self.permissions)
            .field("allowed_group_ids", &self.allowed_group_ids)
            .field("allowed_channel_ids", &self.allowed_channel_ids)
            .field("requests_per_minute", &self.requests_per_minute)
            .field("max_concurrent_requests", &self.max_concurrent_requests)
            .field("quota_limit_amount", &self.quota_limit_amount)
            .field("quota_used_amount", &self.quota_used_amount)
            .finish()
    }
}
#[derive(Clone, Debug, Deserialize, FromRow)]
pub struct ModelRecord {
    pub id: Uuid,
    pub source_model_id: String,
    #[serde(default)]
    pub display_name: String,
    pub currency: String,
    pub price_unit_tokens: i64,
    pub price_effective_at: DateTime<Utc>,
    pub input_unit_price: rust_decimal::Decimal,
    pub cached_input_unit_price: rust_decimal::Decimal,
    pub cache_write_unit_price: rust_decimal::Decimal,
    pub output_unit_price: rust_decimal::Decimal,
    pub advanced_billing: Value,
}
#[derive(Clone, Debug, Deserialize, Serialize)]
pub struct ModelRuleRouteCandidate {
    pub channel_id: Uuid,
    pub upstream_model: String,
    pub weight: i32,
}

#[derive(Clone, Debug, Deserialize, Serialize)]
pub struct ModelRuleRoutingTier {
    pub priority: i32,
    pub selection_strategy: String,
    pub candidates: Vec<ModelRuleRouteCandidate>,
}

#[derive(Clone, Debug)]
pub struct ModelRuleRecord {
    pub id: Uuid,
    pub client_model: String,
    pub api_format: String,
    pub api_operation: ApiOperation,
    pub model_id: Uuid,
    pub model_enabled: bool,
    pub model_currency: String,
    pub price_unit_tokens: i64,
    pub price_effective_at: DateTime<Utc>,
    pub input_unit_price: rust_decimal::Decimal,
    pub cached_input_unit_price: rust_decimal::Decimal,
    pub cache_write_unit_price: rust_decimal::Decimal,
    pub output_unit_price: rust_decimal::Decimal,
    pub advanced_billing: Value,
    pub routing_tiers: Vec<ModelRuleRoutingTier>,
    pub enabled: bool,
}

#[derive(Clone, Debug)]
pub struct ChannelGroupRecord {
    pub id: Uuid,
    pub name: String,
    pub enabled: bool,
}

/// A logical channel's routing capability for exactly one operation.
#[derive(Clone)]
pub struct ChannelRecord {
    pub id: Uuid,
    pub channel_group_id: Uuid,
    pub logical_channel_id: Uuid,
    pub access_id: Uuid,
    pub api_operation: ApiOperation,
    pub connector_kind: crate::domain::ConnectorKind,
    pub request_compression: crate::domain::RequestCompression,
    pub access_revision: Uuid,
    pub capability_revision: Uuid,
    pub name: String,
    pub base_url: String,
    pub enabled: bool,
    pub auto_disabled: bool,
    pub auto_disable_allowed: bool,
    pub billing_multiplier: rust_decimal::Decimal,
    pub proxy_id: Option<Uuid>,
    pub config_template_id: Option<Uuid>,
    pub override_document: Value,
    pub connect_timeout_ms: Option<i32>,
    pub response_header_timeout_ms: Option<i32>,
    pub stream_idle_timeout_ms: Option<i32>,
    pub upstream_auth_kind: String,
    pub upstream_auth_header_name: Option<String>,
    pub upstream_api_key: Option<String>,
    pub available_models: Vec<String>,
    pub test_model: Option<String>,
    pub test_pricing_model_id: Option<Uuid>,
    pub credential: Option<crate::persistence::CredentialIdentity>,
    pub credential_binding_revision: Uuid,
}
impl fmt::Debug for ChannelRecord {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("ChannelRecord")
            .field("id", &self.id)
            .field("channel_group_id", &self.channel_group_id)
            .field("logical_channel_id", &self.logical_channel_id)
            .field("access_id", &self.access_id)
            .field("api_operation", &self.api_operation)
            .field("connector_kind", &self.connector_kind)
            .field("request_compression", &self.request_compression)
            .field("access_revision", &self.access_revision)
            .field("capability_revision", &self.capability_revision)
            .field("name", &self.name)
            .field("base_url", &self.base_url)
            .field("enabled", &self.enabled)
            .field("auto_disabled", &self.auto_disabled)
            .field("auto_disable_allowed", &self.auto_disable_allowed)
            .field("billing_multiplier", &self.billing_multiplier)
            .field("proxy_id", &self.proxy_id)
            .field("config_template_id", &self.config_template_id)
            .field("override_document", &"REDACTED")
            .field("connect_timeout_ms", &self.connect_timeout_ms)
            .field(
                "response_header_timeout_ms",
                &self.response_header_timeout_ms,
            )
            .field("stream_idle_timeout_ms", &self.stream_idle_timeout_ms)
            .field("upstream_auth_kind", &self.upstream_auth_kind)
            .field("upstream_auth_header_name", &self.upstream_auth_header_name)
            .field("upstream_api_key", &"REDACTED")
            .field("available_models", &self.available_models)
            .field("test_model", &self.test_model)
            .finish()
    }
}

#[derive(Deserialize, FromRow)]
pub struct ProxyRecord {
    pub id: Uuid,
    pub name: String,
    pub proxy_url: String,
    pub username: Option<String>,
    pub password: Option<String>,
    pub no_proxy_hosts: Vec<String>,
    pub enabled: bool,
}
impl fmt::Debug for ProxyRecord {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("ProxyRecord")
            .field("id", &self.id)
            .field("name", &self.name)
            .field("proxy_url", &"REDACTED")
            .field("username", &"REDACTED")
            .field("password", &"REDACTED")
            .field("no_proxy_hosts", &self.no_proxy_hosts)
            .field("enabled", &self.enabled)
            .finish()
    }
}

#[derive(Deserialize, FromRow)]
pub struct ConfigTemplateRecord {
    pub id: Uuid,
    pub name: String,
    pub description: Option<String>,
    pub document: Value,
    pub enabled: bool,
}
impl fmt::Debug for ConfigTemplateRecord {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("ConfigTemplateRecord")
            .field("id", &self.id)
            .field("name", &self.name)
            .field("description", &self.description)
            .field("document", &"REDACTED")
            .field("enabled", &self.enabled)
            .finish()
    }
}

#[derive(Clone)]
pub(in crate::persistence) struct PostgresControlPlaneRepository {
    pub(crate) pool: PgPool,
}

/// Explicit, typed management inputs. HTTP owns request decoding; this module
/// owns only fixed SQL statements for these supported resources.
#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ApiKeyCreate {
    pub user_id: Uuid,
    pub name: String,
    pub permissions: Vec<String>,
    pub allowed_group_ids: Vec<Uuid>,
    pub allowed_channel_ids: Vec<Uuid>,
    pub expires_at: Option<DateTime<Utc>>,
    pub requests_per_minute: Option<i32>,
    pub max_concurrent_requests: Option<i32>,
    pub quota_limit_amount: Option<rust_decimal::Decimal>,
}
#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ApiKeyUpdate {
    pub name: String,
    pub status: String,
    pub permissions: Vec<String>,
    pub allowed_group_ids: Vec<Uuid>,
    pub allowed_channel_ids: Vec<Uuid>,
    pub expires_at: Option<DateTime<Utc>>,
    pub requests_per_minute: Option<i32>,
    pub max_concurrent_requests: Option<i32>,
    pub quota_limit_amount: Option<rust_decimal::Decimal>,
}

/// Administrator-owned bounds for the routing targets a user may choose.
#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ApiKeyPolicyInput {
    pub name: String,
    pub allowed_group_ids: Vec<Uuid>,
    pub allowed_channel_ids: Vec<Uuid>,
    pub enabled: bool,
}

#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct UserGroupInput {
    pub name: String,
    #[serde(default)]
    pub description: Option<String>,
    #[serde(default)]
    pub default_api_key_policy_id: Option<Uuid>,
    #[serde(default)]
    pub visible_codex_quota_group_ids: Vec<Uuid>,
    #[serde(default)]
    pub filter_fast_mode: bool,
}

#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct SelfApiKeyCreate {
    pub name: String,
    pub allowed_group_ids: Vec<Uuid>,
    pub allowed_channel_ids: Vec<Uuid>,
    #[serde(default)]
    pub expires_at: Option<DateTime<Utc>>,
    #[serde(default)]
    pub requests_per_minute: Option<i32>,
    #[serde(default)]
    pub max_concurrent_requests: Option<i32>,
    #[serde(default)]
    pub quota_limit_amount: Option<rust_decimal::Decimal>,
}

#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct SelfApiKeyUpdate {
    pub name: String,
    pub status: String,
    pub allowed_group_ids: Vec<Uuid>,
    pub allowed_channel_ids: Vec<Uuid>,
    #[serde(default)]
    pub expires_at: Option<DateTime<Utc>>,
    #[serde(default)]
    pub requests_per_minute: Option<i32>,
    #[serde(default)]
    pub max_concurrent_requests: Option<i32>,
    #[serde(default)]
    pub quota_limit_amount: Option<rust_decimal::Decimal>,
}
#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct UserInput {
    pub display_name: String,
    #[serde(default)]
    pub email: Option<String>,
    #[serde(default = "default_user_role")]
    pub role: String,
    pub status: String,
    pub balance_amount: rust_decimal::Decimal,
    #[serde(default)]
    pub user_group_id: Option<Uuid>,
    #[serde(default)]
    pub default_api_key_policy_id: Option<Uuid>,
}

/// Partial administrator update for a Console user.
///
/// Omitted fields preserve their current value. Nullable fields use a nested
/// option so an explicit JSON `null` can clear the value while omission leaves
/// it unchanged.
#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct UserUpdateInput {
    #[serde(default)]
    pub display_name: Option<String>,
    #[serde(default, deserialize_with = "deserialize_optional_string")]
    pub email: Option<Option<String>>,
    #[serde(default)]
    pub role: Option<String>,
    #[serde(default)]
    pub status: Option<String>,
    #[serde(default)]
    pub balance_amount: Option<rust_decimal::Decimal>,
    #[serde(default)]
    pub user_group_id: Option<Uuid>,
    #[serde(default, deserialize_with = "deserialize_optional_uuid")]
    pub default_api_key_policy_id: Option<Option<Uuid>>,
    #[serde(default)]
    pub websocket_enabled: Option<bool>,
}

impl UserUpdateInput {
    pub(crate) fn is_empty(&self) -> bool {
        self.display_name.is_none()
            && self.email.is_none()
            && self.role.is_none()
            && self.status.is_none()
            && self.balance_amount.is_none()
            && self.user_group_id.is_none()
            && self.default_api_key_policy_id.is_none()
            && self.websocket_enabled.is_none()
    }
}

#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct UserBatchUpdateInput {
    pub items: Vec<UserBatchUpdateTarget>,
    pub changes: UserBatchChanges,
}

#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct UserBatchUpdateTarget {
    pub id: Uuid,
    pub updated_at: DateTime<Utc>,
}

#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct UserBalanceBatchChange {
    pub operation: String,
    pub amount: rust_decimal::Decimal,
}

#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct UserBatchChanges {
    #[serde(default)]
    pub status: Option<String>,
    #[serde(default)]
    pub balance: Option<UserBalanceBatchChange>,
    #[serde(default)]
    pub user_group_id: Option<Uuid>,
    #[serde(default, deserialize_with = "deserialize_optional_uuid")]
    pub default_api_key_policy_id: Option<Option<Uuid>>,
}

impl UserBatchChanges {
    pub(crate) fn is_empty(&self) -> bool {
        self.status.is_none()
            && self.balance.is_none()
            && self.user_group_id.is_none()
            && self.default_api_key_policy_id.is_none()
    }
}

pub(super) fn default_user_role() -> String {
    "user".into()
}
#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ModelInput {
    pub source_model_id: String,
    pub display_name: String,
    #[serde(default)]
    pub provider_name: Option<String>,
    pub enabled: bool,
    pub price_unit_tokens: i64,
    pub input_unit_price: rust_decimal::Decimal,
    pub cached_input_unit_price: rust_decimal::Decimal,
    pub cache_write_unit_price: rust_decimal::Decimal,
    pub output_unit_price: rust_decimal::Decimal,
    pub price_effective_at: DateTime<Utc>,
    /// Create defaults to no advanced billing; omission during an update
    /// preserves the model's existing policy.
    #[serde(default)]
    pub advanced_billing: Option<crate::domain::AdvancedBilling>,
    /// Create defaults to `{}`; omission during an update preserves the
    /// opaque source document which ordinary reads deliberately do not expose.
    #[serde(default)]
    pub source_payload: Option<Value>,
}
pub type ModelSourceVersions = BTreeMap<String, (Uuid, DateTime<Utc>)>;

#[derive(Clone)]
pub struct SyncedModelInput {
    pub model: ModelsDevModel,
    pub preview_token: String,
}

impl SyncedModelInput {
    pub(crate) fn into_reviewed_model(
        self,
        local: Option<(Uuid, DateTime<Utc>)>,
    ) -> Result<ModelsDevModel, RepositoryError> {
        if self.model.preview_token(local) != self.preview_token {
            return Err(RepositoryError::Conflict);
        }
        Ok(self.model)
    }
}
#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ChannelBatchUpdateInput {
    pub items: Vec<ChannelBatchUpdateTarget>,
    pub changes: ChannelBatchChanges,
}
impl ChannelBatchUpdateInput {
    pub(crate) fn validate(&self) -> Result<(), RepositoryError> {
        let changes = &self.changes;
        let mut ids = HashSet::new();
        if !(1..=100).contains(&self.items.len())
            || self.items.iter().any(|item| !ids.insert(item.id))
            || (!changes.has_scalar_changes() && changes.append_model.is_none())
            || changes
                .billing_multiplier
                .is_some_and(|m| m.is_sign_negative())
            || changes
                .append_model
                .as_ref()
                .is_some_and(|model| model.trim().is_empty() || model.chars().count() > 300)
        {
            return Err(RepositoryError::Validation);
        }
        Ok(())
    }
}
#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ChannelBatchUpdateTarget {
    pub id: Uuid,
    pub updated_at: DateTime<Utc>,
}
#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ChannelBatchChanges {
    #[serde(default)]
    pub enabled: Option<bool>,
    #[serde(default)]
    pub auto_disable_allowed: Option<bool>,
    #[serde(default)]
    pub billing_multiplier: Option<rust_decimal::Decimal>,
    #[serde(default, deserialize_with = "deserialize_present_model")]
    pub append_model: Option<String>,
}
pub(super) fn deserialize_present_model<'de, D: serde::Deserializer<'de>>(
    deserializer: D,
) -> Result<Option<String>, D::Error> {
    String::deserialize(deserializer).map(Some)
}
impl ChannelBatchChanges {
    pub(crate) fn has_scalar_changes(&self) -> bool {
        self.enabled.is_some()
            || self.auto_disable_allowed.is_some()
            || self.billing_multiplier.is_some()
    }

    pub(crate) fn model_to_append(&self, before: &Value) -> Option<&str> {
        self.append_model.as_deref().filter(|model| {
            !before["available_models"]
                .as_array()
                .is_some_and(|models| models.iter().any(|entry| entry.as_str() == Some(*model)))
        })
    }
}
#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ModelRuleCreateInput {
    pub model_id: Uuid,
}
#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ProxyCreateInput {
    pub name: String,
    pub proxy_url: String,
    #[serde(default)]
    pub username: Option<String>,
    #[serde(default)]
    pub password: Option<String>,
    #[serde(default)]
    pub no_proxy_hosts: Vec<String>,
    pub enabled: bool,
}
#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ProxyInput {
    pub name: String,
    pub proxy_url: String,
    /// Absent keeps the current credential component; null explicitly clears it.
    #[serde(default, deserialize_with = "deserialize_optional_string")]
    pub username: Option<Option<String>>,
    /// Absent keeps the current credential component; null explicitly clears it.
    #[serde(default, deserialize_with = "deserialize_optional_string")]
    pub password: Option<Option<String>>,
    #[serde(default)]
    pub no_proxy_hosts: Vec<String>,
    pub enabled: bool,
}
#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ConfigTemplateCreateInput {
    pub name: String,
    #[serde(default)]
    pub description: Option<String>,
    pub document: Value,
    pub enabled: bool,
}
#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ConfigTemplateInput {
    pub name: String,
    #[serde(default)]
    pub description: Option<String>,
    /// Omission preserves the stored document; a present value replaces it.
    #[serde(default, deserialize_with = "deserialize_optional_document")]
    pub document: Option<Value>,
    pub enabled: bool,
}
pub(super) fn empty_object() -> Value {
    json!({})
}
pub(super) fn deserialize_optional_string<'de, D>(
    deserializer: D,
) -> Result<Option<Option<String>>, D::Error>
where
    D: serde::Deserializer<'de>,
{
    Option::<String>::deserialize(deserializer).map(Some)
}
pub(super) fn deserialize_optional_uuid<'de, D>(
    deserializer: D,
) -> Result<Option<Option<Uuid>>, D::Error>
where
    D: serde::Deserializer<'de>,
{
    Option::<Uuid>::deserialize(deserializer).map(Some)
}
pub(super) fn deserialize_optional_document<'de, D>(
    deserializer: D,
) -> Result<Option<Value>, D::Error>
where
    D: serde::Deserializer<'de>,
{
    Value::deserialize(deserializer).map(Some)
}
pub(crate) struct ConfigTemplateMutationInput {
    pub(crate) name: String,
    pub(crate) description: Option<String>,
    pub(crate) document: Option<Value>,
    pub(crate) enabled: bool,
}
impl From<ConfigTemplateCreateInput> for ConfigTemplateMutationInput {
    fn from(value: ConfigTemplateCreateInput) -> Self {
        Self {
            name: value.name,
            description: value.description,
            document: Some(value.document),
            enabled: value.enabled,
        }
    }
}
impl From<ConfigTemplateInput> for ConfigTemplateMutationInput {
    fn from(value: ConfigTemplateInput) -> Self {
        Self {
            name: value.name,
            description: value.description,
            document: value.document,
            enabled: value.enabled,
        }
    }
}

pub enum ControlPlaneMutation {
    RegisterPluginArtifact(crate::persistence::PluginArtifactInput),
    SavePlugin {
        plugin_id: String,
        input: crate::persistence::PluginSaveInput,
        expected_revision: i64,
    },
    DeletePluginArtifact {
        plugin_id: String,
        digest: String,
        expected_revision: i64,
    },
    CreateUpstreamAccess(crate::persistence::UpstreamAccessInput),
    UpdateUpstreamAccess {
        id: Uuid,
        input: crate::persistence::UpstreamAccessInput,
        expected_updated_at: DateTime<Utc>,
    },
    SaveOperationRule {
        id: Uuid,
        input: crate::persistence::OperationRuleInput,
        expected_updated_at: Option<DateTime<Utc>>,
    },
    SaveRoutingGroup {
        id: Uuid,
        input: crate::persistence::RoutingGroupInput,
        expected: Option<DateTime<Utc>>,
    },
    SaveLogicalChannel {
        id: Uuid,
        input: crate::persistence::LogicalChannelInput,
        expected: Option<DateTime<Utc>>,
    },
    SaveChannelCapability {
        id: Uuid,
        input: crate::persistence::ChannelCapabilityInput,
        expected: Option<DateTime<Utc>>,
    },
    DeleteRoutingGroup {
        id: Uuid,
        expected: DateTime<Utc>,
    },
    DeleteLogicalChannel {
        id: Uuid,
        expected: DateTime<Utc>,
    },
    DeleteChannelCapability {
        id: Uuid,
        expected: DateTime<Utc>,
    },
    CreateUpstreamCredential(crate::persistence::UpstreamCredentialInput),
    UpdateUpstreamCredential {
        id: Uuid,
        input: crate::persistence::UpstreamCredentialInput,
        expected_updated_at: DateTime<Utc>,
    },
    DeleteUpstreamCredential {
        id: Uuid,
        expected_updated_at: DateTime<Utc>,
    },
    CreateUser(UserInput),
    UpdateUser {
        id: Uuid,
        input: UserUpdateInput,
        expected_updated_at: DateTime<Utc>,
    },
    DeleteUser {
        id: Uuid,
        deleted_by: Uuid,
        expected_updated_at: DateTime<Utc>,
    },
    CreateUserGroup(UserGroupInput),
    UpdateUserGroup {
        id: Uuid,
        input: UserGroupInput,
        expected_updated_at: DateTime<Utc>,
    },
    DeleteUserGroup {
        id: Uuid,
        deleted_by: Uuid,
        expected_updated_at: DateTime<Utc>,
    },
    CreateModel(ModelInput),
    UpdateModel {
        id: Uuid,
        input: ModelInput,
        expected_updated_at: DateTime<Utc>,
    },
    DeleteModel {
        id: Uuid,
        deleted_by: Uuid,
        expected_updated_at: DateTime<Utc>,
    },
    CreateApiKey(ApiKeyCreate),
    CreateApiKeyPolicy(ApiKeyPolicyInput),
    UpdateApiKeyPolicy {
        id: Uuid,
        input: ApiKeyPolicyInput,
        expected_updated_at: DateTime<Utc>,
    },
    UpdateApiKey {
        id: Uuid,
        input: ApiKeyUpdate,
        expected_updated_at: DateTime<Utc>,
    },
    DeleteApiKey {
        id: Uuid,
        deleted_by: Uuid,
        expected_updated_at: DateTime<Utc>,
    },
    RevokeApiKey {
        id: Uuid,
        reason: String,
    },
    RecoverChannel {
        id: Uuid,
        expected_updated_at: DateTime<Utc>,
    },
    CreateRule(ModelRuleCreateInput),
    CreateProxy(ProxyCreateInput),
    UpdateProxy {
        id: Uuid,
        input: ProxyInput,
        expected_updated_at: DateTime<Utc>,
    },
    DeleteProxy {
        id: Uuid,
        expected_updated_at: DateTime<Utc>,
    },
    CreateConfigTemplate(ConfigTemplateCreateInput),
    UpdateConfigTemplate {
        id: Uuid,
        input: ConfigTemplateInput,
        expected_updated_at: DateTime<Utc>,
    },
    UpdateSystemSettings {
        input: SystemSettingsInput,
        expected_updated_at: DateTime<Utc>,
    },
}

pub struct MutationResult {
    pub id: Uuid,
    pub object_type: &'static str,
    pub action: &'static str,
    pub before_redacted: Value,
    pub after_redacted: Value,
    pub created_secret: Option<String>,
    pub reason: Option<String>,
    pub updated_at: DateTime<Utc>,
    pub correlation_id: Option<Uuid>,
}

#[derive(Serialize, FromRow)]
pub struct ControlPlaneUser {
    pub id: Uuid,
    pub email: Option<String>,
    pub display_name: String,
    pub role: String,
    pub status: String,
    pub can_reissue_invitation: bool,
    pub password_change_required: bool,
    pub temporary_password_expires_at: Option<DateTime<Utc>>,
    pub user_group_id: Uuid,
    pub default_api_key_policy_id: Option<Uuid>,
    pub effective_api_key_policy_id: Option<Uuid>,
    pub websocket_enabled: bool,
    pub balance_amount: rust_decimal::Decimal,
    pub created_at: DateTime<Utc>,
    pub updated_at: DateTime<Utc>,
}
#[derive(Serialize, FromRow)]
pub struct ControlPlaneUserGroup {
    pub id: Uuid,
    pub name: String,
    pub description: Option<String>,
    pub default_api_key_policy_id: Option<Uuid>,
    pub visible_codex_quota_group_ids: Vec<Uuid>,
    pub filter_fast_mode: bool,
    pub system_role: Option<String>,
    pub member_count: i64,
    pub created_at: DateTime<Utc>,
    pub updated_at: DateTime<Utc>,
}
#[derive(Serialize, FromRow)]
pub struct ControlPlaneModel {
    pub id: Uuid,
    pub source_model_id: String,
    pub display_name: String,
    pub provider_name: Option<String>,
    pub enabled: bool,
    pub price_unit_tokens: i64,
    pub input_unit_price: rust_decimal::Decimal,
    pub cached_input_unit_price: rust_decimal::Decimal,
    pub cache_write_unit_price: rust_decimal::Decimal,
    pub output_unit_price: rust_decimal::Decimal,
    pub price_effective_at: DateTime<Utc>,
    pub advanced_billing: Value,
    pub last_synced_at: Option<DateTime<Utc>>,
    pub created_at: DateTime<Utc>,
    pub updated_at: DateTime<Utc>,
}
#[derive(Serialize, FromRow)]
pub struct ControlPlaneApiKeyPolicy {
    pub id: Uuid,
    pub name: String,
    pub allowed_group_ids: Vec<Uuid>,
    pub allowed_channel_ids: Vec<Uuid>,
    pub enabled: bool,
    pub created_at: DateTime<Utc>,
    pub updated_at: DateTime<Utc>,
}

#[derive(Clone, Serialize, FromRow)]
pub struct ConsoleApiKey {
    pub id: Uuid,
    pub name: String,
    pub secret: String,
    pub status: String,
    pub expires_at: Option<DateTime<Utc>>,
    pub permissions: Vec<String>,
    pub allowed_group_ids: Vec<Uuid>,
    pub allowed_channel_ids: Vec<Uuid>,
    pub requests_per_minute: Option<i32>,
    pub max_concurrent_requests: Option<i32>,
    pub quota_limit_amount: Option<rust_decimal::Decimal>,
    pub quota_used_amount: rust_decimal::Decimal,
    pub created_at: DateTime<Utc>,
    pub updated_at: DateTime<Utc>,
}

#[derive(Clone, Serialize)]
pub struct SelfApiKeyOptions {
    pub policy_id: Option<Uuid>,
    pub policy_name: Option<String>,
    pub policy_enabled: bool,
    pub groups: Vec<SelfApiKeyGroupOption>,
    pub channels: Vec<SelfApiKeyChannelOption>,
}

#[derive(Clone, Serialize, FromRow)]
pub struct SelfApiKeyGroupOption {
    pub id: Uuid,
    pub name: String,
    pub api_formats: Vec<String>,
    pub enabled: bool,
}

#[derive(Clone, Serialize, FromRow)]
pub struct SelfApiKeyChannelOption {
    pub id: Uuid,
    pub channel_group_id: Uuid,
    pub channel_group_name: String,
    pub channel_group_enabled: bool,
    pub api_formats: Vec<String>,
    pub name: String,
    pub enabled: bool,
    pub auto_disabled: bool,
}

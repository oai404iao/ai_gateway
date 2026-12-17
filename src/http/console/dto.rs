use super::*;

#[derive(Serialize)]
pub(super) struct ErrorBody {
    pub(super) error: &'static str,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(super) field_errors: Option<std::collections::BTreeMap<String, String>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(super) details: Option<serde_json::Value>,
}

impl ErrorBody {
    pub(super) const fn new(error: &'static str) -> Self {
        Self {
            error,
            field_errors: None,
            details: None,
        }
    }
}

#[derive(Serialize)]
pub(super) struct TopologyCounts {
    pub(super) models: usize,
    pub(super) routing_profiles: usize,
    pub(super) operation_rules: usize,
    pub(super) routing_groups: usize,
    pub(super) logical_channels: usize,
    pub(super) channel_capabilities: usize,
    pub(super) upstream_accesses: usize,
    pub(super) upstream_credentials: usize,
}

#[derive(Serialize)]
pub(super) struct TopologyGroupSummary {
    pub(super) id: Uuid,
    pub(super) name: String,
    pub(super) enabled: bool,
    pub(super) channel_count: usize,
    pub(super) enabled_channel_count: usize,
}

#[derive(Serialize)]
pub(super) struct TopologyChannelSummary {
    pub(super) id: Uuid,
    pub(super) name: String,
    pub(super) enabled: bool,
    pub(super) group_id: Uuid,
    pub(super) group_name: String,
    pub(super) access_id: Uuid,
    pub(super) access_name: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(super) connector_kind: Option<crate::domain::ConnectorKind>,
    pub(super) credential_id: Option<Uuid>,
    pub(super) credential_name: Option<String>,
    pub(super) capability_count: usize,
    pub(super) enabled_capability_count: usize,
}

#[derive(Serialize)]
pub(super) struct TopologyModelSummary {
    pub(super) id: Uuid,
    pub(super) display_name: String,
    pub(super) source_model_id: String,
    pub(super) enabled: bool,
    pub(super) has_routing_profile: bool,
    pub(super) operation_rule_count: usize,
    pub(super) enabled_operation_rule_count: usize,
}

#[derive(Serialize)]
pub(super) struct TopologySummaryResponse {
    pub(super) counts: TopologyCounts,
    pub(super) groups: Vec<TopologyGroupSummary>,
    pub(super) channels: Vec<TopologyChannelSummary>,
    pub(super) models: Vec<TopologyModelSummary>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct ConsoleSearchQuery {
    #[serde(default)]
    pub(super) q: Option<String>,
    #[serde(default)]
    pub(super) limit: Option<usize>,
}

#[derive(Serialize)]
pub(super) struct ConsoleSearchItem {
    pub(super) kind: &'static str,
    pub(super) id: Uuid,
    pub(super) title: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(super) subtitle: Option<String>,
    pub(super) href: String,
}

#[derive(Serialize)]
pub(super) struct ConsoleSearchResponse {
    pub(super) items: Vec<ConsoleSearchItem>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct SystemGeneralSettingsPatch {
    pub(super) api_hosts: Vec<String>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct SystemRequestLimitsSettingsPatch {
    pub(super) proxy_body_bytes: usize,
    pub(super) websocket_message_bytes: usize,
    pub(super) image_edit_body_bytes: usize,
    pub(super) image_edit_file_bytes: usize,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct SystemModelsSyncSettingsPatch {
    pub(super) api_url: String,
    pub(super) request_timeout_seconds: u64,
    pub(super) max_response_bytes: usize,
    pub(super) max_model_metadata_bytes: usize,
    pub(super) max_selections: usize,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct SystemDiagnosticsSettingsPatch {
    pub(super) capture_anomalies: bool,
    pub(super) capture_upstream_response: bool,
    pub(super) skip_image_operations: bool,
    pub(super) max_response_body_bytes: usize,
    pub(super) stream_tail_bytes: usize,
    pub(super) retention_days: u32,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct SystemUpstreamSettingsPatch {
    pub(super) connect_timeout_seconds: u64,
    pub(super) response_header_timeout_seconds: u64,
    pub(super) images_response_header_timeout_seconds: u64,
    pub(super) standalone_web_search_response_header_timeout_seconds: u64,
    pub(super) stream_idle_timeout_seconds: u64,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct SystemWebSocketSettingsPatch {
    pub(super) max_idle_connections: usize,
    pub(super) idle_timeout_seconds: u64,
    pub(super) max_connection_age_seconds: u64,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct SystemScheduledTestingSettingsPatch {
    pub(super) mode: String,
    pub(super) auto_recover: bool,
    pub(super) interval_minutes: u64,
    pub(super) prompt: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct SystemSessionAffinitySettingsPatch {
    pub(super) enabled: bool,
    pub(super) max_entries: usize,
    pub(super) default_ttl_seconds: u64,
    pub(super) rules: Vec<SystemSessionAffinityRulePatch>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct SystemSessionAffinityRulePatch {
    name: String,
    enabled: bool,
    api_formats: Vec<String>,
    model_regex: Vec<String>,
    key_sources: Vec<SystemSessionAffinityKeySourcePatch>,
    #[serde(deserialize_with = "Option::deserialize")]
    value_regex: Option<String>,
    #[serde(deserialize_with = "Option::deserialize")]
    ttl_seconds: Option<u64>,
}

#[derive(Deserialize)]
#[serde(tag = "type", rename_all = "snake_case", deny_unknown_fields)]
enum SystemSessionAffinityKeySourcePatch {
    RequestHeader { name: String },
    JsonPointer { pointer: String },
}

impl From<SystemSessionAffinityKeySourcePatch>
    for crate::persistence::SystemSessionAffinityKeySourceInput
{
    fn from(source: SystemSessionAffinityKeySourcePatch) -> Self {
        match source {
            SystemSessionAffinityKeySourcePatch::RequestHeader { name } => {
                Self::RequestHeader { name }
            }
            SystemSessionAffinityKeySourcePatch::JsonPointer { pointer } => {
                Self::JsonPointer { pointer }
            }
        }
    }
}

impl From<SystemSessionAffinityRulePatch> for crate::persistence::SystemSessionAffinityRuleInput {
    fn from(rule: SystemSessionAffinityRulePatch) -> Self {
        Self {
            name: rule.name,
            enabled: rule.enabled,
            api_formats: rule.api_formats,
            model_regex: rule.model_regex,
            key_sources: rule.key_sources.into_iter().map(Into::into).collect(),
            value_regex: rule.value_regex,
            ttl_seconds: rule.ttl_seconds,
        }
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct SystemRequestRetrySettingsPatch {
    pub(super) enabled: bool,
    pub(super) max_retries: u32,
    pub(super) retryable_status_codes: Vec<u16>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct SystemPassiveHealthSettingsPatch {
    pub(super) connection_failure_threshold: u32,
    pub(super) cooldown_seconds: u64,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct SystemAutomaticDisableSettingsPatch {
    pub(super) enabled: bool,
    pub(super) error_status_codes: Vec<u16>,
    pub(super) error_message_keywords: Vec<String>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct SystemReliabilitySettingsPatch {
    pub(super) request_retry: SystemRequestRetrySettingsPatch,
    pub(super) passive_health: SystemPassiveHealthSettingsPatch,
    pub(super) automatic_disable: SystemAutomaticDisableSettingsPatch,
}

#[derive(Serialize)]
pub(super) struct MutationResponse {
    pub(super) id: Uuid,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(super) secret: Option<String>,
    pub(super) correlation_id: Uuid,
}

#[derive(Serialize)]
pub(super) struct ReloadResponse {
    pub(super) correlation_id: Uuid,
}

#[derive(Serialize)]
pub(super) struct UserBatchUpdateResponse {
    pub(super) updated_ids: Vec<Uuid>,
    pub(super) correlation_id: Uuid,
}

#[derive(Serialize)]
pub(super) struct CodexCredentialBatchResponse {
    pub(super) updated_ids: Vec<Uuid>,
    pub(super) correlation_id: Uuid,
}

#[derive(Serialize)]
pub(super) struct LoginResponse {
    pub(super) access_token: String,
    pub(super) token_type: &'static str,
    pub(super) expires_in: u64,
    pub(super) user: crate::application::ConsoleUser,
}

#[derive(Serialize)]
pub(super) struct InvitationResponse {
    pub(super) id: Uuid,
    pub(super) user_id: Uuid,
    pub(super) invitation_token: String,
    pub(super) expires_at: DateTime<Utc>,
    pub(super) correlation_id: Uuid,
}

#[derive(Serialize)]
pub(super) struct TemporaryPasswordResponse {
    pub(super) user_id: Uuid,
    pub(super) temporary_password: String,
    pub(super) expires_at: DateTime<Utc>,
    pub(super) correlation_id: Uuid,
}

#[derive(Serialize)]
pub(super) struct RegistrationInvitationCodeCreateResponse {
    pub(super) id: Uuid,
    pub(super) invitation_code: String,
    pub(super) correlation_id: Uuid,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct LoginInput {
    pub(super) email: String,
    pub(super) password: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct RegisterInput {
    pub(super) invitation_code: String,
    pub(super) email: String,
    pub(super) display_name: String,
    pub(super) password: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct ActivateInvitationInput {
    pub(super) invitation_token: String,
    pub(super) password: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct PasswordChangeInput {
    pub(super) current_password: String,
    pub(super) new_password: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct CompletePasswordResetInput {
    pub(super) new_password: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct TemporaryPasswordInput {
    pub(super) current_password: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct ProfileUpdateInput {
    pub(super) display_name: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct RevokeInput {
    pub(super) reason: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct InviteUserRequest {
    pub(super) email: String,
    pub(super) display_name: String,
    pub(super) role: UserRole,
    #[serde(default)]
    pub(super) initial_balance_amount: rust_decimal::Decimal,
    #[serde(default)]
    pub(super) user_group_id: Option<Uuid>,
    #[serde(default)]
    pub(super) default_api_key_policy_id: Option<Uuid>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct RegistrationInvitationCodeCreateRequest {
    pub(super) name: String,
    pub(super) invitation_code: String,
    #[serde(default)]
    pub(super) max_uses: Option<i64>,
    #[serde(default)]
    pub(super) expires_at: Option<DateTime<Utc>>,
    #[serde(default = "default_true")]
    pub(super) enabled: bool,
    pub(super) user_group_id: Uuid,
    #[serde(default)]
    pub(super) initial_balance_amount: rust_decimal::Decimal,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct RegistrationInvitationCodeUpdateRequest {
    pub(super) name: String,
    #[serde(default)]
    pub(super) max_uses: Option<i64>,
    #[serde(default)]
    pub(super) expires_at: Option<DateTime<Utc>>,
    pub(super) enabled: bool,
    pub(super) user_group_id: Uuid,
    #[serde(default)]
    pub(super) initial_balance_amount: rust_decimal::Decimal,
}

pub(super) const fn default_true() -> bool {
    true
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct LogQuery {
    pub(super) limit: Option<i64>,
    pub(super) cursor: Option<String>,
    pub(super) user_id: Option<Uuid>,
    pub(super) api_key_id: Option<Uuid>,
    pub(super) model: Option<String>,
    pub(super) api_format: Option<String>,
    pub(super) api_operation: Option<String>,
    pub(super) outcome: Option<String>,
    pub(super) started_after: Option<DateTime<Utc>>,
    pub(super) started_before: Option<DateTime<Utc>>,
    pub(super) billed: Option<bool>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct OwnLogQuery {
    pub(super) limit: Option<i64>,
    pub(super) cursor: Option<String>,
    pub(super) api_key_id: Option<Uuid>,
    pub(super) model: Option<String>,
    pub(super) api_format: Option<String>,
    pub(super) api_operation: Option<String>,
    pub(super) outcome: Option<String>,
    pub(super) started_after: Option<DateTime<Utc>>,
    pub(super) started_before: Option<DateTime<Utc>>,
    pub(super) billed: Option<bool>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct AuditLogQuery {
    pub(super) limit: Option<i64>,
    pub(super) cursor: Option<String>,
    pub(super) q: Option<String>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct UserListQuery {
    pub(super) limit: Option<i64>,
    pub(super) cursor: Option<String>,
    pub(super) q: Option<String>,
    pub(super) role: Option<UserRole>,
    pub(super) status: Option<String>,
    pub(super) user_group_id: Option<Uuid>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct AdminApiKeyListQuery {
    pub(super) limit: Option<i64>,
    pub(super) cursor: Option<String>,
    pub(super) q: Option<String>,
    pub(super) user_id: Option<Uuid>,
    pub(super) status: Option<String>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct OwnApiKeyListQuery {
    pub(super) limit: Option<i64>,
    pub(super) cursor: Option<String>,
    pub(super) q: Option<String>,
    pub(super) status: Option<String>,
}

pub(super) fn api_key_list_filter(
    page: PageOptions,
    status: Option<String>,
) -> Result<ApiKeyListFilter, ConsoleError> {
    if status
        .as_deref()
        .is_some_and(|status| !matches!(status, "active" | "disabled" | "revoked"))
    {
        return Err(ConsoleError::Validation);
    }
    Ok(ApiKeyListFilter { page, status })
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct ChannelGroupStatusQuery {
    #[serde(default)]
    pub(super) window: Option<String>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct CostSummaryQuery {
    pub(super) started_after: DateTime<Utc>,
    pub(super) started_before: DateTime<Utc>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct CostStatisticsQuery {
    #[serde(default)]
    pub(super) started_after: Option<DateTime<Utc>>,
    #[serde(default)]
    pub(super) started_before: Option<DateTime<Utc>>,
    #[serde(default)]
    pub(super) granularity: Option<String>,
    #[serde(default)]
    pub(super) user_id: Option<Uuid>,
    #[serde(default)]
    pub(super) api_key_id: Option<Uuid>,
    #[serde(default)]
    pub(super) channel_id: Option<Uuid>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct CodexQuotaWindowHistoryQuery {
    #[serde(default)]
    pub(super) limit: Option<i64>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct SpendLeaderboardQuery {
    #[serde(default)]
    pub(super) period: Option<String>,
    #[serde(default)]
    pub(super) period_start: Option<NaiveDate>,
    #[serde(default)]
    pub(super) limit: Option<i64>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct SessionAffinityCacheQuery {
    #[serde(default)]
    pub(super) rule_name: Option<String>,
}

impl LogQuery {
    pub(super) fn into_filter(self) -> RequestLogFilter {
        RequestLogFilter {
            limit: self.limit.unwrap_or(50),
            cursor: self.cursor,
            user_id: self.user_id,
            api_key_id: self.api_key_id,
            model: self.model,
            api_format: self.api_format,
            api_operation: self.api_operation,
            outcome: self.outcome,
            started_after: self.started_after,
            started_before: self.started_before,
            billed: self.billed,
        }
    }
}

impl OwnLogQuery {
    pub(super) fn into_filter(self) -> RequestLogFilter {
        RequestLogFilter {
            limit: self.limit.unwrap_or(50),
            cursor: self.cursor,
            user_id: None,
            api_key_id: self.api_key_id,
            model: self.model,
            api_format: self.api_format,
            api_operation: self.api_operation,
            outcome: self.outcome,
            started_after: self.started_after,
            started_before: self.started_before,
            billed: self.billed,
        }
    }
}

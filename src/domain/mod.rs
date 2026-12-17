//! Entities, value objects, invariants, and ports.

mod api_format;
mod api_key;
mod api_operation;
mod billing;
mod channel_capability;
mod codex_models;
mod compiled_routing;
mod connector;
mod console_auth;
mod request_log;
mod system_settings;
mod upstream_credential;

pub use api_format::ApiFormat;
pub use api_key::ApiKeyHash;
pub use api_operation::ApiOperation;
pub use billing::{
    AdvancedBilling, AdvancedBillingError, BillingWeekday, CompiledAdvancedBilling,
    LongContextTier, RequestBillingMultiplier, ServiceTierConfig, TimeBillingMultiplier,
    effective_service_tier, normalize_observed_service_tier, normalize_service_tier,
};
pub use channel_capability::{CapabilityError, CapabilitySettings, CapabilityTransport};
pub use codex_models::{
    CodexModelInfo, CodexServiceTier, ModelClientCapabilities, ReasoningLevelCapability,
    TruncationPolicyCapability, build_codex_model_info,
};
pub(crate) use compiled_routing::ChannelIdentity;
pub use compiled_routing::{
    ApiKeyPermission, AuthorizationProfile, ChannelTimeoutPolicy, CompiledApiKey,
    CompiledCandidate, CompiledChannel, CompiledChannelUpstreamPolicy, CompiledConfigTemplate,
    CompiledModelRule, CompiledProxy, CompiledRouteTier, CompiledRuntimeConfig,
    CompiledScheduledTestModel, CompiledUnavailableRouteCandidate, ModelPriceSnapshot,
    ModelRouteKey, NoProxyHost, NoProxyHostError, OutboundNetworkPolicyFingerprint,
    SelectionStrategy,
};
pub use connector::{ConnectorKind, RequestCompression};
pub use console_auth::{ConsolePrincipal, ConsoleSessionPurpose, UserRole};
pub use request_log::{
    RequestBilling, RequestLogEvent, RequestLogOutcome, RequestLogSource, RequestPriceSnapshot,
    RequestProtocol, RequestUsage,
};
pub use system_settings::{
    AutomaticDisableSettings, AutomaticDisableTrigger,
    DEFAULT_IMAGES_RESPONSE_HEADER_TIMEOUT_SECONDS,
    DEFAULT_STANDALONE_WEB_SEARCH_RESPONSE_HEADER_TIMEOUT_SECONDS, DiagnosticsSettings,
    MAX_REQUEST_RETRIES, ModelsSyncSettings, PassiveHealthSettings, RequestLimitsSettings,
    RequestRetrySettings, ResponsesWebSocketSettings, ScheduledTestingMode,
    ScheduledTestingSettings, SessionAffinityKeySource, SessionAffinityRule,
    SessionAffinitySettings, SystemRuntimeSettings, UpstreamTimeoutDefaults,
};
pub use upstream_credential::{CredentialTarget, UpstreamAuth, UpstreamCredentialError};

//! Application use cases: proxying, model listing, Console authentication, and configuration management.

mod auth;
mod billing;
mod channel_automation;
mod channel_models;
mod codex;
mod connector;
mod control_plane;
pub mod diagnostics;
mod model_sync;
mod proxy;
mod proxy_test;
mod request_body;
mod request_log;
mod response_adapter;
mod system_metrics;
mod usage;

pub use auth::{
    AuthError, ConsoleAuthService, ConsoleUser, IssuedInvitation, IssuedRegistrationInvitationCode,
    IssuedSession, IssuedTemporaryPassword, RegistrationInvitationCodeCreateInput,
    RegistrationInvitationCodeMutation, RegistrationInvitationCodeUpdateInput,
    SelfRegistrationInput, hash_console_password,
};
pub(crate) use billing::{
    RequestBillingFactors, request_billing, request_billing_multiplier_for_value,
};
pub use channel_automation::{
    AutomaticDisableService, AutomaticDisableWorker, ErrorKeywordMatcher,
};
pub use channel_models::{
    ChannelModelDiscoveryError, ChannelModelDiscoveryInput, ChannelModelDiscoveryResponse,
    ChannelModelDiscoveryService,
};
pub use codex::{
    CodexConnectorError, CodexConnectorService, CodexCredentialRuntime, CodexCredentialUnavailable,
    CodexOauthCompleteInput, CodexOauthStartResponse, CodexQuotaResetResponse,
    CompiledCodexCredential,
};
pub use connector::UpstreamConnectorRegistry;
pub(crate) use connector::{
    ConnectorAttemptError, ConnectorUnavailable, sanitize_outbound_request_headers,
};
pub use control_plane::{
    ChannelBatchUpdateResult, CodexCredentialBatchResult, ControlPlaneCoordinator,
    ControlPlaneError, ManagedPluginSettingsView, ManagedPluginView, ModelSyncResult,
    UserBatchUpdateResult, plugin_etag,
};
pub use diagnostics::{
    DiagnosticRecord, DiagnosticTriggerKind, DiagnosticsRecorder, DiagnosticsWorker,
};
pub use model_sync::{
    ModelImportRequest, ModelSyncError, ModelSyncPreview, ModelSyncPreviewRequest,
    ModelSyncResponse, ModelSyncSelection, ModelSyncService,
};
pub use proxy::{ModelsResponse, ProxyError, ProxyService};
pub(crate) use proxy::{OutboundRequestBody, UpstreamRequestFacts, inspect_upstream_request};
pub use proxy_test::{ProxyTestError, ProxyTestInput, ProxyTestResponse, ProxyTestService};
pub use request_body::ProxyRequestBodyLimits;
pub use request_log::{
    DurableRequestLogSink, NoopRequestLogSink, QueueRequestLogSink, RecordingRequestLogSink,
    RequestLogAdmissionError, RequestLogIntent, RequestLogPipelineMonitor, RequestLogSink,
};
pub use system_metrics::{SystemLoadReport, SystemMetricsService};
pub(crate) use usage::{ResponseErrorDetails, ResponseUsage, UsageCollector, UsageParserConfig};

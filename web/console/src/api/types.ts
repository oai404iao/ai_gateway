// Console API TypeScript contracts.
//
// This module is a thin re-export shim over `src/api/generated/console-v1.d.ts`,
// which is produced by `pnpm generate:api` from `docs/openapi/console-v1.yaml`.
// The generated file is the single source of truth for request/response
// shapes; do not hand-edit it. Extend the OpenAPI spec and regenerate instead.
//
// Naming: OpenAPI `components.schemas.*` names intentionally match the export
// names below so existing `import type { ConsoleUser } from "@/api/types"`
// callers keep working unchanged.

import type { components, operations } from "@/api/generated/console-v1";

type S = components["schemas"];

// Enums / scalar aliases
export type UserRole = S["UserRole"];
export type ApiFormat = S["ApiFormat"];
export type ApiOperation = S["ApiOperation"];
export type SelectionStrategy = S["SelectionStrategy"];
export type TransportKind = S["TransportKind"];
export type CredentialTransport = S["CredentialTransport"];
export type ProviderView = S["ProviderView"];
export type ProviderAuthorization = S["ProviderAuthorization"];
export type ProviderSettingsView = S["ProviderSettingsView"];
export type ProviderSettingsInput = S["ProviderSettingsInput"];
export type ProviderSettingsDescriptor = S["ProviderSettingsDescriptor"];
export type ProviderSettingField = S["ProviderSettingField"];
export type ProviderSettingsValues = S["ProviderSettingsValues"];
export type ProviderLocalizedText = S["ProviderLocalizedText"];
export type RequestCompression = S["RequestCompression"];
export type UpstreamCredentialView = S["UpstreamCredentialView"];
export type UpstreamAccessView = S["UpstreamAccessView"];
export type UpstreamAccessInput = S["UpstreamAccessInput"];
export type UpstreamCredentialDetail = S["UpstreamCredentialDetail"];
export type UpstreamCredentialInput = S["UpstreamCredentialInput"];
export type UpstreamCredentialCreateInput = S["UpstreamCredentialCreateInput"];
export type RoutingGroupView = S["RoutingGroupView"];
export type RoutingGroupInput = S["RoutingGroupInput"];
export type LogicalChannelView = S["LogicalChannelView"];
export type LogicalChannelWorkspaceView = S["LogicalChannelWorkspaceView"];
export type LogicalChannelInput = S["LogicalChannelInput"];
export type LogicalChannelUpdateInput = S["LogicalChannelUpdateInput"];
export type CapabilitySettings = S["CapabilitySettings"];
export type ChannelCapabilityView = S["ChannelCapabilityView"];
export type ChannelCapabilityInput = S["ChannelCapabilityInput"];
export type OperationRuleView = S["OperationRuleView"];
export type RoutingProfileView = S["RoutingProfileView"];
export type OperationRuleInput = S["OperationRuleInput"];
export type OperationTierInput = S["OperationTierInput"];
export type OperationCandidateInput = S["OperationCandidateInput"];
export type ScheduledTestingMode = S["ScheduledTestingMode"];
export type RequestLogSource = S["RequestLogSource"];
export type RequestProtocol = S["RequestProtocol"];
export type ModelSyncAction = S["ModelSyncAction"];
export type BillingMode = S["BillingMode"];
export type ModelSyncSource = S["ModelSyncSource"];
export type ChannelGroupStatusWindow = S["ChannelGroupStatusWindow"];
export type StatisticsGranularity = S["StatisticsGranularity"];
export type SpendLeaderboardPeriod = S["SpendLeaderboardPeriod"];
export type BillingWeekday = S["BillingWeekday"];

// Auth + shared responses
export type ErrorBody = S["ErrorBody"];
export type ConsoleUser = S["ConsoleUser"];
export type LoginResponse = S["LoginResponse"];
export type ConsoleProfile = S["ConsoleProfile"];
export type ConsoleSession = S["ConsoleSession"];
export type ConsoleSessionState = S["ConsoleSessionState"];
export type InvitationResponse = S["InvitationResponse"];
export type TemporaryPasswordResponse = S["TemporaryPasswordResponse"];
export type RegistrationInvitationCodeCreateResponse =
  S["RegistrationInvitationCodeCreateResponse"];
export type MutationResponse = S["MutationResponse"];
export type UserBatchUpdateResponse = S["UserBatchUpdateResponse"];
export type ReloadResponse = S["ReloadResponse"];
export type SystemSettings = S["SystemSettings"];
export type SystemLoadReport = S["SystemLoadReport"];
export type SystemHostLoad = S["SystemHostLoad"];
export type SystemProcessLoad = S["SystemProcessLoad"];
export type SystemRuntimeLoad = S["SystemRuntimeLoad"];
export type SystemQueuesLoad = S["SystemQueuesLoad"];
export type SystemQueueLoad = S["SystemQueueLoad"];
export type SystemAccountingLoad = S["SystemAccountingLoad"];
export type SystemRequestLogLoad = S["SystemRequestLogLoad"];
export type SystemWebSocketLoad = S["SystemWebSocketLoad"];
export type SystemDatabaseLoad = S["SystemDatabaseLoad"];
export type SystemDatabasePoolLoad = S["SystemDatabasePoolLoad"];
export type SystemRequestRetrySettings = S["SystemRequestRetrySettings"];
export type SystemSessionAffinityKeySource = S["SystemSessionAffinityKeySource"];
export type SystemSessionAffinityRule = S["SystemSessionAffinityRule"];
export type SystemSessionAffinitySettings = S["SystemSessionAffinitySettings"];
export type SystemWebSocketSettings = S["SystemWebSocketSettings"];
export type SystemRequestLimitsSettings = S["SystemRequestLimitsSettings"];
export type SystemDiagnosticsSettings = S["SystemDiagnosticsSettings"];
export type SystemModelsSyncSettings = S["SystemModelsSyncSettings"];
export type DiagnosticTriggerKind = S["DiagnosticTriggerKind"];
export type RequestLogDiagnostics = S["RequestLogDiagnostics"];
export type SessionAffinityCacheReport = S["SessionAffinityCacheReport"];
export type SessionAffinityCacheClearResponse = S["SessionAffinityCacheClearResponse"];

// Resources (views)
export type ApiKeyView = S["ApiKeyView"];
export type ApiKeyPage = S["ApiKeyPage"];
export type AdminApiKeyView = S["AdminApiKeyView"];
export type AdminApiKeyPage = S["AdminApiKeyPage"];
export type ApiKeyPolicyView = S["ApiKeyPolicyView"];
export type SelfApiKeyOptions = S["SelfApiKeyOptions"];
export type SelfApiKeyGroupOption = S["SelfApiKeyGroupOption"];
export type SelfApiKeyChannelOption = S["SelfApiKeyChannelOption"];
export type ApiHostsView = S["ApiHostsView"];
export type ControlPlaneUser = S["ControlPlaneUser"];
export type UserPage = S["UserPage"];
export type UserGroupView = S["UserGroupView"];
export type RegistrationInvitationCodeView = S["RegistrationInvitationCodeView"];
export type ControlPlaneModel = S["ControlPlaneModel"];
export type ModelWorkspaceView = S["ModelWorkspaceView"];
export type AdvancedBilling = S["AdvancedBilling"];
export type LongContextTier = S["LongContextTier"];
export type RequestBillingMultiplier = S["RequestBillingMultiplier"];
export type TimeBillingMultiplier = S["TimeBillingMultiplier"];
export type ServiceTierConfig = S["ServiceTierConfig"];
export type ModelClientCapabilities = S["ModelClientCapabilities"];
export type ReasoningLevelCapability = S["ReasoningLevelCapability"];
export type TruncationPolicyCapability = S["TruncationPolicyCapability"];
export type ChannelModelDiscoveryResponse = S["ChannelModelDiscoveryResponse"];
export type CapabilityBatchUpdateResponse = S["CapabilityBatchUpdateResponse"];
export type OAuthCredentialStatus = S["OAuthCredentialStatus"];
export type OAuthCredentialView = S["OAuthCredentialView"];
export type CredentialQuota = S["CredentialQuota"];
export type QuotaScope = S["QuotaScope"];
export type QuotaSnapshot = S["QuotaSnapshot"];
export type QuotaUnit = S["QuotaUnit"];
export type QuotaLimit = S["QuotaLimit"];
export type QuotaBalance = S["QuotaBalance"];
export type QuotaBenefit = S["QuotaBenefit"];
export type FundingSource = S["FundingSource"];
export type QuotaWindowPeriod = S["QuotaWindowPeriod"];
export type QuotaWindowHistory = S["QuotaWindowHistory"];
export type SelfQuotaCredentialView = S["SelfQuotaCredentialView"];
export type SelfQuotaHistory = S["SelfQuotaHistory"];
export type QuotaResetOutcome = S["QuotaResetOutcome"];
export type QuotaResetResponse = S["QuotaResetResponse"];
export type OAuthCredentialBatchResponse = S["OAuthCredentialBatchResponse"];
export type OAuthStartResponse = S["OAuthStartResponse"];
export type OAuthCredentialExportBundle = S["OAuthCredentialExportBundle"];
export type OAuthCredentialExportProxy = S["OAuthCredentialExportProxy"];
export type OAuthCredentialExportItem = S["OAuthCredentialExportItem"];
export type ProxyView = S["ProxyView"];
export type ProxyTestResponse = S["ProxyTestResponse"];
export type ConfigTemplateView = S["ConfigTemplateView"];
export type ConfigTemplateDetailView = S["ConfigTemplateDetailView"];

// Observability + catalog
export type RequestLogView = S["RequestLogView"];
export type RequestLogPage = S["RequestLogPage"];
export type AuditLogView = S["AuditLogView"];
export type AuditLogPage = S["AuditLogPage"];
export type PersonalUsageReport = S["PersonalUsageReport"];
export type PersonalUsageDay = S["PersonalUsageDay"];
export type ChannelGroupStatusReport = S["ChannelGroupStatusReport"];
export type ChannelGroupStatusModelMetric = S["ChannelGroupStatusModelMetric"];
export type ChannelGroupStatusGroup = S["ChannelGroupStatusGroup"];
export type ChannelGroupStatusGroupModel = S["ChannelGroupStatusGroupModel"];
export type ChannelGroupStatusBucket = S["ChannelGroupStatusBucket"];
export type CostStatisticsReport = S["CostStatisticsReport"];
export type CostStatisticsSummary = S["CostStatisticsSummary"];
export type CostStatisticsBucket = S["CostStatisticsBucket"];
export type CostStatisticsBucketModel = S["CostStatisticsBucketModel"];
export type CostStatisticsModel = S["CostStatisticsModel"];
export type CostStatisticsChannel = S["CostStatisticsChannel"];
export type SpendLeaderboardReport = S["SpendLeaderboardReport"];
export type SpendLeaderboardEntry = S["SpendLeaderboardEntry"];
export type ModelSyncPreview = S["ModelSyncPreview"];
export type ModelSyncPreviewModel = S["ModelSyncPreviewModel"];
export type ModelImportResponse = S["ModelImportResponse"];

// Request bodies
export type LoginInput = S["LoginInput"];
export type RegisterInput = S["RegisterInput"];
export type ActivateInvitationInput = S["ActivateInvitationInput"];
export type ProfileUpdateInput = S["ProfileUpdateInput"];
export type PasswordChangeInput = S["PasswordChangeInput"];
export type CompletePasswordResetInput = S["CompletePasswordResetInput"];
export type TemporaryPasswordInput = S["TemporaryPasswordInput"];
export type RevokeInput = S["RevokeInput"];
export type SelfApiKeyCreateInput = S["SelfApiKeyCreateInput"];
export type SelfApiKeyUpdateInput = S["SelfApiKeyUpdateInput"];
export type InviteUserInput = S["InviteUserInput"];
export type RegistrationInvitationCodeCreateInput = S["RegistrationInvitationCodeCreateInput"];
export type RegistrationInvitationCodeUpdateInput = S["RegistrationInvitationCodeUpdateInput"];
export type UserUpdateInput = S["UserUpdateInput"];
export type UserBatchUpdateTarget = S["UserBatchUpdateTarget"];
export type UserBalanceBatchChange = S["UserBalanceBatchChange"];
export type UserBatchChanges = S["UserBatchChanges"];
export type UserBatchUpdateInput = S["UserBatchUpdateInput"];
export type UserGroupInput = S["UserGroupInput"];
export type ApiKeyPolicyInput = S["ApiKeyPolicyInput"];
export type ApiKeyCreateInput = S["ApiKeyCreateInput"];
export type ApiKeyUpdateInput = S["ApiKeyUpdateInput"];
export type ModelInput = S["ModelInput"];
export type ModelOnboardingInput = S["ModelOnboardingInput"];
export type ModelOnboardingResponse = S["ModelOnboardingResponse"];
export type OnboardingOperationInput = S["OnboardingOperationInput"];
export type ChannelModelDiscoveryInput = S["ChannelModelDiscoveryInput"];
export type CapabilityBatchUpdateTarget = S["CapabilityBatchUpdateTarget"];
export type CapabilityBatchChanges = S["CapabilityBatchChanges"];
export type CapabilityBatchUpdateInput = S["CapabilityBatchUpdateInput"];
export type OAuthStartInput = S["OAuthStartInput"];
export type OAuthCompleteInput = S["OAuthCompleteInput"];
export type OAuthCredentialImportInput = S["OAuthCredentialImportInput"];
export type OAuthCredentialExportInput = S["OAuthCredentialExportInput"];
export type OAuthCredentialUpdateInput = S["OAuthCredentialUpdateInput"];
export type OAuthCredentialBatchOperation = S["OAuthCredentialBatchOperation"];
export type OAuthCredentialBatchTarget = S["OAuthCredentialBatchTarget"];
export type OAuthCredentialBatchInput = S["OAuthCredentialBatchInput"];
export type ModelRuleCreateInput = S["ModelRuleCreateInput"];
export type ProxyCreateInput = S["ProxyCreateInput"];
export type ProxyInput = S["ProxyInput"];
export type ProxyTestInput = S["ProxyTestInput"];
export type ConfigTemplateCreateInput = S["ConfigTemplateCreateInput"];
export type ConfigTemplateInput = S["ConfigTemplateInput"];
export type ModelSyncSelection = S["ModelSyncSelection"];
export type ModelImportRequest = S["ModelImportRequest"];
export type ModelSyncPreviewRequest = S["ModelSyncPreviewRequest"];
export type OwnRequestLogQuery = NonNullable<
  operations["listOwnRequestLogs"]["parameters"]["query"]
>;
export type AdminRequestLogQuery = NonNullable<
  operations["listAllRequestLogs"]["parameters"]["query"]
>;
export type UserListQuery = NonNullable<operations["listUsers"]["parameters"]["query"]>;
export type AdminApiKeyListQuery = NonNullable<operations["listApiKeys"]["parameters"]["query"]>;
export type OwnApiKeyListQuery = NonNullable<operations["listOwnApiKeys"]["parameters"]["query"]>;
export type AuditLogQuery = NonNullable<operations["listAuditLogs"]["parameters"]["query"]>;
export type SystemSettingsInput = S["SystemSettingsInput"];
export type TopologyCounts = S["TopologyCounts"];
export type TopologyGroupSummary = S["TopologyGroupSummary"];
export type TopologyChannelSummary = S["TopologyChannelSummary"];
export type TopologyModelSummary = S["TopologyModelSummary"];
export type TopologySummaryResponse = S["TopologySummaryResponse"];
export type ConsoleSearchItem = S["ConsoleSearchItem"];
export type ConsoleSearchResponse = S["ConsoleSearchResponse"];
export type SystemSettingsSectionPatch = S["SystemSettingsSectionPatch"];

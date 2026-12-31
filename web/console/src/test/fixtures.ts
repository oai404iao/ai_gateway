// Shared Console API fixtures for component and e2e tests.
// Shape comes from the generated types; values are deterministic so tests can
// assert on stable ids/timestamps.

import type {
  ProviderView,
  ProviderSettingsView,
  AdminApiKeyView,
  ApiKeyPolicyView,
  ApiKeyView,
  ChannelGroupStatusReport,
  ConfigTemplateDetailView,
  ConfigTemplateView,
  ConsoleProfile,
  ConsoleSession,
  ConsoleUser,
  CostStatisticsReport,
  ControlPlaneModel,
  ControlPlaneUser,
  LoginResponse,
  PersonalUsageReport,
  ProxyTestResponse,
  ProxyView,
  RegistrationInvitationCodeView,
  RequestLogView,
  SelfApiKeyOptions,
  SelfQuotaCredentialView,
  SelfQuotaHistory,
  SessionAffinityCacheReport,
  SpendLeaderboardReport,
  SystemLoadReport,
  SystemSettings,
  UserGroupView,
  UpstreamAccessView,
  RoutingGroupView,
  RoutingProfileView,
  LogicalChannelView,
  ChannelCapabilityView,
  OperationRuleView,
} from "@/api/types";

function providerFixture(input: Omit<ProviderView, "operation_specs" | "built_in">): ProviderView {
  return {
    ...input,
    built_in: true,
    operation_specs: Object.fromEntries(
      input.operations.map((operation) => [
        operation,
        {
          credential_kinds: input.credential_kinds,
          allow_anonymous: input.allow_anonymous,
          stream: "optional",
        },
      ]),
    ),
  };
}
export const SUBSCRIPTION = providerFixture({
  id: "test_subscription",
  display_name: "Test Subscription",
  operations: ["responses"],
  default_base: "https://subscription.test",
  credential_kinds: ["oauth"],
  allow_anonymous: false,
  capabilities: {
    oauth: true,
    quota_read: true,
    quota_reset: false,
    model_discovery: false,
    credential_import: false,
    settings: false,
  },
});
export const PROVIDERS: ProviderView[] = [
  providerFixture({
    id: "general",
    display_name: "General",
    default_base: "",
    credential_kinds: ["bearer", "header"],
    allow_anonymous: true,
    capabilities: {
      oauth: false,
      quota_read: false,
      quota_reset: false,
      model_discovery: true,
      credential_import: false,
      settings: false,
    },
    operations: [
      "chat_completion",
      "responses",
      "responses-ws",
      "web_search",
      "images_generation",
      "images_edit",
    ],
  }),
  providerFixture({
    id: "codex",
    display_name: "Codex",
    default_base: "https://codex.test",
    credential_kinds: ["oauth"],
    allow_anonymous: false,
    capabilities: {
      oauth: true,
      quota_read: true,
      quota_reset: true,
      model_discovery: true,
      credential_import: true,
      settings: true,
    },
    operations: ["responses", "responses-ws", "web_search", "images_generation", "images_edit"],
  }),
];

export const PROVIDER_SETTINGS: ProviderSettingsView = {
  provider: "codex",
  schema_version: 1,
  revision: 3,
  descriptor: {
    schema_version: 1,
    title: { en: "Example provider settings", "zh-CN": "示例提供商设置" },
    fields: [
      {
        key: "client_label",
        type: "string",
        required: true,
        max_length: 40,
        label: { en: "Client label", "zh-CN": "客户端标签" },
      },
      {
        key: "attempts",
        type: "integer",
        required: true,
        minimum: 1,
        maximum: 5,
        label: { en: "Attempt limit", "zh-CN": "尝试次数上限" },
      },
      {
        key: "compact",
        type: "boolean",
        required: true,
        label: { en: "Compact payload", "zh-CN": "紧凑请求体" },
      },
      {
        key: "mode",
        type: "enum",
        required: true,
        label: { en: "Protocol mode", "zh-CN": "协议模式" },
        options: [
          { value: "standard", label: { en: "Standard" } },
          { value: "extended", label: { en: "Extended" } },
        ],
      },
    ],
    defaults: { client_label: "example-client", attempts: 2, compact: false, mode: "standard" },
  },
  values: { client_label: "configured-client", attempts: 3, compact: false, mode: "extended" },
};

export const UPSTREAM_ACCESS: UpstreamAccessView = {
  id: "00000000-0000-0000-0000-000000001401",
  name: "Primary access",
  provider_kind: "general",
  base_url: "https://api.example.test",
  connect_timeout_ms: null,
  response_header_timeout_ms: 30000,
  stream_idle_timeout_ms: null,
  enabled: true,
  revision: "00000000-0000-0000-0000-000000001402",
  created_at: "2026-01-01T00:00:00Z",
  updated_at: "2026-01-02T00:00:00Z",
  deleted_at: null,
};

export const ADMIN_USER: ConsoleUser = {
  id: "00000000-0000-0000-0000-000000000001",
  email: "admin@example.com",
  display_name: "Initial Admin",
  role: "admin",
  password_change_required: false,
  temporary_password_expires_at: null,
};

export const ADMIN_PROFILE: ConsoleProfile = {
  id: ADMIN_USER.id,
  email: ADMIN_USER.email,
  display_name: ADMIN_USER.display_name,
  role: "admin",
  status: "active",
  balance_amount: "12.50",
  created_at: "2026-01-01T00:00:00.000Z",
  updated_at: "2026-01-02T00:00:00.000Z",
};

export const ADMIN_ACCESS_TOKEN = "test-access-token-admin";

export const USER_USER: ConsoleUser = {
  id: "00000000-0000-0000-0000-000000000002",
  email: "user@example.com",
  display_name: "Console User",
  role: "user",
  password_change_required: false,
  temporary_password_expires_at: null,
};

export const USER_ACCESS_TOKEN = "test-access-token-user";

export const TEMPORARY_PASSWORD_USER: ConsoleUser = {
  ...USER_USER,
  id: "00000000-0000-0000-0000-000000000003",
  email: "reset@example.com",
  display_name: "Password Reset User",
  password_change_required: true,
  temporary_password_expires_at: "2099-08-02T00:00:00.000Z",
};

export const TEMPORARY_PASSWORD_ACCESS_TOKEN = "test-password-change-token";

export const TEMPORARY_PASSWORD_LOGIN_RESPONSE: LoginResponse = {
  access_token: TEMPORARY_PASSWORD_ACCESS_TOKEN,
  token_type: "Bearer",
  expires_in: 900,
  user: TEMPORARY_PASSWORD_USER,
};

export const ADMIN_LOGIN_RESPONSE: LoginResponse = {
  access_token: ADMIN_ACCESS_TOKEN,
  token_type: "Bearer",
  expires_in: 900,
  user: ADMIN_USER,
};

export const ACTIVE_SESSION: ConsoleSession = {
  id: "00000000-0000-0000-0000-0000000000a1",
  user_agent:
    "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 Version/18.0 Safari/605.1.15",
  created_at: "2026-07-27T08:00:00.000Z",
  last_seen_at: "2026-07-27T10:00:00.000Z",
  expires_at: "2099-08-26T08:00:00.000Z",
  revoked_at: null,
  state: "active",
  is_current: true,
};

export const OTHER_ACTIVE_SESSION: ConsoleSession = {
  id: "00000000-0000-0000-0000-0000000000a3",
  user_agent: "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Firefox/128.0",
  created_at: "2026-07-26T08:00:00.000Z",
  last_seen_at: "2026-07-27T09:00:00.000Z",
  expires_at: "2099-08-25T08:00:00.000Z",
  revoked_at: null,
  state: "active",
  is_current: false,
};

export const REVOKED_SESSION: ConsoleSession = {
  id: "00000000-0000-0000-0000-0000000000a2",
  user_agent: "curl/8.7.1 (Linux)",
  created_at: "2026-01-05T10:00:00.000Z",
  last_seen_at: "2026-01-05T10:00:00.000Z",
  expires_at: "2026-01-12T10:00:00.000Z",
  revoked_at: "2026-01-06T10:00:00.000Z",
  state: "revoked",
  is_current: false,
};

export const EXPIRED_SESSION: ConsoleSession = {
  id: "00000000-0000-0000-0000-0000000000a4",
  user_agent: null,
  created_at: "2026-01-01T10:00:00.000Z",
  last_seen_at: "2026-01-01T10:00:00.000Z",
  expires_at: "2026-01-02T10:00:00.000Z",
  revoked_at: null,
  state: "expired",
  is_current: false,
};

export const API_KEY_POLICY: ApiKeyPolicyView = {
  id: "00000000-0000-0000-0000-000000000031",
  name: "default",
  allowed_group_ids: ["00000000-0000-0000-0000-000000000021"],
  allowed_channel_ids: [],
  enabled: true,
  created_at: "2026-01-01T00:00:00.000Z",
  updated_at: "2026-01-02T00:00:00.000Z",
};

export const DEFAULT_USER_GROUP: UserGroupView = {
  id: "00000000-0000-0000-0000-000000000101",
  name: "Default Users",
  description: "Default group for newly invited users.",
  default_api_key_policy_id: API_KEY_POLICY.id,
  visible_codex_quota_group_ids: [],
  system_role: "user",
  member_count: 1,
  created_at: "2026-01-01T00:00:00.000Z",
  updated_at: "2026-01-02T00:00:00.000Z",
};

export const USER_GROUP: UserGroupView = {
  id: "00000000-0000-0000-0000-000000000102",
  name: "Default Administrators",
  description: "Default group for newly invited administrators.",
  default_api_key_policy_id: API_KEY_POLICY.id,
  visible_codex_quota_group_ids: [],
  system_role: "admin",
  member_count: 1,
  created_at: "2026-01-01T00:00:00.000Z",
  updated_at: "2026-01-02T00:00:00.000Z",
};

export const REGISTRATION_INVITATION_CODE: RegistrationInvitationCodeView = {
  id: "00000000-0000-0000-0000-0000000000c1",
  name: "Community launch",
  max_uses: 100,
  used_count: 12,
  expires_at: "2030-01-01T00:00:00.000Z",
  enabled: true,
  user_group_id: DEFAULT_USER_GROUP.id,
  initial_balance_amount: "20.00",
  created_by: ADMIN_USER.id,
  last_used_at: "2026-07-26T12:00:00.000Z",
  created_at: "2026-07-01T00:00:00.000Z",
  updated_at: "2026-07-26T12:00:00.000Z",
};

export const NEW_API_KEY_SECRET = "sk-ag-test-secret-retrievable";

export const OWN_API_KEY: ApiKeyView = {
  id: "00000000-0000-0000-0000-000000000011",
  name: "dev key",
  secret: NEW_API_KEY_SECRET,
  status: "active",
  expires_at: "2027-01-01T00:00:00.000Z",
  allowed_group_ids: ["00000000-0000-0000-0000-000000000021"],
  allowed_channel_ids: [],
  requests_per_minute: 60,
  max_concurrent_requests: 4,
  quota_limit_amount: "10.00",
  quota_used_amount: "1.25",
  created_at: "2026-01-03T00:00:00.000Z",
  updated_at: "2026-01-03T00:00:00.000Z",
};

export const ADMIN_API_KEY: AdminApiKeyView = {
  ...OWN_API_KEY,
  user_id: ADMIN_USER.id,
  user_status: "active",
};

export const CHANNEL_GROUP: RoutingGroupView = {
  id: "00000000-0000-0000-0000-000000000021",
  name: "chat-primary",
  enabled: true,
  deleted_at: null,
  created_at: "2026-01-02T00:00:00.000Z",
  updated_at: "2026-01-02T00:00:00.000Z",
};

export const OWN_QUOTA: SelfQuotaCredentialView = {
  id: "00000000-0000-0000-0000-00000000c010",
  name: "00000000-0000-0000-0000-00000000c010",
  channel_ids: ["00000000-0000-0000-0000-00000000c011"],
  plan_type: "plus",
  observed_at: "2026-08-03T12:00:00Z",
  fresh_until: "2026-08-03T13:00:00Z",
  limits: [
    {
      id: "rolling-limit",
      scope: {},
      period: { kind: "rolling", duration_seconds: 10800 },
      state: "draining",
      used_ratio: "0.96",
      unit: { kind: "ratio" },
    },
    {
      id: "weekly-limit",
      scope: { models: ["alpha"] },
      period: { kind: "rolling", duration_seconds: 604800 },
      state: "available",
      used_ratio: "0.12",
      unit: { kind: "ratio" },
    },
  ],
};

export const OWN_QUOTA_HISTORY: SelfQuotaHistory = {
  credential_id: OWN_QUOTA.id,
  name: OWN_QUOTA.name,
  channel_ids: OWN_QUOTA.channel_ids,
  plan_type: OWN_QUOTA.plan_type,
  periods: [
    {
      resource_id: "rolling-limit",
      credential_id: OWN_QUOTA.id,
      provider_kind: "codex",
      period_start: "2026-08-03T09:00:00Z",
      period_end: "2026-08-03T12:00:00Z",
      observed_at: "2026-08-03T11:59:00Z",
      used_ratio: "0.96",
      unit: { kind: "ratio" },
    },
  ],
};

export const CHANNEL: LogicalChannelView = {
  id: "00000000-0000-0000-0000-000000000022",
  group_id: CHANNEL_GROUP.id,
  access_id: UPSTREAM_ACCESS.id,
  credential_id: "00000000-0000-0000-0000-000000000023",
  name: "upstream-a",
  enabled: true,
  deleted_at: null,
  allow_extra_credits: false,
  allowed_clients: [],
  lock_session: false,
  upstream_session_header: null,
  filter_client_metadata: false,
  upstream_user_agent: "",
  session_identity_mapping_enabled: false,
  route_decisions: [],
  binding_revision: "00000000-0000-0000-0000-000000000024",
  created_at: "2026-01-02T00:00:00.000Z",
  updated_at: "2026-01-02T00:00:00.000Z",
};

export const UPSTREAM_CREDENTIAL = {
  quota_threshold_percent: 95,
  transport_kind: null,
  session_identity_mapping_enabled: false,
  id: CHANNEL.credential_id!,
  name: "Shared upstream identity",
  provider_kind: "general" as const,
  kind: "bearer" as const,
  header_name: null,
  allowed_base_urls: [UPSTREAM_ACCESS.base_url],
  proxy_id: null,
  enabled: true,
  provider_managed: false,
  channel_ids: [CHANNEL.id],
  created_at: CHANNEL.created_at,
  updated_at: CHANNEL.updated_at,
};

export const UPSTREAM_CREDENTIAL_DETAIL = {
  ...UPSTREAM_CREDENTIAL,
  secret: "sk-upstream-test-secret",
};

export const API_KEY_OPTIONS: SelfApiKeyOptions = {
  policy_id: API_KEY_POLICY.id,
  policy_name: API_KEY_POLICY.name,
  policy_enabled: true,
  groups: [
    {
      id: CHANNEL_GROUP.id,
      name: CHANNEL_GROUP.name,
      api_formats: ["open_ai_chat_completions"],
      enabled: CHANNEL_GROUP.enabled,
    },
  ],
  channels: [
    {
      id: CHANNEL.id,
      channel_group_id: CHANNEL.group_id,
      channel_group_name: CHANNEL_GROUP.name,
      channel_group_enabled: CHANNEL_GROUP.enabled,
      api_formats: ["open_ai_chat_completions"],
      name: CHANNEL.name,
      enabled: CHANNEL.enabled,
      auto_disabled: false,
    },
  ],
};

export const MODEL: ControlPlaneModel = {
  id: "00000000-0000-0000-0000-000000000030",
  source_model_id: "openai/gpt-4o-mini",
  display_name: "GPT-4o mini",
  provider_name: "OpenAI",
  enabled: true,
  price_unit_tokens: 1_000_000,
  input_unit_price: "0.15",
  cached_input_unit_price: "0.075",
  cache_write_unit_price: "0.3",
  output_unit_price: "0.6",
  price_effective_at: "2026-01-01T00:00:00.000Z",
  advanced_billing: {
    long_context_tiers: [],
    request_multipliers: [],
  },
  last_synced_at: null,
  created_at: "2026-01-01T00:00:00.000Z",
  updated_at: "2026-01-01T00:00:00.000Z",
};

const MODEL_RULE: RoutingProfileView = {
  id: "00000000-0000-0000-0000-000000000024",
  model_id: MODEL.id,
  client_model: MODEL.source_model_id,
  model_display_name: MODEL.display_name,
  model_enabled: MODEL.enabled,
  created_at: "2026-01-02T00:00:00.000Z",
  updated_at: "2026-01-02T00:00:00.000Z",
};

export const REQUEST_LOG: RequestLogView = {
  id: "11111111-2222-4333-8444-555555555555",
  started_at: "2026-07-21T06:00:00Z",
  completed_at: "2026-07-21T06:00:01Z",
  user_id: ADMIN_USER.id,
  user_name: ADMIN_USER.display_name,
  api_key_id: OWN_API_KEY.id,
  request_source: "client",
  api_format: "open_ai_chat_completions",
  api_operation: "chat_completion",
  request_protocol: "sse",
  client_kind: "other",
  session_source: "none",
  session_id: null,
  client_model: MODEL_RULE.client_model,
  reasoning_effort: "high",
  requested_service_tier: "priority",
  service_tier: "priority",
  upstream_model: "wire-model",
  response_model: null,
  model_rule_id: "00000000-0000-0000-0000-000000000025",
  channel_group_id: CHANNEL_GROUP.id,
  channel_group_name: CHANNEL_GROUP.name,
  channel_id: CHANNEL.id,
  channel_name: CHANNEL.name,
  outcome: "succeeded",
  response_status_code: 200,
  ttft_ms: 100,
  total_duration_ms: 1_000,
  output_tokens_per_second: "4.4444",
  input_tokens: 12,
  cached_input_tokens: 2,
  cache_write_tokens: 0,
  output_tokens: 4,
  reasoning_tokens: 1,
  charged_amount: "0.0001",
  cost_amount: "0.0001",
  peak_pricing: false,
  error_code: null,
  error_summary: null,
  billed_at: "2026-07-21T06:00:02Z",
};

export const PROXY: ProxyView = {
  id: "00000000-0000-0000-0000-000000000026",
  name: "egress-1",
  proxy_url: "http://proxy.example:1080",
  no_proxy_hosts: ["internal.example"],
  enabled: true,
  credential_configured: false,
  created_at: "2026-01-01T00:00:00.000Z",
  updated_at: "2026-01-01T00:00:00.000Z",
};

export const PROXY_TEST_RESULT: ProxyTestResponse = {
  ip: "203.0.113.10",
  continent: "North America",
  continent_code: "NA",
  country: "United States",
  country_code: "US",
  region_code: "CA",
  region_name: "California",
  city: "Los Angeles",
  district: null,
  postal_code: "90001",
  latitude: 34.0522,
  longitude: -118.2437,
  timezone: "America/Los_Angeles",
  utc_offset_seconds: -25_200,
  currency: "USD",
  isp: "Example ISP",
  organization: "Example Organization",
  autonomous_system: "AS64500 Example",
  autonomous_system_name: "EXAMPLE",
  mobile: false,
  proxy: true,
  hosting: false,
  latency_ms: 42,
  rate_limit_remaining: 44,
  rate_limit_reset_seconds: 60,
};

export const CONFIG_TEMPLATE: ConfigTemplateView = {
  id: "00000000-0000-0000-0000-000000000027",
  name: "default-transform",
  description: "Default constrained transform document",
  api_format: "open_ai_chat_completions",
  enabled: true,
  created_at: "2026-01-01T00:00:00.000Z",
  updated_at: "2026-01-02T00:00:00.000Z",
};

export const CONFIG_TEMPLATE_DETAIL: ConfigTemplateDetailView = {
  ...CONFIG_TEMPLATE,
  document: {
    version: 1,
    api_format: "open_ai_chat_completions",
    request_headers: {
      set: {
        "x-template-source": "console-test",
      },
    },
  },
};

export const SYSTEM_SETTINGS: SystemSettings = {
  api_hosts: ["https://api.example.test/v1"],
  upstream: {
    default_transport: "go",
    connect_timeout_seconds: 10,
    response_header_timeout_seconds: 30,
    images_response_header_timeout_seconds: 300,
    standalone_web_search_response_header_timeout_seconds: 300,
    stream_idle_timeout_seconds: 90,
  },
  request_retry: {
    enabled: true,
    max_retries: 1,
    retryable_status_codes: [429, 503],
  },
  passive_health: {
    connection_failure_threshold: 3,
    cooldown_seconds: 30,
  },
  automatic_disable: {
    enabled: true,
    error_status_codes: [302, 500],
    error_message_keywords: ["quota exceeded"],
  },
  scheduled_testing: {
    mode: "off",
    auto_recover: false,
    interval_minutes: 5,
    prompt: "reply '1'",
  },
  session_affinity: {
    enabled: false,
    max_entries: 100_000,
    default_ttl_seconds: 3_600,
    rules: [],
  },
  websocket: {
    max_idle_connections: 128,
    idle_timeout_seconds: 300,
    max_connection_age_seconds: 3_300,
  },
  request_limits: {
    proxy_body_bytes: 134_217_728,
    websocket_message_bytes: 16_777_216,
    image_edit_body_bytes: 134_217_728,
    image_edit_file_bytes: 134_217_728,
  },
  diagnostics: {
    capture_anomalies: false,
    capture_upstream_response: false,
    skip_image_operations: true,
    max_response_body_bytes: 4_194_304,
    stream_tail_bytes: 65_536,
    retention_days: 7,
  },
  models_sync: {
    api_url: "https://models.dev/api.json",
    vercel_api_url: "https://ai-gateway.vercel.sh/v1/models",
    litellm_api_url:
      "https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json",
    request_timeout_seconds: 15,
    max_response_bytes: 10_485_760,
    max_model_metadata_bytes: 65_536,
    max_selections: 100,
  },
  updated_at: "2026-01-02T00:00:00.000Z",
};

export const CONTROL_PLANE_USER: ControlPlaneUser = {
  id: ADMIN_USER.id,
  email: ADMIN_USER.email,
  display_name: ADMIN_USER.display_name,
  role: "admin",
  status: "active",
  can_reissue_invitation: false,
  password_change_required: false,
  temporary_password_expires_at: null,
  user_group_id: USER_GROUP.id,
  default_api_key_policy_id: API_KEY_POLICY.id,
  effective_api_key_policy_id: API_KEY_POLICY.id,
  balance_amount: "12.50",
  created_at: "2026-01-01T00:00:00.000Z",
  updated_at: "2026-01-02T00:00:00.000Z",
};

export const CHANNEL_GROUP_STATUS_REPORT: ChannelGroupStatusReport = {
  window: "24h",
  started_at: "2026-07-20T14:00:00.000Z",
  ended_at: "2026-07-21T13:46:00.000Z",
  bucket_seconds: 1_800,
  models: [
    {
      api_format: "open_ai_chat_completions",
      model: MODEL.source_model_id,
      request_count: 120,
      success_rate: 0.975,
      p90_ttft_ms: 540,
      p50_tps: 31.2,
    },
  ],
  groups: [
    {
      id: CHANNEL_GROUP.id,
      api_format: "open_ai_chat_completions",
      name: CHANNEL_GROUP.name,
      enabled: CHANNEL_GROUP.enabled,
      models: [
        {
          api_format: "open_ai_chat_completions",
          model: MODEL.source_model_id,
          request_count: 120,
          success_rate: 0.975,
          p90_ttft_ms: 540,
          p50_tps: 31.2,
          history: [
            {
              started_at: "2026-07-21T13:30:00.000Z",
              request_count: 4,
              success_rate: 1,
              p90_ttft_ms: 510,
              p50_tps: 32,
            },
          ],
        },
      ],
    },
  ],
};

const PERSONAL_USAGE_COUNTS: Record<string, number> = {
  "2025-08-03": 1,
  "2025-08-04": 2,
  "2025-08-05": 3,
  "2025-08-06": 4,
  "2025-08-07": 5,
  "2025-08-08": 6,
  "2026-07-23": 3,
  "2026-07-24": 5,
  "2026-07-25": 8,
  "2026-07-26": 2,
  "2026-07-27": 4,
};

const PERSONAL_USAGE_DAYS: PersonalUsageReport["days"] = Array.from({ length: 365 }, (_, index) => {
  const date = new Date(Date.UTC(2025, 6, 28 + index)).toISOString().slice(0, 10);
  return {
    date,
    request_count: PERSONAL_USAGE_COUNTS[date] ?? 0,
  };
});

export const PERSONAL_USAGE_REPORT: PersonalUsageReport = {
  started_on: "2025-07-28",
  ended_on: "2026-07-27",
  total_request_count: 43,
  active_day_count: 11,
  current_streak_days: 5,
  longest_streak_days: 6,
  days: PERSONAL_USAGE_DAYS,
};

export const COST_STATISTICS_REPORT: CostStatisticsReport = {
  started_at: "2026-07-14T14:00:00.000Z",
  ended_at: "2026-07-21T14:00:00.000Z",
  granularity: "day",
  summary: {
    request_count: 18_878,
    priced_request_count: 18_800,
    total_tokens: 263_000_000,
    input_tokens: 210_000_000,
    cached_input_tokens: 84_000_000,
    cache_write_tokens: 12_000_000,
    output_tokens: 53_000_000,
    average_rpm: 1.87,
    average_tpm: 26_100,
    cost_amount: "1912.06",
  },
  buckets: [
    {
      started_at: "2026-07-20T00:00:00.000Z",
      request_count: 1_200,
      total_tokens: 16_000_000,
      cost_amount: "120.5",
      models: [
        {
          api_format: "open_ai_chat_completions",
          model: MODEL.source_model_id,
          request_count: 1_200,
          total_tokens: 16_000_000,
          cost_amount: "120.5",
        },
      ],
    },
    {
      started_at: "2026-07-21T00:00:00.000Z",
      request_count: 1_500,
      total_tokens: 18_000_000,
      cost_amount: "146.75",
      models: [
        {
          api_format: "open_ai_chat_completions",
          model: MODEL.source_model_id,
          request_count: 1_500,
          total_tokens: 18_000_000,
          cost_amount: "146.75",
        },
      ],
    },
  ],
  models: [
    {
      api_format: "open_ai_chat_completions",
      model: MODEL.source_model_id,
      request_count: 18_878,
      total_tokens: 263_000_000,
      input_tokens: 210_000_000,
      cached_input_tokens: 84_000_000,
      cache_write_tokens: 12_000_000,
      output_tokens: 53_000_000,
      success_rate: 0.975,
      cost_amount: "1912.06",
    },
  ],
  channels: [
    {
      id: CHANNEL.id,
      name: CHANNEL.name,
      request_count: 18_878,
      total_tokens: 263_000_000,
      input_tokens: 210_000_000,
      cached_input_tokens: 84_000_000,
      cache_write_tokens: 12_000_000,
      output_tokens: 53_000_000,
      success_rate: 0.975,
      cost_amount: "1912.06",
    },
  ],
};

export const OWN_COST_STATISTICS_REPORT: CostStatisticsReport = {
  ...COST_STATISTICS_REPORT,
  channels: [],
};

export const SPEND_LEADERBOARD_REPORT: SpendLeaderboardReport = {
  period: "day",
  period_start: "2026-07-21",
  period_end: "2026-07-22",
  refreshed_at: "2026-07-21T14:15:00.000Z",
  total_cost_amount: "1912.06",
  previous_period_start: "2026-07-20",
  next_period_start: null,
  entries: [
    {
      rank: 1,
      user_id: "00000000-0000-0000-0000-000000000201",
      display_name: "Ada Lovelace",
      request_count: 6_810,
      priced_request_count: 6_800,
      total_tokens: 98_300_000,
      cost_amount: "721.95",
    },
    {
      rank: 2,
      user_id: "00000000-0000-0000-0000-000000000202",
      display_name: "Diego Rivera",
      request_count: 5_024,
      priced_request_count: 5_000,
      total_tokens: 74_200_000,
      cost_amount: "602.12",
    },
    {
      rank: 3,
      user_id: "00000000-0000-0000-0000-000000000203",
      display_name: "Lin Qiao",
      request_count: 3_106,
      priced_request_count: 3_085,
      total_tokens: 51_400_000,
      cost_amount: "385.12",
    },
    {
      rank: 4,
      user_id: "00000000-0000-0000-0000-000000000204",
      display_name: "Mary Jackson",
      request_count: 2_938,
      priced_request_count: 2_915,
      total_tokens: 39_100_000,
      cost_amount: "202.87",
    },
  ],
};

export const SESSION_AFFINITY_CACHE_REPORT: SessionAffinityCacheReport = {
  enabled: false,
  max_entries: 100_000,
  total_entries: 0,
  rules: [],
};

export const SYSTEM_LOAD_REPORT: SystemLoadReport = {
  http_pool: {
    active_resources: 7,
    retired_resources_total: 1_234,
    go_transports: 3,
    go_idle_connections: 0,
    go_leases: 5,
    rust_idle_connections: null,
    rust_leases: null,
  },
  sampled_at: "2026-07-22T10:00:00.000Z",
  started_at: "2026-07-22T08:00:00.000Z",
  uptime_seconds: 7_200,
  host: {
    logical_cpu_count: 8,
    cpu_usage_percent: 42.5,
    load_average_1m: 1.25,
    load_average_5m: 1.1,
    load_average_15m: 0.95,
    memory_total_bytes: 17_179_869_184,
    memory_used_bytes: 8_589_934_592,
    memory_usage_percent: 50,
  },
  process: {
    cpu_usage_percent: 12.5,
    resident_memory_bytes: 536_870_912,
    resident_memory_percent: 3.125,
    open_file_descriptors: 96,
    threads: 18,
  },
  runtime: {
    tracked_api_keys: 12,
    requests_in_current_windows: 320,
    in_flight_requests: 7,
    routing_in_flight_requests: 6,
    tracked_channels: 4,
    cooling_down_channels: 1,
    half_open_channels: 0,
    session_affinity_entries: 128,
  },
  queues: {
    automatic_disable: {
      depth: 0,
      capacity: 1_024,
      utilization_percent: 0,
    },
  },
  configuration: {
    price_pending: false,
    available: true,
    generation: 12,
    last_success: "2026-01-01T00:00:00Z",
    last_error: "",
    changing: 0,
    revision: 3,
    applied: 3,
    unknown: false,
  },
  accounting: {
    active_intents: 12,
    pending_financial_retries: 0,
    reconciliation_required: 1,
    settled_total: 19_742,
    settlement_failures_total: 3,
    accounting_available: true,
  },
  request_log: {
    queue_depth: 8,
    queue_capacity: 256,
    written_total: 19_760,
    dropped_total: 7,
    write_failures_total: 2,
  },
  websocket: {
    active_downstream_sessions: 3,
    idle_upstream_connections: 12,
    leased_upstream_connections: 2,
    pool_capacity: 128,
    idle_pool_utilization_percent: 9.375,
    pool_hits_total: 900,
    pool_misses_total: 100,
    pool_discarded_total: 25,
    idle_timeout_seconds: 300,
    max_connection_age_seconds: 3_300,
  },
  image_body_spool: {
    active_files: 2,
    active_bytes: 67_108_864,
    available_bytes: 536_870_912_000,
    spooled_total: 48,
    spooled_bytes_total: 1_610_612_736,
    storage_failures_total: 0,
  },
  database: {
    control_plane: {
      size: 5,
      idle: 3,
      in_use: 2,
      capacity: 20,
      utilization_percent: 10,
    },
    request_log: {
      size: 4,
      idle: 2,
      in_use: 2,
      capacity: 4,
      utilization_percent: 50,
    },
  },
};

export const ROUTING_GROUP: RoutingGroupView = {
  id: "00000000-0000-0000-0000-000000001501",
  name: "Primary group",
  enabled: true,
  created_at: "2026-01-01T00:00:00Z",
  updated_at: "2026-01-02T00:00:00Z",
  deleted_at: null,
};

export const LOGICAL_CHANNEL: LogicalChannelView = {
  id: "00000000-0000-0000-0000-000000001601",
  group_id: ROUTING_GROUP.id,
  access_id: UPSTREAM_ACCESS.id,
  credential_id: UPSTREAM_CREDENTIAL.id,
  name: "Primary channel",
  enabled: true,
  allow_extra_credits: false,
  allowed_clients: [],
  lock_session: false,
  upstream_session_header: null,
  filter_client_metadata: false,
  upstream_user_agent: "",
  session_identity_mapping_enabled: false,
  route_decisions: [],
  binding_revision: "00000000-0000-0000-0000-000000001602",
  created_at: "2026-01-01T00:00:00Z",
  updated_at: "2026-01-02T00:00:00Z",
  deleted_at: null,
};

export const CHANNEL_CAPABILITY: ChannelCapabilityView = {
  id: "00000000-0000-0000-0000-000000001701",
  channel_id: LOGICAL_CHANNEL.id,
  settings: {
    operation: "responses",
    enabled: true,
    available_models: ["gpt-5", "gpt-5-mini"],
    request_compression: "default",
    responses_continuation: "off",
    test_model: null,
    test_pricing_model_id: null,
    auto_disable_allowed: false,
  },
  auto_disabled: false,
  auto_disable_reason: null,
  auto_disable_at: null,
  status_statistics_enabled: false,
  config_template_id: null,
  override_document: {},
  billing_multiplier: "1",
  revision: "00000000-0000-0000-0000-000000001702",
  created_at: "2026-01-01T00:00:00Z",
  updated_at: "2026-01-02T00:00:00Z",
  deleted_at: null,
};

export const OPERATION_RULE: OperationRuleView = {
  id: "00000000-0000-0000-0000-000000001801",
  model_routing_profile_id: "00000000-0000-0000-0000-000000001802",
  operation: "responses",
  enabled: true,
  routing_tiers: [
    {
      priority: 0,
      selection_strategy: "weighted_random",
      candidates: [
        {
          capability_id: CHANNEL_CAPABILITY.id,
          target_operation: "responses",
          upstream_model: "gpt-5",
          weight: 1,
        },
      ],
    },
  ],
  created_at: "2026-01-01T00:00:00Z",
  updated_at: "2026-01-02T00:00:00Z",
};

export const ROUTING_PROFILE = {
  id: OPERATION_RULE.model_routing_profile_id,
  model_id: MODEL.id,
  client_model: MODEL.source_model_id,
  model_display_name: MODEL.display_name,
  model_enabled: MODEL.enabled,
  created_at: OPERATION_RULE.created_at,
  updated_at: OPERATION_RULE.updated_at,
};

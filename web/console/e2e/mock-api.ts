import type { Page, Route } from "@playwright/test";
import type {
  AdminApiKeyView,
  ApiKeyView,
  ConsoleProfile,
  ConsoleSession,
  ConsoleUser,
  ControlPlaneModel,
  LogicalChannelView,
  RegisterInput,
  TopologySummaryResponse,
} from "../src/api/types";
import {
  PROVIDERS,
  OWN_COST_STATISTICS_REPORT,
  SYSTEM_LOAD_REPORT,
  SYSTEM_SETTINGS,
} from "../src/test/fixtures";

/**
 * Network-layer Console API mocks for e2e tests. Each handler returns
 * deterministic JSON so the SPA can be exercised in a real browser without
 * the Go binary or PostgreSQL. Keep the shapes aligned with
 * `docs/openapi/console-v1.yaml` and `src/test/fixtures.ts`.
 */

const ADMIN_PROFILE = {
  user: {
    id: "00000000-0000-0000-0000-000000000001",
    email: "admin@example.com",
    display_name: "Initial Admin",
    role: "admin" as const,
    password_change_required: false,
    temporary_password_expires_at: null,
    status: "active",
    balance_amount: "0.00",
    default_api_key_policy_id: null,
    created_at: "2026-01-01T00:00:00.000Z",
    updated_at: "2026-01-01T00:00:00.000Z",
  },
  access_token: "e2e-mock-access-token",
};

const TEMPORARY_PASSWORD_PROFILE = {
  user: {
    id: "00000000-0000-0000-0000-000000000003",
    email: "reset@example.com",
    display_name: "Password Reset User",
    role: "user" as const,
    password_change_required: true,
    temporary_password_expires_at: "2099-08-02T00:00:00.000Z",
    status: "active",
    balance_amount: "0.00",
    created_at: "2026-01-01T00:00:00.000Z",
    updated_at: "2026-01-01T00:00:00.000Z",
  },
  access_token: "e2e-password-change-access-token",
};

const RESET_COMPLETED_PROFILE = {
  user: {
    ...TEMPORARY_PASSWORD_PROFILE.user,
    password_change_required: false,
    temporary_password_expires_at: null,
  },
  access_token: "e2e-reset-completed-access-token",
};

export const E2E_MODEL = {
  id: "00000000-0000-0000-0000-000000000030",
  source_model_id: "deepseek/deepseek-chat",
  display_name: "DeepSeek Chat",
  provider_name: "DeepSeek",
  enabled: true,
  price_unit_tokens: 1_000_000,
  input_unit_price: "0.14",
  cached_input_unit_price: "0.014",
  cache_write_unit_price: "0",
  output_unit_price: "0.28",
  price_effective_at: "2026-08-24T00:00:00.000Z",
  advanced_billing: {
    long_context_tiers: [],
    request_multipliers: [],
    time_multipliers: [
      {
        label: "Weekday morning peak",
        weekdays: ["monday", "tuesday", "wednesday", "thursday", "friday"],
        start_time: "01:00",
        end_time: "04:00",
        multiplier: "2",
      },
    ],
  },
  last_synced_at: null,
  created_at: "2026-01-01T00:00:00.000Z",
  updated_at: "2026-08-24T00:00:00.000Z",
} satisfies ControlPlaneModel;

const E2E_SEARCH_MODEL = {
  ...E2E_MODEL,
  id: "00000000-0000-0000-0000-000000000130",
  source_model_id: "gateway-search-model",
  display_name: "Gateway Search",
};

const E2E_IMAGE_MODEL = {
  ...E2E_MODEL,
  id: "00000000-0000-0000-0000-000000000131",
  source_model_id: "gateway-image-model",
  display_name: "Gateway Image",
};

export const E2E_USER = {
  id: "00000000-0000-0000-0000-000000000090",
  email: "batch-user@example.test",
  display_name: "Batch User",
  role: "user" as const,
  status: "active",
  can_reissue_invitation: false,
  password_change_required: false,
  temporary_password_expires_at: null,
  user_group_id: "00000000-0000-0000-0000-000000000101",
  default_api_key_policy_id: null,
  effective_api_key_policy_id: "00000000-0000-0000-0000-000000000031",
  balance_amount: "10.00",
  created_at: "2026-01-01T00:00:00.000Z",
  updated_at: "2026-01-02T00:00:00.000Z",
};

export const E2E_ADMIN_USER_GROUP_ID = "00000000-0000-0000-0000-000000000102";

const E2E_ADMIN_USER = {
  ...E2E_USER,
  id: ADMIN_PROFILE.user.id,
  email: ADMIN_PROFILE.user.email,
  display_name: ADMIN_PROFILE.user.display_name,
  role: "admin",
  user_group_id: E2E_ADMIN_USER_GROUP_ID,
};

const E2E_USER_GROUPS = [
  {
    id: "00000000-0000-0000-0000-000000000101",
    name: "Default Users",
    description: "Default group for newly invited users.",
    default_api_key_policy_id: "00000000-0000-0000-0000-000000000031",
    visible_codex_quota_group_ids: [],
    system_role: "user",
    member_count: 1,
    created_at: "2026-01-01T00:00:00.000Z",
    updated_at: "2026-01-02T00:00:00.000Z",
  },
  {
    id: E2E_ADMIN_USER_GROUP_ID,
    name: "Default Administrators",
    description: "Default group for newly invited administrators.",
    default_api_key_policy_id: "00000000-0000-0000-0000-000000000031",
    visible_codex_quota_group_ids: [],
    system_role: "admin",
    member_count: 1,
    created_at: "2026-01-01T00:00:00.000Z",
    updated_at: "2026-01-02T00:00:00.000Z",
  },
];

const E2E_API_KEY_POLICY = {
  id: "00000000-0000-0000-0000-000000000031",
  name: "default",
  allowed_group_ids: ["00000000-0000-0000-0000-000000000021"],
  allowed_channel_ids: [],
  enabled: true,
  created_at: "2026-01-01T00:00:00.000Z",
  updated_at: "2026-01-02T00:00:00.000Z",
};

const E2E_REGISTRATION_CODE = {
  id: "00000000-0000-0000-0000-0000000000c1",
  name: "Community launch",
  max_uses: 100,
  used_count: 12,
  expires_at: "2030-01-01T00:00:00.000Z",
  enabled: true,
  user_group_id: E2E_USER_GROUPS[0].id,
  initial_balance_amount: "20.00",
  created_by: ADMIN_PROFILE.user.id,
  last_used_at: "2026-07-26T12:00:00.000Z",
  created_at: "2026-07-01T00:00:00.000Z",
  updated_at: "2026-07-26T12:00:00.000Z",
};

const E2E_SESSIONS: ConsoleSession[] = [
  {
    id: "00000000-0000-0000-0000-0000000000e1",
    user_agent:
      "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 Version/18.0 Safari/605.1.15",
    created_at: "2026-07-27T08:00:00.000Z",
    last_seen_at: "2026-07-27T10:00:00.000Z",
    expires_at: "2099-08-26T08:00:00.000Z",
    revoked_at: null,
    state: "active",
    is_current: true,
  },
  {
    id: "00000000-0000-0000-0000-0000000000e2",
    user_agent: "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Firefox/128.0",
    created_at: "2026-07-26T08:00:00.000Z",
    last_seen_at: "2026-07-27T09:00:00.000Z",
    expires_at: "2099-08-25T08:00:00.000Z",
    revoked_at: null,
    state: "active",
    is_current: false,
  },
  {
    id: "00000000-0000-0000-0000-0000000000e3",
    user_agent: "curl/8.7.1 (Linux)",
    created_at: "2026-01-05T10:00:00.000Z",
    last_seen_at: "2026-01-05T10:00:00.000Z",
    expires_at: "2026-01-12T10:00:00.000Z",
    revoked_at: "2026-01-06T10:00:00.000Z",
    state: "revoked",
    is_current: false,
  },
];

export const E2E_API_KEY_SECRET = "sk-e2e-retrievable-api-key";
export const E2E_API_KEY = {
  id: "00000000-0000-0000-0000-000000000011",
  name: "e2e key",
  secret: E2E_API_KEY_SECRET,
  status: "active",
  expires_at: null,
  allowed_group_ids: ["00000000-0000-0000-0000-000000000021"],
  allowed_channel_ids: [],
  requests_per_minute: 60,
  max_concurrent_requests: 4,
  quota_limit_amount: "10.00",
  quota_used_amount: "1.25",
  created_at: "2026-01-03T00:00:00.000Z",
  updated_at: "2026-01-03T00:00:00.000Z",
} satisfies ApiKeyView;
const E2E_ADMIN_API_KEY = {
  ...E2E_API_KEY,
  user_id: E2E_USER.id,
  user_status: E2E_USER.status,
} satisfies AdminApiKeyView;
export const E2E_CODEX_GROUP_ID = "00000000-0000-0000-0000-00000000c001";
export const E2E_CODEX_CREDENTIAL_ID = "00000000-0000-0000-0000-00000000c002";

export const E2E_STANDARD_CHANNEL_ID = "00000000-0000-0000-0000-000000000030";

export const E2E_ROUTING_GROUP_ID = "00000000-0000-0000-0000-0000000002a0";

const E2E_ROUTING_GROUPS = [
  {
    id: E2E_ROUTING_GROUP_ID,
    name: "Standard group",
    enabled: true,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-02T00:00:00Z",
    deleted_at: null,
  },
  {
    id: E2E_CODEX_GROUP_ID,
    name: "Codex subscriptions",
    enabled: true,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-02T00:00:00Z",
    deleted_at: null,
  },
];

export const E2E_CHANNEL_ETAG = '"2026-01-02T00:00:00.000000Z"';
const subscription = {
  model: "gpt-5",
  operation: "responses",
  state: "available",
  reason: "funding",
  funding_kind: "subscription",
  retry_at: null,
} as const;
const E2E_LOGICAL_CHANNELS: LogicalChannelView[] = [
  {
    id: E2E_STANDARD_CHANNEL_ID,
    group_id: E2E_ROUTING_GROUP_ID,
    access_id: "00000000-0000-0000-0000-0000000000a1",
    credential_id: null,
    name: "Upstream A",
    enabled: true,
    allow_extra_credits: false,
    allowed_clients: [],
    lock_session: false,
    upstream_session_header: null,
    filter_client_metadata: false,
    upstream_user_agent: "",
    route_decisions: [
      {
        model: "gpt-5",
        operation: "chat_completion",
        state: "available",
        reason: "unmetered",
        funding_kind: "",
        retry_at: null,
      },
    ],
    binding_revision: "00000000-0000-0000-0000-0000000000b1",
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-02T00:00:00Z",
    deleted_at: null,
  },
  {
    id: E2E_CODEX_CREDENTIAL_ID,
    group_id: E2E_CODEX_GROUP_ID,
    access_id: E2E_CODEX_GROUP_ID,
    credential_id: E2E_CODEX_CREDENTIAL_ID,
    name: "Personal Plus",
    enabled: true,
    allow_extra_credits: true,
    allowed_clients: [],
    lock_session: false,
    upstream_session_header: null,
    filter_client_metadata: false,
    upstream_user_agent: "",
    route_decisions: [
      subscription,
      { ...subscription, model: "credits-model", funding_kind: "extra_credits" },
      { ...subscription, model: "spent-model", state: "exhausted" },
      {
        model: "busy-model",
        operation: "responses-ws",
        state: "cooling",
        reason: "rate_limit",
        funding_kind: "",
        retry_at: "2030-01-15T10:00:00Z",
      },
    ],
    binding_revision: "00000000-0000-0000-0000-0000000000b2",
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-02T00:00:00Z",
    deleted_at: null,
  },
];

export const E2E_CAPABILITY_ETAG = '"2026-01-03T00:00:00.000000Z"';
const E2E_CHANNEL_CAPABILITIES = [
  {
    id: "00000000-0000-0000-0000-0000000000c1",
    channel_id: E2E_STANDARD_CHANNEL_ID,
    settings: {
      operation: "chat_completion",
      enabled: true,
      available_models: ["gpt-5"],
      request_compression: "default",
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
    revision: "00000000-0000-0000-0000-0000000000c2",
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-03T00:00:00Z",
    deleted_at: null,
  },
];

const E2E_OPERATION_RULES = [
  {
    id: "00000000-0000-0000-0000-0000000000d1",
    model_routing_profile_id: "00000000-0000-0000-0000-0000000000d2",
    operation: "chat_completion",
    enabled: true,
    routing_tiers: [
      {
        priority: 0,
        selection_strategy: "weighted_random",
        candidates: [
          {
            capability_id: "00000000-0000-0000-0000-0000000000c1",
            upstream_model: "gpt-5",
            weight: 1,
          },
        ],
      },
    ],
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-02T00:00:00Z",
  },
];

export const E2E_CODEX_CREDENTIAL = {
  provider_kind: "codex",
  id: E2E_CODEX_CREDENTIAL_ID,
  channel_ids: [E2E_CODEX_CREDENTIAL_ID],
  label: "Personal Plus",
  email: "codex@example.test",
  account_id: "account-123",
  user_id: "user-123",
  plan_type: "plus",
  is_fedramp: false,
  access_token_expires_at: "2026-07-29T15:00:00.000Z",
  last_refreshed_at: "2026-07-29T12:00:00.000Z",
  quota_threshold_percent: 95,
  auth_status: "valid",
  last_error_code: null,
  last_error_summary: null,
  proxy_id: null,
  enabled: true,
  available_models: ["gpt-5-codex"],
  created_at: "2026-07-29T12:00:00.000Z",
  updated_at: "2026-07-29T12:00:00.000Z",
};

const E2E_COST_STATISTICS = {
  started_at: "2026-07-01T00:00:00.000Z",
  ended_at: "2026-07-24T12:00:00.000Z",
  granularity: "day",
  summary: {
    request_count: 12,
    priced_request_count: 12,
    total_tokens: 1_200_000,
    input_tokens: 900_000,
    cached_input_tokens: 300_000,
    cache_write_tokens: 20_000,
    output_tokens: 300_000,
    average_rpm: 0.5,
    average_tpm: 50_000,
    cost_amount: "1912.06",
  },
  buckets: [],
  models: [],
  channels: [],
};

const E2E_PERSONAL_USAGE_COUNTS: Record<string, number> = {
  "2026-07-24": 2,
  "2026-07-25": 4,
  "2026-07-26": 1,
  "2026-07-27": 6,
};

const E2E_PERSONAL_USAGE = {
  started_on: "2025-07-28",
  ended_on: "2026-07-27",
  total_request_count: 13,
  active_day_count: 4,
  current_streak_days: 4,
  longest_streak_days: 4,
  days: Array.from({ length: 365 }, (_, index) => {
    const date = new Date(Date.UTC(2025, 6, 28 + index)).toISOString().slice(0, 10);
    return {
      date,
      request_count: E2E_PERSONAL_USAGE_COUNTS[date] ?? 0,
    };
  }),
};

const E2E_SYSTEM_LOAD = {
  configuration: SYSTEM_LOAD_REPORT.configuration,
  http_pool: SYSTEM_LOAD_REPORT.http_pool,
  sampled_at: "2026-07-27T10:00:00.000Z",
  started_at: "2026-07-27T08:00:00.000Z",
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
    enabled: true,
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

const E2E_PROXY_TEST_RESULT = {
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
  isp: "E2E ISP",
  organization: "E2E Organization",
  autonomous_system: "AS64500 E2E",
  autonomous_system_name: "E2E",
  mobile: false,
  proxy: true,
  hosting: false,
  latency_ms: 42,
  rate_limit_remaining: 44,
  rate_limit_reset_seconds: 60,
};

const E2E_SPEND_LEADERBOARD = {
  period: "day",
  period_start: "2026-07-24",
  period_end: "2026-07-25",
  refreshed_at: "2026-07-24T12:15:00.000Z",
  total_cost_amount: "1912.06",
  previous_period_start: "2026-07-23",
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
  ],
};

const E2E_PERSONAL_REQUEST_LOG = {
  id: "00000000-0000-0000-0000-0000000000f1",
  started_at: "2026-07-28T10:00:00.000Z",
  completed_at: "2026-07-28T10:00:01.000Z",
  user_id: ADMIN_PROFILE.user.id,
  user_name: null,
  api_key_id: "00000000-0000-0000-0000-000000000011",
  request_source: "client",
  api_format: "open_ai_responses",
  api_operation: "responses",
  request_protocol: "sse",
  client_kind: "codex",
  session_source: "session-id",
  session_id: "synthetic-session-0123456789abcdef",
  client_model: "gateway-e2e-model",
  reasoning_effort: "high",
  requested_service_tier: "priority",
  service_tier: "priority",
  upstream_model: "upstream-e2e-model",
  response_model: null,
  model_rule_id: "00000000-0000-0000-0000-0000000000f2",
  outcome: "failed",
  response_status_code: 429,
  ttft_ms: 120,
  total_duration_ms: 1_000,
  output_tokens_per_second: "4.5455",
  input_tokens: 12,
  cached_input_tokens: 2,
  cache_write_tokens: 0,
  output_tokens: 4,
  reasoning_tokens: 1,
  charged_amount: "0.00010000",
  cost_amount: "0.00010000",
  peak_pricing: true,
  error_code: "rate_limit_exceeded",
  error_summary: "Upstream rate limit exceeded.",
  billed_at: "2026-07-28T10:00:02.000Z",
};

export const E2E_SYSTEM_REQUEST_LOG = {
  ...E2E_PERSONAL_REQUEST_LOG,
  user_id: E2E_USER.id,
  user_name: E2E_USER.display_name,
  channel_group_id: "00000000-0000-0000-0000-000000000021",
  channel_group_name: "chat-primary",
  channel_id: "00000000-0000-0000-0000-000000000022",
  channel_name: "upstream-channel-name-long-enough-to-overflow-the-request-log-column",
};

function paginateMock<T>(items: T[], url: URL, includeTotal = false) {
  const limit = Math.max(1, Number(url.searchParams.get("limit") ?? 50) || 50);
  const offset = Math.max(0, Number(url.searchParams.get("cursor") ?? 0) || 0);
  const slice = items.slice(offset, offset + limit);
  const nextOffset = offset + slice.length;
  return {
    items: slice,
    next_cursor: nextOffset < items.length ? String(nextOffset) : null,
    ...(includeTotal ? { total: items.length } : {}),
  };
}

export async function mockConsoleApi(page: Page): Promise<void> {
  let authenticated = false;
  let resetCredits = 2;
  const oauthCredential = { ...E2E_CODEX_CREDENTIAL };
  let session: { user: ConsoleUser & ConsoleProfile; access_token: string } = ADMIN_PROFILE;
  const issuedSession = () => ({ ...session, token_type: "Bearer", expires_in: 900 });
  const sessions = structuredClone(E2E_SESSIONS);
  await page.route("**/console/v1/**", (route: Route) => {
    const url = new URL(route.request().url());
    const method = route.request().method();
    const path = url.pathname;

    if (path === "/console/v1/auth/login" && method === "POST") {
      // The SPA stores the access token from the response body. This in-memory
      // flag stands in for the HttpOnly refresh cookie after a full reload.
      const input = route.request().postDataJSON() as { email?: string };
      if (input.email === TEMPORARY_PASSWORD_PROFILE.user.email)
        session = TEMPORARY_PASSWORD_PROFILE;
      else if (input.email === E2E_USER.email)
        session = { user: E2E_USER, access_token: "e2e-user-token" };
      else if (input.email === ADMIN_PROFILE.user.email) session = ADMIN_PROFILE;
      else return route.fulfill({ status: 401, json: { error: "Unauthorized" } });
      authenticated = true;
      return route.fulfill({ json: issuedSession() });
    }
    if (path === "/console/v1/auth/register" && method === "POST") {
      const { email, display_name } = route.request().postDataJSON() as RegisterInput;
      session = {
        user: { ...E2E_USER, email, display_name },
        access_token: "e2e-registered-user-token",
      };
      authenticated = true;
      return route.fulfill({ json: issuedSession() });
    }
    if (path === "/console/v1/auth/refresh" && method === "POST") {
      if (authenticated) {
        return route.fulfill({ json: issuedSession() });
      }
      // Start unauthenticated so the login page renders; the login or
      // registration POST above establishes the mocked refresh session.
      return route.fulfill({
        status: 401,
        json: { error: "Unauthorized" },
      });
    }
    if (
      !authenticated ||
      route.request().headers().authorization !== `Bearer ${session.access_token}`
    ) {
      return route.fulfill({ status: 401, json: { error: "Unauthorized" } });
    }
    if (path === "/console/v1/auth/logout" && method === "POST") {
      authenticated = false;
      return route.fulfill({ status: 204 });
    }
    if (path === "/console/v1/auth/complete-password-reset" && method === "POST") {
      session = RESET_COMPLETED_PROFILE;
      return route.fulfill({ json: issuedSession() });
    }
    if (path === "/console/v1/me" && method === "GET") {
      return route.fulfill({ status: 200, json: session.user });
    }
    if (path === "/console/v1/me/sessions" && method === "GET") {
      return route.fulfill({ status: 200, json: sessions });
    }
    const targetSession = sessions.find(({ id }) => path === `/console/v1/me/sessions/${id}`);
    if (targetSession && method === "DELETE") {
      targetSession.state = "revoked";
      targetSession.revoked_at = "2026-07-28T12:00:00.000Z";
      if (targetSession.is_current) authenticated = false;
      return route.fulfill({ status: 204 });
    }
    if (path === "/console/v1/me/usage" && method === "GET") {
      return route.fulfill({ status: 200, json: E2E_PERSONAL_USAGE });
    }
    if (path === "/console/v1/me/quotas" && method === "GET") {
      return route.fulfill({
        status: 200,
        json: [
          {
            id: E2E_CODEX_CREDENTIAL_ID,
            name: E2E_CODEX_CREDENTIAL_ID,
            channel_ids: [E2E_CODEX_CREDENTIAL_ID],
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
          },
        ],
      });
    }
    if (path === `/console/v1/me/quotas/${E2E_CODEX_CREDENTIAL_ID}/history` && method === "GET") {
      return route.fulfill({
        status: 200,
        json: {
          credential_id: E2E_CODEX_CREDENTIAL_ID,
          name: E2E_CODEX_CREDENTIAL_ID,
          channel_ids: [E2E_CODEX_CREDENTIAL_ID],
          plan_type: "plus",
          periods: [
            {
              resource_id: "rolling-limit",
              credential_id: E2E_CODEX_CREDENTIAL_ID,
              provider_kind: "codex",
              period_start: "2026-08-03T09:00:00Z",
              period_end: "2026-08-03T12:00:00Z",
              observed_at: "2026-08-03T11:59:00Z",
              used_ratio: "0.96",
              unit: { kind: "ratio" },
            },
          ],
        },
      });
    }
    if (path === "/console/v1/me/request-logs" && method === "GET") {
      const model = url.searchParams.get("model");
      const log = { ...E2E_PERSONAL_REQUEST_LOG, user_id: session.user.id };
      const rows = !model || model === log.client_model ? [log] : [];
      return route.fulfill({ status: 200, json: paginateMock(rows, url) });
    }
    if (path === `/console/v1/me/request-logs/${E2E_PERSONAL_REQUEST_LOG.id}` && method === "GET") {
      return route.fulfill({
        status: 200,
        json: { ...E2E_PERSONAL_REQUEST_LOG, user_id: session.user.id },
      });
    }
    if (path === "/console/v1/users" && method === "GET") {
      const q = (url.searchParams.get("q") ?? "").trim().toLowerCase();
      const rows = [E2E_USER, E2E_ADMIN_USER].filter(
        (user) =>
          !q || [user.display_name, user.email].some((value) => value?.toLowerCase().includes(q)),
      );
      return route.fulfill({ status: 200, json: paginateMock(rows, url, true) });
    }
    if (path === `/console/v1/users/${E2E_USER.id}` && method === "GET") {
      return route.fulfill({
        status: 200,
        headers: { ETag: `"${E2E_USER.updated_at}"` },
        json: E2E_USER,
      });
    }
    if (path === `/console/v1/users/${E2E_USER.id}` && method === "PATCH") {
      return route.fulfill({
        status: 200,
        json: {
          id: E2E_USER.id,
          correlation_id: "00000000-0000-0000-0000-000000000092",
        },
      });
    }
    if (path === "/console/v1/api-keys" && method === "GET") {
      const q = (url.searchParams.get("q") ?? "").trim().toLowerCase();
      const userId = url.searchParams.get("user_id");
      const status = url.searchParams.get("status");
      const rows = [E2E_ADMIN_API_KEY].filter(
        (key) =>
          (!userId || key.user_id === userId) &&
          (!status || key.status === status) &&
          (!q || key.name.toLowerCase().includes(q)),
      );
      return route.fulfill({ status: 200, json: paginateMock(rows, url, true) });
    }
    if (path === `/console/v1/api-keys/${E2E_API_KEY.id}` && method === "GET") {
      return route.fulfill({
        status: 200,
        headers: { ETag: `"${E2E_API_KEY.updated_at}"` },
        json: E2E_ADMIN_API_KEY,
      });
    }
    if (path === "/console/v1/user-groups" && method === "GET") {
      return route.fulfill({ status: 200, json: E2E_USER_GROUPS });
    }
    if (path === `/console/v1/user-groups/${E2E_USER_GROUPS[1].id}` && method === "GET") {
      return route.fulfill({
        status: 200,
        headers: { ETag: `"${E2E_USER_GROUPS[1].updated_at}"` },
        json: E2E_USER_GROUPS[1],
      });
    }
    if (path === `/console/v1/user-groups/${E2E_USER_GROUPS[1].id}` && method === "PUT") {
      return route.fulfill({
        status: 200,
        json: {
          id: E2E_USER_GROUPS[1].id,
          correlation_id: "00000000-0000-0000-0000-000000000103",
        },
      });
    }
    if (path === "/console/v1/registration-invitation-codes" && method === "GET") {
      return route.fulfill({ status: 200, json: [E2E_REGISTRATION_CODE] });
    }
    if (path === "/console/v1/registration-invitation-codes" && method === "POST") {
      return route.fulfill({
        status: 201,
        json: {
          id: E2E_REGISTRATION_CODE.id,
          invitation_code: "COMMUNITY-ACCESS-2026",
          correlation_id: "00000000-0000-0000-0000-0000000000c2",
        },
      });
    }
    if (
      path === `/console/v1/registration-invitation-codes/${E2E_REGISTRATION_CODE.id}` &&
      method === "GET"
    ) {
      return route.fulfill({
        status: 200,
        headers: { ETag: `"${E2E_REGISTRATION_CODE.updated_at}"` },
        json: E2E_REGISTRATION_CODE,
      });
    }
    if (
      path === `/console/v1/registration-invitation-codes/${E2E_REGISTRATION_CODE.id}` &&
      method === "PUT"
    ) {
      return route.fulfill({
        status: 200,
        json: {
          id: E2E_REGISTRATION_CODE.id,
          correlation_id: "00000000-0000-0000-0000-0000000000c3",
        },
      });
    }
    if (path === "/console/v1/api-key-policies" && method === "GET") {
      return route.fulfill({ status: 200, json: [E2E_API_KEY_POLICY] });
    }
    if (path === "/console/v1/model-options" && method === "GET") {
      return route.fulfill({
        status: 200,
        json: [E2E_MODEL, E2E_SEARCH_MODEL, E2E_IMAGE_MODEL]
          .map((model) => model.source_model_id)
          .sort(),
      });
    }
    if (path === "/console/v1/models" && method === "GET") {
      return route.fulfill({
        status: 200,
        json: [E2E_MODEL, E2E_SEARCH_MODEL, E2E_IMAGE_MODEL],
      });
    }
    if (path === `/console/v1/models/${E2E_MODEL.id}` && method === "GET") {
      return route.fulfill({
        status: 200,
        headers: { ETag: `"${E2E_MODEL.updated_at}"` },
        json: E2E_MODEL,
      });
    }
    if (path === `/console/v1/models/${E2E_MODEL.id}/workspace` && method === "GET") {
      return route.fulfill({
        status: 200,
        json: {
          model: E2E_MODEL,
          model_etag: `"${E2E_MODEL.updated_at}"`,
          profile: {
            id: E2E_OPERATION_RULES[0].model_routing_profile_id,
            model_id: E2E_MODEL.id,
            client_model: E2E_MODEL.source_model_id,
            model_display_name: E2E_MODEL.display_name,
            model_enabled: true,
            created_at: "2026-01-01T00:00:00Z",
            updated_at: "2026-01-02T00:00:00Z",
          },
          operation_rules: E2E_OPERATION_RULES,
        },
      });
    }
    if (path === `/console/v1/models/${E2E_MODEL.id}` && method === "PUT") {
      return route.fulfill({
        status: 200,
        json: {
          id: E2E_MODEL.id,
          correlation_id: "00000000-0000-0000-0000-000000000030",
        },
      });
    }
    if (path === `/console/v1/models/${E2E_MODEL.id}` && method === "DELETE") {
      return route.fulfill({
        status: 200,
        json: {
          id: E2E_MODEL.id,
          correlation_id: "00000000-0000-0000-0000-000000000031",
        },
      });
    }
    if (path === "/console/v1/network/proxies" && method === "GET") {
      return route.fulfill({ status: 200, json: [] });
    }
    if (path === "/console/v1/transforms/templates" && method === "GET") {
      return route.fulfill({ status: 200, json: [] });
    }
    if (path === "/console/v1/users/batch" && method === "POST") {
      return route.fulfill({
        status: 200,
        json: {
          updated_ids: [E2E_USER.id],
          correlation_id: "00000000-0000-0000-0000-000000000091",
        },
      });
    }
    if (path === "/console/v1/me/api-keys" && method === "GET") {
      const q = (url.searchParams.get("q") ?? "").trim().toLowerCase();
      const status = url.searchParams.get("status");
      const rows = [E2E_API_KEY].filter(
        (key) => (!status || key.status === status) && (!q || key.name.toLowerCase().includes(q)),
      );
      return route.fulfill({
        status: 200,
        json: paginateMock(rows, url, true),
      });
    }
    if (path === `/console/v1/me/api-keys/${E2E_API_KEY.id}` && method === "GET") {
      return route.fulfill({
        status: 200,
        headers: { ETag: `"${E2E_API_KEY.updated_at}"` },
        json: E2E_API_KEY,
      });
    }
    if (path === `/console/v1/me/api-keys/${E2E_API_KEY.id}` && method === "DELETE") {
      return route.fulfill({
        status: 200,
        json: {
          id: E2E_API_KEY.id,
          correlation_id: "00000000-0000-0000-0000-000000000012",
        },
      });
    }
    if (path === "/console/v1/me/api-hosts" && method === "GET") {
      return route.fulfill({
        status: 200,
        json: { api_hosts: ["https://api.e2e.example.test/v1"] },
      });
    }
    if (path === "/console/v1/statistics/channel-group-status" && method === "GET") {
      return route.fulfill({
        status: 200,
        json: {
          window: "24h",
          started_at: "2026-07-23T00:00:00.000Z",
          ended_at: "2026-07-24T00:00:00.000Z",
          bucket_seconds: 3600,
          models: [],
          groups: [],
        },
      });
    }
    if (path === "/console/v1/statistics/costs/summary" && method === "GET") {
      return route.fulfill({ status: 200, json: OWN_COST_STATISTICS_REPORT.summary });
    }
    if (path === "/console/v1/statistics/costs" && method === "GET") {
      return route.fulfill({
        status: 200,
        json: OWN_COST_STATISTICS_REPORT,
      });
    }
    if (path === "/console/v1/system/statistics/costs" && method === "GET") {
      return route.fulfill({ status: 200, json: E2E_COST_STATISTICS });
    }
    if (path === "/console/v1/statistics/spend-leaderboard" && method === "GET") {
      return route.fulfill({ status: 200, json: E2E_SPEND_LEADERBOARD });
    }
    if (path === "/console/v1/system/load" && method === "GET") {
      return route.fulfill({ status: 200, json: E2E_SYSTEM_LOAD });
    }
    if (path === "/console/v1/routing/upstream-credentials/oauth" && method === "GET") {
      return route.fulfill({
        status: 200,
        json: [oauthCredential],
      });
    }
    if (
      path ===
        `/console/v1/routing/upstream-credentials/${E2E_CODEX_CREDENTIAL_ID}/quota/refresh` &&
      method === "POST"
    ) {
      oauthCredential.updated_at = "2026-07-29T12:01:00.000Z";
      return route.fulfill({ status: 204 });
    }
    if (
      path === `/console/v1/routing/upstream-credentials/${E2E_CODEX_CREDENTIAL_ID}/quota/reset` &&
      method === "POST"
    ) {
      resetCredits -= 1;
      oauthCredential.updated_at = "2026-07-29T12:02:00.000Z";
      return route.fulfill({
        status: 200,
        json: {
          outcome: "reset",
          windows_reset: 2,
          quota_refreshed: true,
          correlation_id: "00000000-0000-0000-0000-00000000c004",
        },
      });
    }
    const quotaPath = `/console/v1/routing/upstream-credentials/${E2E_CODEX_CREDENTIAL_ID}/quota`;
    if (path === quotaPath && method === "GET")
      return route.fulfill({
        json: {
          credential_id: E2E_CODEX_CREDENTIAL_ID,
          provider_kind: "codex",
          fresh_until: "2099-01-01T00:00:00Z",
          last_error_code: null,
          snapshot: {
            observed_at: E2E_CODEX_CREDENTIAL.updated_at,
            limits: [
              {
                id: "primary",
                scope: {},
                state: "draining",
                unit: { kind: "ratio" },
                used_ratio: "0.96",
                period: { kind: "rolling", duration_seconds: 18000 },
              },
              {
                id: "special",
                scope: { models: ["model-alpha"], operations: ["responses"] },
                state: "available",
                unit: { kind: "request" },
                remaining: "23",
                period: { kind: "calendar" },
              },
            ],
            balances: [
              {
                id: "credits",
                kind: "unknown",
                scope: {},
                remaining: "4.7500",
                unit: { kind: "credit", credit_id: "points" },
              },
            ],
            benefits: [
              {
                id: "priority",
                kind: "priority_pass",
                status: "available",
                scope: {},
                available_count: 7,
              },
              {
                id: "empty",
                kind: "quota_reset",
                status: "available",
                scope: {},
                available_count: 0,
              },
              {
                id: "expired",
                kind: "quota_reset",
                status: "available",
                scope: {},
                available_count: 3,
                expires_at: "2020-01-01T00:00:00Z",
              },
              {
                id: "reset",
                kind: "quota_reset",
                status: "available",
                scope: {},
                available_count: resetCredits,
              },
            ],
          },
        },
      });
    if (path === `${quotaPath}/history` && method === "GET")
      return route.fulfill({
        json: {
          periods: [
            {
              provider_kind: "codex",
              credential_id: E2E_CODEX_CREDENTIAL_ID,
              resource_id: "primary",
              period_end: E2E_CODEX_CREDENTIAL.updated_at,
              observed_at: E2E_CODEX_CREDENTIAL.updated_at,
              used_ratio: "0.96",
              unit: { kind: "ratio" },
            },
          ],
        },
      });
    if (path === "/console/v1/routing/upstream-credentials/oauth/batch" && method === "POST") {
      return route.fulfill({
        status: 200,
        json: {
          updated_ids: [E2E_CODEX_CREDENTIAL_ID],
          correlation_id: "00000000-0000-0000-0000-00000000c003",
        },
      });
    }
    if (path === "/console/v1/routing/upstream-credentials" && method === "GET") {
      return route.fulfill({
        status: 200,
        json: [
          {
            id: E2E_CODEX_CREDENTIAL_ID,
            name: "Personal Plus",
            provider_kind: "codex",
            kind: "oauth",
            header_name: null,
            allowed_base_urls: ["https://codex.test"],
            enabled: true,
            provider_managed: true,
            channel_ids: [E2E_CODEX_CREDENTIAL_ID],
            created_at: "2026-01-01T00:00:00Z",
            updated_at: "2026-01-02T00:00:00Z",
          },
        ],
      });
    }
    if (path === "/console/v1/routing/accesses" && method === "GET") {
      return route.fulfill({
        status: 200,
        json: [
          {
            id: E2E_LOGICAL_CHANNELS[0].access_id,
            name: "General access",
            provider_kind: "general",
            transport_kind: "go",
            base_url: "https://upstream.test",
            proxy_id: null,
            enabled: true,
            connect_timeout_ms: null,
            response_header_timeout_ms: null,
            stream_idle_timeout_ms: null,
            revision: "00000000-0000-0000-0000-0000000000a3",
            created_at: "2026-01-01T00:00:00Z",
            updated_at: "2026-01-02T00:00:00Z",
            deleted_at: null,
          },
          {
            id: E2E_CODEX_GROUP_ID,
            name: "Codex access",
            provider_kind: "codex",
            transport_kind: "go",
            base_url: "https://codex.test",
            proxy_id: null,
            enabled: true,
            connect_timeout_ms: null,
            response_header_timeout_ms: null,
            stream_idle_timeout_ms: null,
            revision: "00000000-0000-0000-0000-0000000000a2",
            created_at: "2026-01-01T00:00:00Z",
            updated_at: "2026-01-02T00:00:00Z",
            deleted_at: null,
          },
        ],
      });
    }
    if (path === "/console/v1/routing/groups" && method === "GET") {
      return route.fulfill({ status: 200, json: E2E_ROUTING_GROUPS });
    }
    const routingGroup = E2E_ROUTING_GROUPS.find(
      (group) => path === `/console/v1/routing/groups/${group.id}`,
    );
    if (routingGroup && method === "GET") {
      return route.fulfill({
        status: 200,
        headers: { ETag: `"${routingGroup.updated_at}"` },
        json: routingGroup,
      });
    }
    if (routingGroup && method === "PUT") {
      return route.fulfill({ status: 200, json: { id: routingGroup.id } });
    }
    if (path === "/console/v1/routing/logical-channels" && method === "GET") {
      return route.fulfill({ status: 200, json: E2E_LOGICAL_CHANNELS });
    }
    if (path === "/console/v1/routing/topology-summary" && method === "GET") {
      const summary: TopologySummaryResponse = {
        counts: {
          models: 0,
          routing_profiles: 0,
          operation_rules: 0,
          routing_groups: 2,
          logical_channels: 2,
          channel_capabilities: 3,
          upstream_accesses: 2,
          upstream_credentials: 1,
        },
        models: [],
        groups: E2E_ROUTING_GROUPS.map((group) => ({
          ...group,
          channel_count: 1,
          enabled_channel_count: 1,
        })),
        channels: [
          {
            ...E2E_LOGICAL_CHANNELS[0],
            group_name: "Standard group",
            access_name: "General access",
            provider_kind: "general",
            transport_kind: "go",
            credential_name: null,
            capability_count: 1,
            enabled_capability_count: 1,
          },
          {
            ...E2E_LOGICAL_CHANNELS[1],
            group_name: "Codex subscriptions",
            access_name: "Codex access",
            provider_kind: "codex",
            transport_kind: "go",
            credential_name: "Personal Plus",
            capability_count: 2,
            enabled_capability_count: 2,
          },
        ],
      };
      return route.fulfill({ json: summary });
    }
    if (
      path === `/console/v1/routing/logical-channels/${E2E_STANDARD_CHANNEL_ID}` &&
      method === "GET"
    ) {
      return route.fulfill({
        status: 200,
        headers: { ETag: E2E_CHANNEL_ETAG },
        json: E2E_LOGICAL_CHANNELS[0],
      });
    }
    if (
      path === `/console/v1/routing/logical-channels/${E2E_STANDARD_CHANNEL_ID}/workspace` &&
      method === "GET"
    ) {
      return route.fulfill({
        status: 200,
        json: {
          channel: E2E_LOGICAL_CHANNELS[0],
          channel_etag: E2E_CHANNEL_ETAG,
          capabilities: E2E_CHANNEL_CAPABILITIES.filter(
            (item) => item.channel_id === E2E_STANDARD_CHANNEL_ID,
          ),
        },
      });
    }
    if (
      path === `/console/v1/routing/logical-channels/${E2E_STANDARD_CHANNEL_ID}` &&
      (method === "PUT" || method === "DELETE")
    ) {
      return route.fulfill({
        json: {
          id: E2E_STANDARD_CHANNEL_ID,
          correlation_id: "00000000-0000-0000-0000-000000000801",
        },
      });
    }
    if (path === "/console/v1/routing/capabilities" && method === "GET") {
      return route.fulfill({ status: 200, json: E2E_CHANNEL_CAPABILITIES });
    }
    if (
      path === `/console/v1/routing/capabilities/${E2E_CHANNEL_CAPABILITIES[0].id}` &&
      method === "GET"
    ) {
      return route.fulfill({
        status: 200,
        headers: { ETag: E2E_CAPABILITY_ETAG },
        json: E2E_CHANNEL_CAPABILITIES[0],
      });
    }
    if (
      path === `/console/v1/routing/capabilities/${E2E_CHANNEL_CAPABILITIES[0].id}` &&
      method === "PUT"
    ) {
      return route.fulfill({
        json: {
          id: E2E_CHANNEL_CAPABILITIES[0].id,
          correlation_id: "00000000-0000-0000-0000-000000000802",
        },
      });
    }
    if (path === "/console/v1/routing/operation-rules" && method === "GET") {
      return route.fulfill({ status: 200, json: E2E_OPERATION_RULES });
    }
    if (path === "/console/v1/routing/profiles" && method === "GET") {
      return route.fulfill({
        status: 200,
        json: [
          {
            id: E2E_OPERATION_RULES[0].model_routing_profile_id,
            model_id: E2E_MODEL.id,
            client_model: E2E_MODEL.source_model_id,
            model_display_name: E2E_MODEL.display_name,
            model_enabled: true,
            created_at: "2026-01-01T00:00:00Z",
            updated_at: "2026-01-02T00:00:00Z",
          },
        ],
      });
    }
    if (
      path === `/console/v1/routing/operation-rules/${E2E_OPERATION_RULES[0].id}` &&
      method === "GET"
    ) {
      return route.fulfill({
        status: 200,
        headers: { ETag: `"${E2E_OPERATION_RULES[0].updated_at}"` },
        json: E2E_OPERATION_RULES[0],
      });
    }
    if (path === "/console/v1/network/proxies/test" && method === "POST") {
      return route.fulfill({ status: 200, json: E2E_PROXY_TEST_RESULT });
    }
    if (path === "/console/v1/request-logs" && method === "GET") {
      const model = url.searchParams.get("model");
      const userId = url.searchParams.get("user_id");
      const apiKeyId = url.searchParams.get("api_key_id");
      const rows =
        (!model || model === E2E_SYSTEM_REQUEST_LOG.client_model) &&
        (!userId || userId === E2E_SYSTEM_REQUEST_LOG.user_id) &&
        (!apiKeyId || apiKeyId === E2E_SYSTEM_REQUEST_LOG.api_key_id)
          ? [E2E_SYSTEM_REQUEST_LOG]
          : [];
      return route.fulfill({ status: 200, json: paginateMock(rows, url) });
    }
    if (path === "/console/v1/audit-logs" && method === "GET") {
      return route.fulfill({ status: 200, json: paginateMock([], url) });
    }
    if (path === `/console/v1/request-logs/${E2E_SYSTEM_REQUEST_LOG.id}` && method === "GET") {
      return route.fulfill({ status: 200, json: E2E_SYSTEM_REQUEST_LOG });
    }
    if (path === "/console/v1/me/api-key-options" && method === "GET") {
      return route.fulfill({
        status: 200,
        json: {
          policy_id: "00000000-0000-0000-0000-000000000031",
          policy_name: "default",
          policy_enabled: true,
          groups: [
            {
              id: "00000000-0000-0000-0000-000000000021",
              name: "chat-primary",
              api_formats: ["open_ai_chat_completions"],
              enabled: true,
            },
            {
              id: "00000000-0000-0000-0000-000000000025",
              name: "images-disabled",
              api_formats: ["open_ai_images"],
              enabled: false,
            },
          ],
          channels: [
            {
              id: "00000000-0000-0000-0000-000000000022",
              channel_group_id: "00000000-0000-0000-0000-000000000021",
              channel_group_name: "chat-primary",
              channel_group_enabled: true,
              api_formats: ["open_ai_chat_completions"],
              name: "upstream-a",
              enabled: true,
              auto_disabled: false,
            },
            {
              id: "00000000-0000-0000-0000-000000000026",
              channel_group_id: "00000000-0000-0000-0000-000000000025",
              channel_group_name: "images-disabled",
              channel_group_enabled: false,
              api_formats: ["open_ai_images"],
              name: "images-disabled-upstream",
              enabled: true,
              auto_disabled: false,
            },
          ],
        },
      });
    }
    if (path === "/console/v1/me/api-keys" && method === "POST") {
      return route.fulfill({
        status: 201,
        json: {
          id: "00000000-0000-0000-0000-000000000012",
          secret: "sk-e2e-created-api-key",
          correlation_id: "11111111-0000-0000-0000-000000000000",
        },
      });
    }
    if (path === "/console/v1/system/providers" && method === "GET") {
      return route.fulfill({ json: PROVIDERS });
    }
    if (path.startsWith("/console/v1/system/settings/") && method === "PATCH") {
      return route.fulfill({
        status: 200,
        json: {
          id: "00000000-0000-0000-0000-000000000000",
          correlation_id: "00000000-0000-0000-0000-000000000803",
        },
      });
    }
    if (path === "/console/v1/system/settings") {
      if (method === "GET") {
        return route.fulfill({
          status: 200,
          json: SYSTEM_SETTINGS,
          headers: { ETag: `"${SYSTEM_SETTINGS.updated_at}"` },
        });
      }
      if (method === "PUT") {
        return route.fulfill({
          status: 200,
          json: {
            id: "00000000-0000-0000-0000-000000000000",
            correlation_id: "00000000-0000-0000-0000-000000000803",
          },
        });
      }
    }
    throw new Error(`Unhandled Console API request: ${method} ${path}`);
  });
}

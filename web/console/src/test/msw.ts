import { http, HttpResponse, passthrough } from "msw";
import { setupServer } from "msw/node";
import { toast } from "sonner";
import { afterAll, afterEach, beforeAll } from "vitest";
import {
  CONNECTOR_PLUGINS,
  PLUGIN,
  BUILT_IN_PLUGIN,
  PLUGIN_SETTINGS,
  PLUGIN_JOB,
  ADMIN_ACCESS_TOKEN,
  ADMIN_API_KEY,
  ADMIN_LOGIN_RESPONSE,
  ADMIN_PROFILE,
  ADMIN_USER,
  ACTIVE_SESSION,
  API_KEY_OPTIONS,
  API_KEY_POLICY,
  UPSTREAM_CREDENTIAL,
  UPSTREAM_CREDENTIAL_DETAIL,
  UPSTREAM_ACCESS,
  ROUTING_GROUP,
  LOGICAL_CHANNEL,
  CHANNEL_CAPABILITY,
  OPERATION_RULE,
  ROUTING_PROFILE,
  CHANNEL_GROUP_STATUS_REPORT,
  CONFIG_TEMPLATE,
  CONFIG_TEMPLATE_DETAIL,
  CONTROL_PLANE_USER,
  COST_STATISTICS_REPORT,
  DEFAULT_USER_GROUP,
  EXPIRED_SESSION,
  MODEL,
  NEW_API_KEY_SECRET,
  OWN_CODEX_QUOTA,
  OWN_CODEX_QUOTA_HISTORY,
  OWN_COST_STATISTICS_REPORT,
  OTHER_ACTIVE_SESSION,
  OWN_API_KEY,
  PERSONAL_USAGE_REPORT,
  PROXY,
  PROXY_TEST_RESULT,
  REGISTRATION_INVITATION_CODE,
  REVOKED_SESSION,
  SESSION_AFFINITY_CACHE_REPORT,
  SPEND_LEADERBOARD_REPORT,
  SYSTEM_SETTINGS,
  SYSTEM_LOAD_REPORT,
  TEMPORARY_PASSWORD_ACCESS_TOKEN,
  TEMPORARY_PASSWORD_LOGIN_RESPONSE,
  USER_ACCESS_TOKEN,
  USER_GROUP,
  USER_USER,
} from "@/test/fixtures";
import { clearSession, setSession } from "@/api/session-store";

const unhandledConsoleRequests: string[] = [];

/**
 * Default MSW handlers covering the routes touched by the component tests.
 * Routes are registered relative to `location.origin` (jsdom defaults to
 * http://localhost), matching how the SPA fetches relative `/console/v1/*`
 * URLs. Override per-test with `server.use(...)` for mutations that return
 * secrets or change state.
 */
export const handlers = [
  http.get("/console/v1/plugins", () => HttpResponse.json([BUILT_IN_PLUGIN, PLUGIN])),
  http.get("/console/v1/plugins/:id/workspace", ({ params }) => {
    const isBuiltIn = params.id === "general";
    return HttpResponse.json({
      plugin: isBuiltIn ? BUILT_IN_PLUGIN : PLUGIN,
      plugin_etag: '"plugin-3"',
      settings: isBuiltIn ? null : PLUGIN_SETTINGS,
      settings_etag: isBuiltIn ? null : '"plugin-3"',
    });
  }),
  http.get("/console/v1/plugins/:id/settings", () =>
    HttpResponse.json(PLUGIN_SETTINGS, { headers: { ETag: '"plugin-3"' } }),
  ),
  http.get("/console/v1/plugins/:id", ({ params }) =>
    HttpResponse.json(params.id === "general" ? BUILT_IN_PLUGIN : PLUGIN, {
      headers: { ETag: '"plugin-3"' },
    }),
  ),
  http.post("/console/v1/plugins/reauth", () =>
    HttpResponse.json({ token: "plugin-test-authorization", expires_at: "2099-01-01T00:00:00Z" }),
  ),
  http.get("/console/v1/plugins/jobs/:id", () => HttpResponse.json(PLUGIN_JOB)),
  http.get("/console/v1/system/connectors", () => HttpResponse.json(CONNECTOR_PLUGINS)),
  http.post("/console/v1/auth/refresh", () =>
    HttpResponse.json(ADMIN_LOGIN_RESPONSE, { headers: { "Set-Cookie": "refresh=rotated" } }),
  ),
  http.post("/console/v1/auth/login", () =>
    HttpResponse.json(ADMIN_LOGIN_RESPONSE, { headers: { "Set-Cookie": "refresh=rotated" } }),
  ),
  http.post("/console/v1/auth/logout", () => new HttpResponse(null, { status: 204 })),
  http.post("/console/v1/auth/complete-password-reset", () =>
    HttpResponse.json(ADMIN_LOGIN_RESPONSE, {
      headers: { "Set-Cookie": "refresh=rotated" },
    }),
  ),

  http.get("/console/v1/me", () => HttpResponse.json(ADMIN_PROFILE)),
  http.patch("/console/v1/me", async ({ request }) => {
    const body = (await request.json()) as { display_name?: string };
    return HttpResponse.json({
      ...ADMIN_PROFILE,
      display_name: body.display_name ?? ADMIN_PROFILE.display_name,
    });
  }),
  http.post("/console/v1/me/password", () => new HttpResponse(null, { status: 204 })),

  http.get("/console/v1/me/sessions", () =>
    HttpResponse.json([ACTIVE_SESSION, OTHER_ACTIVE_SESSION, REVOKED_SESSION, EXPIRED_SESSION]),
  ),
  http.delete("/console/v1/me/sessions", () => new HttpResponse(null, { status: 204 })),
  http.delete("/console/v1/me/sessions/:id", () => new HttpResponse(null, { status: 204 })),

  http.get("/console/v1/me/api-keys", ({ request }) => {
    const url = new URL(request.url);
    const status = url.searchParams.get("status");
    const q = url.searchParams.get("q")?.trim().toLowerCase() ?? "";
    const items = [OWN_API_KEY].filter(
      (key) => (!status || key.status === status) && (!q || key.name.toLowerCase().includes(q)),
    );
    return HttpResponse.json({ items, next_cursor: null, total: items.length });
  }),
  http.get("/console/v1/me/codex-quotas", () => HttpResponse.json([OWN_CODEX_QUOTA])),
  http.get("/console/v1/me/codex-quotas/:id/windows", () =>
    HttpResponse.json(OWN_CODEX_QUOTA_HISTORY),
  ),
  http.get("/console/v1/me/api-key-options", () => HttpResponse.json(API_KEY_OPTIONS)),
  http.get("/console/v1/me/api-hosts", () =>
    HttpResponse.json({ api_hosts: SYSTEM_SETTINGS.api_hosts }),
  ),
  http.get("/console/v1/me/api-keys/:id", () =>
    HttpResponse.json(OWN_API_KEY, {
      headers: { ETag: `"${OWN_API_KEY.updated_at}"` },
    }),
  ),
  http.post("/console/v1/me/api-keys", () =>
    HttpResponse.json(
      {
        id: OWN_API_KEY.id,
        secret: NEW_API_KEY_SECRET,
        correlation_id: "11111111-0000-0000-0000-000000000000",
      },
      { status: 201 },
    ),
  ),

  http.get("/console/v1/users", ({ request }) => {
    const q = new URL(request.url).searchParams.get("q")?.trim().toLowerCase() ?? "";
    const items = [CONTROL_PLANE_USER].filter(
      (user) =>
        !q ||
        user.display_name.toLowerCase().includes(q) ||
        (user.email?.toLowerCase().includes(q) ?? false),
    );
    return HttpResponse.json({ items, next_cursor: null, total: items.length });
  }),
  http.get("/console/v1/users/:id", () =>
    HttpResponse.json(CONTROL_PLANE_USER, {
      headers: { ETag: `"${CONTROL_PLANE_USER.updated_at}"` },
    }),
  ),
  http.post("/console/v1/users/:id/temporary-password", ({ params }) =>
    HttpResponse.json(
      {
        user_id: String(params.id),
        temporary_password: "AGW-test-temporary-password",
        expires_at: "2099-08-02T00:00:00.000Z",
        correlation_id: "11111111-0000-0000-0000-0000000000d1",
      },
      { status: 201 },
    ),
  ),
  http.get("/console/v1/user-groups", () => HttpResponse.json([DEFAULT_USER_GROUP, USER_GROUP])),
  http.get("/console/v1/user-groups/:id", () =>
    HttpResponse.json(USER_GROUP, {
      headers: { ETag: `"${USER_GROUP.updated_at}"` },
    }),
  ),
  http.get("/console/v1/registration-invitation-codes", () =>
    HttpResponse.json([REGISTRATION_INVITATION_CODE]),
  ),
  http.get("/console/v1/registration-invitation-codes/:id", () =>
    HttpResponse.json(REGISTRATION_INVITATION_CODE, {
      headers: { ETag: `"${REGISTRATION_INVITATION_CODE.updated_at}"` },
    }),
  ),
  http.post("/console/v1/registration-invitation-codes", () =>
    HttpResponse.json(
      {
        id: REGISTRATION_INVITATION_CODE.id,
        invitation_code: "COMMUNITY-ACCESS-2026",
        correlation_id: "11111111-0000-0000-0000-0000000000c1",
      },
      { status: 201 },
    ),
  ),
  http.put("/console/v1/registration-invitation-codes/:id", () =>
    HttpResponse.json({
      id: REGISTRATION_INVITATION_CODE.id,
      correlation_id: "11111111-0000-0000-0000-0000000000c2",
    }),
  ),
  http.get("/console/v1/api-key-policies", () => HttpResponse.json([API_KEY_POLICY])),
  http.get("/console/v1/api-key-policies/:id", () =>
    HttpResponse.json(API_KEY_POLICY, {
      headers: { ETag: `"${API_KEY_POLICY.updated_at}"` },
    }),
  ),
  http.get("/console/v1/api-keys", ({ request }) => {
    const url = new URL(request.url);
    const userId = url.searchParams.get("user_id");
    const q = url.searchParams.get("q")?.trim().toLowerCase() ?? "";
    const items = [ADMIN_API_KEY].filter(
      (key) => (!userId || key.user_id === userId) && (!q || key.name.toLowerCase().includes(q)),
    );
    return HttpResponse.json({ items, next_cursor: null, total: items.length });
  }),
  http.get("/console/v1/api-keys/:id", () =>
    HttpResponse.json(ADMIN_API_KEY, {
      headers: { ETag: `"${ADMIN_API_KEY.updated_at}"` },
    }),
  ),
  http.get("/console/v1/models", () => HttpResponse.json([MODEL])),
  http.get("/console/v1/model-options", () => HttpResponse.json([MODEL.source_model_id])),
  http.get("/console/v1/models/:id", () =>
    HttpResponse.json(MODEL, {
      headers: { ETag: `"${MODEL.updated_at}"` },
    }),
  ),
  http.get("/console/v1/models/:id/workspace", () =>
    HttpResponse.json({
      model: MODEL,
      model_etag: `"${MODEL.updated_at}"`,
      profile: ROUTING_PROFILE,
      operation_rules: [OPERATION_RULE],
    }),
  ),
  http.get("/console/v1/routing/accesses", () => HttpResponse.json([UPSTREAM_ACCESS])),
  http.get("/console/v1/routing/accesses/:id", () =>
    HttpResponse.json(UPSTREAM_ACCESS, { headers: { ETag: `"${UPSTREAM_ACCESS.updated_at}"` } }),
  ),
  http.get("/console/v1/routing/upstream-credentials", () =>
    HttpResponse.json([UPSTREAM_CREDENTIAL]),
  ),
  http.get("/console/v1/routing/upstream-credentials/codex", () => HttpResponse.json([])),
  http.get(`/console/v1/routing/upstream-credentials/${UPSTREAM_CREDENTIAL.id}`, () =>
    HttpResponse.json(UPSTREAM_CREDENTIAL_DETAIL, {
      headers: { ETag: `"${UPSTREAM_CREDENTIAL.updated_at}"` },
    }),
  ),
  http.post("/console/v1/routing/channels/models/discover", () =>
    HttpResponse.json({ models: CHANNEL_CAPABILITY.settings.available_models }),
  ),
  http.get("/console/v1/network/proxies", () => HttpResponse.json([PROXY])),
  http.get("/console/v1/network/proxies/:id", () =>
    HttpResponse.json(PROXY, {
      headers: { ETag: `"${PROXY.updated_at}"` },
    }),
  ),
  http.post("/console/v1/network/proxies/test", () => HttpResponse.json(PROXY_TEST_RESULT)),
  http.get("/console/v1/transforms/templates", () => HttpResponse.json([CONFIG_TEMPLATE])),
  http.get("/console/v1/transforms/templates/:id", () =>
    HttpResponse.json(CONFIG_TEMPLATE_DETAIL, {
      headers: { ETag: `"${CONFIG_TEMPLATE.updated_at}"` },
    }),
  ),
  http.get("/console/v1/request-logs", () => HttpResponse.json({ items: [], next_cursor: null })),
  http.get("/console/v1/me/request-logs", () =>
    HttpResponse.json({ items: [], next_cursor: null }),
  ),
  http.get("/console/v1/me/usage", () => HttpResponse.json(PERSONAL_USAGE_REPORT)),
  http.get("/console/v1/statistics/channel-group-status", () =>
    HttpResponse.json(CHANNEL_GROUP_STATUS_REPORT),
  ),
  http.get("/console/v1/statistics/costs/summary", () =>
    HttpResponse.json(OWN_COST_STATISTICS_REPORT.summary),
  ),
  http.get("/console/v1/statistics/costs", () => HttpResponse.json(OWN_COST_STATISTICS_REPORT)),
  http.get("/console/v1/system/statistics/costs", () => HttpResponse.json(COST_STATISTICS_REPORT)),
  http.get("/console/v1/statistics/spend-leaderboard", () =>
    HttpResponse.json(SPEND_LEADERBOARD_REPORT),
  ),
  http.get("/console/v1/system/load", () => HttpResponse.json(SYSTEM_LOAD_REPORT)),
  http.get("/console/v1/system/session-affinity/cache", () =>
    HttpResponse.json(SESSION_AFFINITY_CACHE_REPORT),
  ),
  http.delete("/console/v1/system/session-affinity/cache", () =>
    HttpResponse.json({
      cleared_entries: 0,
      cache: SESSION_AFFINITY_CACHE_REPORT,
    }),
  ),
  http.get("/console/v1/audit-logs", () => HttpResponse.json({ items: [], next_cursor: null })),
  http.get("/console/v1/system/settings", () =>
    HttpResponse.json(SYSTEM_SETTINGS, {
      headers: { ETag: `"${SYSTEM_SETTINGS.updated_at}"` },
    }),
  ),
  http.patch("/console/v1/system/settings/:section", () =>
    HttpResponse.json({
      id: "00000000-0000-0000-0000-0000000000f1",
      correlation_id: "11111111-0000-0000-0000-000000000000",
    }),
  ),
  http.post("/console/v1/system/settings/:section/reset", () =>
    HttpResponse.json({
      id: "00000000-0000-0000-0000-0000000000f1",
      correlation_id: "11111111-0000-0000-0000-000000000001",
    }),
  ),
  http.get("/console/v1/request-logs/:id/diagnostics", () =>
    HttpResponse.json({ error: "not_found" }, { status: 404 }),
  ),

  http.get("/console/v1/routing/groups", () => HttpResponse.json([ROUTING_GROUP])),
  http.get("/console/v1/routing/groups/:id", () =>
    HttpResponse.json(ROUTING_GROUP, {
      headers: { ETag: `"${ROUTING_GROUP.updated_at}"` },
    }),
  ),
  http.get("/console/v1/routing/logical-channels", () => HttpResponse.json([LOGICAL_CHANNEL])),
  http.get("/console/v1/routing/logical-channels/:id", () =>
    HttpResponse.json(LOGICAL_CHANNEL, {
      headers: { ETag: `"${LOGICAL_CHANNEL.updated_at}"` },
    }),
  ),
  http.get("/console/v1/routing/logical-channels/:id/workspace", () =>
    HttpResponse.json({
      channel: LOGICAL_CHANNEL,
      channel_etag: `"${LOGICAL_CHANNEL.updated_at}"`,
      capabilities: [CHANNEL_CAPABILITY],
    }),
  ),
  http.get("/console/v1/routing/capabilities", () => HttpResponse.json([CHANNEL_CAPABILITY])),
  http.get("/console/v1/routing/capabilities/:id", () =>
    HttpResponse.json(CHANNEL_CAPABILITY, {
      headers: { ETag: `"${CHANNEL_CAPABILITY.updated_at}"` },
    }),
  ),
  http.get("/console/v1/routing/profiles", () => HttpResponse.json([ROUTING_PROFILE])),
  http.get("/console/v1/routing/operation-rules", () => HttpResponse.json([OPERATION_RULE])),
  http.get("/console/v1/routing/operation-rules/:id", () =>
    HttpResponse.json(OPERATION_RULE, {
      headers: { ETag: `"${OPERATION_RULE.updated_at}"` },
    }),
  ),

  http.all("*", ({ request }) => {
    const { pathname } = new URL(request.url);
    if (!pathname.startsWith("/console/v1/")) return passthrough();
    unhandledConsoleRequests.push(`${request.method} ${pathname}`);
    return HttpResponse.json({ error: "unhandled_console_request" }, { status: 501 });
  }),
];

export const server = setupServer(...handlers);

beforeAll(() => server.listen({ onUnhandledRequest: "warn" }));
afterEach(() => {
  toast.dismiss();
  server.resetHandlers();
  clearSession();
  const unhandled = unhandledConsoleRequests.splice(0);
  if (unhandled.length > 0)
    throw new Error(`Unhandled Console API requests:\n${unhandled.join("\n")}`);
});
afterAll(() => server.close());

/** Pre-seeds the in-memory session so a page renders as already authenticated. */
export function seedAuthenticatedSession() {
  setSession({
    status: "authenticated",
    accessToken: ADMIN_ACCESS_TOKEN,
    user: ADMIN_USER,
  });
}

/** Pre-seeds a regular-user session for role-sensitive page tests. */
export function seedUserSession() {
  server.use(
    http.post("/console/v1/auth/refresh", () =>
      HttpResponse.json({
        access_token: USER_ACCESS_TOKEN,
        token_type: "Bearer",
        expires_in: 900,
        user: USER_USER,
      }),
    ),
  );
  setSession({
    status: "authenticated",
    accessToken: USER_ACCESS_TOKEN,
    user: USER_USER,
  });
}

/** Pre-seeds a temporary-password session restricted to the reset flow. */
export function seedPasswordChangeSession() {
  server.use(
    http.post("/console/v1/auth/refresh", () =>
      HttpResponse.json(TEMPORARY_PASSWORD_LOGIN_RESPONSE),
    ),
  );
  setSession({
    status: "authenticated",
    accessToken: TEMPORARY_PASSWORD_ACCESS_TOKEN,
    user: TEMPORARY_PASSWORD_LOGIN_RESPONSE.user,
  });
}

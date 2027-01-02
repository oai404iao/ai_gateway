import { beforeEach, describe, expect, it } from "vitest";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { renderConsoleApp, renderConsolePage } from "@/test/render";
import type { SystemSettingsSectionPatch } from "@/api/types";
import { server, seedAuthenticatedSession } from "@/test/msw";
import { SYSTEM_SETTINGS } from "@/test/fixtures";
import { SETTINGS_SECTIONS, type SettingsSection } from "./settings-sections";
import { SystemPage } from "./system-page";

function renderSettings(section: SettingsSection = "upstream") {
  const { label } = SETTINGS_SECTIONS.find(({ id }) => id === section)!;
  renderConsolePage(`/admin/system/${section}`, <SystemPage section={section} label={label} />);
}

describe("SystemPage", () => {
  beforeEach(seedAuthenticatedSession);

  it("opens only the selected settings category", async () => {
    const user = userEvent.setup();
    renderConsoleApp("/admin/system/general");
    expect(await screen.findByRole("heading", { name: "API hosts" })).toBeInTheDocument();
    expect(window.location.pathname).toBe("/admin/system/general");
    const sidebar = within(screen.getByRole("navigation", { name: "Management navigation" }));
    expect(sidebar.getByRole("link", { name: "System settings" })).toHaveAttribute(
      "aria-current",
      "page",
    );
    const menu = () =>
      within(screen.getByRole("navigation", { name: "System settings navigation" }));
    expect(menu().getByRole("link", { name: "API hosts" })).toHaveAttribute("aria-current", "page");
    expect(screen.queryByLabelText("Connect timeout (seconds)")).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "MCP Servers" })).not.toBeInTheDocument();

    await user.click(menu().getByRole("link", { name: "Transport and timeouts" }));
    const timeout = await screen.findByLabelText("Connect timeout (seconds)");
    await user.clear(timeout);
    await user.type(timeout, "12");
    const changes = screen.getByRole("complementary", { name: "Pending settings changes" });
    expect(changes).toHaveTextContent("Connect timeout (seconds)");
    expect(changes).toHaveTextContent("10 → 12");
    await user.click(menu().getByRole("link", { name: "API hosts" }));
    expect(
      await screen.findByRole("alertdialog", { name: "Discard unsaved changes?" }),
    ).toBeInTheDocument();
    expect(timeout).toHaveValue(12);
    await user.click(screen.getByRole("button", { name: "Discard changes" }));
    expect(await screen.findByRole("heading", { name: "API hosts" })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Codex" })).not.toBeInTheDocument();
    await user.click(menu().getByRole("link", { name: "Transport and timeouts" }));
    expect(await screen.findByLabelText("Connect timeout (seconds)")).toHaveValue(
      SYSTEM_SETTINGS.upstream.connect_timeout_seconds,
    );
  });

  it("redirects /admin/system to general, switches sections via internal nav, and patches only the active section", async () => {
    let patchedSection: string | null = null;
    let patchedBody: SystemSettingsSectionPatch | null = null;
    let ifMatch: string | null = null;
    server.use(
      http.patch("/console/v1/system/settings/:section", async ({ params, request }) => {
        patchedSection = String(params.section);
        patchedBody = (await request.json()) as SystemSettingsSectionPatch;
        ifMatch = request.headers.get("if-match");
        return HttpResponse.json({
          id: "00000000-0000-0000-0000-0000000000f1",
          correlation_id: "11111111-0000-0000-0000-000000000009",
        });
      }),
    );

    const user = userEvent.setup();
    renderConsoleApp("/admin/system");
    expect(await screen.findByRole("heading", { name: "API hosts" })).toBeInTheDocument();
    expect(window.location.pathname).toBe("/admin/system/general");

    const sectionNav = () =>
      within(screen.getByRole("navigation", { name: "System settings navigation" }));
    expect(sectionNav().getByText("Connections and protocols")).toBeInTheDocument();
    expect(sectionNav().getByText("Routing and health")).toBeInTheDocument();
    expect(sectionNav().getByText("Maintenance")).toBeInTheDocument();
    expect(sectionNav().getByRole("link", { name: "API hosts" })).toHaveAttribute(
      "aria-current",
      "page",
    );

    await user.click(sectionNav().getByRole("link", { name: "Responses WebSocket" }));
    expect(await screen.findByRole("heading", { name: "Responses WebSocket" })).toBeInTheDocument();
    expect(window.location.pathname).toBe("/admin/system/websocket");
    expect(sectionNav().getByRole("link", { name: "Responses WebSocket" })).toHaveAttribute(
      "aria-current",
      "page",
    );

    const idleTimeout = await screen.findByLabelText("Idle timeout (seconds)");
    await user.clear(idleTimeout);
    await user.type(idleTimeout, "240");
    const age = screen.getByLabelText("Maximum connection age (seconds)");
    await user.clear(age);
    await user.type(age, "30");
    const capacity = screen.getByLabelText("Maximum idle connections");
    await user.clear(capacity);
    await user.type(capacity, "0");

    await user.click(sectionNav().getByRole("link", { name: "API hosts" }));
    expect(
      await screen.findByRole("alertdialog", { name: "Discard unsaved changes?" }),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(window.location.pathname).toBe("/admin/system/websocket");

    await user.click(screen.getByRole("button", { name: "Save system settings" }));
    await waitFor(() => expect(patchedSection).toBe("websocket"));
    expect(ifMatch).toBe(`"${SYSTEM_SETTINGS.updated_at}"`);
    expect(patchedBody).toEqual({
      ...SYSTEM_SETTINGS.websocket,
      idle_timeout_seconds: 240,
      max_connection_age_seconds: 30,
      max_idle_connections: 0,
    });
    expect(await screen.findByText("System settings saved and applied.")).toBeInTheDocument();
  });

  it("reloads the complete settings and ETag after an edit conflict", async () => {
    const { updated_at: oldVersion, ...original } = SYSTEM_SETTINGS;
    const latest = {
      ...original,
      api_hosts: ["https://latest.example.test/v1"],
      upstream: { ...original.upstream, connect_timeout_seconds: 14 },
      request_retry: { ...original.request_retry, retryable_status_codes: [429, 503] },
    };
    const writes: { section: string; etag: string | null; body: unknown }[] = [];
    server.use(
      http.get("/console/v1/system/settings", () => {
        const changed = writes.length > 0;
        return HttpResponse.json(
          {
            ...(changed ? latest : original),
            updated_at: changed ? "2026-02-01T00:00:00Z" : oldVersion,
          },
          { headers: { ETag: changed ? '"new-version"' : '"old-version"' } },
        );
      }),
      http.patch("/console/v1/system/settings/:section", async ({ params, request }) => {
        writes.push({
          section: String(params.section),
          etag: request.headers.get("if-match"),
          body: await request.json(),
        });
        if (writes.length === 1) {
          return HttpResponse.json(
            { error: "conflict", message: "Changed elsewhere" },
            { status: 409 },
          );
        }
        return HttpResponse.json({ id: "settings", correlation_id: "settings-updated" });
      }),
    );
    const user = userEvent.setup();
    renderSettings();
    const timeout = await screen.findByLabelText("Connect timeout (seconds)");
    await user.clear(timeout);
    await user.type(timeout, "12");
    const save = screen.getByRole("button", { name: "Save system settings" });
    await user.click(save);
    expect(
      await screen.findByText("System settings changed elsewhere. Your draft was not saved."),
    ).toBeInTheDocument();
    expect(writes).toEqual([
      {
        section: "upstream",
        etag: '"old-version"',
        body: { ...original.upstream, connect_timeout_seconds: 12 },
      },
    ]);
    expect(timeout).toHaveValue(12);
    expect(save).toBeDisabled();

    const loadLatest = screen.getByRole("button", { name: "Load latest version" });
    await user.click(loadLatest);
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(timeout).toHaveValue(12);
    expect(writes).toHaveLength(1);

    await user.click(loadLatest);
    await user.click(screen.getByRole("button", { name: "Discard changes" }));
    await waitFor(() => expect(timeout).toHaveValue(14));
    await user.clear(timeout);
    await user.type(timeout, "15");
    await user.click(save);
    expect(await screen.findByText("System settings saved and applied.")).toBeInTheDocument();
    expect(writes).toHaveLength(2);
    expect(writes[1]).toEqual({
      section: "upstream",
      etag: '"new-version"',
      body: { ...latest.upstream, connect_timeout_seconds: 15 },
    });
  });

  it("persists database-backed forwarding settings with its ETag", async () => {
    let section: string | null = null;
    let received: unknown;
    let ifMatch: string | null = null;
    server.use(
      http.patch("/console/v1/system/settings/:section", async ({ params, request }) => {
        section = String(params.section);
        received = await request.json();
        ifMatch = request.headers.get("if-match");
        return HttpResponse.json({
          id: "00000000-0000-0000-0000-0000000000f1",
          correlation_id: "11111111-0000-0000-0000-000000000000",
        });
      }),
    );
    const user = userEvent.setup();
    renderSettings();

    const connectTimeout = await screen.findByLabelText("Connect timeout (seconds)");
    const transport = screen.getByRole("combobox", { name: "Default transport" });
    expect(transport).toHaveTextContent("Go");
    expect(transport).toHaveAccessibleDescription(/anonymous channels and credentials/i);
    await user.click(transport);
    expect(screen.queryByRole("option", { name: "System default" })).not.toBeInTheDocument();
    await user.click(await screen.findByRole("option", { name: "Rust" }));
    await user.clear(connectTimeout);
    await user.type(connectTimeout, "12");
    for (const [label, value] of [
      ["Response header timeout (seconds)", "5"],
      ["Images response header timeout (seconds)", "12"],
      ["Web search response header timeout (seconds)", "4"],
    ]) {
      const input = screen.getByLabelText(label);
      await user.clear(input);
      await user.type(input, value);
    }
    await user.click(screen.getByRole("button", { name: /save system settings/i }));

    expect(section).toBe("upstream");
    expect(received).toEqual({
      ...SYSTEM_SETTINGS.upstream,
      default_transport: "rust",
      connect_timeout_seconds: 12,
      response_header_timeout_seconds: 5,
      images_response_header_timeout_seconds: 12,
      standalone_web_search_response_header_timeout_seconds: 4,
    });
    expect(screen.queryByLabelText("Codex originator")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Maximum cache entries")).not.toBeInTheDocument();
    expect(ifMatch).toBe('"2026-01-02T00:00:00.000Z"');
    expect(await screen.findByText("System settings saved and applied.")).toBeInTheDocument();
  });

  it("rejects zero as a response-header timeout", async () => {
    const user = userEvent.setup();
    renderSettings();

    const input = await screen.findByLabelText("Response header timeout (seconds)");
    await user.clear(input);
    await user.type(input, "0");
    await user.click(screen.getByRole("button", { name: /save system settings/i }));

    expect(await screen.findByText("Enter a positive number of seconds.")).toBeInTheDocument();
    expect(input).toHaveAttribute("aria-invalid", "true");
  });

  it("bounds automatic retries after the initial attempt", async () => {
    const user = userEvent.setup();
    renderSettings("reliability");

    const maximumRetries = await screen.findByLabelText("Maximum retries");
    await user.clear(maximumRetries);
    await user.type(maximumRetries, "11");
    await user.click(screen.getByRole("button", { name: /save system settings/i }));

    expect(
      await screen.findByText("Maximum retries must be between 1 and 10."),
    ).toBeInTheDocument();
  });

  it.each([
    ["HTTP error status codes", "401, 503"],
    ["HTTP error status codes", "429, 503"],
    ["Retryable upstream status codes", "503, 503"],
  ])("rejects %s containing %s", async (label, codes) => {
    const user = userEvent.setup();
    renderSettings("reliability");

    const statuses = await screen.findByLabelText(label);
    await user.clear(statuses);
    await user.type(statuses, codes);
    await user.click(screen.getByRole("button", { name: /save system settings/i }));

    await waitFor(() => expect(statuses).toHaveAttribute("aria-invalid", "true"));
  });

  it("preserves repeated automatic disable rules when saving a retry change", async () => {
    const automaticDisable = {
      enabled: true,
      error_status_codes: [503, 503],
      error_message_keywords: ["Timeout", "timeout", " timeout ", " timeout ", "𠮷".repeat(200)],
    };
    let savedBody: unknown;
    server.use(
      http.get("/console/v1/system/settings", () =>
        HttpResponse.json(
          { ...SYSTEM_SETTINGS, automatic_disable: automaticDisable },
          { headers: { ETag: '"v1"' } },
        ),
      ),
      http.patch("/console/v1/system/settings/reliability", async ({ request }) => {
        savedBody = await request.json();
        return HttpResponse.json({ id: "settings", correlation_id: "settings-updated" });
      }),
    );

    const user = userEvent.setup();
    renderSettings("reliability");
    const retries = await screen.findByLabelText("Maximum retries");
    await user.clear(retries);
    await user.type(retries, "3");
    await user.click(screen.getByRole("button", { name: "Save system settings" }));

    await waitFor(() =>
      expect(savedBody).toEqual({
        request_retry: { ...SYSTEM_SETTINGS.request_retry, max_retries: 3 },
        passive_health: SYSTEM_SETTINGS.passive_health,
        automatic_disable: automaticDisable,
      }),
    );
  });

  it("parses retryable upstream statuses into candidate failover policy", async () => {
    let section: string | null = null;
    let received: { request_retry?: { retryable_status_codes?: number[] } } | undefined;
    let releaseResponse!: () => void;
    const responsePending = new Promise<void>((resolve) => {
      releaseResponse = resolve;
    });
    server.use(
      http.patch("/console/v1/system/settings/:section", async ({ params, request }) => {
        section = String(params.section);
        received = (await request.json()) as {
          request_retry?: { retryable_status_codes?: number[] };
        };
        await responsePending;
        return HttpResponse.json({
          id: "00000000-0000-0000-0000-0000000000f1",
          correlation_id: "11111111-0000-0000-0000-000000000002",
        });
      }),
    );
    const user = userEvent.setup();
    renderConsoleApp("/admin/system/reliability");

    const statuses = await screen.findByLabelText("Retryable upstream status codes");
    await user.clear(statuses);
    await user.type(statuses, "429, 502");
    await user.click(screen.getByRole("button", { name: /save system settings/i }));

    const retry = screen.getByRole("switch", { name: "Enable automatic retry" });
    try {
      await waitFor(() => {
        expect(section).toBe("reliability");
        expect(received?.request_retry?.retryable_status_codes).toEqual([429, 502]);
      });
      expect(statuses).toBeDisabled();
      expect(retry).toHaveAttribute("aria-disabled", "true");
    } finally {
      releaseResponse();
    }
    await waitFor(() => expect(statuses).toBeEnabled());
    expect(retry).not.toHaveAttribute("aria-disabled", "true");
  });

  it("shows Not found for an unknown settings category", async () => {
    renderConsoleApp("/admin/system/codex");
    expect(await screen.findByText("Not found")).toBeInTheDocument();
    expect(window.location.pathname).toBe("/admin/system/codex");
    expect(screen.queryByLabelText("Synthetic Git origin")).not.toBeInTheDocument();
  });

  it("keeps a new affinity rule in the draft until the section is saved", async () => {
    const patches: unknown[] = [];
    server.use(
      http.patch("/console/v1/system/settings/affinity", async ({ request }) => {
        patches.push(await request.json());
        return HttpResponse.json({ id: "settings", correlation_id: "affinity-updated" });
      }),
    );
    const user = userEvent.setup();
    renderSettings("affinity");
    await user.click(await screen.findByRole("button", { name: "Add rule" }));
    const dialog = within(screen.getByRole("dialog", { name: "Add affinity rule" }));
    await user.type(dialog.getByLabelText("Rule name"), "Example");
    await user.click(dialog.getByText("Anthropic Messages"));
    await user.click(dialog.getByRole("button", { name: "Save rule" }));
    expect(patches).toHaveLength(0);
    expect(await screen.findByRole("row", { name: /Example/ })).toHaveTextContent(
      "Anthropic Messages",
    );
    expect(
      screen.getByRole("complementary", { name: "Pending settings changes" }),
    ).toHaveTextContent("Affinity rules");
    await user.click(screen.getByRole("button", { name: "Save system settings" }));
    await screen.findByText("System settings saved and applied.");
    expect(patches).toEqual([
      {
        ...SYSTEM_SETTINGS.session_affinity,
        rules: [
          expect.objectContaining({
            name: "Example",
            api_formats: ["open_ai_responses", "anthropic_messages"],
          }),
        ],
      },
    ]);
  });

  it("shows valid affinity cache counts and clears one rule", async () => {
    let clearedRule: string | null = null;
    server.use(
      http.get("/console/v1/system/settings", () =>
        HttpResponse.json(
          {
            ...SYSTEM_SETTINGS,
            session_affinity: {
              ...SYSTEM_SETTINGS.session_affinity,
              enabled: true,
              rules: [
                {
                  name: "codex-responses",
                  enabled: true,
                  api_formats: ["open_ai_responses"],
                  model_regex: ["^gpt-.*$"],
                  key_sources: [{ type: "json_pointer", pointer: "/prompt_cache_key" }],
                  value_regex: null,
                  ttl_seconds: null,
                },
              ],
            },
          },
          { headers: { ETag: `"${SYSTEM_SETTINGS.updated_at}"` } },
        ),
      ),
      http.get("/console/v1/system/session-affinity/cache", () =>
        HttpResponse.json({
          enabled: true,
          max_entries: 100_000,
          total_entries: 3,
          rules: [{ name: "codex-responses", entries: 3 }],
        }),
      ),
      http.delete("/console/v1/system/session-affinity/cache", ({ request }) => {
        clearedRule = new URL(request.url).searchParams.get("rule_name");
        return HttpResponse.json({
          cleared_entries: 3,
          cache: {
            enabled: true,
            max_entries: 100_000,
            total_entries: 0,
            rules: [{ name: "codex-responses", entries: 0 }],
          },
        });
      }),
    );
    const user = userEvent.setup();
    renderConsoleApp("/admin/system/affinity");

    const rule = await screen.findByText("codex-responses");
    const row = rule.closest("tr");
    expect(row).not.toBeNull();
    expect(await within(row as HTMLElement).findByText("3")).toBeInTheDocument();

    await user.click(
      within(row as HTMLElement).getByRole("button", {
        name: "Clear cache for codex-responses",
      }),
    );
    await user.click(screen.getByRole("button", { name: "Clear cache" }));

    await waitFor(() => expect(clearedRule).toBe("codex-responses"));
    expect(await screen.findByText("Cleared 3 cached entries.")).toBeInTheDocument();
  });

  it("saves the active section even when an unmounted section has invalid values", async () => {
    let section: string | null = null;
    let savedBody: SystemSettingsSectionPatch | null = null;
    server.use(
      http.get("/console/v1/system/settings", () =>
        HttpResponse.json(
          {
            ...SYSTEM_SETTINGS,
            scheduled_testing: { ...SYSTEM_SETTINGS.scheduled_testing, prompt: "" },
            models_sync: { ...SYSTEM_SETTINGS.models_sync, vercel_api_url: undefined },
          },
          { headers: { ETag: '"v1"' } },
        ),
      ),
      http.patch("/console/v1/system/settings/:section", async ({ params, request }) => {
        section = String(params.section);
        savedBody = (await request.json()) as SystemSettingsSectionPatch;
        return HttpResponse.json({ id: "settings", correlation_id: "settings-updated" });
      }),
    );

    const user = userEvent.setup();
    renderSettings("upstream");
    const timeout = await screen.findByLabelText("Connect timeout (seconds)");
    await user.clear(timeout);
    await user.type(timeout, "12");
    await user.click(screen.getByRole("button", { name: "Save system settings" }));

    await waitFor(() => expect(savedBody).not.toBeNull());
    expect(section).toBe("upstream");
    expect(savedBody).toEqual({ ...SYSTEM_SETTINGS.upstream, connect_timeout_seconds: 12 });
  });

  it("clears API hosts without sending any other settings", async () => {
    let body: unknown;
    server.use(
      http.patch("/console/v1/system/settings/general", async ({ request }) => {
        body = await request.json();
        return HttpResponse.json({ id: "settings", correlation_id: "hosts-cleared" });
      }),
    );
    const user = userEvent.setup();
    renderSettings("general");
    await user.clear(await screen.findByRole("textbox", { name: "API hosts" }));
    await user.click(screen.getByRole("button", { name: "Save system settings" }));
    await waitFor(() => expect(body).toEqual({ api_hosts: [] }));
  });

  it("loads the stored test mode and stops scheduled tests without replacing the prompt or interval", async () => {
    const stored = {
      mode: "failure_only",
      auto_recover: true,
      interval_minutes: 17,
      prompt: " ping ",
    };
    let body: unknown;
    server.use(
      http.get("/console/v1/system/settings", () =>
        HttpResponse.json(
          { ...SYSTEM_SETTINGS, scheduled_testing: stored },
          { headers: { ETag: '"test-v1"' } },
        ),
      ),
      http.patch("/console/v1/system/settings/testing", async ({ request }) => {
        body = await request.json();
        return HttpResponse.json({ id: "settings", correlation_id: "tests-off" });
      }),
    );
    const user = userEvent.setup();
    renderConsoleApp("/admin/system/testing");
    const mode = await screen.findByRole("combobox", { name: "Test mode" });
    expect(mode).toHaveTextContent("Failures only");
    expect(mode).toHaveAccessibleDescription(/Failures only.*charges/i);
    await user.click(mode);
    expect(await screen.findByRole("option", { name: "Global" })).toBeInTheDocument();
    await user.click(screen.getByRole("option", { name: "Off" }));
    await user.click(screen.getByRole("switch", { name: "Automatically recover" }));
    await user.click(screen.getByRole("button", { name: "Save system settings" }));
    await waitFor(() => expect(body).toEqual({ ...stored, mode: "off", auto_recover: false }));
  });

  it("uses the server's test settings and new ETag after reset", async () => {
    const restored = { mode: "off", auto_recover: false, interval_minutes: 9, prompt: "restored" };
    let current = { ...restored, mode: "global", auto_recover: true };
    let etag = '"v1"';
    let write: unknown;
    server.use(
      http.get("/console/v1/system/settings", () =>
        HttpResponse.json(
          { ...SYSTEM_SETTINGS, scheduled_testing: current },
          { headers: { ETag: etag } },
        ),
      ),
      http.post("/console/v1/system/settings/testing/reset", () => {
        current = restored;
        etag = '"v2"';
        return HttpResponse.json({ id: "settings", correlation_id: "tests-reset" });
      }),
      http.patch("/console/v1/system/settings/testing", async ({ request }) => {
        write = { etag: request.headers.get("if-match"), body: await request.json() };
        return HttpResponse.json({ id: "settings", correlation_id: "tests-saved" });
      }),
    );
    const user = userEvent.setup();
    renderSettings("testing");
    const mode = await screen.findByRole("combobox", { name: "Test mode" });
    expect(mode).toHaveTextContent("Global");
    await user.click(screen.getByRole("button", { name: "Restore defaults" }));
    await user.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", {
        name: "Restore defaults",
      }),
    );
    await waitFor(() => expect(mode).toHaveTextContent("Off"));
    expect(screen.getByRole("switch", { name: "Automatically recover" })).not.toBeChecked();
    await user.click(screen.getByRole("button", { name: "Save system settings" }));
    await waitFor(() => expect(write).toEqual({ etag: '"v2"', body: restored }));
  });

  it("saves the diagnostics section via PATCH with ETag", async () => {
    let section: string | null = null;
    let ifMatch: string | null = null;
    let savedBody: SystemSettingsSectionPatch | null = null;
    server.use(
      http.get("/console/v1/system/settings", () =>
        HttpResponse.json(SYSTEM_SETTINGS, { headers: { ETag: '"diag-v1"' } }),
      ),
      http.patch("/console/v1/system/settings/:section", async ({ params, request }) => {
        section = String(params.section);
        ifMatch = request.headers.get("if-match");
        savedBody = (await request.json()) as SystemSettingsSectionPatch;
        return HttpResponse.json({ id: "settings", correlation_id: "diag-updated" });
      }),
    );

    const user = userEvent.setup();
    renderConsoleApp("/admin/system/diagnostics");

    const captureUpstream = await screen.findByRole("switch", {
      name: "Capture raw upstream response headers and body",
    });
    const anomalies = screen.getByRole("switch", { name: "Automatic anomaly capture" });
    expect(anomalies).not.toBeChecked();
    expect(captureUpstream).not.toBeChecked();
    expect(anomalies).toHaveAccessibleDescription(/unredacted.*bodies/i);
    await user.click(captureUpstream);
    const maxBody = screen.getByLabelText("Max response body size (bytes)");
    await user.clear(maxBody);
    await user.type(maxBody, "8388608");
    const streamTail = screen.getByLabelText("Stream tail buffer size (bytes)");
    await user.clear(streamTail);
    await user.type(streamTail, "131072");
    const retentionDays = screen.getByLabelText("Retention days");
    await user.clear(retentionDays);
    await user.type(retentionDays, "14");

    await user.click(screen.getByRole("button", { name: "Save system settings" }));

    await waitFor(() => expect(savedBody).not.toBeNull());
    expect(section).toBe("diagnostics");
    expect(ifMatch).toBe('"diag-v1"');
    expect(savedBody).toEqual({
      capture_anomalies: false,
      capture_upstream_response: true,
      skip_image_operations: true,
      max_response_body_bytes: 8_388_608,
      stream_tail_bytes: 131_072,
      retention_days: 14,
    });
  });

  it("validates diagnostics retention_days bounds", async () => {
    const user = userEvent.setup();
    renderSettings("diagnostics");

    const retentionDays = await screen.findByLabelText("Retention days");
    await user.clear(retentionDays);
    await user.type(retentionDays, "3651");
    await user.click(screen.getByRole("button", { name: "Save system settings" }));

    expect(
      await screen.findByText("Retention days must be between 1 and 3650 days."),
    ).toBeInTheDocument();
  });

  it("saves a smaller image body limit without changing the file limit", async () => {
    let section: string | null = null;
    let ifMatch: string | null = null;
    let savedBody: SystemSettingsSectionPatch | null = null;
    server.use(
      http.patch("/console/v1/system/settings/:section", async ({ params, request }) => {
        section = String(params.section);
        ifMatch = request.headers.get("if-match");
        savedBody = (await request.json()) as SystemSettingsSectionPatch;
        return HttpResponse.json({ id: "settings", correlation_id: "limits-updated" });
      }),
    );

    const user = userEvent.setup();
    renderSettings("request-limits");

    expect(await screen.findByRole("heading", { name: "Request size limits" })).toBeInTheDocument();
    const imageBody = await screen.findByLabelText("Image edit multipart body limit (bytes)");
    await user.clear(imageBody);
    await user.type(imageBody, "67108864");
    await user.click(screen.getByRole("button", { name: "Save system settings" }));

    await waitFor(() => expect(savedBody).not.toBeNull());
    expect(section).toBe("request-limits");
    expect(ifMatch).toBe(`"${SYSTEM_SETTINGS.updated_at}"`);
    expect(savedBody).toEqual({
      ...SYSTEM_SETTINGS.request_limits,
      image_edit_body_bytes: 67_108_864,
    });
  });

  it("requires both catalog URLs before replacing legacy model sync settings", async () => {
    const legacy = {
      ...SYSTEM_SETTINGS.models_sync,
      vercel_api_url: undefined,
      litellm_api_url: undefined,
    };
    let savedBody: unknown;
    server.use(
      http.get("/console/v1/system/settings", () =>
        HttpResponse.json(
          { ...SYSTEM_SETTINGS, models_sync: legacy },
          { headers: { ETag: '"v1"' } },
        ),
      ),
      http.patch("/console/v1/system/settings/models-sync", async ({ request }) => {
        savedBody = await request.json();
        return HttpResponse.json({ id: "settings", correlation_id: "sync-updated" });
      }),
    );
    const user = userEvent.setup();
    renderSettings("models-sync");
    const save = await screen.findByRole("button", { name: "Save system settings" });
    await user.click(save);
    expect(await screen.findByText("Vercel AI Gateway API URL is required.")).toBeInTheDocument();
    expect(screen.getByText("LiteLLM API URL is required.")).toBeInTheDocument();
    expect(savedBody).toBeUndefined();

    await user.type(screen.getByLabelText("Vercel AI Gateway API URL"), "https://v.example.com");
    await user.type(screen.getByLabelText("LiteLLM API URL"), "https://l.example.com");
    await user.click(save);
    await waitFor(() =>
      expect(savedBody).toEqual({
        ...SYSTEM_SETTINGS.models_sync,
        vercel_api_url: "https://v.example.com",
        litellm_api_url: "https://l.example.com",
      }),
    );
  });

  it("rejects non-HTTPS models-sync catalog URLs and saves valid HTTPS settings", async () => {
    let section: string | null = null;
    let savedBody: SystemSettingsSectionPatch | null = null;
    server.use(
      http.patch("/console/v1/system/settings/:section", async ({ params, request }) => {
        section = String(params.section);
        savedBody = (await request.json()) as SystemSettingsSectionPatch;
        return HttpResponse.json({ id: "settings", correlation_id: "sync-updated" });
      }),
    );

    const user = userEvent.setup();
    renderConsoleApp("/admin/system/models-sync");

    expect(await screen.findByRole("heading", { name: "Model sync" })).toBeInTheDocument();
    const apiUrl = await screen.findByLabelText("Catalog API URL");
    await user.clear(apiUrl);
    await user.type(apiUrl, "http://models.dev/api.json");
    await user.click(screen.getByRole("button", { name: "Save system settings" }));

    expect(
      await screen.findByText(
        "Catalog API URL must be a valid HTTPS URL without credentials or fragments.",
      ),
    ).toBeInTheDocument();
    expect(savedBody).toBeNull();

    await user.clear(apiUrl);
    await user.type(apiUrl, "https://mirror.example.com/models.json");
    const maxSelections = screen.getByLabelText("Max selections per import");
    await user.clear(maxSelections);
    await user.type(maxSelections, "250");
    await user.click(screen.getByRole("button", { name: "Save system settings" }));

    await waitFor(() => expect(savedBody).not.toBeNull());
    expect(section).toBe("models-sync");
    expect(savedBody).toEqual({
      ...SYSTEM_SETTINGS.models_sync,
      api_url: "https://mirror.example.com/models.json",
      max_selections: 250,
    });
  });

  it("restores section defaults with If-Match and refreshes form state", async () => {
    let resetSection: string | null = null;
    let resetIfMatch: string | null = null;
    let resetBodyText = "";
    let resetCompleted = false;
    server.use(
      http.get("/console/v1/system/settings", () =>
        HttpResponse.json(
          resetCompleted
            ? {
                ...SYSTEM_SETTINGS,
                request_limits: {
                  ...SYSTEM_SETTINGS.request_limits,
                  proxy_body_bytes: 134_217_728,
                },
                updated_at: "2026-02-01T00:00:00.000Z",
              }
            : {
                ...SYSTEM_SETTINGS,
                request_limits: {
                  ...SYSTEM_SETTINGS.request_limits,
                  proxy_body_bytes: 1_048_576,
                },
              },
          {
            headers: {
              ETag: resetCompleted ? '"limits-reset-v2"' : '"limits-v1"',
            },
          },
        ),
      ),
      http.post("/console/v1/system/settings/:section/reset", async ({ params, request }) => {
        resetSection = String(params.section);
        resetIfMatch = request.headers.get("if-match");
        resetBodyText = await request.text();
        resetCompleted = true;
        return HttpResponse.json({
          id: "settings",
          correlation_id: "corr-reset-1",
        });
      }),
    );

    const user = userEvent.setup();
    renderSettings("request-limits");

    const proxyLimit = await screen.findByLabelText("Proxy JSON/SSE request body limit (bytes)");
    expect(proxyLimit).toHaveValue(1_048_576);

    await user.clear(proxyLimit);
    await user.type(proxyLimit, "2097152");
    expect(
      screen.getByRole("complementary", { name: "Pending settings changes" }),
    ).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Restore defaults" }));
    const dialog = await screen.findByRole("alertdialog", {
      name: "Restore Request size limits to defaults?",
    });
    await user.click(within(dialog).getByRole("button", { name: "Restore defaults" }));

    await waitFor(() => expect(resetSection).toBe("request-limits"));
    expect(resetIfMatch).toBe('"limits-v1"');
    expect(resetBodyText).toBe("");
    await waitFor(() => expect(proxyLimit).toHaveValue(134_217_728));
    expect(
      screen.queryByRole("complementary", { name: "Pending settings changes" }),
    ).not.toBeInTheDocument();
    expect(
      await screen.findByText("Section restored to defaults (corr-reset-1)."),
    ).toBeInTheDocument();
  });

  it("handles 409 conflicts when restoring defaults", async () => {
    server.use(
      http.post("/console/v1/system/settings/:section/reset", () =>
        HttpResponse.json({ error: "conflict", message: "Changed elsewhere" }, { status: 409 }),
      ),
    );

    const user = userEvent.setup();
    renderSettings("general");

    expect(await screen.findByRole("heading", { name: "API hosts" })).toBeInTheDocument();
    await user.click(await screen.findByRole("button", { name: "Restore defaults" }));
    const dialog = await screen.findByRole("alertdialog", {
      name: "Restore API hosts to defaults?",
    });
    expect(dialog).toHaveTextContent("clears all configured API hosts");
    await user.click(within(dialog).getByRole("button", { name: "Restore defaults" }));

    expect(
      await screen.findByText("System settings changed elsewhere. Your draft was not saved."),
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Load latest version" })).toBeInTheDocument();
  });

  it("locks fields during delayed refresh after reset and issues a single GET", async () => {
    let resetCompleted = false;
    let getsAfterReset = 0;
    let resolveRefresh!: () => void;
    const refreshGate = new Promise<void>((resolve) => {
      resolveRefresh = resolve;
    });

    server.use(
      http.get("/console/v1/system/settings", async () => {
        if (resetCompleted) {
          getsAfterReset += 1;
          await refreshGate;
        }
        return HttpResponse.json(
          resetCompleted
            ? {
                ...SYSTEM_SETTINGS,
                request_limits: {
                  ...SYSTEM_SETTINGS.request_limits,
                  proxy_body_bytes: 134_217_728,
                },
                updated_at: "2026-02-01T00:00:00.000Z",
              }
            : {
                ...SYSTEM_SETTINGS,
                request_limits: {
                  ...SYSTEM_SETTINGS.request_limits,
                  proxy_body_bytes: 1_048_576,
                },
              },
          {
            headers: {
              ETag: resetCompleted ? '"limits-reset-v2"' : '"limits-v1"',
            },
          },
        );
      }),
      http.post("/console/v1/system/settings/:section/reset", () => {
        resetCompleted = true;
        return HttpResponse.json({
          id: "settings",
          correlation_id: "corr-reset-delayed",
        });
      }),
    );

    const user = userEvent.setup();
    renderSettings("request-limits");

    const proxyLimit = await screen.findByLabelText("Proxy JSON/SSE request body limit (bytes)");
    expect(proxyLimit).toHaveValue(1_048_576);

    await user.click(screen.getByRole("button", { name: "Restore defaults" }));
    const dialog = await screen.findByRole("alertdialog", {
      name: "Restore Request size limits to defaults?",
    });
    await user.click(within(dialog).getByRole("button", { name: "Restore defaults" }));

    await waitFor(() => expect(getsAfterReset).toBe(1));
    expect(proxyLimit).toBeDisabled();
    expect(screen.getByRole("button", { name: "Save system settings" })).toBeDisabled();

    resolveRefresh();

    await waitFor(() => expect(proxyLimit).toHaveValue(134_217_728));
    expect(proxyLimit).toBeEnabled();
    expect(getsAfterReset).toBe(1);
    expect(
      await screen.findByText("Section restored to defaults (corr-reset-delayed)."),
    ).toBeInTheDocument();
  });

  it("preserves dirty draft and navigation guard when refresh fails after reset", async () => {
    let resetCompleted = false;

    server.use(
      http.get("/console/v1/system/settings", () => {
        if (resetCompleted) {
          return HttpResponse.json(
            { error: "internal", message: "Refresh failed" },
            { status: 500 },
          );
        }
        return HttpResponse.json(
          {
            ...SYSTEM_SETTINGS,
            request_limits: {
              ...SYSTEM_SETTINGS.request_limits,
              proxy_body_bytes: 1_048_576,
            },
          },
          { headers: { ETag: '"limits-v1"' } },
        );
      }),
      http.post("/console/v1/system/settings/:section/reset", () => {
        resetCompleted = true;
        return HttpResponse.json({
          id: "settings",
          correlation_id: "corr-reset-fail",
        });
      }),
    );

    const user = userEvent.setup();
    renderConsoleApp("/admin/system/request-limits");

    const proxyLimit = await screen.findByLabelText("Proxy JSON/SSE request body limit (bytes)");
    await user.clear(proxyLimit);
    await user.type(proxyLimit, "2097152");

    await user.click(screen.getByRole("button", { name: "Restore defaults" }));
    const dialog = await screen.findByRole("alertdialog", {
      name: "Restore Request size limits to defaults?",
    });
    await user.click(within(dialog).getByRole("button", { name: "Restore defaults" }));

    expect(
      await screen.findByText("The latest version could not be loaded. Your draft has been kept."),
    ).toBeInTheDocument();
    expect(proxyLimit).toHaveValue(2_097_152);
    expect(
      screen.getByRole("complementary", { name: "Pending settings changes" }),
    ).toBeInTheDocument();

    const menu = within(screen.getByRole("navigation", { name: "System settings navigation" }));
    await user.click(menu.getByRole("link", { name: "API hosts" }));
    expect(
      await screen.findByRole("alertdialog", { name: "Discard unsaved changes?" }),
    ).toBeInTheDocument();
  });

  it("rejects models-sync catalog URLs with a trailing empty fragment", async () => {
    let patchCalled = false;
    server.use(
      http.patch("/console/v1/system/settings/:section", () => {
        patchCalled = true;
        return HttpResponse.json({ id: "settings", correlation_id: "sync-updated" });
      }),
    );

    const user = userEvent.setup();
    renderSettings("models-sync");

    const apiUrl = await screen.findByLabelText("Catalog API URL");
    await user.clear(apiUrl);
    await user.type(apiUrl, "https://example.org/path#");
    await user.click(screen.getByRole("button", { name: "Save system settings" }));

    expect(
      await screen.findByText(
        "Catalog API URL must be a valid HTTPS URL without credentials or fragments.",
      ),
    ).toBeInTheDocument();
    expect(patchCalled).toBe(false);
  });

  it("translates reset section label and integer validation errors in zh-CN", async () => {
    window.localStorage.setItem("ai-gateway-console.locale", "zh-CN");
    try {
      const user = userEvent.setup();
      renderSettings("request-limits");

      const proxyLimit = await screen.findByLabelText("代理 JSON/SSE 请求体限额（字节）");
      await user.clear(proxyLimit);
      await user.click(screen.getByRole("button", { name: "保存系统设置" }));
      expect(await screen.findByText("请输入正整数。")).toBeInTheDocument();

      await user.type(proxyLimit, "1.5");
      await user.click(screen.getByRole("button", { name: "保存系统设置" }));
      expect(await screen.findByText("请输入正整数。")).toBeInTheDocument();

      await user.click(screen.getByRole("button", { name: "恢复默认值" }));
      expect(
        await screen.findByRole("alertdialog", { name: "将 请求大小限制 恢复为默认值？" }),
      ).toBeInTheDocument();
    } finally {
      window.localStorage.removeItem("ai-gateway-console.locale");
    }
  });
});

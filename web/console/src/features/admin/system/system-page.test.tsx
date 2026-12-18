import { describe, expect, it } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { BrowserRouter } from "react-router";
import { AppProviders } from "@/app/providers";
import { AppRouter } from "@/app/router";
import type { SystemSettingsSectionPatch } from "@/api/types";
import { server, seedAuthenticatedSession } from "@/test/msw";
import { SYSTEM_SETTINGS } from "@/test/fixtures";

function renderApp(section = "upstream") {
  const path = section ? `/admin/system/${section}` : "/admin/system";
  window.history.replaceState({}, "", path);
  render(
    <AppProviders>
      <BrowserRouter>
        <AppRouter />
      </BrowserRouter>
    </AppProviders>,
  );
}

describe("SystemPage", () => {
  it("opens only the selected settings category", async () => {
    seedAuthenticatedSession();
    const user = userEvent.setup();
    renderApp("general");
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

    await user.click(menu().getByRole("link", { name: "Upstream timeouts" }));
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
    await user.click(menu().getByRole("link", { name: "Upstream timeouts" }));
    expect(await screen.findByLabelText("Connect timeout (seconds)")).toHaveValue(
      SYSTEM_SETTINGS.upstream.connect_timeout_seconds,
    );
  });

  it("redirects /admin/system to general, switches sections via internal nav, and patches only the active section", async () => {
    seedAuthenticatedSession();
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
    renderApp("");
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
    });
    expect(await screen.findByText("System settings saved and applied.")).toBeInTheDocument();
  });

  it("reloads the complete settings and ETag after an edit conflict", async () => {
    seedAuthenticatedSession();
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
    renderApp();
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
    seedAuthenticatedSession();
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
    renderApp();

    const connectTimeout = await screen.findByLabelText("Connect timeout (seconds)");
    await user.clear(connectTimeout);
    await user.type(connectTimeout, "12");
    await user.click(screen.getByRole("button", { name: /save system settings/i }));

    expect(section).toBe("upstream");
    expect(received).toEqual({
      ...SYSTEM_SETTINGS.upstream,
      connect_timeout_seconds: 12,
    });
    expect(screen.queryByLabelText("Codex originator")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Maximum cache entries")).not.toBeInTheDocument();
    expect(ifMatch).toBe('"2026-01-02T00:00:00.000Z"');
    expect(await screen.findByText("System settings saved and applied.")).toBeInTheDocument();
  });

  it("requires the response-header timeout to exceed the connect timeout", async () => {
    seedAuthenticatedSession();
    const user = userEvent.setup();
    renderApp();

    const responseHeaderTimeout = await screen.findByLabelText("Response header timeout (seconds)");
    await user.clear(responseHeaderTimeout);
    await user.type(responseHeaderTimeout, "10");
    await user.click(screen.getByRole("button", { name: /save system settings/i }));

    expect(
      await screen.findByText("Response header timeout must exceed connect timeout."),
    ).toBeInTheDocument();
  });

  it("requires the Images response-header timeout to exceed the connect timeout", async () => {
    seedAuthenticatedSession();
    const user = userEvent.setup();
    renderApp();

    const imagesResponseHeaderTimeout = await screen.findByLabelText(
      "Images response header timeout (seconds)",
    );
    await user.clear(imagesResponseHeaderTimeout);
    await user.type(imagesResponseHeaderTimeout, "10");
    await user.click(screen.getByRole("button", { name: /save system settings/i }));

    expect(
      await screen.findByText("Images response header timeout must exceed connect timeout."),
    ).toBeInTheDocument();
  });

  it("requires the web-search response-header timeout to exceed the connect timeout", async () => {
    seedAuthenticatedSession();
    const user = userEvent.setup();
    renderApp();

    const responseHeaderTimeout = await screen.findByLabelText(
      "Web search response header timeout (seconds)",
    );
    await user.clear(responseHeaderTimeout);
    await user.type(responseHeaderTimeout, "10");
    await user.click(screen.getByRole("button", { name: /save system settings/i }));

    expect(
      await screen.findByText("Web search response header timeout must exceed connect timeout."),
    ).toBeInTheDocument();
  });

  it("bounds automatic retries after the initial attempt", async () => {
    seedAuthenticatedSession();
    const user = userEvent.setup();
    renderApp("reliability");

    const maximumRetries = await screen.findByLabelText("Maximum retries");
    await user.clear(maximumRetries);
    await user.type(maximumRetries, "11");
    await user.click(screen.getByRole("button", { name: /save system settings/i }));

    expect(
      await screen.findByText("Maximum retries must be between 1 and 10."),
    ).toBeInTheDocument();
  });

  it("parses retryable upstream statuses into candidate failover policy", async () => {
    seedAuthenticatedSession();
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
    renderApp("reliability");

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
    seedAuthenticatedSession();
    renderApp("codex");
    expect(await screen.findByText("Not found")).toBeInTheDocument();
    expect(window.location.pathname).toBe("/admin/system/codex");
    expect(screen.queryByLabelText("Synthetic Git origin")).not.toBeInTheDocument();
  });

  it("shows valid affinity cache counts and clears one rule", async () => {
    seedAuthenticatedSession();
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
    renderApp("affinity");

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
    seedAuthenticatedSession();
    let section: string | null = null;
    let savedBody: SystemSettingsSectionPatch | null = null;
    server.use(
      http.get("/console/v1/system/settings", () =>
        HttpResponse.json(
          {
            ...SYSTEM_SETTINGS,
            scheduled_testing: { ...SYSTEM_SETTINGS.scheduled_testing, prompt: "" },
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
    renderApp("upstream");
    const timeout = await screen.findByLabelText("Connect timeout (seconds)");
    await user.clear(timeout);
    await user.type(timeout, "12");
    await user.click(screen.getByRole("button", { name: "Save system settings" }));

    await waitFor(() => expect(savedBody).not.toBeNull());
    expect(section).toBe("upstream");
    expect(savedBody).toEqual({ ...SYSTEM_SETTINGS.upstream, connect_timeout_seconds: 12 });
  });

  it("saves the diagnostics section via PATCH with ETag", async () => {
    seedAuthenticatedSession();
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
    renderApp("diagnostics");

    const captureUpstream = await screen.findByRole("switch", {
      name: "Capture raw upstream response headers and body",
    });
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
      capture_anomalies: true,
      capture_upstream_response: true,
      skip_image_operations: true,
      max_response_body_bytes: 8_388_608,
      stream_tail_bytes: 131_072,
      retention_days: 14,
    });
  });

  it("validates diagnostics retention_days bounds", async () => {
    seedAuthenticatedSession();
    const user = userEvent.setup();
    renderApp("diagnostics");

    const retentionDays = await screen.findByLabelText("Retention days");
    await user.clear(retentionDays);
    await user.type(retentionDays, "3651");
    await user.click(screen.getByRole("button", { name: "Save system settings" }));

    expect(
      await screen.findByText("Retention days must be between 1 and 3650 days."),
    ).toBeInTheDocument();
  });

  it("validates request-limits cross-field bounds and saves via PATCH", async () => {
    seedAuthenticatedSession();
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
    renderApp("request-limits");

    expect(await screen.findByRole("heading", { name: "Request size limits" })).toBeInTheDocument();
    const imageBody = await screen.findByLabelText("Image edit multipart body limit (bytes)");
    const imageFile = screen.getByLabelText("Image edit single file limit (bytes)");

    await user.clear(imageBody);
    await user.type(imageBody, "1048576");
    await user.clear(imageFile);
    await user.type(imageFile, "2097152");
    await user.click(screen.getByRole("button", { name: "Save system settings" }));

    expect(
      await screen.findByText("Image edit file limit cannot exceed image edit body limit."),
    ).toBeInTheDocument();
    expect(savedBody).toBeNull();

    await user.clear(imageFile);
    await user.type(imageFile, "524288");
    await user.click(screen.getByRole("button", { name: "Save system settings" }));

    await waitFor(() => expect(savedBody).not.toBeNull());
    expect(section).toBe("request-limits");
    expect(ifMatch).toBe(`"${SYSTEM_SETTINGS.updated_at}"`);
    expect(savedBody).toEqual({
      ...SYSTEM_SETTINGS.request_limits,
      image_edit_body_bytes: 1_048_576,
      image_edit_file_bytes: 524_288,
    });
  });

  it("rejects non-HTTPS models-sync catalog URLs and saves valid HTTPS settings", async () => {
    seedAuthenticatedSession();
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
    renderApp("models-sync");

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
    seedAuthenticatedSession();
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
    renderApp("request-limits");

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
    seedAuthenticatedSession();
    server.use(
      http.post("/console/v1/system/settings/:section/reset", () =>
        HttpResponse.json({ error: "conflict", message: "Changed elsewhere" }, { status: 409 }),
      ),
    );

    const user = userEvent.setup();
    renderApp("general");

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
    seedAuthenticatedSession();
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
    renderApp("request-limits");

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
    seedAuthenticatedSession();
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
    renderApp("request-limits");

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
    seedAuthenticatedSession();
    let patchCalled = false;
    server.use(
      http.patch("/console/v1/system/settings/:section", () => {
        patchCalled = true;
        return HttpResponse.json({ id: "settings", correlation_id: "sync-updated" });
      }),
    );

    const user = userEvent.setup();
    renderApp("models-sync");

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
    seedAuthenticatedSession();
    window.localStorage.setItem("ai-gateway-console.locale", "zh-CN");
    try {
      const user = userEvent.setup();
      renderApp("request-limits");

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

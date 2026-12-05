import { describe, expect, it } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { BrowserRouter, Link } from "react-router";
import { http, HttpResponse } from "msw";
import { AppProviders } from "@/app/providers";
import { AppRouter } from "@/app/router";
import {
  ADMIN_LOGIN_RESPONSE,
  CONNECTOR_PLUGINS,
  PLUGIN_JOB,
  PLUGIN_SETTINGS,
} from "@/test/fixtures";
import { seedAuthenticatedSession, server } from "@/test/msw";
import type { PluginSettingsInput } from "@/api/types";

function renderPage(path = "/admin/plugins/example") {
  seedAuthenticatedSession();
  window.history.replaceState({}, "", path);
  render(
    <AppProviders>
      <BrowserRouter>
        <AppRouter />
      </BrowserRouter>
    </AppProviders>,
  );
}

async function confirm(user: ReturnType<typeof userEvent.setup>, label: string) {
  const dialog = await screen.findByRole("dialog", { name: "Authorize plugin operation" });
  await user.type(within(dialog).getByLabelText("Current password"), "administrator-password");
  await user.click(within(dialog).getByRole("button", { name: label }));
}

describe("Plugin management", () => {
  it("renders a non-provider-specific descriptor and preserves seeded boolean and enum values", async () => {
    let body: PluginSettingsInput | undefined;
    let etag: string | null = null;
    let token: string | null = null;
    server.use(
      http.put("/console/v1/plugins/example/settings", async ({ request }) => {
        body = (await request.json()) as PluginSettingsInput;
        etag = request.headers.get("if-match");
        token = request.headers.get("x-plugin-authorization");
        return HttpResponse.json({ id: "example", correlation_id: "saved" });
      }),
    );
    const user = userEvent.setup();
    renderPage();
    expect(await screen.findByLabelText("Client label")).toHaveValue("configured-client");
    expect(screen.getByLabelText("Attempt limit")).toHaveValue(3);
    expect(screen.getByRole("switch", { name: "Compact payload" })).not.toBeChecked();
    expect(screen.getByRole("combobox", { name: "Protocol mode" })).toHaveTextContent("Extended");
    await user.clear(screen.getByLabelText("Client label"));
    await user.type(screen.getByLabelText("Client label"), "new-client");
    await user.click(screen.getByRole("button", { name: "Save plugin settings" }));
    expect(body).toBeUndefined();
    await confirm(user, "Save plugin settings");
    await waitFor(() =>
      expect(body).toEqual({
        schema_version: 1,
        values: { ...PLUGIN_SETTINGS.values, client_label: "new-client" },
      }),
    );
    expect(etag).toBe('"plugin-3"');
    expect(token).toBe("plugin-test-authorization");
    expect(await screen.findByText("Plugin settings saved and applied.")).toBeInTheDocument();
    for (const storage of [localStorage, sessionStorage]) {
      const secrets = ["plugin-test-authorization", "administrator-password"];
      expect(
        Object.entries(storage).some(([key, value]) =>
          secrets.some((secret) => key.includes(secret) || value.includes(secret)),
        ),
      ).toBe(false);
    }
  });

  it("rejects a required field before requesting native authorization", async () => {
    let reauths = 0;
    server.use(
      http.post("/console/v1/plugins/reauth", () => {
        reauths++;
        return HttpResponse.json({ error: "unexpected_reauthentication" }, { status: 403 });
      }),
    );
    const user = userEvent.setup();
    renderPage();
    await user.clear(await screen.findByLabelText("Attempt limit"));
    await user.click(screen.getByRole("button", { name: "Save plugin settings" }));
    expect(await screen.findByText("This setting is required.")).toBeInTheDocument();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(reauths).toBe(0);
  });

  it("leaves empty-string business validation to the plugin rather than inventing a minimum length", async () => {
    let body: PluginSettingsInput | undefined;
    server.use(
      http.put("/console/v1/plugins/example/settings", async ({ request }) => {
        body = (await request.json()) as PluginSettingsInput;
        return HttpResponse.json({ id: "example", correlation_id: "saved" });
      }),
    );
    const user = userEvent.setup();
    renderPage();
    await user.clear(await screen.findByLabelText("Client label"));
    await user.click(screen.getByRole("button", { name: "Save plugin settings" }));
    await confirm(user, "Save plugin settings");
    await waitFor(() => expect(body?.values.client_label).toBe(""));
  });

  it("never mutates after failed password verification and clears the password", async () => {
    let writes = 0;
    server.use(
      http.post("/console/v1/plugins/reauth", () =>
        HttpResponse.json({ error: "forbidden" }, { status: 403 }),
      ),
      http.put("/console/v1/plugins/example/state", () => {
        writes++;
        return HttpResponse.json({});
      }),
    );
    const user = userEvent.setup();
    renderPage();
    await user.click(await screen.findByRole("button", { name: "Disable plugin" }));
    await confirm(user, "Disable plugin");
    expect(
      await screen.findByText("Console rejected the request (forbidden)."),
    ).toBeInTheDocument();
    expect(screen.getByLabelText("Current password")).toHaveValue("");
    expect(writes).toBe(0);
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("does not refresh and replay a rejected single-use authorization token", async () => {
    let writes = 0;
    let refreshes = 0;
    server.use(
      http.put("/console/v1/plugins/example/state", () => {
        writes++;
        return HttpResponse.json({ error: "invalid_credentials" }, { status: 401 });
      }),
      http.post("/console/v1/auth/refresh", () => {
        refreshes++;
        return HttpResponse.json(ADMIN_LOGIN_RESPONSE);
      }),
    );
    const user = userEvent.setup();
    renderPage();
    const disable = await screen.findByRole("button", { name: "Disable plugin" });
    const initialRefreshes = refreshes;
    await user.click(disable);
    await confirm(user, "Disable plugin");
    expect(
      await screen.findByText("Console rejected the request (invalid_credentials)."),
    ).toBeInTheDocument();
    expect(writes).toBe(1);
    expect(refreshes).toBe(initialRefreshes);
  });

  it("reloads values and ETags after a conflict rather than retrying stale state", async () => {
    let conflict = false;
    const etags: (string | null)[] = [];
    server.use(
      http.get("/console/v1/plugins/example/workspace", () =>
        HttpResponse.json({
          plugin: {
            id: "example",
            version: "1.0.0",
            status: "enabled",
            built_in: false,
            revision: 3,
            artifact_digest: "a".repeat(64),
            artifacts: [
              { digest: "a".repeat(64), version: "1.0.0", installed_at: "2026-01-01T00:00:00Z" },
              { digest: "b".repeat(64), version: "1.1.0", installed_at: "2026-01-02T00:00:00Z" },
            ],
          },
          plugin_etag: '"plugin-3"',
          settings: {
            ...PLUGIN_SETTINGS,
            values: {
              ...PLUGIN_SETTINGS.values,
              client_label: conflict ? "changed-elsewhere" : "configured-client",
            },
          },
          settings_etag: conflict ? '"plugin-4"' : '"plugin-3"',
        }),
      ),
      http.put("/console/v1/plugins/example/settings", ({ request }) => {
        etags.push(request.headers.get("if-match"));
        if (!conflict) {
          conflict = true;
          return HttpResponse.json({ error: "conflict" }, { status: 409 });
        }
        return HttpResponse.json({ id: "example", correlation_id: "saved" });
      }),
    );
    const user = userEvent.setup();
    renderPage();
    await screen.findByLabelText("Client label");
    await user.click(screen.getByRole("button", { name: "Save plugin settings" }));
    await confirm(user, "Save plugin settings");
    await waitFor(() =>
      expect(screen.getByLabelText("Client label")).toHaveValue("changed-elsewhere"),
    );
    await user.click(screen.getByRole("button", { name: "Save plugin settings" }));
    await confirm(user, "Save plugin settings");
    await waitFor(() => expect(etags).toEqual(['"plugin-3"', '"plugin-4"']));
  });

  it("keeps the built-in connector read-only without fetching plugin settings", async () => {
    let settingsReads = 0;
    server.use(
      http.get("/console/v1/plugins/general/settings", () => {
        settingsReads++;
        return HttpResponse.json(PLUGIN_SETTINGS);
      }),
    );
    renderPage("/admin/plugins/general");
    expect(
      await screen.findByText(
        "Built-in connector. Lifecycle and plugin settings are not editable.",
      ),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Disable plugin" })).not.toBeInTheDocument();
    expect(settingsReads).toBe(0);
  });

  it("switches versions only after explicit reauthentication with the detail ETag", async () => {
    let body: unknown;
    let etag: string | null = null;
    server.use(
      http.put("/console/v1/plugins/example/state", async ({ request }) => {
        body = await request.json();
        etag = request.headers.get("if-match");
        return HttpResponse.json({ id: "example", correlation_id: "upgraded" });
      }),
    );
    const user = userEvent.setup();
    renderPage();
    await user.click(await screen.findByRole("combobox", { name: "Installed version" }));
    await user.click(await screen.findByRole("option", { name: /1.1.0/ }));
    await user.click(screen.getByRole("button", { name: "Enable selected version" }));
    await confirm(user, "Enable selected version");
    await waitFor(() => expect(body).toEqual({ enabled: true, artifact_digest: "b".repeat(64) }));
    expect(etag).toBe('"plugin-3"');
  });

  it("shows discovery job failures and preserves the installed plugin inventory", async () => {
    server.use(
      http.post("/console/v1/plugins/discover", () =>
        HttpResponse.json(
          { ...PLUGIN_JOB, operation: "discover", status: "queued" },
          { status: 202 },
        ),
      ),
      http.get("/console/v1/plugins/jobs/:id", () =>
        HttpResponse.json({
          ...PLUGIN_JOB,
          operation: "discover",
          status: "failed",
          error_code: "invalid_package",
        }),
      ),
    );
    const user = userEvent.setup();
    renderPage("/admin/plugins");
    await user.click(await screen.findByRole("button", { name: "Discover plugins" }));
    await confirm(user, "Discover plugins");
    expect(
      await screen.findByText("Plugin operation failed (invalid_package)."),
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Edit general" })).toBeInTheDocument();
  });

  it("refreshes the credentials page's cached connector list after disabling a plugin", async () => {
    let enabled = true;
    server.use(
      http.get("/console/v1/system/connectors", () =>
        HttpResponse.json(
          enabled
            ? [
                ...CONNECTOR_PLUGINS,
                {
                  id: "example",
                  version: "1.0.0",
                  abi_version: 1,
                  built_in: false,
                  operations: ["responses"],
                },
              ]
            : CONNECTOR_PLUGINS,
        ),
      ),
      http.put("/console/v1/plugins/example/state", async ({ request }) => {
        enabled = ((await request.json()) as { enabled: boolean }).enabled;
        return HttpResponse.json({ id: "example", correlation_id: "disabled" });
      }),
    );
    const user = userEvent.setup();
    seedAuthenticatedSession();
    const credentials = "/admin/routing/upstream-credentials";
    window.history.replaceState({}, "", credentials);
    render(
      <AppProviders>
        <BrowserRouter>
          <Link to="/admin/plugins/example">Edit example plugin</Link>
          <Link to={credentials}>Browse credentials</Link>
          <AppRouter />
        </BrowserRouter>
      </AppProviders>,
    );
    expect(await screen.findByRole("tab", { name: "example" })).toBeVisible();
    await user.click(screen.getByRole("link", { name: "Edit example plugin" }));
    await user.click(await screen.findByRole("button", { name: "Disable plugin" }));
    await confirm(user, "Disable plugin");
    await screen.findByText("Plugin state updated.");
    await user.click(screen.getByRole("link", { name: "Browse credentials" }));
    expect(await screen.findByRole("tab", { name: "General" })).toBeVisible();
    await waitFor(() =>
      expect(screen.queryByRole("tab", { name: "example" })).not.toBeInTheDocument(),
    );
  });
});

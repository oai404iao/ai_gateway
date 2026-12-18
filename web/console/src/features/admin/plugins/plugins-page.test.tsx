import { describe, expect, it } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { BrowserRouter } from "react-router";
import { http, HttpResponse } from "msw";
import { AppProviders } from "@/app/providers";
import { AppRouter } from "@/app/router";
import { ADMIN_LOGIN_RESPONSE, PLUGIN, PLUGIN_SETTINGS } from "@/test/fixtures";
import { seedAuthenticatedSession, server } from "@/test/msw";
import type { PluginSettingsInput } from "@/api/types";

function renderPage(path = "/admin/plugins/codex") {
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
      http.put("/console/v1/plugins/codex/settings", async ({ request }) => {
        body = (await request.json()) as PluginSettingsInput;
        etag = request.headers.get("if-match");
        token = request.headers.get("x-plugin-authorization");
        return HttpResponse.json({ id: "codex", correlation_id: "saved" });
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
    expect(etag).toBe(`"settings-3-1-${PLUGIN.artifact_digest}"`);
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

  it("rejects a required field before requesting authorization", async () => {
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
      http.put("/console/v1/plugins/codex/settings", async ({ request }) => {
        body = (await request.json()) as PluginSettingsInput;
        return HttpResponse.json({ id: "codex", correlation_id: "saved" });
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
      http.put("/console/v1/plugins/codex/settings", () => {
        writes++;
        return HttpResponse.json({});
      }),
    );
    const user = userEvent.setup();
    renderPage();
    await user.click(await screen.findByRole("button", { name: "Save plugin settings" }));
    await confirm(user, "Save plugin settings");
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
      http.put("/console/v1/plugins/codex/settings", () => {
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
    const save = await screen.findByRole("button", { name: "Save plugin settings" });
    const initialRefreshes = refreshes;
    await user.click(save);
    await confirm(user, "Save plugin settings");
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
      http.get("/console/v1/plugins/codex/workspace", () =>
        HttpResponse.json({
          plugin: PLUGIN,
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
      http.put("/console/v1/plugins/codex/settings", ({ request }) => {
        etags.push(request.headers.get("if-match"));
        if (!conflict) {
          conflict = true;
          return HttpResponse.json({ error: "conflict" }, { status: 409 });
        }
        return HttpResponse.json({ id: "codex", correlation_id: "saved" });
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
    expect(screen.queryByRole("button", { name: "Save plugin settings" })).not.toBeInTheDocument();
    expect(settingsReads).toBe(0);
  });

  it("shows the paired digest, with no installer or lifecycle mutations", async () => {
    const user = userEvent.setup();
    renderPage("/admin/plugins");
    expect(await screen.findByText("aaaaaaaaaaaa")).toBeVisible();
    expect(screen.queryByLabelText("Plugin package")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Discover plugins" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Edit codex" }));
    await user.click(await screen.findByText("Executable digest"));
    expect(screen.getByText(PLUGIN.artifact_digest!)).toBeVisible();
    expect(screen.queryByRole("combobox", { name: "Installed version" })).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", {
        name: /Disable plugin|Enable selected version|Delete artifact/,
      }),
    ).not.toBeInTheDocument();
  });

  it("shows connector errors without offering settings when unavailable", async () => {
    server.use(
      http.get("/console/v1/plugins/codex/workspace", () =>
        HttpResponse.json({
          plugin: { ...PLUGIN, status: "unavailable", error_code: "plugin_unavailable" },
          plugin_etag: '"plugin-3"',
          settings: null,
          settings_etag: null,
        }),
      ),
    );
    renderPage();
    expect(await screen.findByText("Plugin unavailable")).toBeVisible();
    expect(screen.getByText("Unavailable")).toBeVisible();
    expect(screen.queryByRole("button", { name: "Save plugin settings" })).not.toBeInTheDocument();
  });

  it("refetches the committed settings after a failed reload without retrying the write", async () => {
    let writes = 0;
    server.use(
      http.get("/console/v1/plugins/codex/workspace", () =>
        HttpResponse.json({
          plugin: writes
            ? { ...PLUGIN, status: "unavailable", error_code: "reload_failed" }
            : PLUGIN,
          plugin_etag: '"plugin-3"',
          settings: PLUGIN_SETTINGS,
          settings_etag: `"settings-${3 + writes}-1-${PLUGIN.artifact_digest}"`,
        }),
      ),
      http.put("/console/v1/plugins/codex/settings", () => {
        writes++;
        return HttpResponse.json({ error: "settings_committed_reload_failed" }, { status: 503 });
      }),
    );
    const user = userEvent.setup();
    renderPage();
    await user.click(await screen.findByRole("button", { name: "Save plugin settings" }));
    await confirm(user, "Save plugin settings");
    expect(await screen.findByText("Plugin unavailable")).toBeVisible();
    expect(writes).toBe(1);
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save plugin settings" })).toBeEnabled();
  });
});

import { describe, expect, it } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { BrowserRouter } from "react-router";
import { http, HttpResponse } from "msw";
import { AppProviders } from "@/app/providers";
import { AppRouter } from "@/app/router";
import { ADMIN_LOGIN_RESPONSE, PROVIDER_SETTINGS } from "@/test/fixtures";
import { seedAuthenticatedSession, server } from "@/test/msw";
import type { ProviderSettingsInput } from "@/api/types";

function renderPage(path = "/admin/providers/codex") {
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
  const dialog = await screen.findByRole("dialog", { name: "Authorize provider settings" });
  await user.type(within(dialog).getByLabelText("Current password"), "administrator-password");
  await user.click(within(dialog).getByRole("button", { name: label }));
}

describe("Provider management", () => {
  it("renders a non-provider-specific descriptor and preserves seeded boolean and enum values", async () => {
    let body: ProviderSettingsInput | undefined;
    let etag: string | null = null;
    let token: string | null = null;
    server.use(
      http.put("/console/v1/providers/codex/settings", async ({ request }) => {
        body = (await request.json()) as ProviderSettingsInput;
        etag = request.headers.get("if-match");
        token = request.headers.get("x-provider-authorization");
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
    await user.click(screen.getByRole("button", { name: "Save provider settings" }));
    expect(body).toBeUndefined();
    await confirm(user, "Save provider settings");
    await waitFor(() =>
      expect(body).toEqual({
        schema_version: 1,
        values: { ...PROVIDER_SETTINGS.values, client_label: "new-client" },
      }),
    );
    expect(etag).toBe('"settings-3"');
    expect(token).toBe("provider-test-authorization");
    expect(await screen.findByText("Provider settings saved and applied.")).toBeInTheDocument();
    for (const storage of [localStorage, sessionStorage]) {
      const secrets = ["provider-test-authorization", "administrator-password"];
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
      http.post("/console/v1/providers/reauth", () => {
        reauths++;
        return HttpResponse.json({ error: "unexpected_reauthentication" }, { status: 403 });
      }),
    );
    const user = userEvent.setup();
    renderPage();
    await user.clear(await screen.findByLabelText("Attempt limit"));
    await user.click(screen.getByRole("button", { name: "Save provider settings" }));
    expect(await screen.findByText("This setting is required.")).toBeInTheDocument();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(reauths).toBe(0);
  });

  it("leaves empty-string business validation to the provider rather than inventing a minimum length", async () => {
    let body: ProviderSettingsInput | undefined;
    server.use(
      http.put("/console/v1/providers/codex/settings", async ({ request }) => {
        body = (await request.json()) as ProviderSettingsInput;
        return HttpResponse.json({ id: "codex", correlation_id: "saved" });
      }),
    );
    const user = userEvent.setup();
    renderPage();
    await user.clear(await screen.findByLabelText("Client label"));
    await user.click(screen.getByRole("button", { name: "Save provider settings" }));
    await confirm(user, "Save provider settings");
    await waitFor(() => expect(body?.values.client_label).toBe(""));
  });

  it("never mutates after failed password verification and clears the password", async () => {
    let writes = 0;
    server.use(
      http.post("/console/v1/providers/reauth", () =>
        HttpResponse.json({ error: "forbidden" }, { status: 403 }),
      ),
      http.put("/console/v1/providers/codex/settings", () => {
        writes++;
        return HttpResponse.json({});
      }),
    );
    const user = userEvent.setup();
    renderPage();
    await user.click(await screen.findByRole("button", { name: "Save provider settings" }));
    await confirm(user, "Save provider settings");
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
      http.put("/console/v1/providers/codex/settings", () => {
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
    const save = await screen.findByRole("button", { name: "Save provider settings" });
    const initialRefreshes = refreshes;
    await user.click(save);
    await confirm(user, "Save provider settings");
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
      http.get("/console/v1/providers/codex/settings", () =>
        HttpResponse.json(
          {
            ...PROVIDER_SETTINGS,
            values: {
              ...PROVIDER_SETTINGS.values,
              client_label: conflict ? "changed-elsewhere" : "configured-client",
            },
          },
          { headers: { ETag: conflict ? '"provider-4"' : '"provider-3"' } },
        ),
      ),
      http.put("/console/v1/providers/codex/settings", ({ request }) => {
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
    await user.click(screen.getByRole("button", { name: "Save provider settings" }));
    await confirm(user, "Save provider settings");
    await waitFor(() =>
      expect(screen.getByLabelText("Client label")).toHaveValue("changed-elsewhere"),
    );
    await user.click(screen.getByRole("button", { name: "Save provider settings" }));
    await confirm(user, "Save provider settings");
    await waitFor(() => expect(etags).toEqual(['"provider-3"', '"provider-4"']));
  });

  it("refetches the committed settings after a failed reload without retrying the write", async () => {
    let writes = 0;
    server.use(
      http.get("/console/v1/providers/codex/settings", () =>
        HttpResponse.json(
          {
            ...PROVIDER_SETTINGS,
            reload_failed: writes > 0,
          },
          { headers: { ETag: `"settings-${3 + writes}"` } },
        ),
      ),
      http.put("/console/v1/providers/codex/settings", () => {
        writes++;
        return HttpResponse.json({ error: "settings_committed_reload_failed" }, { status: 503 });
      }),
    );
    const user = userEvent.setup();
    renderPage();
    await user.click(await screen.findByRole("button", { name: "Save provider settings" }));
    await confirm(user, "Save provider settings");
    expect(
      await screen.findByText("Settings saved, but the gateway could not apply them."),
    ).toBeVisible();
    expect(
      await screen.findByText("The saved settings are not active on this instance."),
    ).toBeVisible();
    expect(writes).toBe(1);
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save provider settings" })).toBeEnabled();
  });
});

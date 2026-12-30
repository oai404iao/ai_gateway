import { describe, expect, it } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { BrowserRouter } from "react-router";
import { http, HttpResponse } from "msw";
import { AppProviders } from "@/app/providers";
import { AppRouter } from "@/app/router";
import { server, seedAuthenticatedSession } from "@/test/msw";
import { PROVIDERS, UPSTREAM_CREDENTIAL, UPSTREAM_CREDENTIAL_DETAIL } from "@/test/fixtures";
import type { UpstreamCredentialInput } from "@/api/types";

function renderAt(id: string) {
  seedAuthenticatedSession();
  window.history.replaceState({}, "", `/admin/routing/upstream-credentials/${id}`);
  render(
    <AppProviders>
      <BrowserRouter>
        <AppRouter />
      </BrowserRouter>
    </AppProviders>,
  );
}

describe("upstream credential management", () => {
  it("shows balance-only quota on a static credential without inventing windows", async () => {
    server.use(
      http.get("/console/v1/system/providers", () =>
        HttpResponse.json([
          { ...PROVIDERS[0], capabilities: { ...PROVIDERS[0].capabilities, quota_read: true } },
        ]),
      ),
      http.get("/console/v1/routing/upstream-credentials/:id/quota", () =>
        HttpResponse.json({
          snapshot: {
            observed_at: UPSTREAM_CREDENTIAL.updated_at,
            balances: [
              {
                id: "paid",
                kind: "purchased",
                scope: { kind: "workspace" },
                remaining: "0",
                unit: { kind: "currency", currency: "USD" },
              },
              {
                id: "promo",
                kind: "promotional",
                scope: {},
                unit: { kind: "credit", credit_id: "pts" },
              },
              {
                id: "plan",
                kind: "included",
                scope: {},
                unlimited: true,
                unit: { kind: "request" },
              },
              {
                id: "credits",
                kind: "unknown",
                scope: {},
                remaining: "0.00",
                has_credits: true,
                unlimited: true,
                unit: { kind: "credit", credit_id: "codex" },
              },
            ],
            funding: [
              {
                id: "extra_credits",
                kind: "extra_credits",
                scope: {},
                balance_ids: ["credits"],
                availability: "exhausted",
              },
            ],
          },
        }),
      ),
    );
    renderAt(UPSTREAM_CREDENTIAL.id);
    expect(await screen.findByText("0 USD")).toBeVisible();
    expect(screen.getByText("Unknown pts")).toBeVisible();
    expect(screen.getByText("Unlimited")).toBeVisible();
    expect(screen.getByText("0 Codex Credits")).toBeVisible();
    expect(screen.getByText("Credits enabled · Unlimited")).toBeVisible();
    expect(screen.getByText("Extra Credits · exhausted")).toBeVisible();
    expect(screen.queryByText(/Credits available/)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /reset quota/i })).not.toBeInTheDocument();
  });
  it("assigns a static credential to a registered provider without offering Codex impersonation", async () => {
    let submitted: UpstreamCredentialInput | undefined;
    server.use(
      http.post("/console/v1/routing/upstream-credentials", async ({ request }) => {
        submitted = (await request.json()) as UpstreamCredentialInput;
        return HttpResponse.json({ id: UPSTREAM_CREDENTIAL.id }, { status: 201 });
      }),
    );
    const user = userEvent.setup();
    renderAt("new");
    await user.type(await screen.findByLabelText("Name"), "Provider credential");
    await user.type(screen.getByLabelText("Credential secret"), "test-secret");
    await user.type(screen.getByLabelText("Allowed Base URLs"), "https://api.example.test");
    await user.click(screen.getByRole("combobox", { name: "Provider" }));
    expect(screen.queryByRole("option", { name: /codex/i })).not.toBeInTheDocument();
    await user.click(await screen.findByRole("option", { name: "General" }));
    await user.click(screen.getByRole("combobox", { name: "Transport" }));
    await user.click(await screen.findByRole("option", { name: "Rust" }));
    await user.click(screen.getByRole("button", { name: "Save credential" }));
    await waitFor(() => expect(submitted?.provider_kind).toBe("general"));
    expect(submitted?.kind).toBe("bearer");
    expect(submitted?.transport_kind).toBe("rust");
  });
  it("creates a scoped credential without reselecting the default authentication type", async () => {
    let submitted: UpstreamCredentialInput | undefined;
    server.use(
      http.post("/console/v1/routing/upstream-credentials", async ({ request }) => {
        submitted = (await request.json()) as UpstreamCredentialInput;
        return HttpResponse.json(
          { id: UPSTREAM_CREDENTIAL.id, correlation_id: "test-create" },
          { status: 201 },
        );
      }),
    );
    const user = userEvent.setup();
    renderAt("new");
    await user.type(await screen.findByLabelText("Name"), "Reusable identity");
    expect(screen.getByRole("combobox", { name: "Transport" })).toHaveTextContent("System default");
    await user.type(screen.getByLabelText("Credential secret"), "test-new-secret");
    await user.type(screen.getByLabelText("Allowed Base URLs"), "https://api.example.test");
    await user.click(screen.getByRole("button", { name: "Save credential" }));
    await waitFor(() =>
      expect(submitted).toEqual({
        name: "Reusable identity",
        kind: "bearer",
        provider_kind: "general",
        header_name: null,
        secret: "test-new-secret",
        allowed_base_urls: ["https://api.example.test"],
        transport_kind: null,
        proxy_id: null,
        enabled: true,
        session_identity_mapping_enabled: false,
      }),
    );
  });

  it("creates from a provider tab without reselecting the provider", async () => {
    let submitted: UpstreamCredentialInput | undefined;
    server.use(
      http.post("/console/v1/routing/upstream-credentials", async ({ request }) => {
        submitted = (await request.json()) as UpstreamCredentialInput;
        return HttpResponse.json(
          { id: UPSTREAM_CREDENTIAL.id, correlation_id: UPSTREAM_CREDENTIAL.id },
          { status: 201 },
        );
      }),
    );
    const user = userEvent.setup();
    renderAt("?provider=general");
    expect(await screen.findByRole("columnheader", { name: "Transport" })).toBeVisible();
    expect(screen.getByRole("cell", { name: "System default" })).toBeVisible();
    await user.click(await screen.findByRole("button", { name: "New credential" }));
    expect(await screen.findByRole("combobox", { name: "Provider" })).toHaveTextContent(/general/i);
    await user.type(screen.getByLabelText("Name"), "Scoped to provider");
    await user.type(screen.getByLabelText("Credential secret"), "test-secret");
    await user.type(screen.getByLabelText("Allowed Base URLs"), "https://api.example.test");
    await user.click(screen.getByRole("button", { name: "Save credential" }));
    await waitFor(() => expect(submitted?.provider_kind).toBe("general"));
  });

  it.each(["unknown", "codex"])(
    "requires a valid static provider for a %s create link",
    async (requested) => {
      const user = userEvent.setup();
      renderAt(`new?provider=${requested}`);
      expect(await screen.findByText("Choose an available provider.")).toBeVisible();
      const save = screen.getByRole("button", { name: "Save credential" });
      expect(save).toBeDisabled();
      await user.click(screen.getByRole("combobox", { name: "Provider" }));
      await user.click(await screen.findByRole("option", { name: "General" }));
      expect(save).toBeEnabled();
    },
  );

  it("preserves or rotates a shared secret explicitly and sends the detail ETag", async () => {
    const submitted: UpstreamCredentialInput[] = [];
    let ifMatch: string | null = null;
    server.use(
      http.get("/console/v1/routing/upstream-credentials/:id", () =>
        HttpResponse.json(
          { ...UPSTREAM_CREDENTIAL_DETAIL, transport_kind: "rust" },
          { headers: { ETag: `"${UPSTREAM_CREDENTIAL.updated_at}"` } },
        ),
      ),
      http.put("/console/v1/routing/upstream-credentials/:id", async ({ request }) => {
        submitted.push((await request.json()) as UpstreamCredentialInput);
        ifMatch = request.headers.get("if-match");
        return HttpResponse.json({ id: UPSTREAM_CREDENTIAL.id, correlation_id: "test-update" });
      }),
    );
    const user = userEvent.setup();
    renderAt(UPSTREAM_CREDENTIAL.id);
    await waitFor(() =>
      expect(screen.getByLabelText("Name")).toHaveValue(UPSTREAM_CREDENTIAL.name),
    );
    expect(screen.getByLabelText("Credential secret")).toHaveValue("");
    const transport = screen.getByRole("combobox", { name: "Transport" });
    expect(transport).toHaveTextContent("Rust");
    expect(screen.getByRole("button", { name: "Delete credential" })).toBeDisabled();
    await user.click(screen.getByRole("button", { name: "Save credential" }));
    await waitFor(() => expect(submitted).toHaveLength(1));
    expect(submitted[0].transport_kind).toBe("rust");
    expect(submitted[0]).not.toHaveProperty("secret");
    expect(ifMatch).toBe(`"${UPSTREAM_CREDENTIAL.updated_at}"`);
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Save credential" })).toBeEnabled(),
    );
    await user.type(screen.getByLabelText("Credential secret"), "rotated-test-secret");
    await user.click(transport);
    await user.click(await screen.findByRole("option", { name: "System default" }));
    await user.click(screen.getByRole("button", { name: "Save credential" }));
    await waitFor(() => expect(submitted[1]?.secret).toBe("rotated-test-secret"));
    expect(submitted[1].transport_kind).toBeNull();
  });

  it("reloads a conflicting credential edit", async () => {
    const writes: { ifMatch: string | null; name: string }[] = [];
    const editedElsewhere = {
      ...UPSTREAM_CREDENTIAL_DETAIL,
      name: "New upstream identity",
      transport_kind: "go",
      updated_at: "2026-08-02T00:00:00Z",
    };
    const path = `/console/v1/routing/upstream-credentials/${UPSTREAM_CREDENTIAL.id}`;
    server.use(
      http.get(path, () => {
        const current = writes.length ? editedElsewhere : UPSTREAM_CREDENTIAL_DETAIL;
        return HttpResponse.json(current, { headers: { ETag: `"${current.updated_at}"` } });
      }),
      http.put(path, async ({ request }) => {
        const input = (await request.json()) as UpstreamCredentialInput;
        const { name } = input;
        const ifMatch = request.headers.get("if-match");
        writes.push({ ifMatch, name });
        return ifMatch === `"${editedElsewhere.updated_at}"`
          ? HttpResponse.json({ id: UPSTREAM_CREDENTIAL.id })
          : HttpResponse.json({ error: "conflict" }, { status: 409 });
      }),
    );
    const user = userEvent.setup();
    renderAt(UPSTREAM_CREDENTIAL.id);
    await waitFor(() =>
      expect(screen.getByLabelText("Name")).toHaveValue(UPSTREAM_CREDENTIAL.name),
    );
    await user.type(screen.getByLabelText("Name"), " renamed");
    await user.click(screen.getByRole("button", { name: "Save credential" }));
    expect(
      await screen.findByText(
        "This credential was changed elsewhere or is still in use. Reloading.",
      ),
    ).toBeInTheDocument();
    expect(await screen.findByDisplayValue(editedElsewhere.name)).toBeVisible();
    expect(screen.getByRole("combobox", { name: "Transport" })).toHaveTextContent("Go");
    expect(writes).toEqual([
      {
        ifMatch: `"${UPSTREAM_CREDENTIAL.updated_at}"`,
        name: `${UPSTREAM_CREDENTIAL.name} renamed`,
      },
    ]);
    await user.click(screen.getByRole("button", { name: "Save credential" }));
    await waitFor(() => expect(writes).toHaveLength(2));
    expect(writes[1]).toEqual({
      ifMatch: `"${editedElsewhere.updated_at}"`,
      name: editedElsewhere.name,
    });
  });

  it("shows OAuth authentication separately from quota on the generic detail page", async () => {
    server.use(
      http.get("/console/v1/routing/upstream-credentials/oauth/:id", () =>
        HttpResponse.json(
          { auth_status: "uncertain", access_token_expires_at: UPSTREAM_CREDENTIAL.updated_at },
          { headers: { ETag: '"1"' } },
        ),
      ),
      http.get("/console/v1/routing/upstream-credentials/:id/quota", () =>
        HttpResponse.json({
          snapshot: {
            observed_at: UPSTREAM_CREDENTIAL.updated_at,
            limits: [
              {
                id: "spend_control",
                scope: { kind: "account" },
                period: { kind: "unknown" },
                state: "exhausted",
                unit: { kind: "credit", credit_id: "codex" },
                used: "1.2300",
                capacity: "1.2300",
                remaining: "0.0000",
                remaining_percent: "0.00",
              },
            ],
            balances: [
              {
                id: "credits",
                kind: "purchased",
                unit: { kind: "credit", credit_id: "pts" },
                remaining: "2.500",
                scope: {},
              },
            ],
          },
        }),
      ),
      http.get("/console/v1/routing/upstream-credentials/:id", () =>
        HttpResponse.json(
          {
            ...UPSTREAM_CREDENTIAL_DETAIL,
            provider_kind: "codex",
            kind: "oauth",
            provider_managed: true,
            secret: null,
          },
          { headers: { ETag: `"${UPSTREAM_CREDENTIAL.updated_at}"` } },
        ),
      ),
    );
    renderAt(UPSTREAM_CREDENTIAL.id);
    await waitFor(() =>
      expect(screen.getByRole("link", { name: "Back to credentials" })).toHaveAttribute(
        "href",
        "/admin/routing/upstream-credentials?provider=codex",
      ),
    );
    expect(await screen.findByText("Token refresh uncertain")).toBeVisible();
    expect(await screen.findByText("2.5 pts")).toBeVisible();
    expect(screen.getByText("Spending limit · exhausted")).toBeVisible();
    expect(
      screen.getByText("1.23 / 1.23 Codex Credits · 0 Codex Credits remaining · 0% remaining"),
    ).toBeVisible();
    expect(screen.queryByRole("button", { name: "Save credential" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Delete credential" })).not.toBeInTheDocument();
  });
});

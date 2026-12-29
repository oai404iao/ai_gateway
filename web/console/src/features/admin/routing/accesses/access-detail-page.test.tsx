import { describe, expect, it } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { BrowserRouter } from "react-router";
import { http, HttpResponse } from "msw";
import { AppProviders } from "@/app/providers";
import { AppRouter } from "@/app/router";
import { server, seedAuthenticatedSession } from "@/test/msw";
import { PROVIDERS, SUBSCRIPTION, UPSTREAM_ACCESS } from "@/test/fixtures";
import type { UpstreamAccessInput } from "@/api/types";

function renderAt(id: string) {
  seedAuthenticatedSession();
  window.history.replaceState({}, "", `/admin/routing/accesses/${id}`);
  render(
    <AppProviders>
      <BrowserRouter>
        <AppRouter />
      </BrowserRouter>
    </AppProviders>,
  );
}

describe("upstream accesses", () => {
  it("selects provider and transport independently without changing authentication or topology", async () => {
    let submitted: UpstreamAccessInput | undefined;
    server.use(
      http.get("/console/v1/system/providers", () =>
        HttpResponse.json([...PROVIDERS, SUBSCRIPTION]),
      ),
      http.post("/console/v1/routing/accesses", async ({ request }) => {
        submitted = (await request.json()) as UpstreamAccessInput;
        return HttpResponse.json({ id: UPSTREAM_ACCESS.id }, { status: 201 });
      }),
    );
    const user = userEvent.setup();
    renderAt("new");
    await user.type(await screen.findByLabelText("Name"), "External access");
    await user.type(screen.getByLabelText("Base URL"), "https://api.example.test");
    await user.click(screen.getByRole("combobox", { name: "Provider" }));
    await user.click(await screen.findByRole("option", { name: SUBSCRIPTION.display_name }));
    await user.click(screen.getByRole("combobox", { name: "Transport" }));
    await user.click(await screen.findByRole("option", { name: "Rust" }));
    await user.click(screen.getByRole("button", { name: "Save access" }));
    await waitFor(() => expect(submitted?.provider_kind).toBe(SUBSCRIPTION.id));
    expect(submitted?.transport_kind).toBe("rust");
    expect(submitted?.enabled).toBe(false);
  });
  it("creates a disabled access without reselecting seeded selects or adding credentials", async () => {
    let submitted: UpstreamAccessInput | undefined;
    server.use(
      http.post("/console/v1/routing/accesses", async ({ request }) => {
        submitted = (await request.json()) as UpstreamAccessInput;
        return HttpResponse.json({ id: UPSTREAM_ACCESS.id }, { status: 201 });
      }),
    );
    const user = userEvent.setup();
    renderAt("new");
    await user.type(await screen.findByLabelText("Name"), "Independent access");
    await user.type(screen.getByLabelText("Base URL"), "https://api.example.test");
    await user.click(screen.getByRole("button", { name: "Save access" }));
    await waitFor(() =>
      expect(submitted).toEqual({
        name: "Independent access",
        provider_kind: "general",
        transport_kind: "go",
        base_url: "https://api.example.test",
        proxy_id: null,
        connect_timeout_ms: null,
        response_header_timeout_ms: null,
        stream_idle_timeout_ms: null,
        enabled: false,
      }),
    );
  });

  it("keeps an unregistered access visible but prevents editing it as another provider", async () => {
    server.use(
      http.get("/console/v1/routing/accesses/:id", () =>
        HttpResponse.json(
          { ...UPSTREAM_ACCESS, provider_kind: SUBSCRIPTION.id },
          { headers: { ETag: `"${UPSTREAM_ACCESS.updated_at}"` } },
        ),
      ),
    );
    renderAt(UPSTREAM_ACCESS.id);
    expect(await screen.findByText(`${SUBSCRIPTION.id} · Unavailable`)).toBeVisible();
    expect(screen.getByLabelText("Base URL")).toHaveValue(UPSTREAM_ACCESS.base_url);
    expect(screen.getByRole("button", { name: "Save access" })).toBeDisabled();
  });
  it("preserves loaded network settings and sends If-Match without touching select fields", async () => {
    let submitted: UpstreamAccessInput | undefined;
    let ifMatch: string | null = null;
    server.use(
      http.get("/console/v1/routing/accesses/:id", () =>
        HttpResponse.json(
          { ...UPSTREAM_ACCESS, transport_kind: "rust" },
          { headers: { ETag: `"${UPSTREAM_ACCESS.updated_at}"` } },
        ),
      ),
      http.put("/console/v1/routing/accesses/:id", async ({ request }) => {
        submitted = (await request.json()) as UpstreamAccessInput;
        ifMatch = request.headers.get("if-match");
        return HttpResponse.json({ id: UPSTREAM_ACCESS.id });
      }),
    );
    const user = userEvent.setup();
    renderAt(UPSTREAM_ACCESS.id);
    await waitFor(() => expect(screen.getByLabelText("Name")).toHaveValue(UPSTREAM_ACCESS.name));
    expect(screen.getByLabelText("Provider")).toBeDisabled();
    await user.click(screen.getByRole("button", { name: "Save access" }));
    await waitFor(() => expect(submitted?.response_header_timeout_ms).toBe(30000));
    expect(submitted?.provider_kind).toBe("general");
    expect(submitted?.transport_kind).toBe("rust");
    expect(submitted?.proxy_id).toBeNull();
    expect(ifMatch).toBe(`"${UPSTREAM_ACCESS.updated_at}"`);
  });

  it("keeps the draft ETag when refocusing after another administrator switches to Rust", async () => {
    const path = `/console/v1/routing/accesses/${UPSTREAM_ACCESS.id}`;
    let current = UPSTREAM_ACCESS;
    const writes: (string | null)[] = [];
    server.use(
      http.get(path, () =>
        HttpResponse.json(current, { headers: { ETag: `"${current.updated_at}"` } }),
      ),
      http.put(path, ({ request }) => {
        writes.push(request.headers.get("if-match"));
        return HttpResponse.json({ error: "conflict" }, { status: 409 });
      }),
    );
    const user = userEvent.setup();
    renderAt(UPSTREAM_ACCESS.id);
    const name = await screen.findByDisplayValue(UPSTREAM_ACCESS.name);
    await user.type(name, " draft");
    current = {
      ...UPSTREAM_ACCESS,
      name: "Updated access",
      transport_kind: "rust",
      updated_at: "2026-08-02T00:00:00Z",
    };
    window.dispatchEvent(new Event("visibilitychange"));
    await screen.findByRole("heading", { name: current.name });
    expect(name).toHaveValue(`${UPSTREAM_ACCESS.name} draft`);
    await user.click(screen.getByRole("button", { name: "Save access" }));
    await waitFor(() => expect(writes).toEqual([`"${UPSTREAM_ACCESS.updated_at}"`]));
    expect(await screen.findByDisplayValue(current.name)).toBeVisible();
    expect(screen.getByLabelText("Transport")).toHaveTextContent(/rust/i);
  });

  it("reloads the full dirty draft on conflict before retrying and blocks non-positive timeouts", async () => {
    const writes: { ifMatch: string | null; name: string; transport: string | undefined }[] = [];
    const editedElsewhere = {
      ...UPSTREAM_ACCESS,
      name: "New upstream access",
      transport_kind: "rust",
      updated_at: "2026-08-02T00:00:00Z",
    };
    const path = `/console/v1/routing/accesses/${UPSTREAM_ACCESS.id}`;
    server.use(
      http.get(path, () => {
        const current = writes.length ? editedElsewhere : UPSTREAM_ACCESS;
        return HttpResponse.json(current, { headers: { ETag: `"${current.updated_at}"` } });
      }),
      http.put(path, async ({ request }) => {
        const { name, transport_kind } = (await request.json()) as UpstreamAccessInput;
        const ifMatch = request.headers.get("if-match");
        writes.push({ ifMatch, name, transport: transport_kind });
        return ifMatch === `"${editedElsewhere.updated_at}"`
          ? HttpResponse.json({ id: UPSTREAM_ACCESS.id })
          : HttpResponse.json({ error: "conflict" }, { status: 409 });
      }),
    );
    const user = userEvent.setup();
    renderAt(UPSTREAM_ACCESS.id);
    await waitFor(() => expect(screen.getByLabelText("Name")).toHaveValue(UPSTREAM_ACCESS.name));
    await user.type(screen.getByLabelText("Connect timeout (ms)"), "0");
    await user.click(screen.getByRole("button", { name: "Save access" }));
    expect(writes).toEqual([]);
    await user.clear(screen.getByLabelText("Connect timeout (ms)"));
    await user.type(screen.getByLabelText("Name"), " draft");
    await user.click(screen.getByRole("button", { name: "Save access" }));
    expect(
      await screen.findByText("This access was changed elsewhere. Reloading."),
    ).toBeInTheDocument();
    expect(await screen.findByDisplayValue(editedElsewhere.name)).toBeVisible();
    expect(writes).toEqual([
      {
        ifMatch: `"${UPSTREAM_ACCESS.updated_at}"`,
        name: `${UPSTREAM_ACCESS.name} draft`,
        transport: "go",
      },
    ]);
    await user.click(screen.getByRole("button", { name: "Save access" }));
    await waitFor(() => expect(writes).toHaveLength(2));
    expect(writes[1]).toEqual({
      ifMatch: `"${editedElsewhere.updated_at}"`,
      name: editedElsewhere.name,
      transport: "rust",
    });
  });
});

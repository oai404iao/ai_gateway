import { describe, expect, it } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { BrowserRouter } from "react-router";
import { http, HttpResponse } from "msw";
import { AppProviders } from "@/app/providers";
import { AppRouter } from "@/app/router";
import { server, seedAuthenticatedSession } from "@/test/msw";
import {
  LOGICAL_CHANNEL,
  ROUTING_GROUP,
  UPSTREAM_ACCESS,
  UPSTREAM_CREDENTIAL,
} from "@/test/fixtures";
import type { LogicalChannelInput, LogicalChannelView } from "@/api/types";

const restricted: LogicalChannelView = {
  ...LOGICAL_CHANNEL,
  allowed_clients: ["pi", "other"],
  lock_session: true,
  upstream_session_header: "X-Example-Session",
  filter_client_metadata: true,
  upstream_user_agent: "Partner/1.0 (Linux)",
};

const path = "/console/v1/routing/logical-channels";
const lockLabel = "Lock sessions to this channel on entry";
const headerLabel = "Upstream session header";
const filterLabel = "Filter client metadata";
const uaLabel = "Upstream User-Agent";
const detailPath = `/admin/routing/logical-channels/${LOGICAL_CHANNEL.id}`;

function serveChannel(channel: LogicalChannelView) {
  server.use(
    http.get(`${path}/:id`, () =>
      HttpResponse.json(channel, { headers: { ETag: `"${channel.updated_at}"` } }),
    ),
  );
}

function renderAt(path: string) {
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

describe("logical channels", () => {
  it("lists channels with resolved group, access, and credential names", async () => {
    server.use(
      http.get("/console/v1/routing/logical-channels", () =>
        HttpResponse.json([
          {
            ...LOGICAL_CHANNEL,
            route_decisions: [
              {
                model: "model-a",
                operation: "responses",
                state: "exhausted",
                funding_kind: "subscription",
                reason: "funding",
                retry_at: null,
              },
            ],
          },
          {
            ...restricted,
            id: "second",
            name: "Backup",
          },
        ]),
      ),
    );
    await import("@/features/admin/routing/channel-configuration-page");
    renderAt("/admin/routing/channels");
    expect(await screen.findByText("Primary channel")).toBeVisible();
    expect(
      screen.queryByRole("columnheader", { name: "New session routing" }),
    ).not.toBeInTheDocument();
    expect(screen.queryByText(/model-a|Paused: subscription exhausted/)).not.toBeInTheDocument();
    expect(screen.getByText("Unrestricted clients")).not.toBeVisible();
    await userEvent.setup().click(screen.getByText("Default policy"));
    expect(
      screen.queryByRole("complementary", { name: "Primary channel" }),
    ).not.toBeInTheDocument();
    expect(screen.getByText("Unrestricted clients")).toBeVisible();
    expect(screen.getByText("No new locks")).toBeVisible();
    expect(screen.getByText("Pi, Other")).toBeVisible();
    expect(screen.getByText("Lock on entry · X-Example-Session")).toBeVisible();
    expect(screen.getByText("Metadata filtering on")).toBeVisible();
    expect(screen.getByText("Metadata filtering off")).toBeVisible();
    expect(screen.getByText("UA: Partner/1.0 (Linux)")).toBeVisible();
    expect(screen.getAllByText(ROUTING_GROUP.name).length).toBeGreaterThan(0);
    expect(screen.getAllByText(UPSTREAM_ACCESS.name).length).toBeGreaterThan(0);
  });

  it("preserves client and session settings when only Credits change", async () => {
    serveChannel(restricted);
    let submitted: LogicalChannelInput | undefined;
    let ifMatch: string | null = null;
    server.use(
      http.put("/console/v1/routing/logical-channels/:id", async ({ request }) => {
        submitted = (await request.json()) as LogicalChannelInput;
        ifMatch = request.headers.get("if-match");
        return HttpResponse.json({ id: LOGICAL_CHANNEL.id });
      }),
    );
    const user = userEvent.setup();
    renderAt(`/admin/routing/logical-channels/${LOGICAL_CHANNEL.id}`);
    await waitFor(() => expect(screen.getByLabelText("Name")).toHaveValue(LOGICAL_CHANNEL.name));
    const credits = screen.getByRole("switch", { name: "Allow extra Credits" });
    expect(credits).not.toBeChecked();
    await user.click(credits);
    await user.click(screen.getByRole("button", { name: "Save channel" }));
    await waitFor(() => expect(submitted?.credential_id).toBe(LOGICAL_CHANNEL.credential_id));
    expect(submitted?.allow_extra_credits).toBe(true);
    expect(submitted?.group_id).toBe(LOGICAL_CHANNEL.group_id);
    expect(submitted?.access_id).toBe(LOGICAL_CHANNEL.access_id);
    expect(submitted).toMatchObject({
      allowed_clients: restricted.allowed_clients,
      lock_session: true,
      upstream_session_header: restricted.upstream_session_header,
      filter_client_metadata: true,
      upstream_user_agent: "Partner/1.0 (Linux)",
    });
    expect(ifMatch).toBe(`"${LOGICAL_CHANNEL.updated_at}"`);
  });

  it("creates an unrestricted channel without locking or injecting a header", async () => {
    let submitted: unknown;
    server.use(
      http.post(path, async ({ request }) => {
        submitted = await request.json();
        return HttpResponse.json({ id: LOGICAL_CHANNEL.id }, { status: 201 });
      }),
    );
    const user = userEvent.setup();
    renderAt("/admin/routing/logical-channels/new");
    expect(
      await screen.findByRole("button", { name: "Unrestricted", pressed: true }),
    ).toBeVisible();
    expect(screen.getByRole("switch", { name: lockLabel })).not.toBeChecked();
    expect(screen.getByRole("switch", { name: filterLabel })).not.toBeChecked();
    await user.type(screen.getByLabelText("Name"), "New channel");
    await user.click(screen.getByRole("combobox", { name: "Channel group" }));
    await user.click(await screen.findByRole("option", { name: ROUTING_GROUP.name }));
    await user.click(screen.getByRole("combobox", { name: "Upstream access" }));
    await user.click(await screen.findByRole("option", { name: new RegExp(UPSTREAM_ACCESS.name) }));
    await user.click(screen.getByRole("button", { name: "Save channel" }));
    await waitFor(() =>
      expect(submitted).toMatchObject({
        allowed_clients: [],
        lock_session: false,
        upstream_session_header: null,
        filter_client_metadata: false,
        upstream_user_agent: "",
      }),
    );
  });

  it("locks edits while the new channel POST is pending", async () => {
    let submitted: LogicalChannelInput | undefined;
    let releasePost!: () => void;
    const post = new Promise<void>((resolve) => (releasePost = resolve));
    server.use(
      http.post(path, async ({ request }) => {
        submitted = (await request.json()) as LogicalChannelInput;
        await post;
        return HttpResponse.json({ id: LOGICAL_CHANNEL.id }, { status: 201 });
      }),
    );
    const user = userEvent.setup();
    renderAt("/admin/routing/logical-channels/new");
    await user.type(await screen.findByLabelText("Name"), "Created channel");
    await user.click(screen.getByRole("combobox", { name: "Channel group" }));
    await user.click(await screen.findByRole("option", { name: ROUTING_GROUP.name }));
    await user.click(screen.getByRole("combobox", { name: "Upstream access" }));
    await user.click(await screen.findByRole("option", { name: new RegExp(UPSTREAM_ACCESS.name) }));
    const header = screen.getByLabelText(headerLabel);
    const filter = screen.getByRole("switch", { name: filterLabel });
    await user.click(filter);
    await user.type(header, "X-One");
    const ua = screen.getByLabelText(uaLabel);
    await user.click(ua);
    await user.paste("\t Partner/2.0 (test) \t");
    const save = screen.getByRole("button", { name: "Save channel" });
    await user.click(save);
    await waitFor(() => expect(submitted?.upstream_session_header).toBe("X-One"));
    await waitFor(() => expect(save).toBeDisabled());
    expect(submitted?.filter_client_metadata).toBe(true);
    expect(submitted?.upstream_user_agent).toBe("Partner/2.0 (test)");
    expect.soft(ua).toBeDisabled();
    await user.type(header, "-Two");
    expect.soft(header).toBeDisabled();
    expect.soft(header).toHaveValue("X-One");
    await user.click(filter);
    expect.soft(filter).toBeChecked();

    serveChannel({ ...LOGICAL_CHANNEL, ...submitted });
    releasePost();
    expect(await screen.findByRole("heading", { name: "Created channel" })).toBeVisible();
    expect(screen.getByLabelText(headerLabel)).toHaveValue("X-One");
    expect(screen.getByLabelText(uaLabel)).toHaveValue("Partner/2.0 (test)");
  });

  it("rejects invalid User-Agent values and accepts the printable limit after trimming", async () => {
    const writes: unknown[] = [];
    server.use(
      http.put(`${path}/:id`, async ({ request }) => {
        writes.push(await request.json());
        return HttpResponse.json({ id: LOGICAL_CHANNEL.id });
      }),
    );
    const user = userEvent.setup();
    renderAt(detailPath);
    const ua = await screen.findByLabelText(uaLabel);
    const save = screen.getByRole("button", { name: "Save channel" });
    for (const invalid of ["UA/1.0\r\n", "One\tTwo", "UA/中文", "A".repeat(1025)]) {
      await user.clear(ua);
      await user.paste(invalid);
      await user.click(save);
      await waitFor(() => expect(ua).toHaveAccessibleDescription(/1024 printable ASCII/));
    }
    expect(writes).toHaveLength(0);
    await user.clear(ua);
    await user.paste(` ${"A".repeat(1024)} `);
    await user.click(save);
    await waitFor(() => expect(writes).toMatchObject([{ upstream_user_agent: "A".repeat(1024) }]));
  });

  it("allows User-Agent authentication only after clearing the channel override", async () => {
    const writes: unknown[] = [];
    server.use(
      http.get("/console/v1/routing/upstream-credentials", () =>
        HttpResponse.json([{ ...UPSTREAM_CREDENTIAL, kind: "header", header_name: "uSeR-aGeNt" }]),
      ),
      http.put(`${path}/:id`, async ({ request }) => {
        writes.push(await request.json());
        return HttpResponse.json({ id: LOGICAL_CHANNEL.id });
      }),
    );
    const user = userEvent.setup();
    renderAt(detailPath);
    const ua = await screen.findByLabelText(uaLabel);
    await user.type(ua, "Partner/1.0");
    const save = screen.getByRole("button", { name: "Save channel" });
    await user.click(save);
    expect(await screen.findByText(/uses User-Agent for authentication/)).toBeVisible();
    expect(writes).toHaveLength(0);
    const credential = screen.getByRole("combobox", { name: "Credential" });
    await user.click(credential);
    await user.click(await screen.findByRole("option", { name: "No authentication" }));
    await waitFor(() => expect(ua).toBeValid());
    expect(ua).toHaveValue("Partner/1.0");
    await user.click(credential);
    await user.click(await screen.findByRole("option", { name: UPSTREAM_CREDENTIAL.name }));
    await user.clear(ua);
    await user.paste(" \t ");
    await user.click(save);
    await waitFor(() =>
      expect(writes).toMatchObject([
        { upstream_user_agent: "", credential_id: UPSTREAM_CREDENTIAL.id },
      ]),
    );
  });

  it("requires a selection and keeps an explicit selection of all nine clients", async () => {
    const requests: unknown[] = [];
    server.use(
      http.put(`${path}/:id`, async ({ request }) => {
        requests.push(await request.json());
        return HttpResponse.json({ id: LOGICAL_CHANNEL.id });
      }),
    );
    const user = userEvent.setup();
    renderAt(detailPath);
    await user.click(await screen.findByRole("button", { name: "Selected clients" }));
    const save = screen.getByRole("button", { name: "Save channel" });
    await user.click(save);
    expect(await screen.findByText("Select at least one client.")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Select all" }));
    const lock = screen.getByRole("switch", { name: lockLabel });
    await user.click(lock);
    expect(lock).toHaveAccessibleDescription(/Rejects requests without a session ID/);
    const header = screen.getByLabelText(headerLabel);
    await user.type(header, "Foo: bar");
    await user.click(save);
    expect(await screen.findByText(/Enter a header name without spaces/)).toBeVisible();
    expect(requests).toHaveLength(0);
    server.use(
      http.put(
        `${path}/:id`,
        () => HttpResponse.json({ error: "invalid routing configuration" }, { status: 422 }),
        { once: true },
      ),
    );
    await user.clear(header);
    await user.type(header, "Authorization");
    await user.click(save);
    expect(await screen.findByText(/Check for a reserved header/)).toBeVisible();
    expect(header).toHaveValue("Authorization");
    await waitFor(() => expect(header).toHaveFocus());
    await user.clear(header);
    await user.type(header, "X-Session-Id");
    await user.click(save);
    await waitFor(() =>
      expect(requests).toMatchObject([
        {
          allowed_clients: [
            "codex",
            "claude_code",
            "opencode",
            "pi",
            "grok_build",
            "zcode",
            "omp",
            "dsh",
            "other",
          ],
          lock_session: true,
          upstream_session_header: "X-Session-Id",
        },
      ]),
    );
  });

  it("copies saved settings to a new named channel, not its identity or capabilities", async () => {
    serveChannel(restricted);
    let submitted: unknown;
    server.use(
      http.post(path, async ({ request }) => {
        submitted = await request.json();
        return HttpResponse.json({ id: "new-id" }, { status: 201 });
      }),
    );
    const user = userEvent.setup();
    renderAt(detailPath);
    await user.click(await screen.findByRole("link", { name: "Copy channel" }));
    expect(await screen.findByRole("heading", { name: "Copy channel" })).toBeVisible();
    const name = await screen.findByLabelText("Name");
    expect(name).toHaveValue("");
    expect(screen.getByRole("checkbox", { name: "Other" })).toBeChecked();
    expect(screen.getByRole("switch", { name: lockLabel })).toBeChecked();
    expect(screen.getByRole("switch", { name: filterLabel })).toBeChecked();
    expect(screen.getByLabelText(headerLabel)).toHaveValue(restricted.upstream_session_header);
    expect(screen.getByLabelText(uaLabel)).toHaveValue("Partner/1.0 (Linux)");
    await user.type(name, "Copy");
    await user.click(screen.getByRole("button", { name: "Save channel" }));
    await waitFor(() =>
      expect(submitted).toEqual({
        name: "Copy",
        group_id: restricted.group_id,
        access_id: restricted.access_id,
        credential_id: restricted.credential_id,
        enabled: true,
        allow_extra_credits: false,
        allowed_clients: ["pi", "other"],
        lock_session: true,
        upstream_session_header: "X-Example-Session",
        filter_client_metadata: true,
        upstream_user_agent: "Partner/1.0 (Linux)",
      }),
    );
  });

  it("restores all workspace policy fields when discarding edits to switch tabs", async () => {
    server.use(
      http.get(`${path}/:id/workspace`, () =>
        HttpResponse.json({
          channel: restricted,
          channel_etag: `"${restricted.updated_at}"`,
          capabilities: [],
        }),
      ),
    );
    const user = userEvent.setup();
    renderAt("/admin/routing/channels");
    await user.click(await screen.findByRole("button", { name: `Edit ${restricted.name}` }));
    await user.click(await screen.findByRole("button", { name: "Unrestricted" }));
    await user.click(screen.getByRole("switch", { name: lockLabel }));
    await user.click(screen.getByRole("switch", { name: filterLabel }));
    await user.clear(screen.getByLabelText(headerLabel));
    await user.clear(screen.getByLabelText(uaLabel));
    await user.click(screen.getByRole("tab", { name: "Channel capabilities" }));
    await user.click(await screen.findByRole("button", { name: "Discard changes" }));
    await user.click(screen.getByRole("tab", { name: "Channel settings" }));
    expect(await screen.findByRole("checkbox", { name: "Pi" })).toBeChecked();
    expect(screen.getByRole("checkbox", { name: "Other" })).toBeChecked();
    expect(screen.getByRole("switch", { name: lockLabel })).toBeChecked();
    expect(screen.getByRole("switch", { name: filterLabel })).toBeChecked();
    expect(screen.getByLabelText(headerLabel)).toHaveValue(restricted.upstream_session_header);
    expect(screen.getByLabelText(uaLabel)).toHaveValue("Partner/1.0 (Linux)");
  });

  it("locks edits through PUT and the following GET, then saves with the refreshed ETag", async () => {
    const user = userEvent.setup();
    renderAt(detailPath);
    const header = await screen.findByLabelText(headerLabel);
    const save = screen.getByRole("button", { name: "Save channel" });
    const writes: unknown[] = [];
    let releasePut!: () => void;
    let releaseGet!: () => void;
    const put = new Promise<void>((resolve) => (releasePut = resolve));
    const get = new Promise<void>((resolve) => (releaseGet = resolve));
    let reads = 0;
    const updated_at = "2026-02-03T00:00:01Z";
    server.use(
      http.put(`${path}/:id`, async ({ request }) => {
        writes.push({ etag: request.headers.get("If-Match"), body: await request.json() });
        await put;
        return HttpResponse.json({ id: LOGICAL_CHANNEL.id });
      }),
      http.get(`${path}/:id`, async () => {
        reads++;
        await get;
        return HttpResponse.json(
          {
            ...LOGICAL_CHANNEL,
            updated_at,
            upstream_session_header: "X-One",
            filter_client_metadata: true,
          },
          { headers: { ETag: `"${updated_at}"` } },
        );
      }),
    );

    const filter = screen.getByRole("switch", { name: filterLabel });
    await user.click(filter);
    await user.type(header, "X-One");
    await user.click(save);
    await waitFor(() => expect(writes).toHaveLength(1));
    await user.click(filter);
    expect.soft(filter).toBeChecked();
    expect.soft(header).toBeDisabled();
    expect(save).toBeDisabled();
    releasePut();
    await waitFor(() => expect(reads).toBe(1));
    await user.click(filter);
    expect.soft(filter).toBeChecked();
    expect.soft(header).toBeDisabled();
    expect.soft(save).toBeDisabled();
    releaseGet();
    await waitFor(() => expect(save).toBeEnabled());
    expect(filter).toBeChecked();
    await user.click(filter);
    expect(header).toHaveValue("X-One");
    await user.clear(header);
    await user.type(header, "X-Two");
    serveChannel({
      ...LOGICAL_CHANNEL,
      updated_at: "2026-02-03T00:00:02Z",
      upstream_session_header: "X-Two",
    });
    await user.click(save);
    await waitFor(() => expect(writes).toHaveLength(2));
    expect(writes).toMatchObject([
      {
        etag: `"${LOGICAL_CHANNEL.updated_at}"`,
        body: { upstream_session_header: "X-One", filter_client_metadata: true },
      },
      {
        etag: `"${updated_at}"`,
        body: { upstream_session_header: "X-Two", filter_client_metadata: false },
      },
    ]);
    await waitFor(() => expect(save).toBeEnabled());
    expect(header).toHaveValue("X-Two");
  });

  it("requires a successful workspace reload after the post-save GET fails", async () => {
    const user = userEvent.setup();
    renderAt("/admin/routing/channels");
    await user.click(await screen.findByRole("button", { name: `Edit ${LOGICAL_CHANNEL.name}` }));
    const header = await screen.findByLabelText(headerLabel);
    const save = screen.getByRole("button", { name: "Save channel" });
    const versions: (string | null)[] = [];
    server.use(
      http.put(`${path}/:id`, ({ request }) => {
        versions.push(request.headers.get("If-Match"));
        return HttpResponse.json({ id: LOGICAL_CHANNEL.id });
      }),
      http.get(`${path}/:id/workspace`, () => new HttpResponse(null, { status: 503 }), {
        once: true,
      }),
    );
    await user.type(header, "X-One");
    await user.click(save);
    const reload = await screen.findByRole("button", { name: "Reload latest" });
    expect(header).toHaveValue("X-One");
    expect(save).toBeDisabled();
    const updated_at = "2026-02-03T00:00:01Z";
    server.use(
      http.get(`${path}/:id/workspace`, () =>
        HttpResponse.json({
          channel: { ...LOGICAL_CHANNEL, updated_at, upstream_session_header: "X-One" },
          channel_etag: `"${updated_at}"`,
          capabilities: [],
        }),
      ),
    );
    await user.click(reload);
    await waitFor(() => expect(save).toBeEnabled());
    await user.clear(header);
    await user.type(header, "X-Two");
    await user.click(save);
    await waitFor(() =>
      expect(versions).toEqual([`"${LOGICAL_CHANNEL.updated_at}"`, `"${updated_at}"`]),
    );
  });

  it("preserves edits on conflict and reloads the latest policy and ETag before replacing", async () => {
    const user = userEvent.setup();
    server.use(
      http.put(`${path}/:id`, () => HttpResponse.json({ error: "conflict" }, { status: 409 })),
    );
    renderAt(detailPath);
    const header = await screen.findByLabelText(headerLabel);
    await user.type(header, "Draft");
    const ua = screen.getByLabelText(uaLabel);
    await user.type(ua, "Draft/1");
    const save = screen.getByRole("button", { name: "Save channel" });
    await user.click(save);
    const reload = await screen.findByRole("button", { name: "Reload latest" });
    expect(header).toHaveValue("Draft");
    expect(ua).toHaveValue("Draft/1");
    const filter = screen.getByRole("switch", { name: filterLabel });
    expect(filter).not.toBeChecked();
    expect(save).toBeDisabled();
    const updated_at = "2026-02-03T00:00:00Z";
    serveChannel({ ...restricted, updated_at });
    await user.click(reload);
    await waitFor(() => expect(header).toHaveValue(restricted.upstream_session_header));
    expect(ua).toHaveValue("Partner/1.0 (Linux)");
    await user.clear(ua);
    expect(filter).toBeChecked();
    await user.click(screen.getByRole("checkbox", { name: "Pi" }));
    const lock = screen.getByRole("switch", { name: lockLabel });
    expect(lock).toBeChecked();
    await user.click(lock);
    expect(lock).toHaveAccessibleDescription(/binds incoming sessions to this channel/);
    await user.clear(header);
    let written: unknown;
    server.use(
      http.put(`${path}/:id`, async ({ request }) => {
        written = { etag: request.headers.get("If-Match"), body: await request.json() };
        return HttpResponse.json({ id: restricted.id });
      }),
    );
    await user.click(save);
    await waitFor(() =>
      expect(written).toMatchObject({
        etag: `"${updated_at}"`,
        body: {
          allowed_clients: ["other"],
          lock_session: false,
          upstream_session_header: null,
          filter_client_metadata: true,
          upstream_user_agent: "",
        },
      }),
    );
  });

  it("binds a provider-managed OAuth credential to a matching provider access", async () => {
    let submitted: LogicalChannelInput | undefined;
    const oauthCredential = {
      ...UPSTREAM_CREDENTIAL,
      id: "753133de-c7ce-4a57-939a-3aeeffbd5944",
      name: "External OAuth credential",
      provider_kind: "codex",
      kind: "oauth",
      provider_managed: true,
    };
    server.use(
      http.get("/console/v1/routing/accesses", () =>
        HttpResponse.json([{ ...UPSTREAM_ACCESS, provider_kind: "codex" }]),
      ),
      http.get("/console/v1/routing/upstream-credentials", () =>
        HttpResponse.json([UPSTREAM_CREDENTIAL, oauthCredential]),
      ),
      http.get("/console/v1/routing/logical-channels/:id", () =>
        HttpResponse.json(
          { ...LOGICAL_CHANNEL, credential_id: null },
          { headers: { ETag: `"${LOGICAL_CHANNEL.updated_at}"` } },
        ),
      ),
      http.put("/console/v1/routing/logical-channels/:id", async ({ request }) => {
        submitted = (await request.json()) as LogicalChannelInput;
        return HttpResponse.json({ id: LOGICAL_CHANNEL.id });
      }),
    );
    const user = userEvent.setup();
    renderAt(`/admin/routing/logical-channels/${LOGICAL_CHANNEL.id}`);
    await user.click(await screen.findByRole("combobox", { name: "Credential" }));
    await user.click(await screen.findByRole("option", { name: oauthCredential.name }));
    const ua = await screen.findByLabelText(uaLabel);
    expect(ua).toBeDisabled();
    expect(ua).toHaveAccessibleDescription(/User-Agent configured in Codex identity/);
    await user.click(screen.getByRole("switch", { name: filterLabel }));
    await user.click(screen.getByRole("button", { name: "Save channel" }));
    await waitFor(() => expect(submitted?.credential_id).toBe(oauthCredential.id));
    expect(submitted?.filter_client_metadata).toBe(true);
    expect(submitted?.upstream_user_agent).toBe("");
  });
});

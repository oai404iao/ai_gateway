import { act, cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { Link, Route, Routes } from "react-router";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { ProxyDetailPage } from "@/features/admin/network/proxy-detail-page";
import {
  API_KEY_POLICY,
  CONFIG_TEMPLATE_DETAIL,
  CONTROL_PLANE_USER,
  PROXY,
  PROXY_TEST_RESULT,
} from "@/test/fixtures";
import { seedAuthenticatedSession, server } from "@/test/msw";
import { renderConsoleApp, renderConsolePage } from "@/test/render";

beforeEach(seedAuthenticatedSession);
afterEach(cleanup);

async function reload(user: ReturnType<typeof userEvent.setup>, action = "Discard changes") {
  await user.click(await screen.findByRole("button", { name: "Reload latest" }));
  await user.click(
    within(await screen.findByRole("alertdialog")).getByRole("button", { name: action }),
  );
}

describe("Admin detail drafts", () => {
  it.each([
    {
      resource: "proxy",
      path: `network/proxies/${PROXY.id}`,
      record: PROXY,
      fields: { proxy_url: PROXY.proxy_url, no_proxy_hosts: PROXY.no_proxy_hosts },
    },
    {
      resource: "template",
      path: `transforms/templates/${CONFIG_TEMPLATE_DETAIL.id}`,
      record: CONFIG_TEMPLATE_DETAIL,
      fields: {
        description: CONFIG_TEMPLATE_DETAIL.description,
        document: CONFIG_TEMPLATE_DETAIL.document,
      },
    },
    {
      resource: "policy",
      path: `api-key-policies/${API_KEY_POLICY.id}`,
      record: API_KEY_POLICY,
      fields: { allowed_group_ids: API_KEY_POLICY.allowed_group_ids, allowed_channel_ids: [] },
    },
  ])(
    "saves the $resource draft with its original ETag until a confirmed reload",
    async ({ resource, path, record, fields }) => {
      const endpoint = `/console/v1/${path}`;
      let version = 1;
      const writes: { etag: string | null; body: unknown }[] = [];
      server.use(
        http.get(endpoint, () =>
          HttpResponse.json(
            version === 1 ? record : { ...record, name: `Server ${version}`, enabled: false },
            { headers: { ETag: `"v${version}"` } },
          ),
        ),
        http.put(endpoint, async ({ request }) => {
          writes.push({ etag: request.headers.get("If-Match"), body: await request.json() });
          if (writes.length === 1) return HttpResponse.json({ error: "conflict" }, { status: 409 });
          version++;
          return HttpResponse.json({ id: record.id, correlation_id: record.id });
        }),
      );
      const user = userEvent.setup();
      renderConsoleApp(`/admin/${path}`);
      const name = await screen.findByDisplayValue(record.name);
      const save = screen.getByRole("button", { name: `Save ${resource}` });
      fireEvent.change(name, { target: { value: "Local edit" } });
      version = 2;
      window.dispatchEvent(new Event("visibilitychange"));
      await screen.findByText("Disabled");
      await user.click(save);
      await waitFor(() => expect(writes).toHaveLength(1));
      expect(writes[0]).toEqual({
        etag: '"v1"',
        body: { ...fields, name: "Local edit", enabled: true },
      });
      expect(await screen.findByText("This record was updated elsewhere")).toBeVisible();
      expect(save).toBeDisabled();
      expect(name).toHaveValue("Local edit");

      version = 3;
      await reload(user);
      await waitFor(() => expect(name).toHaveValue("Server 3"));
      fireEvent.change(name, { target: { value: "Reviewed" } });
      await user.click(save);
      await waitFor(() => expect(name).toHaveValue("Server 4"));
      expect(writes[1]).toEqual({
        etag: '"v3"',
        body: { ...fields, name: "Reviewed", enabled: false },
      });
      fireEvent.change(name, { target: { value: "Next edit" } });
      await user.click(save);
      await waitFor(() => expect(writes).toHaveLength(3));
      expect(writes[2]).toEqual({
        etag: '"v4"',
        body: { ...fields, name: "Next edit", enabled: false },
      });
    },
  );

  it("discards unfinished visual rules on reload but preserves them on background refresh", async () => {
    const endpoint = `/console/v1/transforms/templates/${CONFIG_TEMPLATE_DETAIL.id}`;
    let version = 1;
    const writes: { etag: string | null; body: unknown }[] = [];
    server.use(
      http.get(endpoint, () =>
        HttpResponse.json(
          { ...CONFIG_TEMPLATE_DETAIL, name: `Template ${version}` },
          { headers: { ETag: `"v${version}"` } },
        ),
      ),
      http.put(endpoint, async ({ request }) => {
        writes.push({ etag: request.headers.get("If-Match"), body: await request.json() });
        return HttpResponse.json({ error: "conflict" }, { status: 409 });
      }),
    );
    const user = userEvent.setup();
    const startRule = async (value: string) => {
      await user.click(screen.getByRole("button", { name: "Add request body rule" }));
      fireEvent.change(screen.getByLabelText("Value (JSON)"), {
        target: { value: JSON.stringify(value) },
      });
    };
    renderConsoleApp(`/admin/transforms/templates/${CONFIG_TEMPLATE_DETAIL.id}`);
    const name = await screen.findByDisplayValue("Template 1");
    const save = screen.getByRole("button", { name: "Save template" });
    fireEvent.change(name, { target: { value: "Local" } });
    await user.click(save);
    await screen.findByText("This record was updated elsewhere");
    await startRule("discarded");
    version = 2;
    await reload(user);
    await screen.findByDisplayValue("Template 2");
    expect(screen.queryByLabelText("JSON pointer")).not.toBeInTheDocument();

    await startRule("kept");
    server.use(http.get(endpoint, () => new HttpResponse(null, { status: 503 }), { once: true }));
    window.dispatchEvent(new Event("visibilitychange"));
    await screen.findByText("Request failed");
    expect(screen.getByLabelText("Value (JSON)")).toHaveValue('"kept"');
    version = 3;
    window.dispatchEvent(new Event("visibilitychange"));
    await screen.findByText("Template 3");
    expect(name).toHaveValue("Template 2");
    fireEvent.change(screen.getByLabelText("JSON pointer"), { target: { value: "/messages" } });
    await user.click(save);
    await waitFor(() =>
      expect(writes[1]).toMatchObject({
        etag: '"v2"',
        body: { document: { request_json: [{ op: "add", path: "/messages", value: "kept" }] } },
      }),
    );
  });

  it.each(["reload", "edit"])("ignores a late proxy test after %s", async (action) => {
    const endpoint = `/console/v1/network/proxies/${PROXY.id}`;
    const nextUrl = "http://proxy2.example:1080";
    let release!: () => void;
    const pending = new Promise<void>((resolve) => {
      release = resolve;
    });
    server.use(
      http.get(endpoint, () => HttpResponse.json(PROXY, { headers: { ETag: '"v1"' } }), {
        once: true,
      }),
      http.get(endpoint, () =>
        HttpResponse.json({ ...PROXY, proxy_url: nextUrl }, { headers: { ETag: '"v2"' } }),
      ),
      http.put(endpoint, () => HttpResponse.json({ error: "conflict" }, { status: 409 })),
      http.post("/console/v1/network/proxies/test", async () => {
        await pending;
        return action === "reload"
          ? HttpResponse.json(PROXY_TEST_RESULT)
          : HttpResponse.json({ error: "proxy_test_timeout" }, { status: 504 });
      }),
    );
    const user = userEvent.setup();
    renderConsoleApp(`/admin/network/proxies/${PROXY.id}`);
    const url = await screen.findByDisplayValue(PROXY.proxy_url);
    if (action === "reload") {
      fireEvent.change(screen.getByLabelText("Name"), { target: { value: "Local" } });
      await user.click(screen.getByRole("button", { name: "Save proxy" }));
      await screen.findByText("This record was updated elsewhere");
    }
    const test = screen.getByRole("button", { name: "Test proxy" });
    await user.click(test);
    await waitFor(() => expect(test).toBeDisabled());
    if (action === "reload") await reload(user);
    else fireEvent.change(url, { target: { value: nextUrl } });
    await screen.findByDisplayValue(nextUrl);
    await act(async () => release());
    await waitFor(() => expect(test).toBeEnabled());
    expect(screen.queryByText(PROXY_TEST_RESULT.ip)).not.toBeInTheDocument();
    expect(screen.queryByText("Proxy test succeeded")).not.toBeInTheDocument();
    expect(screen.queryByText("The proxy test timed out.")).not.toBeInTheDocument();
  });

  it("drops the previous draft and version when switching proxies after a confirmed discard", async () => {
    const other = { ...PROXY, id: "00000000-0000-0000-0000-000000000099", name: "Other proxy" };
    const writes: { etag: string | null; body: unknown }[] = [];
    server.use(
      http.get(`/console/v1/network/proxies/${other.id}`, () =>
        HttpResponse.json(other, { headers: { ETag: '"other"' } }),
      ),
      http.put(`/console/v1/network/proxies/${other.id}`, async ({ request }) => {
        writes.push({ etag: request.headers.get("If-Match"), body: await request.json() });
        return HttpResponse.json({ id: other.id, correlation_id: other.id });
      }),
    );
    const user = userEvent.setup();
    renderConsolePage(
      `/admin/network/proxies/${PROXY.id}`,
      <>
        <Link to={`/admin/network/proxies/${other.id}`}>Next proxy</Link>
        <Routes>
          <Route path="/admin/network/proxies/:id" element={<ProxyDetailPage />} />
        </Routes>
      </>,
    );
    fireEvent.change(await screen.findByLabelText("Password"), { target: { value: "draft-only" } });
    await user.click(screen.getByRole("link", { name: "Next proxy" }));
    await user.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", {
        name: "Discard changes",
      }),
    );
    await screen.findByDisplayValue(other.name);
    expect(screen.getByLabelText("Password")).toHaveValue("");
    await user.click(screen.getByRole("button", { name: "Save proxy" }));
    await waitFor(() =>
      expect(writes).toEqual([
        {
          etag: '"other"',
          body: {
            name: other.name,
            proxy_url: other.proxy_url,
            no_proxy_hosts: other.no_proxy_hosts,
            enabled: true,
          },
        },
      ]),
    );
  });

  it("blocks another save if the post-save version could not be loaded", async () => {
    const endpoint = `/console/v1/network/proxies/${PROXY.id}`;
    const writes: (string | null)[] = [];
    let unavailable = false;
    server.use(
      http.get(endpoint, () => {
        if (unavailable) return new HttpResponse(null, { status: 503 });
        return HttpResponse.json(writes.length ? { ...PROXY, name: "Reloaded" } : PROXY, {
          headers: { ETag: writes.length ? '"v2"' : '"v1"' },
        });
      }),
      http.put(endpoint, ({ request }) => {
        writes.push(request.headers.get("If-Match"));
        unavailable = writes.length === 1;
        return HttpResponse.json({ id: PROXY.id, correlation_id: PROXY.id });
      }),
    );
    const user = userEvent.setup();
    renderConsoleApp(`/admin/network/proxies/${PROXY.id}`);
    const name = await screen.findByDisplayValue(PROXY.name);
    fireEvent.change(name, { target: { value: "Saved" } });
    const save = screen.getByRole("button", { name: "Save proxy" });
    await user.click(save);
    await screen.findByText("Reload required");
    expect(screen.getByLabelText("Name")).toHaveValue("Saved");
    expect(save).toBeDisabled();
    unavailable = false;
    await user.click(screen.getByRole("button", { name: "Reload latest" }));
    await screen.findByDisplayValue("Reloaded");
    await user.click(screen.getByRole("button", { name: "Save proxy" }));
    await waitFor(() => expect(writes).toEqual(['"v1"', '"v2"']));
  });

  it("keeps an edited balance and its ETag through a refetch, cancellation and failed reload", async () => {
    const endpoint = `/console/v1/users/${CONTROL_PLANE_USER.id}`;
    const writes: { etag: string | null; body: unknown }[] = [];
    let version = 1;
    let unavailable = false;
    server.use(
      http.get(endpoint, () => {
        if (unavailable) return new HttpResponse(null, { status: 503 });
        return HttpResponse.json(
          { ...CONTROL_PLANE_USER, balance_amount: `${version}0.00` },
          { headers: { ETag: `"v${version}"` } },
        );
      }),
      http.patch(endpoint, async ({ request }) => {
        writes.push({ etag: request.headers.get("If-Match"), body: await request.json() });
        if (writes.length === 1) return HttpResponse.json({ error: "conflict" }, { status: 412 });
        version++;
        return HttpResponse.json({
          id: CONTROL_PLANE_USER.id,
          correlation_id: CONTROL_PLANE_USER.id,
        });
      }),
    );
    const user = userEvent.setup();
    renderConsoleApp(`/admin/users/${CONTROL_PLANE_USER.id}`);
    const balance = await screen.findByDisplayValue("10");
    const save = screen.getByRole("button", { name: "Update balance" });
    fireEvent.change(screen.getByLabelText("Display name"), { target: { value: "Another draft" } });
    await user.clear(balance);
    await user.type(balance, "15");
    version = 2;
    window.dispatchEvent(new Event("visibilitychange"));
    await screen.findByText("20 USD");
    await user.click(save);
    await waitFor(() => expect(writes).toHaveLength(1));
    expect(writes[0]).toEqual({ etag: '"v1"', body: { balance_amount: "15" } });
    expect(save).toBeDisabled();
    await reload(user, "Cancel");
    expect(balance).toHaveValue("15");
    unavailable = true;
    await reload(user);
    expect(
      await screen.findByText("The latest version could not be loaded. Your draft has been kept."),
    ).toBeVisible();
    expect(balance).toHaveValue("15");
    expect(save).toBeDisabled();

    version = 3;
    unavailable = false;
    await reload(user);
    await waitFor(() => expect(balance).toHaveValue("30"));
    expect(screen.getByLabelText("Display name")).toHaveValue("Another draft");
    await user.clear(balance);
    await user.type(balance, "35");
    await user.click(save);
    await waitFor(() => expect(balance).toHaveValue("40"));
    expect(writes[1]).toEqual({ etag: '"v3"', body: { balance_amount: "35" } });
  });
});

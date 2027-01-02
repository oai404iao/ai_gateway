import { afterEach, describe, expect, it, vi } from "vitest";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { seedAuthenticatedSession, seedUserSession, server } from "@/test/msw";
import { formatDateTime } from "@/lib/dates";
import { renderConsoleApp } from "@/test/render";
import {
  CHANNEL,
  CHANNEL_GROUP,
  ROUTING_GROUP,
  LOGICAL_CHANNEL,
  COST_STATISTICS_REPORT,
  OWN_API_KEY,
  MODEL,
} from "@/test/fixtures";

function renderApp(path = "/statistics") {
  return renderConsoleApp(path);
}

describe("StatisticsPage", () => {
  afterEach(() => {
    vi.useRealTimers();
  });
  it("opens the personal overview at the Console root", async () => {
    seedAuthenticatedSession();
    renderApp("/");

    expect(
      await screen.findByRole("heading", { name: "Gateway overview" }, { timeout: 5_000 }),
    ).toBeInTheDocument();
    expect(window.location.pathname).toBe("/");
    expect(await screen.findByRole("tab", { name: "Model distribution" })).toBeInTheDocument();
  });

  it("keeps administrator personal analytics owner-scoped and exposes system analytics", async () => {
    seedAuthenticatedSession();
    const ownQueries: URLSearchParams[] = [];
    let systemCostRequests = 0;
    server.use(
      http.get("/console/v1/statistics/costs", ({ request }) => {
        ownQueries.push(new URL(request.url).searchParams);
        return HttpResponse.json({
          ...COST_STATISTICS_REPORT,
          channels: [],
        });
      }),
      http.get("/console/v1/system/statistics/costs", () => {
        systemCostRequests += 1;
        return HttpResponse.json(COST_STATISTICS_REPORT);
      }),
    );
    const user = userEvent.setup();
    renderApp();

    await user.click(await screen.findByRole("tab", { name: "Personal usage" }));
    expect(await screen.findByText("Request activity", {}, { timeout: 5_000 })).toBeInTheDocument();
    expect(screen.getByText("43")).toBeInTheDocument();
    expect(screen.getByText("11 / 365")).toBeInTheDocument();
    expect(screen.getByText("5 days")).toBeInTheDocument();
    expect(screen.getByText("6 days")).toBeInTheDocument();
    expect(
      screen.getByLabelText(
        `8 requests on Jul 25, 2026 UTC · ${formatDateTime("2026-07-25T00:00:00Z")} – ${formatDateTime("2026-07-26T00:00:00Z")} · ${Intl.DateTimeFormat().resolvedOptions().timeZone}`,
      ),
    ).toBeInTheDocument();
    expect(
      within(screen.getByRole("navigation", { name: "Switch workspace" })).getByRole("link", {
        name: "Admin",
      }),
    ).toHaveAttribute("href", "/admin/models");
    expect(screen.queryByRole("tab", { name: "System load" })).not.toBeInTheDocument();

    await user.click(screen.getByRole("tab", { name: "Cost statistics" }));

    expect(
      await screen.findByRole("button", { name: /^Total cost/ }, { timeout: 5_000 }),
    ).toHaveAttribute("aria-pressed", "true");
    const dayLegend = `UTC days · Times in ${Intl.DateTimeFormat().resolvedOptions().timeZone}`;
    expect(screen.getByText("Model trends").parentElement).toHaveTextContent(dayLegend);
    expect(screen.getByRole("combobox", { name: "API key" })).not.toBeVisible();
    await user.click(screen.getByText("Filters", { selector: "summary" }));
    const keyFilter = screen.getByRole("combobox", { name: "API key" });
    await user.click(keyFilter);
    await user.click(await screen.findByRole("option", { name: OWN_API_KEY.name }));
    await user.click(screen.getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(ownQueries.at(-1)?.get("api_key_id")).toBe(OWN_API_KEY.id));
    const modelLink = screen.getByRole("link", {
      name: `Related requests for ${MODEL.source_model_id} · Chat Completions`,
    });
    const modelUrl = new URL((modelLink as HTMLAnchorElement).href);
    expect(modelUrl.pathname).toBe("/usage/request-logs");
    expect(Object.fromEntries(modelUrl.searchParams)).toMatchObject({
      model: MODEL.source_model_id,
      api_format: "open_ai_chat_completions",
      api_key_id: OWN_API_KEY.id,
      started_after: ownQueries.at(-1)?.get("started_after"),
    });
    expect(screen.queryByRole("combobox", { name: "Channel" })).not.toBeInTheDocument();
    expect(screen.queryByText("Channel details")).not.toBeInTheDocument();
    expect(ownQueries.length).toBeGreaterThan(0);
    expect(ownQueries.every((query) => !query.has("user_id"))).toBe(true);
    expect(ownQueries.every((query) => !query.has("channel_id"))).toBe(true);
    expect(systemCostRequests).toBe(0);

    await user.click(
      within(screen.getByRole("navigation", { name: "Switch workspace" })).getByRole("link", {
        name: "Admin",
      }),
    );
    const managementNav = await screen.findByRole("navigation", {
      name: "Management navigation",
    });
    expect(within(managementNav).getByRole("link", { name: "System load" })).toHaveAttribute(
      "href",
      "/admin/system-load",
    );
    await user.click(within(managementNav).getByRole("link", { name: "Cost statistics" }));

    expect(window.location.pathname).toBe("/admin/cost-statistics");
    expect(await screen.findByRole("heading", { name: "Cost statistics" })).toBeInTheDocument();
    expect((await screen.findAllByText(MODEL.source_model_id)).length).toBeGreaterThan(0);
    expect((await screen.findAllByText("97.5%")).length).toBeGreaterThan(0);

    expect(screen.getAllByText("1,912.06 USD").length).toBeGreaterThan(0);
    expect(screen.getByText("Model cost breakdown")).toBeInTheDocument();
    expect(screen.getByText("Channel details")).toBeInTheDocument();
    expect(screen.getByText(dayLegend)).toBeVisible();
    expect(screen.getByRole("combobox", { name: "Channel" })).not.toBeVisible();
    await user.click(screen.getByText("Filters", { selector: "summary" }));
    expect(screen.getByRole("combobox", { name: "Channel" })).toBeVisible();
    expect(screen.getAllByText(CHANNEL.name).length).toBeGreaterThan(0);
    expect(screen.getByText("Cache rate", { selector: "dt" }).nextElementSibling).toHaveTextContent(
      "40%",
    );
    expect(screen.getAllByRole("columnheader", { name: "Input tokens" }).length).toBeGreaterThan(0);
    expect(
      screen.getAllByRole("columnheader", { name: "Cache hit tokens" }).length,
    ).toBeGreaterThan(0);
    expect(screen.getAllByRole("columnheader", { name: "Cache rate" }).length).toBeGreaterThan(0);
    expect(
      screen.getAllByRole("columnheader", { name: "Cache write tokens" }).length,
    ).toBeGreaterThan(0);
    expect(screen.getAllByRole("columnheader", { name: "Output tokens" }).length).toBeGreaterThan(
      0,
    );
    expect(screen.getAllByText("210M").length).toBeGreaterThan(0);
    expect(screen.getAllByText("84M").length).toBeGreaterThan(0);
    expect(screen.getAllByText("12M").length).toBeGreaterThan(0);
    expect(screen.getAllByText("53M").length).toBeGreaterThan(0);
    expect(screen.getAllByText("40%").length).toBeGreaterThan(0);
    expect(systemCostRequests).toBeGreaterThan(0);

    await user.click(screen.getByRole("link", { name: "System load" }));

    expect(window.location.pathname).toBe("/admin/system-load");
    expect(await screen.findByRole("heading", { name: "System load" })).toBeInTheDocument();
    expect(await screen.findByText("Host CPU")).toBeInTheDocument();
    expect(screen.getByText("42.5%")).toBeInTheDocument();
    expect(screen.getByText("Bounded queues")).toBeInTheDocument();
    expect(screen.getByText("Automatic disable")).toBeInTheDocument();
    expect(screen.getByText("19,742")).toBeInTheDocument();
    expect(screen.getByText("Responses WebSocket pool")).toBeInTheDocument();
    expect(screen.getByText("900 / 100")).toBeInTheDocument();
  });

  it("keeps regular-user statistics scoped to their own costs", async () => {
    seedUserSession();
    const user = userEvent.setup();
    let adminUserRequests = 0;
    let adminKeyRequests = 0;
    server.use(
      http.get("/console/v1/users", () => {
        adminUserRequests += 1;
        return new HttpResponse(null, { status: 403 });
      }),
      http.get("/console/v1/api-keys", () => {
        adminKeyRequests += 1;
        return new HttpResponse(null, { status: 403 });
      }),
    );
    renderApp();

    await user.click(await screen.findByRole("tab", { name: "Personal usage" }));
    expect(await screen.findByText("Request activity", {}, { timeout: 5_000 })).toBeInTheDocument();
    const consoleNav = screen.getByRole("navigation", { name: "Console navigation" });
    expect(within(consoleNav).getByRole("link", { name: "Usage" })).toHaveAttribute(
      "href",
      "/statistics",
    );
    expect(within(consoleNav).getByRole("link", { name: "Channel group status" })).toHaveAttribute(
      "href",
      "/channel-group-status",
    );
    expect(within(consoleNav).getByRole("link", { name: "Subscription quotas" })).toHaveAttribute(
      "href",
      "/quotas",
    );
    expect(within(consoleNav).getByRole("link", { name: "Spend leaderboard" })).toHaveAttribute(
      "href",
      "/leaderboard",
    );
    expect(screen.queryByRole("navigation", { name: "Switch workspace" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Admin" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Model configuration" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "System load" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Cost statistics" })).not.toBeInTheDocument();
    expect(screen.queryByRole("tab", { name: "System load" })).not.toBeInTheDocument();

    await user.click(screen.getByRole("tab", { name: "Cost statistics" }));

    expect(
      await screen.findByRole("button", { name: /^Total cost/ }, { timeout: 5_000 }),
    ).toBeVisible();
    await user.click(screen.getByText("Filters", { selector: "summary" }));
    expect(screen.queryByRole("combobox", { name: "Channel" })).not.toBeInTheDocument();
    expect(screen.queryByText("Channel details")).not.toBeInTheDocument();

    expect(screen.getByRole("combobox", { name: "API key" })).toBeVisible();
    expect(screen.queryByText("All users")).not.toBeInTheDocument();
    expect(adminUserRequests).toBe(0);
    expect(adminKeyRequests).toBe(0);
  });

  it("shows public channel-group status on its own page", async () => {
    seedUserSession();
    renderApp("/channel-group-status");

    expect(
      await screen.findByRole("heading", { name: "Channel group status" }),
    ).toBeInTheDocument();
    expect(await screen.findByText("Model overview")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Spend leaderboard" })).toHaveAttribute(
      "href",
      "/leaderboard",
    );
    expect(await screen.findByText(CHANNEL_GROUP.name)).toBeInTheDocument();
    expect(screen.queryByText("Total cost")).not.toBeInTheDocument();
  });

  it("edits local seconds without shifting the untouched boundary of a linked report", async () => {
    seedUserSession();
    const queries: URLSearchParams[] = [];
    server.use(
      http.get("/console/v1/statistics/costs", ({ request }) => {
        queries.push(new URL(request.url).searchParams);
        return HttpResponse.json({ ...COST_STATISTICS_REPORT, channels: [] });
      }),
    );
    const user = userEvent.setup();
    const start = "2026-11-01T09:30:12.345Z";
    const end = new Date(2026, 10, 2, 12, 0, 0);
    renderApp(`/statistics?started_after=${start}&started_before=${end.toISOString()}`);
    await user.click(await screen.findByText("Filters", { selector: "summary" }));
    const time = screen.getByRole("textbox", { name: "To (HH:mm:ss)" });
    expect(time).toHaveValue("12:00:00");
    await user.clear(time);
    await user.type(time, "17:45:39");
    await user.click(screen.getByRole("button", { name: "Apply" }));
    await waitFor(() =>
      expect(queries.at(-1)?.get("started_before")).toBe(
        new Date(2026, 10, 2, 17, 45, 39).toISOString(),
      ),
    );
    expect(queries.at(-1)?.get("started_after")).toBe(start);
  });

  it("defaults to today and applies week and month ranges with useful granularities", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date("2026-07-15T12:00:00Z"));
    seedAuthenticatedSession();
    const queries: URLSearchParams[] = [];
    server.use(
      http.get("/console/v1/system/statistics/costs", ({ request }) => {
        queries.push(new URL(request.url).searchParams);
        return HttpResponse.json(COST_STATISTICS_REPORT);
      }),
    );
    const user = userEvent.setup();
    renderApp("/admin/cost-statistics");

    await waitFor(() => {
      expect(queries.length).toBeGreaterThan(0);
      expect(queries.at(-1)?.get("granularity")).toBe("hour");
    });
    expect(screen.getByRole("button", { name: "Today" })).toHaveAttribute("aria-pressed", "true");

    await user.click(screen.getByText("Filters", { selector: "summary" }));
    const apply = screen.getByRole("button", { name: "Apply" });
    const initialQueryCount = queries.length;
    await user.click(apply);
    await waitFor(() => expect(queries).toHaveLength(initialQueryCount + 1));
    await waitFor(() => expect(apply).toBeEnabled());
    await user.click(apply);
    await waitFor(() => expect(queries).toHaveLength(initialQueryCount + 2));

    const channelSelect = screen.getByRole("combobox", { name: "Channel" });
    await user.click(channelSelect);
    await user.click(
      await screen.findByRole("option", {
        name: `${ROUTING_GROUP.name} · ${LOGICAL_CHANNEL.name}`,
      }),
    );
    await user.click(screen.getByRole("button", { name: "Apply" }));
    await waitFor(() => {
      expect(queries.at(-1)?.get("channel_id")).toBe(LOGICAL_CHANNEL.id);
    });
    expect(screen.getByText("Applied filters: Channel")).toBeVisible();

    const todayStart = new Date(queries.at(-1)?.get("started_after") ?? "");
    const todayEnd = new Date(queries.at(-1)?.get("started_before") ?? "");
    expect(todayStart.getHours()).toBe(0);
    expect(todayStart.getMinutes()).toBe(0);
    expect(todayStart.toDateString()).toBe(todayEnd.toDateString());

    await user.click(screen.getByRole("button", { name: "This week" }));
    await waitFor(() => {
      expect(queries.at(-1)?.get("granularity")).toBe("day");
      expect(queries.at(-1)?.get("channel_id")).toBe(LOGICAL_CHANNEL.id);
      const startedAt = new Date(queries.at(-1)?.get("started_after") ?? "");
      expect(startedAt.getDay()).toBe(1);
      expect(startedAt.getHours()).toBe(0);
    });

    await user.click(screen.getByRole("button", { name: "This month" }));
    await waitFor(() => {
      const startedAt = new Date(queries.at(-1)?.get("started_after") ?? "");
      expect(startedAt.getDate()).toBe(1);
      expect(startedAt.getHours()).toBe(0);
    });
  });

  it("requires explicitly removing an obsolete credential filter before fetching costs", async () => {
    seedAuthenticatedSession();
    const user = userEvent.setup();
    const credentialId = "00000000-0000-0000-0000-00000000d001";
    const queries: URLSearchParams[] = [];
    server.use(
      http.get("/console/v1/system/statistics/costs", ({ request }) => {
        queries.push(new URL(request.url).searchParams);
        return HttpResponse.json(COST_STATISTICS_REPORT);
      }),
    );
    renderApp(
      `/admin/cost-statistics?started_after=${encodeURIComponent(
        "2026-07-29T09:00:00.000Z",
      )}&started_before=${encodeURIComponent(
        "2026-07-29T12:00:00.000Z",
      )}&granularity=hour&api_key_id=${OWN_API_KEY.id}&codex_credential_id=${credentialId}`,
    );

    const remove = await screen.findByRole("button", { name: "Remove credential filter" });
    expect(queries).toHaveLength(0);
    await user.click(remove);
    await waitFor(() => expect(queries).toHaveLength(1));
    expect(Object.fromEntries(queries[0])).toEqual({
      started_after: "2026-07-29T09:00:00.000Z",
      started_before: "2026-07-29T12:00:00.000Z",
      granularity: "hour",
      api_key_id: OWN_API_KEY.id,
    });
    expect(screen.queryByRole("combobox", { name: "OAuth credential" })).not.toBeInTheDocument();
  });
});

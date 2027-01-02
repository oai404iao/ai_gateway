import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { MemoryRouter } from "react-router";
import { describe, expect, it, vi } from "vitest";
import { formatDateTime } from "@/lib/dates";
import { STORAGE_KEY } from "@/app/i18n";
import { AppProviders } from "@/app/providers";
import { OWN_COST_STATISTICS_REPORT as report, REQUEST_LOG } from "@/test/fixtures";
import { seedAuthenticatedSession, seedUserSession, server } from "@/test/msw";
import { GatewayOverviewPage } from "./gateway-overview-page";
import { overviewWindow } from "./usage-window";

function renderOverview() {
  render(
    <AppProviders>
      <MemoryRouter>
        <GatewayOverviewPage />
      </MemoryRouter>
    </AppProviders>,
  );
}

function urlOf(link: HTMLElement) {
  return new URL(link.getAttribute("href")!, "https://console.test");
}

describe("Gateway overview", () => {
  it.each([
    ["member", seedUserSession],
    ["administrator", seedAuthenticatedSession],
  ] as const)(
    "queries only owner resources and drills into the failed request for a %s",
    async (_, seed) => {
      seed();
      const costs: URLSearchParams[] = [],
        summaries: URLSearchParams[] = [],
        logs: URLSearchParams[] = [],
        system: string[] = [];
      server.use(
        http.get("/console/v1/statistics/costs", ({ request }) => {
          costs.push(new URL(request.url).searchParams);
          return HttpResponse.json(report);
        }),
        http.get("/console/v1/statistics/costs/summary", ({ request }) => {
          summaries.push(new URL(request.url).searchParams);
          return HttpResponse.json(report.summary);
        }),
        http.get("/console/v1/me/request-logs", ({ request }) => {
          logs.push(new URL(request.url).searchParams);
          return HttpResponse.json({
            items: [{ ...REQUEST_LOG, outcome: "failed", response_status_code: 503 }],
            next_cursor: null,
          });
        }),
        http.get(/\/console\/v1\/(system\/statistics\/costs|request-logs)$/, ({ request }) => {
          system.push(request.url);
          return new HttpResponse(null, { status: 403 });
        }),
      );
      const user = userEvent.setup();
      renderOverview();
      const ledger = await screen.findByRole("tabpanel", { name: "Model distribution" });
      const model = urlOf(
        await within(ledger).findByRole("link", {
          name: `Related requests for ${report.models[0].model} · Chat Completions`,
        }),
      );
      expect(model.pathname).toBe("/usage/request-logs");
      expect(model.searchParams.get("api_format")).toBe(report.models[0].api_format);
      expect(model.searchParams.get("model")).toBe(report.models[0].model);
      expect(logs).toHaveLength(0);

      const interval = screen.getByRole("link", { name: "Interval logs" });
      const clock = new Intl.DateTimeFormat("en-US", {
        hourCycle: "h23",
        hour: "2-digit",
        minute: "2-digit",
      });
      const selected = screen.getByText("Selected interval").parentElement!;
      expect(selected).toHaveTextContent(clock.format(new Date("2026-07-21T00:00:00Z")));
      expect(selected).toHaveTextContent(clock.format(new Date("2026-07-21T14:00:00Z")));
      expect(urlOf(interval).searchParams.get("started_after")).toBe("2026-07-21T00:00:00.000Z");
      expect(urlOf(interval).searchParams.get("started_before")).toBe(
        "2026-07-21T13:59:59.999999Z",
      );
      await user.click(screen.getByRole("button", { name: "Previous interval" }));
      expect(urlOf(interval).searchParams.get("started_after")).toBe("2026-07-20T00:00:00.000Z");
      const tokens = screen.getByRole("button", { name: /^Total tokens/ });
      await user.click(tokens);
      expect(tokens).toHaveAttribute("aria-pressed", "true");
      expect(screen.getByText("16M Tokens")).toBeVisible();

      await user.click(screen.getByRole("button", { name: "Last 24 hours" }));
      const day = urlOf(screen.getByRole("link", { name: "Usage report" }));
      const start = day.searchParams.get("started_after")!,
        end = day.searchParams.get("started_before")!;
      expect(Date.parse(end) - Date.parse(start)).toBe(86_400_000);
      await waitFor(() =>
        expect(
          costs.some(
            (q) =>
              q.get("started_after") === start &&
              q.get("started_before") === end &&
              q.get("granularity") === "hour",
          ),
        ).toBe(true),
      );
      expect(costs).toHaveLength(2); // one full report per visited range
      const prior = overviewWindow(Date.parse(end), "24h", true);
      await waitFor(() => expect(Object.fromEntries(summaries.at(-1)!)).toEqual(prior));
      expect(costs.every((q) => !q.has("user_id") && !q.has("channel_id"))).toBe(true);
      await user.click(screen.getByRole("tab", { name: "Failed requests" }));
      const failed = await screen.findByRole("tabpanel", { name: "Failed requests" });
      const request = urlOf(
        await within(failed).findByRole("link", {
          name: formatDateTime(REQUEST_LOG.started_at, true),
        }),
      );
      expect(request.pathname).toBe("/usage/request-logs");
      expect(request.searchParams.get("id")).toBe(REQUEST_LOG.id);
      expect(logs.at(-1)?.get("outcome")).toBe("failed");
      expect(logs.at(-1)?.get("started_after")).toBe(start);
      expect(logs.at(-1)?.get("started_before")).toBe(request.searchParams.get("started_before"));
      expect(system).toEqual([]);
    },
  );

  it("formats token and cost tooltips without replacing their series labels in Chinese", async () => {
    seedUserSession();
    const locale = localStorage.getItem(STORAGE_KEY);
    localStorage.setItem(STORAGE_KEY, "zh-CN");
    // jsdom has no layout; give the responsive chart a measurable viewport.
    const rect = vi
      .spyOn(HTMLElement.prototype, "getBoundingClientRect")
      .mockImplementation(function (this: HTMLElement) {
        return this.classList.contains("recharts-responsive-container")
          ? new DOMRect(0, 0, 600, 240)
          : new DOMRect();
      });
    const clientWidth = vi
      .spyOn(HTMLElement.prototype, "clientWidth", "get")
      .mockImplementation(function (this: HTMLElement) {
        return this.classList.contains("recharts-responsive-container") ? 600 : 0;
      });
    const clientHeight = vi
      .spyOn(HTMLElement.prototype, "clientHeight", "get")
      .mockImplementation(function (this: HTMLElement) {
        return this.classList.contains("recharts-responsive-container") ? 240 : 0;
      });
    try {
      const modelCost = "0.00000001";
      const bucket = report.buckets[0];
      server.use(
        http.get("/console/v1/statistics/costs", () =>
          HttpResponse.json({
            ...report,
            summary: { ...report.summary, cost_amount: "9007199254740991.123456" },
            buckets: [
              {
                ...bucket,
                cost_amount: modelCost,
                models: [{ ...bucket.models[0], cost_amount: modelCost }],
              },
              report.buckets[1],
            ],
          }),
        ),
      );
      renderOverview();
      const user = userEvent.setup();
      const cost = await screen.findByRole("button", { name: /^总花费/ });
      expect(cost).toHaveTextContent("9,007,199,254,740,991.12346 USD");
      const chart = await screen.findByRole("application");
      const tooltip = within(
        chart.parentElement!.querySelector<HTMLElement>(".recharts-tooltip-wrapper")!,
      );
      await user.click(screen.getByRole("button", { name: /^总 Token/ }));
      fireEvent.focus(chart);
      expect(await tooltip.findByText("16M")).toBeVisible();
      expect(tooltip.getByText(bucket.models[0].model)).toBeVisible();
      await user.click(cost);
      fireEvent.focus(chart);
      expect(await tooltip.findByText("<0.00001 USD")).toBeVisible();
      expect(tooltip.getByText(bucket.models[0].model)).toBeVisible();
    } finally {
      rect.mockRestore();
      clientWidth.mockRestore();
      clientHeight.mockRestore();
      if (locale === null) localStorage.removeItem(STORAGE_KEY);
      else localStorage.setItem(STORAGE_KEY, locale);
    }
  });

  it("keeps separate drill-downs for one requested model used in two formats", async () => {
    seedUserSession();
    const chat = report.models[0];
    server.use(
      http.get("/console/v1/statistics/costs", () =>
        HttpResponse.json({
          ...report,
          models: [chat, { ...chat, api_format: "open_ai_responses" }],
        }),
      ),
    );
    renderOverview();
    const ledger = await screen.findByRole("tabpanel", { name: "Model distribution" });
    for (const [label, format] of [
      ["Chat Completions", "open_ai_chat_completions"],
      ["Responses", "open_ai_responses"],
    ]) {
      const link = await within(ledger).findByRole("link", {
        name: `Related requests for ${chat.model} · ${label}`,
      });
      expect(Object.fromEntries(urlOf(link).searchParams)).toMatchObject({
        model: chat.model,
        api_format: format,
      });
    }
  });

  it("keeps previous overview data visible while switching time windows", async () => {
    seedUserSession();
    let resolveNext!: (value: Response) => void;
    const nextPending = new Promise<Response>((resolve) => {
      resolveNext = resolve;
    });
    server.use(
      http.get("/console/v1/statistics/costs", () => HttpResponse.json(report)),
      http.get("/console/v1/statistics/costs/summary", () => HttpResponse.json(report.summary)),
    );
    const user = userEvent.setup();
    renderOverview();
    const ledger = await screen.findByRole("tabpanel", { name: "Model distribution" });
    expect(await within(ledger).findByText(report.models[0].model)).toBeVisible();

    server.use(http.get("/console/v1/statistics/costs", () => nextPending));
    await user.click(screen.getByRole("button", { name: "Last 24 hours" }));
    expect(within(ledger).getByText(report.models[0].model)).toBeVisible();

    resolveNext(
      HttpResponse.json({
        ...report,
        models: [{ ...report.models[0], model: "window-updated-model" }],
      }),
    );
    expect(await within(ledger).findByText("window-updated-model")).toBeVisible();
  });
});

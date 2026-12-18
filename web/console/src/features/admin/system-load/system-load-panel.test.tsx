import { describe, expect, it } from "vitest";
import { render, screen, within } from "@testing-library/react";
import { BrowserRouter } from "react-router";
import { AppProviders } from "@/app/providers";
import { AppRouter } from "@/app/router";
import { http, HttpResponse } from "msw";
import type { SystemLoadReport } from "@/api/types";
import { SYSTEM_LOAD_REPORT } from "@/test/fixtures";
import { seedAuthenticatedSession, server } from "@/test/msw";

function renderApp() {
  window.history.replaceState({}, "", "/admin/system-load");
  render(
    <AppProviders>
      <BrowserRouter>
        <AppRouter />
      </BrowserRouter>
    </AppProviders>,
  );
}

describe("SystemLoadPanel", () => {
  it.each([
    [0, "Unavailable", "—"],
    [3, "Failures recorded", "≥ 3"],
  ] as const)(
    "does not assume missing counters are zero with %i known failures",
    async (failures, status, value) => {
      seedAuthenticatedSession();
      const report: SystemLoadReport = {
        ...SYSTEM_LOAD_REPORT,
        runtime: { ...SYSTEM_LOAD_REPORT.runtime, half_open_channels: null },
        queues: {
          ...SYSTEM_LOAD_REPORT.queues,
          request_log_projection: { depth: null, capacity: null, utilization_percent: null },
        },
        request_log: {
          ...SYSTEM_LOAD_REPORT.request_log,
          projected_rows_total: null,
          projection_deferred_total: null,
          settled_rows_total: null,
          spool_append_failures_total: failures,
          ingress_failures_total: null,
          projection_failures_total: null,
          settlement_failures_total: null,
        },
      };
      server.use(http.get("/console/v1/system/load", () => HttpResponse.json(report)));
      renderApp();
      const title = await screen.findByText("Request-log durability");
      const card = within(title.closest('[data-slot="card"]') as HTMLElement);
      expect(card.getByText(status)).toBeVisible();
      expect(card.getByText(value)).toBeVisible();
      expect(card.queryByText("No failures")).not.toBeInTheDocument();
      expect(screen.getByText("Half-open").nextElementSibling).toHaveTextContent("—");
      const queues = within(
        screen.getByText("Bounded queues").closest('[data-slot="card"]') as HTMLElement,
      );
      expect(queues.getByText("Unavailable")).toBeVisible();
      expect(queues.getByText("—")).toBeVisible();
      expect(queues.getByText("0 / 1,024")).toBeVisible();
    },
  );

  it("shows Images edit spool capacity and active files", async () => {
    seedAuthenticatedSession();
    renderApp();

    const title = await screen.findByText("Images edit body spool");
    const durability = screen.getByText("Request-log durability").closest('[data-slot="card"]');
    expect(within(durability as HTMLElement).getByText("No failures")).toBeVisible();
    const card = title.closest('[data-slot="card"]');
    expect(card).not.toBeNull();
    expect(within(card as HTMLElement).getByText("2")).toBeInTheDocument();
    expect(within(card as HTMLElement).getByText("500 GiB")).toBeInTheDocument();
    expect(within(card as HTMLElement).getByText("No failures")).toBeInTheDocument();
  });
});

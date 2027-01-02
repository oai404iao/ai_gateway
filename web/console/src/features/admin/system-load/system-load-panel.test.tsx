import { beforeEach, describe, expect, it } from "vitest";
import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { renderConsoleApp, renderConsolePage } from "@/test/render";
import { SystemLoadPage } from "./system-load-page";
import { http, HttpResponse } from "msw";
import type { SystemLoadReport } from "@/api/types";
import { SYSTEM_LOAD_REPORT } from "@/test/fixtures";
import { seedAuthenticatedSession, server } from "@/test/msw";

function expectMetric(label: string, value: string) {
  expect(screen.getByText(label).parentElement?.nextElementSibling?.textContent).toBe(value);
}

const spoolBudget = "Original uploads and converted files share the same capacity.";
const spoolFailures = "Capacity, free space and I/O failures since process startup.";

describe("SystemLoadPanel", () => {
  beforeEach(seedAuthenticatedSession);

  it("distinguishes missing CPU usage from available load averages and zero usage", async () => {
    const report: SystemLoadReport = {
      ...SYSTEM_LOAD_REPORT,
      host: { ...SYSTEM_LOAD_REPORT.host, cpu_usage_percent: null },
      process: { ...SYSTEM_LOAD_REPORT.process, cpu_usage_percent: 0 },
    };
    server.use(http.get("/console/v1/system/load", () => HttpResponse.json(report)));
    renderConsolePage("/admin/system-load", <SystemLoadPage />);
    const host = (await screen.findByText("Host CPU")).closest<HTMLElement>('[data-slot="card"]')!;
    expect(host).toHaveTextContent("Usage unavailable");
    expect(host).toHaveTextContent("8 logical CPUs · Load average (1/5/15 min): 1.25 / 1.1 / 0.95");
    expect(within(host).queryByRole("progressbar")).not.toBeInTheDocument();
    expect(screen.getByRole("progressbar", { name: "Gateway CPU" })).toHaveAttribute(
      "aria-valuenow",
      "0",
    );
  });

  it("pairs current usage with instance limits and separates process totals by reason", async () => {
    const report: SystemLoadReport = {
      ...SYSTEM_LOAD_REPORT,
      runtime: {
        ...SYSTEM_LOAD_REPORT.runtime,
        max_in_flight_requests: 96,
        in_flight_image_requests: 1,
        max_image_requests: 2,
        decoded_input_bytes: 1_572_864,
        max_decoded_input_bytes: 268_435_456,
        draining_requests: 3,
        drain_stops_total: { completed: 10, timeout: 2 },
        rejected_in_flight_total: 17,
        rejected_images_total: 0,
        rejected_input_total: 5,
        skipped_probe_rounds_total: 4,
        upload_idle_timeout_seconds: 30,
        upload_timeouts_total: 6,
      },
      websocket: {
        ...SYSTEM_LOAD_REPORT.websocket,
        max_downstream_sessions: 64,
        rejected_downstream_sessions_total: 13,
        downstream_idle_timeout_seconds: 600,
        downstream_idle_timeouts_total: 9,
      },
      image_body_spool: {
        active_files: 2,
        active_bytes: 67_108_864,
        reserved_bytes: 1_048_576,
        capacity_bytes: 1_073_741_824,
        available_bytes: null,
        min_free_bytes: 5_368_709_120,
        spooled_total: 48,
        spooled_bytes_total: 1_610_612_736,
        storage_failures_total: 7,
      },
    };
    server.use(http.get("/console/v1/system/load", () => HttpResponse.json(report)));
    renderConsoleApp("/admin/system-load");
    await screen.findByText("In-flight requests");
    expectMetric("In-flight requests", "7 / 96");
    expectMetric("In-flight image requests", "1 / 2");
    expectMetric("Active downstream sessions", "3 / 64");
    expectMetric("Idle upstream pool", "12 / 128");
    expectMetric("Decoded input", "1.5 MiB / 256 MiB");
    expect(screen.getByText(/Buffered HTTP JSON and WebSocket request payloads/i)).toBeVisible();
    expectMetric("Requests draining", "3");
    expectMetric("Drain stops", "12");
    expect(screen.getByText(/Completed: 10.*Drain timeout: 2/)).toBeVisible();
    expectMetric("In-flight limit rejections", "17");
    expectMetric("Image limit rejections", "0");
    expectMetric("Input budget rejections", "5");
    expectMetric("Downstream session rejections", "13");
    expectMetric("Skipped probe rounds", "4");
    expectMetric("Upload timeouts", "6");
    expectMetric("Downstream idle timeouts", "9");
    expect(screen.getByText(/30s without upload progress/)).toBeVisible();
    expect(screen.getByText(/10m 0s waiting for a turn/)).toBeVisible();
    expectMetric("Spool usage / capacity", "65 MiB / 1 GiB");
    expect(screen.getByText("64 MiB written · 1 MiB reserved")).toBeVisible();
    expectMetric("Filesystem free space", "—");
    expectMetric("Minimum free space", "5 GiB");
    expectMetric("Spool storage failures", "7");
    expect(screen.getByText("Failures recorded")).toBeVisible();
    expect(screen.getByText(spoolBudget)).toBeVisible();
    expect(screen.getByText(spoolFailures)).toBeVisible();
  });

  it("keeps missing limits and unknown readings distinct from zero on refresh", async () => {
    const user = userEvent.setup();
    renderConsoleApp("/admin/system-load");
    await screen.findByText("In-flight requests");
    expectMetric("In-flight requests", "7 / —");
    expectMetric("Active downstream sessions", "3 / —");
    expectMetric("Decoded input", "— / —");
    expectMetric("Drain stops", "—");
    expectMetric("Spool usage / capacity", "— / —");
    expect(screen.getByText("64 MiB written · — reserved")).toBeVisible();

    const report: SystemLoadReport = {
      ...SYSTEM_LOAD_REPORT,
      runtime: {
        ...SYSTEM_LOAD_REPORT.runtime,
        in_flight_requests: null,
        max_in_flight_requests: 128,
        decoded_input_bytes: 0,
        max_decoded_input_bytes: null,
        drain_stops_total: {},
        draining_requests: null,
        upload_timeouts_total: null,
      },
      websocket: { ...SYSTEM_LOAD_REPORT.websocket, active_downstream_sessions: null },
      image_body_spool: null,
    };
    server.use(http.get("/console/v1/system/load", () => HttpResponse.json(report)));
    await user.click(screen.getByRole("button", { name: "Refresh" }));
    await screen.findByText("— / 128");
    expectMetric("Active downstream sessions", "— / —");
    expectMetric("Decoded input", "0 B / —");
    expectMetric("Requests draining", "—");
    expectMetric("Drain stops", "0");
    expectMetric("Upload timeouts", "—");
    expect(screen.queryByText("No failures")).not.toBeInTheDocument();
    expect(screen.queryByText(spoolBudget)).not.toBeInTheDocument();
    expect(screen.queryByText(spoolFailures)).not.toBeInTheDocument();
  });

  it("separates HTTP resources, Go transports, connections and leases from Rust metrics", async () => {
    renderConsolePage("/admin/system-load", <SystemLoadPage />);
    await screen.findByText("Upstream HTTP pools");
    for (const [label, value] of [
      ["Active resources", "7"],
      ["Retired resources (total)", "1,234"],
      ["Go transport instances", "3"],
      ["Go idle connections", "0"],
      ["Go active leases", "5"],
      ["Rust remote idle connections", "Unavailable"],
      ["Rust remote active leases", "Unavailable"],
    ] as const) {
      expect(screen.getByText(label).nextElementSibling?.textContent).toBe(value);
    }
  });

  it("shows unavailable HTTP metrics for older gateways", async () => {
    const report = { ...SYSTEM_LOAD_REPORT };
    delete report.http_pool;
    server.use(http.get("/console/v1/system/load", () => HttpResponse.json(report)));
    renderConsolePage("/admin/system-load", <SystemLoadPage />);
    await screen.findByText("Upstream HTTP pools");
    expect(screen.getByText("Active resources").nextElementSibling).toHaveTextContent(
      "Unavailable",
    );
    expect(screen.getByText("Go active leases").nextElementSibling).toHaveTextContent(
      "Unavailable",
    );
  });

  it("distinguishes unavailable accounting counts from zero retries and log failures", async () => {
    const report: SystemLoadReport = {
      ...SYSTEM_LOAD_REPORT,
      runtime: { ...SYSTEM_LOAD_REPORT.runtime, half_open_channels: null },
      accounting: {
        ...SYSTEM_LOAD_REPORT.accounting,
        active_intents: null,
        reconciliation_required: null,
        accounting_available: false,
      },
    };
    server.use(http.get("/console/v1/system/load", () => HttpResponse.json(report)));
    renderConsolePage("/admin/system-load", <SystemLoadPage />);
    await screen.findByText("Accounting");
    for (const [label, value] of [
      ["Configuration Available", "Yes"],
      ["Published Generation", "12"],
      ["Accounting Available", "No"],
      ["Active Intents", "—"],
      ["Reconciliation Required", "—"],
      ["Pending Financial Retries", "0"],
      ["Settlement Failures", "3"],
      ["Settled Total", "19,742"],
      ["Queue Depth", "8"],
      ["Queue Capacity", "256"],
      ["Written Total", "19,760"],
      ["Dropped Total", "7"],
      ["Write Failures", "2"],
    ] as const) {
      expectMetric(label, value);
    }
    expect(screen.getByText("Half-open").nextElementSibling).toHaveTextContent("—");
    expect(screen.getByText("0 / 1,024")).toBeVisible();
  });

  it("keeps legacy spool readings without claiming coverage of converted files or limits", async () => {
    renderConsolePage("/admin/system-load", <SystemLoadPage />);

    const title = await screen.findByText("Images edit body spool");
    const card = title.closest('[data-slot="card"]');
    expect(card).not.toBeNull();
    expect(within(card as HTMLElement).getByText("2")).toBeInTheDocument();
    expect(within(card as HTMLElement).getByText("500 GiB")).toBeInTheDocument();
    expect(within(card as HTMLElement).getByText("No failures")).toBeInTheDocument();
    expectMetric("Spool storage failures", "0");
    expect(screen.queryByText(spoolBudget)).not.toBeInTheDocument();
    expect(screen.queryByText(spoolFailures)).not.toBeInTheDocument();
  });
});

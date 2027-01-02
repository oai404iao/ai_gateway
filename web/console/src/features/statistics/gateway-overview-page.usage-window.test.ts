import { describe, expect, it } from "vitest";
import { OWN_COST_STATISTICS_REPORT as report } from "@/test/fixtures";
import { overviewWindow, usageSlices, usageTimeLabels } from "./usage-window";

describe("Gateway overview", () => {
  it("pairs the UTC date key with its local interval without relabeling hourly points", () => {
    const started_at = "2026-07-21T00:00:00Z";
    const ended_at = "2026-07-22T00:00:00Z";
    const day = { ...report, started_at, ended_at };
    const labels = usageTimeLabels(day, "en-US");
    const clock = new Intl.DateTimeFormat("en-US", {
      month: "2-digit",
      day: "2-digit",
      hour: "2-digit",
      minute: "2-digit",
      hourCycle: "h23",
    });
    const start = Date.parse(started_at);
    const end = Date.parse(ended_at);
    const local = clock.formatRange(start, end);
    expect(labels.tick(started_at)).toBe("07/21");
    expect(labels.bucket(started_at)).toBe(`07/21 UTC · ${local}`);
    const hourly = usageTimeLabels({ ...day, granularity: "hour" }, "en-US", true);
    expect(hourly.interval(start, end)).toBe(`07/21 UTC · ${local}`);
    expect(hourly.bucket(started_at)).toBe(clock.formatRange(start, start + 3_600_000));
  });

  it("compares matching UTC windows across month boundaries and clips partial hourly slices", () => {
    const end = Date.parse("2026-03-02T00:15:00Z");
    expect(overviewWindow(end, "7d")).toEqual({
      started_after: "2026-02-24T00:00:00.000Z",
      started_before: "2026-03-02T00:15:00.000Z",
    });
    expect(overviewWindow(end, "7d", true)).toEqual({
      started_after: "2026-02-17T00:00:00.000Z",
      started_before: "2026-02-23T00:15:00.000Z",
    });
    const interval = usageSlices(
      {
        ...report,
        granularity: "hour",
        started_at: "2026-07-20T00:35:00Z",
        ended_at: "2026-07-20T01:12:00Z",
        buckets: [report.buckets[0], { ...report.buckets[1], started_at: "2026-07-20T01:00:00Z" }],
      },
      false,
    );
    expect(interval.map((s) => [s.start, s.end])).toEqual([
      [Date.parse("2026-07-20T00:35:00Z"), Date.parse("2026-07-20T01:00:00Z")],
      [Date.parse("2026-07-20T01:00:00Z"), Date.parse("2026-07-20T01:12:00Z")],
    ]);
  });
});

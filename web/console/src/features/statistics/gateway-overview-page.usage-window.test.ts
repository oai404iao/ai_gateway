import { describe, expect, it } from "vitest";
import { OWN_COST_STATISTICS_REPORT as report } from "@/test/fixtures";
import { overviewWindow, usageSlices } from "./usage-window";

describe("Gateway overview", () => {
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

import { QueryClient } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { ConsoleUser } from "@/api/types";
import { ROUTE_CHUNK_LOADERS } from "@/app/route-loaders";
import { overviewEndTimestamp, overviewWindow } from "@/features/statistics/usage-window";
import { prefetchRoute } from "@/lib/route-prefetch";

const memberUser: ConsoleUser = {
  id: "u-1",
  email: "member@example.com",
  display_name: "Member",
  role: "user",
  password_change_required: false,
  temporary_password_expires_at: null,
};

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("overviewEndTimestamp", () => {
  it("aligns timestamps to the start of the current UTC minute", () => {
    expect(overviewEndTimestamp(1_700_000_099_999)).toBe(1_700_000_040_000);
    expect(overviewEndTimestamp(1_700_000_100_000)).toBe(1_700_000_100_000);
  });
});

describe("prefetchRoute", () => {
  it("warms chunk loader and matching pilot query keys for overview, logs, and api keys", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-11-29T12:34:56.789Z"));

    const overviewLoader = vi
      .spyOn(ROUTE_CHUNK_LOADERS, "/")
      .mockResolvedValue({ default: () => null });
    const logsLoader = vi
      .spyOn(ROUTE_CHUNK_LOADERS, "/usage/request-logs")
      .mockResolvedValue({ default: () => null });
    const keysLoader = vi
      .spyOn(ROUTE_CHUNK_LOADERS, "/api-keys")
      .mockResolvedValue({ default: () => null });

    const queryClient = new QueryClient();
    const prefetchSpy = vi.spyOn(queryClient, "prefetchQuery").mockResolvedValue(undefined);

    prefetchRoute("/", { queryClient, user: memberUser, isAuthenticated: true });
    expect(overviewLoader).toHaveBeenCalledTimes(1);
    const expectedEnd = overviewEndTimestamp(Date.now());
    expect(prefetchSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        queryKey: [
          "console",
          "own",
          "statistics",
          "costs",
          { ...overviewWindow(expectedEnd, "7d"), granularity: "hour" },
        ],
      }),
    );

    prefetchRoute("/usage/request-logs?outcome=failed&id=11111111-1111-1111-1111-111111111111", {
      queryClient,
      user: memberUser,
      isAuthenticated: true,
    });
    expect(logsLoader).toHaveBeenCalledTimes(1);
    expect(prefetchSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        queryKey: [
          "console",
          "me",
          "request-logs",
          expect.objectContaining({ outcome: "failed", limit: 50, cursor: undefined }),
        ],
      }),
    );

    prefetchRoute("/api-keys?status=active&pageSize=50", {
      queryClient,
      user: memberUser,
      isAuthenticated: true,
    });
    expect(keysLoader).toHaveBeenCalledTimes(1);
    expect(prefetchSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        queryKey: [
          "console",
          "me",
          "api-keys",
          { limit: 50, cursor: undefined, q: undefined, status: "active" },
        ],
      }),
    );

    vi.useRealTimers();
  });

  it("skips prefetch when unauthenticated, non-admin for admin routes, or saveData is enabled", () => {
    const overviewLoader = vi
      .spyOn(ROUTE_CHUNK_LOADERS, "/")
      .mockResolvedValue({ default: () => null });
    const usersLoader = vi
      .spyOn(ROUTE_CHUNK_LOADERS, "/admin/users")
      .mockResolvedValue({ default: () => null });
    const queryClient = new QueryClient();
    const prefetchSpy = vi.spyOn(queryClient, "prefetchQuery").mockResolvedValue(undefined);

    prefetchRoute("/", { queryClient, user: null, isAuthenticated: false });
    prefetchRoute("/", {
      queryClient,
      user: { ...memberUser, password_change_required: true },
      isAuthenticated: true,
    });
    prefetchRoute("/admin/users", { queryClient, user: memberUser, isAuthenticated: true });

    vi.stubGlobal("navigator", { connection: { saveData: true } });
    prefetchRoute("/", { queryClient, user: memberUser, isAuthenticated: true });

    expect(overviewLoader).not.toHaveBeenCalled();
    expect(usersLoader).not.toHaveBeenCalled();
    expect(prefetchSpy).not.toHaveBeenCalled();
  });

  it("swallows speculative chunk and query rejections without unhandled errors", async () => {
    vi.spyOn(ROUTE_CHUNK_LOADERS, "/").mockRejectedValue(new Error("chunk failed"));
    const queryClient = new QueryClient();
    vi.spyOn(queryClient, "prefetchQuery").mockRejectedValue(new Error("network failed"));

    expect(() =>
      prefetchRoute("/", { queryClient, user: memberUser, isAuthenticated: true }),
    ).not.toThrow();
    await Promise.resolve();
  });
});

import { act, render, renderHook, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { I18nProvider } from "@/app/i18n-provider";
import { AsyncResource } from "@/components/shared/async-resource";
import { LOADING_INDICATOR_DELAY_MS, useDelayedLoading } from "@/lib/loading-delay";

beforeEach(() => {
  vi.useFakeTimers();
});

afterEach(() => {
  vi.useRealTimers();
});

describe("useDelayedLoading", () => {
  it("stays false before threshold, becomes true at threshold, and resets immediately when deactivated", () => {
    const { result, rerender } = renderHook(({ active }) => useDelayedLoading(active), {
      initialProps: { active: true },
    });
    expect(result.current).toBe(false);

    act(() => {
      vi.advanceTimersByTime(LOADING_INDICATOR_DELAY_MS - 1);
    });
    expect(result.current).toBe(false);

    act(() => {
      vi.advanceTimersByTime(1);
    });
    expect(result.current).toBe(true);

    rerender({ active: false });
    expect(result.current).toBe(false);
  });

  it("clears pending timer on unmount", () => {
    const clearTimeoutSpy = vi.spyOn(window, "clearTimeout");
    const { unmount } = renderHook(() => useDelayedLoading(true));
    unmount();
    expect(clearTimeoutSpy).toHaveBeenCalled();
    clearTimeoutSpy.mockRestore();
  });
});

describe("AsyncResource loading, error, and placeholder transitions", () => {
  it("delays visual loading indicator while keeping busy status, and shows errors immediately", () => {
    const { rerender } = render(
      <I18nProvider>
        <AsyncResource isLoading error={null}>
          <div>Ready</div>
        </AsyncResource>
      </I18nProvider>,
    );

    const status = screen.getByRole("status");
    expect(status).toHaveAttribute("aria-busy", "true");
    expect(status).toHaveAttribute("data-loading-visible", "false");

    act(() => {
      vi.advanceTimersByTime(LOADING_INDICATOR_DELAY_MS);
    });
    expect(screen.getByRole("status")).toHaveAttribute("data-loading-visible", "true");

    rerender(
      <I18nProvider>
        <AsyncResource isLoading={false} error={new Error("Network down")}>
          <div>Ready</div>
        </AsyncResource>
      </I18nProvider>,
    );
    expect(screen.getByText("Network down")).toBeInTheDocument();
  });

  it("keeps placeholder children mounted instead of flashing empty state during refetch", () => {
    render(
      <I18nProvider>
        <AsyncResource isLoading={false} isPlaceholderData isEmpty error={null} emptyTitle="Empty">
          <div>Stale table</div>
        </AsyncResource>
      </I18nProvider>,
    );

    expect(screen.getByText("Stale table")).toBeInTheDocument();
    expect(screen.queryByText("Empty")).not.toBeInTheDocument();
  });
});

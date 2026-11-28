import { act, renderHook } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { useIsMobile } from "./use-mobile";

describe("useIsMobile", () => {
  it("reads the mobile breakpoint synchronously on initial render and reacts to media changes", () => {
    let matches = true;
    const listeners = new Set<() => void>();
    const originalMatchMedia = window.matchMedia;
    vi.stubGlobal("matchMedia", (query: string) => ({
      matches: query === "(max-width: 767px)" ? matches : false,
      media: query,
      onchange: null,
      addEventListener: (_: string, cb: () => void) => listeners.add(cb),
      removeEventListener: (_: string, cb: () => void) => listeners.delete(cb),
      addListener: () => {},
      removeListener: () => {},
      dispatchEvent: () => false,
    }));

    try {
      const { result } = renderHook(() => useIsMobile());
      expect(result.current).toBe(true);

      matches = false;
      act(() => {
        for (const listener of listeners) listener();
      });
      expect(result.current).toBe(false);
    } finally {
      window.matchMedia = originalMatchMedia;
    }
  });
});

import { useEffect, useState } from "react";

/** Shared spin-delay threshold (ms) before showing loading indicators. */
export const LOADING_INDICATOR_DELAY_MS = 180;

/**
 * Delays showing a loading indicator until `active` has remained true for
 * `delayMs`. Resets immediately when `active` becomes false or on unmount.
 */
export function useDelayedLoading(
  active: boolean,
  delayMs: number = LOADING_INDICATOR_DELAY_MS,
): boolean {
  const [visible, setVisible] = useState(() => active && delayMs <= 0);

  useEffect(() => {
    if (!active) {
      setVisible(false);
      return;
    }
    if (delayMs <= 0) {
      setVisible(true);
      return;
    }
    setVisible(false);
    const timer = window.setTimeout(() => {
      setVisible(true);
    }, delayMs);
    return () => {
      window.clearTimeout(timer);
    };
  }, [active, delayMs]);

  return active && visible;
}

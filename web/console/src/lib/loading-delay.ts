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
  const immediate = active && delayMs <= 0;
  const [delayedVisible, setDelayedVisible] = useState(false);
  const [prevKey, setPrevKey] = useState(() => `${active}:${delayMs}`);
  const currentKey = `${active}:${delayMs}`;
  if (prevKey !== currentKey) {
    setPrevKey(currentKey);
    if (delayedVisible) setDelayedVisible(false);
  }

  useEffect(() => {
    if (!active || delayMs <= 0) return;
    const timer = window.setTimeout(() => {
      setDelayedVisible(true);
    }, delayMs);
    return () => {
      window.clearTimeout(timer);
    };
  }, [active, delayMs]);

  return immediate || (active && delayedVisible);
}

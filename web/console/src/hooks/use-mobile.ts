import * as React from "react";

const MOBILE_BREAKPOINT = 768;

function getIsMobile(): boolean {
  if (typeof window === "undefined") return false;
  return (
    window.innerWidth < MOBILE_BREAKPOINT ||
    Boolean(window.matchMedia?.(`(max-width: ${MOBILE_BREAKPOINT - 1}px)`).matches)
  );
}

function subscribe(onStoreChange: () => void) {
  const media = window.matchMedia?.(`(max-width: ${MOBILE_BREAKPOINT - 1}px)`);
  if (!media) return () => {};
  media.addEventListener("change", onStoreChange);
  return () => media.removeEventListener("change", onStoreChange);
}

export function useIsMobile() {
  return React.useSyncExternalStore(subscribe, getIsMobile, () => false);
}

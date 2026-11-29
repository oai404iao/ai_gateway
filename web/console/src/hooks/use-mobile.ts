import * as React from "react";

const MOBILE_BREAKPOINT = 768;

function getIsMobile(): boolean {
  if (typeof window === "undefined") return false;
  return (
    window.innerWidth < MOBILE_BREAKPOINT ||
    Boolean(window.matchMedia?.(`(max-width: ${MOBILE_BREAKPOINT - 1}px)`).matches)
  );
}

export function useIsMobile() {
  const [isMobile, setIsMobile] = React.useState<boolean>(getIsMobile);

  React.useEffect(() => {
    const media = window.matchMedia(`(max-width: ${MOBILE_BREAKPOINT - 1}px)`);
    const onChange = () => {
      setIsMobile(getIsMobile());
    };
    media.addEventListener("change", onChange);
    setIsMobile(getIsMobile());
    return () => media.removeEventListener("change", onChange);
  }, []);

  return isMobile;
}

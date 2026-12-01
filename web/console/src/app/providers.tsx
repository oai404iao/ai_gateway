import { useEffect, useMemo, useRef } from "react";
import { MotionConfig } from "motion/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { TooltipProvider } from "@/components/ui/tooltip";
import { Toaster } from "@/components/ui/sonner";
import { ThemeProvider } from "@/app/theme";
import { I18nProvider } from "@/app/i18n-provider";
import { sessionScope } from "@/api/session-store";
import { refreshAccessToken } from "@/api/client";
import { useSession } from "@/lib/use-session";
import { ErrorBoundary } from "@/components/shared/error-boundary";
import { Brand } from "@/components/shared/brand";
import { RouteFallback } from "@/components/shared/route-fallback";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/ui/spinner";
import { useIsMobile } from "@/hooks/use-mobile";
import { useDelayedLoading } from "@/lib/loading-delay";
import styles from "@/app/layouts/console-layout.module.css";

const AUTH_PATHS = new Set(["/login", "/register", "/activate-invitation", "/change-password"]);

function isAuthPathname(): boolean {
  return typeof window !== "undefined" && AUTH_PATHS.has(window.location.pathname);
}

function createSessionCache(scope: string) {
  const client = new QueryClient({
    defaultOptions: {
      queries: { retry: false, staleTime: 30_000, gcTime: 5 * 60_000, refetchOnWindowFocus: false },
      mutations: { retry: false },
    },
  });
  return { scope, client };
}

function SessionGateShellSkeleton() {
  const mobile = useIsMobile();
  const showRailSkeleton = useDelayedLoading(true);
  return (
    <div className={styles.shell}>
      <div className={styles.rail}>
        <header className={styles.header}>
          <Brand compact />
          {mobile && (
            <div className={styles.tools} aria-hidden="true">
              <Skeleton className={showRailSkeleton ? "h-8 w-24" : "invisible h-8 w-24"} />
            </div>
          )}
        </header>
        {!mobile && (
          <>
            <Skeleton
              className={showRailSkeleton ? "h-8 w-full" : "invisible h-8 w-full"}
              aria-hidden="true"
            />
            <div className={styles.navigation} aria-hidden="true">
              <div
                className={
                  showRailSkeleton
                    ? "flex flex-col gap-2 px-2 pt-2"
                    : "invisible flex flex-col gap-2 px-2 pt-2"
                }
              >
                <Skeleton className="h-4 w-20" />
                <Skeleton className="h-8 w-full" />
                <Skeleton className="h-8 w-4/5" />
                <Skeleton className="h-8 w-5/6" />
                <Skeleton className="h-8 w-3/4" />
              </div>
            </div>
            <div className={styles.tools} aria-hidden="true">
              <Skeleton className={showRailSkeleton ? "h-8 w-full" : "invisible h-8 w-full"} />
            </div>
          </>
        )}
      </div>
      {mobile && (
        <div className={styles.dock} aria-hidden="true">
          {[0, 1, 2, 3].map((slot) => (
            <div key={slot} className={styles.navLink}>
              <Skeleton className={showRailSkeleton ? "h-8 w-10" : "invisible h-8 w-10"} />
            </div>
          ))}
        </div>
      )}
      <div className={styles.stage}>
        <main className="flex min-w-0 flex-col gap-6">
          <RouteFallback />
        </main>
      </div>
    </div>
  );
}

/** Restores the session once on load using the HttpOnly refresh cookie. */
function SessionGate({ children }: { children: React.ReactNode }) {
  const { status, user } = useSession();
  const scope = sessionScope(user);
  const cache = useMemo(() => createSessionCache(scope), [scope]);
  const prevCacheRef = useRef(cache);
  useEffect(() => {
    const prev = prevCacheRef.current;
    if (prev !== cache) {
      prev.client.clear();
      prevCacheRef.current = cache;
    }
  }, [cache]);
  const booted = useRef(false);

  useEffect(() => {
    if (booted.current) return;
    booted.current = true;
    void refreshAccessToken();
  }, []);

  if (status === "loading") {
    if (isAuthPathname()) {
      return (
        <div className="flex min-h-svh items-center justify-center">
          <Spinner className="size-6" />
        </div>
      );
    }
    return <SessionGateShellSkeleton />;
  }
  return <QueryClientProvider client={cache.client}>{children}</QueryClientProvider>;
}

export function AppProviders({ children }: { children: React.ReactNode }) {
  return (
    <ErrorBoundary>
      <MotionConfig reducedMotion="user" transition={{ duration: 0.15 }}>
        <I18nProvider>
          <ThemeProvider>
            <TooltipProvider>
              <SessionGate>{children}</SessionGate>
              <Toaster closeButton />
            </TooltipProvider>
          </ThemeProvider>
        </I18nProvider>
      </MotionConfig>
    </ErrorBoundary>
  );
}

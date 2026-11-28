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
import { Skeleton } from "@/components/ui/skeleton";

function createSessionCache(scope: string) {
  const client = new QueryClient({
    defaultOptions: {
      queries: { retry: false, staleTime: 30_000, gcTime: 5 * 60_000, refetchOnWindowFocus: false },
      mutations: { retry: false },
    },
  });
  return { scope, client };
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
    return (
      <div
        role="status"
        aria-label="Loading session"
        className="mx-auto flex min-h-svh w-full max-w-6xl flex-col gap-6 p-6 md:grid md:grid-cols-[14rem_minmax(0,1fr)]"
      >
        <div className="hidden flex-col gap-3 border-r pr-4 md:flex" aria-hidden="true">
          <Skeleton className="h-7 w-28" />
          <Skeleton className="h-8 w-full" />
          <Skeleton className="h-6 w-3/4" />
          <Skeleton className="h-6 w-2/3" />
          <Skeleton className="h-6 w-4/5" />
        </div>
        <div className="flex flex-col gap-4" aria-hidden="true">
          <Skeleton className="h-8 w-56" />
          <Skeleton className="h-44 w-full" />
          <Skeleton className="h-44 w-full" />
        </div>
      </div>
    );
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

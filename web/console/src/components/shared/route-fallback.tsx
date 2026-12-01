import { useI18n } from "@/app/i18n";
import { Skeleton } from "@/components/ui/skeleton";
import { useDelayedLoading } from "@/lib/loading-delay";

/** Suspense fallback shown while a route chunk loads, aligned with PageHeader + body slots. */
export function RouteFallback() {
  const { t } = useI18n();
  const showLoading = useDelayedLoading(true);
  return (
    <div
      role="status"
      aria-busy="true"
      aria-label={t("Loading")}
      data-loading-visible={showLoading ? "true" : "false"}
      className={
        showLoading
          ? "flex flex-col gap-6 opacity-100 transition-opacity"
          : "invisible flex flex-col gap-6"
      }
    >
      <div className="flex flex-wrap items-center justify-between gap-3" aria-hidden="true">
        <Skeleton className="h-8 w-56" />
        <Skeleton className="h-8 w-24" />
      </div>
      <Skeleton className="h-40 w-full" aria-hidden="true" />
      <Skeleton className="h-44 w-full" aria-hidden="true" />
    </div>
  );
}

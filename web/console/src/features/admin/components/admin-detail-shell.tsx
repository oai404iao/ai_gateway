import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Separator } from "@/components/ui/separator";
import { Skeleton } from "@/components/ui/skeleton";
import { PageHeader } from "@/components/shared/page-header";
import { AsyncResource } from "@/components/shared/async-resource";
import { ConflictBanner, type ConflictBannerProps } from "@/components/shared/conflict-banner";
import { useI18n } from "@/app/i18n";

interface AdminDetailShellProps {
  title: string;
  description?: string;
  backPath: string;
  backLabel?: string;
  isLoading: boolean;
  error: unknown;
  hasData: boolean;
  /** Shown when data is present: read-only facts. */
  detailCard?: React.ReactNode;
  /** Shown when data is present: edit form. */
  editCard?: React.ReactNode;
  /** Shown when data is present: destructive actions. */
  dangerZone?: React.ReactNode;
  canDelete?: boolean;
  conflict?: ConflictBannerProps | null;
  headerActions?: React.ReactNode;
  navigationGuard?: React.ReactNode;
  actionBar?: React.ReactNode;
  embedded?: boolean;
  inDrawer?: boolean;
}

export function AdminDetailShell({
  title,
  description,
  backPath,
  backLabel,
  isLoading,
  error,
  hasData,
  detailCard,
  editCard,
  dangerZone,
  canDelete = true,
  conflict,
  headerActions,
  navigationGuard,
  actionBar,
  embedded = false,
  inDrawer = false,
}: AdminDetailShellProps) {
  const { t } = useI18n();
  const visibleDangerZone = canDelete ? dangerZone : undefined;
  if (embedded && !inDrawer) {
    return (
      <>
        {navigationGuard}
        <AsyncResource
          isLoading={isLoading}
          error={error}
          fallback={<Skeleton className="h-64 w-full rounded-xl" />}
        >
          {hasData ? (
            <>
              {conflict ? <ConflictBanner {...conflict} /> : null}
              {editCard}
            </>
          ) : null}
        </AsyncResource>
      </>
    );
  }
  if (inDrawer) {
    return (
      <div className="flex min-w-0 flex-col gap-4">
        {navigationGuard}
        {description ? <p className="text-xs text-muted-foreground">{t(description)}</p> : null}
        {headerActions ? (
          <div className="flex flex-wrap items-center gap-2">{headerActions}</div>
        ) : null}
        <AsyncResource
          isLoading={isLoading}
          error={error}
          fallback={<Skeleton className="h-64 w-full rounded-xl" />}
        >
          {hasData ? (
            <>
              {conflict ? <ConflictBanner {...conflict} /> : null}
              {editCard}
              {detailCard}
              {actionBar}
              {visibleDangerZone ? (
                <Card className="border-destructive/30 bg-destructive/[0.03]">
                  <CardHeader>
                    <CardTitle className="text-sm text-destructive">{t("Danger zone")}</CardTitle>
                  </CardHeader>
                  <CardContent>{visibleDangerZone}</CardContent>
                </Card>
              ) : null}
            </>
          ) : null}
        </AsyncResource>
      </div>
    );
  }
  return (
    <div className="flex min-w-0 flex-col gap-6">
      {navigationGuard}
      <PageHeader
        title={t(title)}
        description={description ? t(description) : undefined}
        backTo={backPath}
        backLabel={backLabel}
        actions={headerActions}
      />
      <AsyncResource
        isLoading={isLoading}
        error={error}
        fallback={
          <div className="grid min-w-0 items-start gap-5 xl:grid-cols-[minmax(0,1fr)_18rem]">
            <Skeleton className="h-72 w-full rounded-xl" />
            <Skeleton className="h-48 w-full rounded-xl" />
          </div>
        }
      >
        {hasData ? (
          <>
            {conflict ? <ConflictBanner {...conflict} /> : null}
            {editCard && detailCard ? (
              <div className="grid min-w-0 items-start gap-5 xl:grid-cols-[minmax(0,1fr)_18rem]">
                <div className="min-w-0">{editCard}</div>
                <aside className="flex min-w-0 flex-col gap-4 xl:sticky xl:top-20">
                  {detailCard}
                </aside>
              </div>
            ) : (
              <>
                {editCard}
                {detailCard}
              </>
            )}
            {actionBar}
            {visibleDangerZone ? (
              <>
                <Separator />
                <Card>
                  <CardHeader>
                    <CardTitle className="text-destructive">{t("Danger zone")}</CardTitle>
                  </CardHeader>
                  <CardContent>{visibleDangerZone}</CardContent>
                </Card>
              </>
            ) : null}
          </>
        ) : null}
      </AsyncResource>
    </div>
  );
}

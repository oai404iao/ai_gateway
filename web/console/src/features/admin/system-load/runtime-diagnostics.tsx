import type { SystemDatabasePoolLoad, SystemLoadReport } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { Badge } from "@/components/ui/badge";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Separator } from "@/components/ui/separator";
import { formatDateTime } from "@/lib/dates";
import { formatBytes, formatInteger } from "@/lib/formatters";
import { MetricRow, UtilizationRow } from "./load-metrics";

function PoolRow({ label, pool }: { label: string; pool: SystemDatabasePoolLoad }) {
  const { t } = useI18n();
  return (
    <UtilizationRow
      label={label}
      percent={pool.utilization_percent}
      description={t("{used} of {capacity} connections in use", {
        used: pool.in_use,
        capacity: pool.capacity,
      })}
    >
      <div className="flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted-foreground tabular-nums">
        <span>
          {t("Open")}: {formatInteger(pool.size)}
        </span>
        <span>
          {t("Idle")}: {formatInteger(pool.idle)}
        </span>
      </div>
    </UtilizationRow>
  );
}

export function RuntimeDiagnostics({ data }: { data: SystemLoadReport }) {
  const { t } = useI18n();
  const pool = data.http_pool;
  const spool = data.image_body_spool;
  const hasSpoolBudget = spool?.capacity_bytes != null;
  const spoolUsage =
    spool?.active_bytes != null && spool.reserved_bytes != null
      ? spool.active_bytes + spool.reserved_bytes
      : null;
  return (
    <details
      className="rounded-2xl border bg-card/50 p-4"
      open={
        !data.configuration.available ||
        data.configuration.unknown ||
        !data.accounting.accounting_available ||
        (data.accounting.reconciliation_required ?? 0) > 0 ||
        (data.accounting.settlement_failures_total ?? 0) > 0 ||
        (spool?.storage_failures_total ?? 0) > 0
      }
    >
      <summary className="cursor-pointer text-sm font-medium text-muted-foreground">
        {t("Advanced runtime diagnostics")}
      </summary>
      <div className="mt-4 grid gap-4 md:grid-cols-2">
        <Card>
          <CardHeader>
            <CardTitle>{t("Runtime configuration")}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            <MetricRow
              label={t("Configuration Available")}
              value={
                <Badge variant={data.configuration.available ? "success" : "destructive"}>
                  {t(data.configuration.available ? "Yes" : "No")}
                </Badge>
              }
            />
            <MetricRow
              label={t("Published Generation")}
              value={formatInteger(data.configuration.generation)}
            />
            <MetricRow
              label={t("Last publication")}
              value={
                data.configuration.generation
                  ? formatDateTime(data.configuration.last_success)
                  : "—"
              }
            />
            <MetricRow
              label={t("Publication status")}
              value={t(
                data.configuration.unknown
                  ? "Commit outcome unknown. Verify the database before restarting. Do not resubmit."
                  : data.configuration.changing
                    ? "Committing"
                    : data.configuration.price_pending ||
                        data.configuration.revision !== data.configuration.applied
                      ? "Committed but not applied. Reload after fixing the configuration."
                      : "Applied",
              )}
            />
            <MetricRow label={t("Failure stage")} value={data.configuration.last_error || "—"} />
          </CardContent>
        </Card>
        <Card>
          <CardHeader>
            <CardTitle>{t("Accounting")}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            <MetricRow
              label={t("Accounting Available")}
              value={
                <Badge variant={data.accounting.accounting_available ? "success" : "destructive"}>
                  {t(data.accounting.accounting_available ? "Yes" : "No")}
                </Badge>
              }
            />
            <Separator />
            <MetricRow
              label={t("Active Intents")}
              value={formatInteger(data.accounting.active_intents)}
            />
            <Separator />
            <MetricRow
              label={t("Pending Financial Retries")}
              value={formatInteger(data.accounting.pending_financial_retries)}
            />
            <Separator />
            <MetricRow
              label={t("Reconciliation Required")}
              value={formatInteger(data.accounting.reconciliation_required)}
              description={t(
                "Includes unresolved requests from previous runs and failed settlements.",
              )}
            />
            <Separator />
            <MetricRow
              label={t("Settled Total")}
              value={formatInteger(data.accounting.settled_total)}
            />
            <Separator />
            <MetricRow
              label={t("Settlement Failures")}
              value={formatInteger(data.accounting.settlement_failures_total)}
            />
          </CardContent>
        </Card>

        <Card>
          <CardHeader>
            <CardTitle>{t("Request logs")}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            <MetricRow
              label={t("Queue Depth")}
              value={formatInteger(data.request_log.queue_depth)}
            />
            <Separator />
            <MetricRow
              label={t("Queue Capacity")}
              value={formatInteger(data.request_log.queue_capacity)}
            />
            <Separator />
            <MetricRow
              label={t("Written Total")}
              value={formatInteger(data.request_log.written_total)}
            />
            <Separator />
            <MetricRow
              label={t("Dropped Total")}
              value={formatInteger(data.request_log.dropped_total)}
            />
            <Separator />
            <MetricRow
              label={t("Write Failures")}
              value={formatInteger(data.request_log.write_failures_total)}
            />
          </CardContent>
        </Card>

        <Card>
          <CardHeader>
            <CardTitle>{t("Images edit body spool")}</CardTitle>
            {hasSpoolBudget && (
              <CardDescription>
                {t("Original uploads and converted files share the same capacity.")}
              </CardDescription>
            )}
            <CardAction>
              {spool?.storage_failures_total == null ? (
                <Badge variant="secondary">{t("Unavailable")}</Badge>
              ) : (
                <Badge variant={spool.storage_failures_total > 0 ? "destructive" : "success"}>
                  {t(spool.storage_failures_total > 0 ? "Failures recorded" : "No failures")}
                </Badge>
              )}
            </CardAction>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            <MetricRow
              label={t("Spool usage / capacity")}
              value={`${formatBytes(spoolUsage)} / ${formatBytes(spool?.capacity_bytes)}`}
              description={t("{written} written · {reserved} reserved", {
                written: formatBytes(spool?.active_bytes),
                reserved: formatBytes(spool?.reserved_bytes),
              })}
            />
            <MetricRow
              label={t("Active temporary files")}
              value={formatInteger(spool?.active_files)}
            />
            <Separator />
            <MetricRow
              label={t("Filesystem free space")}
              value={formatBytes(spool?.available_bytes)}
            />
            <MetricRow label={t("Minimum free space")} value={formatBytes(spool?.min_free_bytes)} />
            <Separator />
            <MetricRow
              label={t("Cumulative temporary files")}
              value={formatInteger(spool?.spooled_total)}
              description={t("{bytes} written since this process started.", {
                bytes: formatBytes(spool?.spooled_bytes_total),
              })}
            />
            <Separator />
            <MetricRow
              label={t("Spool storage failures")}
              value={formatInteger(spool?.storage_failures_total)}
              description={
                hasSpoolBudget
                  ? t("Capacity, free space and I/O failures since process startup.")
                  : undefined
              }
            />
          </CardContent>
        </Card>

        <Card>
          <CardHeader>
            <CardTitle>{t("Database pools")}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            <PoolRow label={t("Control plane")} pool={data.database.control_plane} />
            <Separator />
            <PoolRow label={t("Request log database")} pool={data.database.request_log} />
          </CardContent>
        </Card>

        <Card>
          <CardHeader>
            <CardTitle>{t("Upstream HTTP pools")}</CardTitle>
          </CardHeader>
          <CardContent>
            <dl className="grid gap-4">
              {[
                [t("Active resources"), pool?.active_resources],
                [t("Retired resources (total)"), pool?.retired_resources_total],
                [t("Go transport instances"), pool?.go_transports],
                [t("Go idle connections"), pool?.go_idle_connections],
                [t("Go active leases"), pool?.go_leases],
                [t("Rust remote idle connections"), pool?.rust_idle_connections],
                [t("Rust remote active leases"), pool?.rust_leases],
              ].map(([label, value]) => (
                <div key={String(label)} className="flex items-center justify-between gap-3">
                  <dt className="text-sm text-muted-foreground">{label}</dt>
                  <dd className="font-medium tabular-nums">
                    {typeof value === "number" ? formatInteger(value) : t("Unavailable")}
                  </dd>
                </div>
              ))}
            </dl>
          </CardContent>
        </Card>
      </div>
    </details>
  );
}

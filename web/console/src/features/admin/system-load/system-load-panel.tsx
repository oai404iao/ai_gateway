import { useState } from "react";
import { RefreshCw } from "lucide-react";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Progress } from "@/components/ui/progress";
import { Separator } from "@/components/ui/separator";
import { Spinner } from "@/components/ui/spinner";
import { AsyncResource } from "@/components/shared/async-resource";
import { useSystemLoad } from "@/features/admin/system-load/api";
import type {
  SystemDatabasePoolLoad,
  SystemLoadReport,
  SystemQueueLoad,
  SystemRuntimeLoad,
} from "@/api/types";
import { formatDateTime } from "@/lib/dates";
import {
  formatAgeSeconds,
  formatBytes,
  formatInteger,
  formatNumber,
  formatPercentValue,
} from "@/lib/formatters";
import { type KnownI18nKey, useI18n } from "@/app/i18n";

type BadgeVariant = "default" | "secondary" | "destructive" | "success" | "warning" | "info";

function pressureStatus(value: number | null): {
  label: string;
  variant: BadgeVariant;
} {
  if (value === null) return { label: "Unavailable", variant: "secondary" };
  if (value >= 90) return { label: "Critical", variant: "destructive" };
  if (value >= 70) return { label: "Elevated", variant: "warning" };
  return { label: "Normal", variant: "success" };
}

function MetricCard({
  title,
  value,
  description,
  percent,
}: {
  title: string;
  value: React.ReactNode;
  description: string;
  percent: number | null;
}) {
  const { t } = useI18n();
  const resolvedStatus = pressureStatus(percent);
  return (
    <Card size="sm">
      <CardHeader>
        <CardDescription>{title}</CardDescription>
        <CardAction>
          <Badge variant={resolvedStatus.variant}>{t(resolvedStatus.label)}</Badge>
        </CardAction>
      </CardHeader>
      <CardContent className="flex flex-col gap-2">
        <CardTitle className="text-2xl tabular-nums">{value}</CardTitle>
        {percent !== null ? <Progress value={Math.min(100, Math.max(0, percent))} /> : null}
        <CardDescription className="text-xs">{description}</CardDescription>
      </CardContent>
    </Card>
  );
}

function QueueRow({
  label,
  description,
  queue,
}: {
  label: string;
  description: string;
  queue: SystemQueueLoad;
}) {
  const { t } = useI18n();
  const status = pressureStatus(queue.utilization_percent);
  return (
    <div className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-col gap-1">
          <span className="font-medium">{label}</span>
          <span className="text-xs text-muted-foreground">{description}</span>
        </div>
        <div className="flex items-center gap-2">
          <span className="text-sm tabular-nums">
            {queue.capacity > 0
              ? `${formatInteger(queue.depth)} / ${formatInteger(queue.capacity)}`
              : "—"}
          </span>
          <Badge variant={status.variant}>{t(status.label)}</Badge>
        </div>
      </div>
      {queue.utilization_percent !== null ? <Progress value={queue.utilization_percent} /> : null}
    </div>
  );
}

function MetricRow({
  label,
  value,
  description,
}: {
  label: string;
  value: React.ReactNode;
  description?: string;
}) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-3">
      <div className="flex min-w-0 grow basis-36 flex-col gap-1">
        <span className="font-medium">{label}</span>
        {description && <span className="text-xs text-muted-foreground">{description}</span>}
      </div>
      <span className="text-sm font-medium tabular-nums">{value}</span>
    </div>
  );
}

function ContinuationMetrics({ load }: { load: SystemLoadReport["responses_continuation"] }) {
  const { t } = useI18n();
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("Responses HTTP continuation")}</CardTitle>
        <CardDescription>
          {t("Current bridge pool and continuation decisions since startup.")}
        </CardDescription>
      </CardHeader>
      <CardContent>
        {!load ? (
          t("Unavailable")
        ) : (
          <div className="grid gap-x-10 gap-y-3 lg:grid-cols-2">
            <MetricRow
              label={t("Idle / in flight / shadow")}
              value={[load.idle, load.in_flight, load.shadow_entries].join(" / ")}
            />
            <MetricRow
              label={t("Eligible / observed")}
              value={`${load.eligible_total} / ${load.observe_total}`}
            />
            <MetricRow
              label={t("Potential deltas (observe)")}
              value={formatInteger(load.would_delta_total)}
            />
            <MetricRow label={t("Actual WS deltas")} value={formatInteger(load.ws_delta_total)} />
            <MetricRow
              label={t("Full HTTP / full WS")}
              value={`${load.http_full_total} / ${load.ws_full_total}`}
            />
            <MetricRow label={t("WS upgrades")} value={formatInteger(load.ws_upgrade_total)} />
            <MetricRow
              label={t("Pre-write fallback / WS lost")}
              value={`${load.ws_prewrite_fallback_total} / ${load.ws_lost_total}`}
            />
            <details className="lg:col-span-2">
              <summary className="cursor-pointer text-sm">{t("Decision reasons")}</summary>
              {Object.entries(load.reasons_total ?? {}).map(([key, value]) => (
                <MetricRow key={key} label={key} value={formatInteger(value)} />
              ))}
            </details>
          </div>
        )}
      </CardContent>
    </Card>
  );
}

type DrainStops = SystemRuntimeLoad["drain_stops_total"];

const drainReasons = [
  ["completed", "Completed: {count}"],
  ["failed", "Failed: {count}"],
  ["incomplete", "Incomplete: {count}"],
  ["interrupted", "Interrupted: {count}"],
  ["usage", "Final usage: {count}"],
  ["malformed", "Malformed response: {count}"],
  ["events", "Event limit: {count}"],
  ["bytes", "Byte limit: {count}"],
  ["upstream_closed", "Upstream closed: {count}"],
  ["shutdown", "Shutdown: {count}"],
  ["request_deadline", "Request deadline: {count}"],
  ["timeout", "Drain timeout: {count}"],
  ["idle", "Upstream idle: {count}"],
  ["interrupt_write_failed", "Interrupt write failed: {count}"],
  ["invalid_interrupt_event", "Invalid interrupt event: {count}"],
] as const satisfies ReadonlyArray<[keyof NonNullable<DrainStops>, KnownI18nKey]>;

function DrainStopsRow({ stops }: { stops: DrainStops }) {
  const { t } = useI18n();
  const details = [];
  let total = 0;
  if (stops) {
    for (const [reason, label] of drainReasons) {
      const count = stops[reason] ?? 0;
      total += count;
      if (count > 0) details.push(t(label, { count: formatInteger(count) }));
    }
  }
  return (
    <MetricRow
      label={t("Drain stops")}
      value={formatInteger(stops ? total : null)}
      description={details.join(" · ")}
    />
  );
}

function InstanceLoad({ runtime, websocket }: Pick<SystemLoadReport, "runtime" | "websocket">) {
  const { t } = useI18n();
  return (
    <>
      <Card>
        <CardHeader>
          <CardTitle>{t("Instance limits")}</CardTitle>
          <CardDescription>
            {t(
              "Current usage / limit. Image and draining requests count toward the in-flight total.",
            )}
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <MetricRow
            label={t("In-flight requests")}
            value={`${formatInteger(runtime.in_flight_requests)} / ${formatInteger(runtime.max_in_flight_requests)}`}
            description={t("{routing} routed upstream · {window} in RPM windows", {
              routing: formatInteger(runtime.routing_in_flight_requests),
              window: formatInteger(runtime.requests_in_current_windows),
            })}
          />
          <MetricRow
            label={t("In-flight image requests")}
            value={`${formatInteger(runtime.in_flight_image_requests)} / ${formatInteger(runtime.max_image_requests)}`}
          />
          <MetricRow
            label={t("Requests draining")}
            value={formatInteger(runtime.draining_requests)}
          />
          <MetricRow
            label={t("Active downstream sessions")}
            value={`${formatInteger(websocket.active_downstream_sessions)} / ${formatInteger(websocket.max_downstream_sessions)}`}
            description={t("Admitted WebSocket handshakes and open connections.")}
          />
          <MetricRow
            label={t("Decoded input")}
            value={`${formatBytes(runtime.decoded_input_bytes)} / ${formatBytes(runtime.max_decoded_input_bytes)}`}
            description={t("Buffered HTTP JSON and WebSocket request payloads.")}
          />
        </CardContent>
      </Card>
      <Card>
        <CardHeader>
          <CardTitle>{t("Resource events")}</CardTitle>
          <CardDescription>
            {t("Totals since process startup. Rejections exclude API key limits.")}
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-3">
          <MetricRow
            label={t("In-flight limit rejections")}
            value={formatInteger(runtime.rejected_in_flight_total)}
          />
          <MetricRow
            label={t("Image limit rejections")}
            value={formatInteger(runtime.rejected_images_total)}
          />
          <MetricRow
            label={t("Input budget rejections")}
            value={formatInteger(runtime.rejected_input_total)}
          />
          <MetricRow
            label={t("Downstream session rejections")}
            value={formatInteger(websocket.rejected_downstream_sessions_total)}
          />
          <MetricRow
            label={t("Skipped probe rounds")}
            value={formatInteger(runtime.skipped_probe_rounds_total)}
          />
          <MetricRow
            label={t("Upload timeouts")}
            value={formatInteger(runtime.upload_timeouts_total)}
            description={t("{time} without upload progress", {
              time: formatAgeSeconds(runtime.upload_idle_timeout_seconds),
            })}
          />
          <MetricRow
            label={t("Downstream idle timeouts")}
            value={formatInteger(websocket.downstream_idle_timeouts_total)}
            description={t("{time} waiting for a turn", {
              time: formatAgeSeconds(websocket.downstream_idle_timeout_seconds),
            })}
          />
          <DrainStopsRow stops={runtime.drain_stops_total} />
        </CardContent>
      </Card>
    </>
  );
}

function PoolRow({ label, pool }: { label: string; pool: SystemDatabasePoolLoad }) {
  const { t } = useI18n();
  const status = pressureStatus(pool.utilization_percent);
  return (
    <div className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-col gap-1">
          <span className="font-medium">{label}</span>
          <span className="text-xs text-muted-foreground">
            {t("{used} of {capacity} connections in use", {
              used: pool.in_use,
              capacity: pool.capacity,
            })}
          </span>
        </div>
        <Badge variant={status.variant}>{t(status.label)}</Badge>
      </div>
      {pool.utilization_percent !== null ? <Progress value={pool.utilization_percent} /> : null}
      <div className="flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted-foreground tabular-nums">
        <span>
          {t("Open")}: {formatInteger(pool.size)}
        </span>
        <span>
          {t("Idle")}: {formatInteger(pool.idle)}
        </span>
      </div>
    </div>
  );
}

export function SystemLoadPanel() {
  const query = useSystemLoad();
  const { t } = useI18n();
  const data = query.data;
  const pool = data?.http_pool;
  const spool = data?.image_body_spool;
  const hasSpoolBudget = spool?.capacity_bytes != null;
  const spoolUsage =
    spool?.active_bytes != null && spool.reserved_bytes != null
      ? spool.active_bytes + spool.reserved_bytes
      : null;
  const [refreshing, setRefreshing] = useState(false);
  const handleRefresh = async () => {
    setRefreshing(true);
    try {
      await query.refetch();
    } finally {
      setRefreshing(false);
    }
  };

  return (
    <div className="flex flex-col gap-6">
      <Card>
        <CardHeader>
          <CardTitle>{t("Current instance")}</CardTitle>
          <CardDescription>
            {t("Metrics for this instance refresh every 5 seconds.")}
          </CardDescription>
          <CardAction>
            <Button
              variant="outline"
              size="sm"
              disabled={query.isPending || refreshing}
              onClick={() => void handleRefresh()}
            >
              {refreshing ? (
                <Spinner data-icon="inline-start" />
              ) : (
                <RefreshCw data-icon="inline-start" />
              )}
              {t("Refresh")}
            </Button>
          </CardAction>
        </CardHeader>
        <CardContent>
          <AsyncResource isLoading={query.isLoading} error={query.error}>
            {data ? (
              <div className="flex flex-wrap gap-x-6 gap-y-2 text-sm text-muted-foreground">
                <span>
                  {t("Last sampled")}: {formatDateTime(data.sampled_at)}
                </span>
                <span>
                  {t("Gateway uptime")}: {formatAgeSeconds(data.uptime_seconds)}
                </span>
                <span>
                  {t("Started")}: {formatDateTime(data.started_at)}
                </span>
              </div>
            ) : null}
          </AsyncResource>
        </CardContent>
      </Card>

      {data ? (
        <>
          <div className="grid gap-3 sm:grid-cols-2 xl:grid-cols-4">
            <MetricCard
              title={t("Host CPU")}
              value={formatPercentValue(data.host.cpu_usage_percent)}
              description={t("{count} logical CPUs · load {one} / {five} / {fifteen}", {
                count: formatInteger(data.host.logical_cpu_count),
                one: formatNumber(data.host.load_average_1m),
                five: formatNumber(data.host.load_average_5m),
                fifteen: formatNumber(data.host.load_average_15m),
              })}
              percent={data.host.cpu_usage_percent}
            />
            <MetricCard
              title={t("Host memory")}
              value={formatPercentValue(data.host.memory_usage_percent)}
              description={`${formatBytes(data.host.memory_used_bytes)} / ${formatBytes(
                data.host.memory_total_bytes,
              )}`}
              percent={data.host.memory_usage_percent}
            />
            <MetricCard
              title={t("Gateway CPU")}
              value={formatPercentValue(data.process.cpu_usage_percent)}
              description={t("Share of total host CPU capacity.")}
              percent={data.process.cpu_usage_percent}
            />
            <MetricCard
              title={t("Gateway memory")}
              value={formatBytes(data.process.resident_memory_bytes)}
              description={t("{percent} of host memory (RSS).", {
                percent: formatPercentValue(data.process.resident_memory_percent),
              })}
              percent={data.process.resident_memory_percent}
            />
          </div>

          <div className="grid gap-6 xl:grid-cols-2">
            <InstanceLoad runtime={data.runtime} websocket={data.websocket} />
            <Card>
              <CardHeader>
                <CardTitle>{t("Bounded queues")}</CardTitle>
              </CardHeader>
              <CardContent className="flex flex-col gap-4">
                <QueueRow
                  label={t("Automatic disable")}
                  description={t("Upstream error events waiting for control-plane changes.")}
                  queue={data.queues.automatic_disable}
                />
              </CardContent>
            </Card>

            <Card>
              <CardHeader>
                <CardTitle>{t("Runtime state")}</CardTitle>
              </CardHeader>
              <CardContent>
                <dl className="grid gap-4 sm:grid-cols-2">
                  {[
                    [t("Tracked API keys"), data.runtime.tracked_api_keys],
                    [t("Tracked channels"), data.runtime.tracked_channels],
                    [t("Cooling down"), data.runtime.cooling_down_channels],
                    [t("Half-open"), data.runtime.half_open_channels],
                    [t("Affinity entries"), data.runtime.session_affinity_entries],
                    [t("Open file descriptors"), data.process.open_file_descriptors],
                    [t("Threads"), data.process.threads],
                  ].map(([label, value]) => (
                    <div key={String(label)} className="flex items-center justify-between gap-3">
                      <dt className="text-sm text-muted-foreground">{label}</dt>
                      <dd className="font-medium tabular-nums">
                        {formatInteger(typeof value === "number" ? value : null)}
                      </dd>
                    </div>
                  ))}
                </dl>
              </CardContent>
            </Card>

            <Card className="xl:col-span-2">
              <CardHeader>
                <CardTitle>{t("Responses WebSocket pool")}</CardTitle>
              </CardHeader>
              <CardContent className="grid gap-4 md:grid-cols-2">
                <div className="flex flex-col gap-4">
                  <MetricRow
                    label={t("Leased upstream connections")}
                    value={formatInteger(data.websocket.leased_upstream_connections)}
                  />
                  <Separator />
                  <div className="flex flex-col gap-2">
                    <MetricRow
                      label={t("Idle upstream pool")}
                      value={`${formatInteger(data.websocket.idle_upstream_connections)} / ${formatInteger(data.websocket.pool_capacity)}`}
                      description={t("Clean upstream connections available for exact-key reuse.")}
                    />
                    {data.websocket.idle_pool_utilization_percent !== null ? (
                      <Progress value={data.websocket.idle_pool_utilization_percent} />
                    ) : null}
                  </div>
                </div>

                <div className="flex flex-col gap-4">
                  <MetricRow
                    label={t("Pool hits / misses")}
                    value={`${formatInteger(data.websocket.pool_hits_total)} / ${formatInteger(data.websocket.pool_misses_total)}`}
                    description={t("Cumulative exact-key reuse lookups for this process.")}
                  />
                  <Separator />
                  <MetricRow
                    label={t("Discarded connections")}
                    value={formatInteger(data.websocket.pool_discarded_total)}
                    description={t(
                      "Closed, expired, replaced, or otherwise non-reusable connections.",
                    )}
                  />
                  <Separator />
                  <MetricRow
                    label={t("Pool policy")}
                    value={`${formatAgeSeconds(data.websocket.idle_timeout_seconds)} / ${formatAgeSeconds(
                      data.websocket.max_connection_age_seconds,
                    )}`}
                    description={t("Idle timeout / maximum connection age.")}
                  />
                </div>
              </CardContent>
            </Card>
          </div>

          <ContinuationMetrics load={data.responses_continuation} />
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
                  <MetricRow
                    label={t("Failure stage")}
                    value={data.configuration.last_error || "—"}
                  />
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
                      <Badge
                        variant={data.accounting.accounting_available ? "success" : "destructive"}
                      >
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
                  <MetricRow
                    label={t("Minimum free space")}
                    value={formatBytes(spool?.min_free_bytes)}
                  />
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
        </>
      ) : null}
    </div>
  );
}

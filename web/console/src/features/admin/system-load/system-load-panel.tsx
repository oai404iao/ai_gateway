import { useState } from "react";
import { RefreshCw } from "lucide-react";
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
import type { SystemLoadReport, SystemRuntimeLoad } from "@/api/types";
import { formatDateTime } from "@/lib/dates";
import {
  formatAgeSeconds,
  formatBytes,
  formatInteger,
  formatNumber,
  formatPercentValue,
} from "@/lib/formatters";
import { type KnownI18nKey, useI18n } from "@/app/i18n";
import { MetricCard, MetricRow, UtilizationRow } from "./load-metrics";
import { RuntimeDiagnostics } from "./runtime-diagnostics";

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
              <summary className="cursor-pointer text-sm">
                {t("Bridge decisions and retention failures")}
              </summary>
              <p className="my-2 text-xs text-muted-foreground">
                {t(
                  "One request can count in both categories. output_unproven includes the individual proof failures below.",
                )}
              </p>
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

export function SystemLoadPanel() {
  const query = useSystemLoad();
  const { t } = useI18n();
  const data = query.data;
  const queue = data?.queues.automatic_disable;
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
              description={t(
                "{count} logical CPUs · Load average (1/5/15 min): {one} / {five} / {fifteen}",
                {
                  count: formatInteger(data.host.logical_cpu_count),
                  one: formatNumber(data.host.load_average_1m),
                  five: formatNumber(data.host.load_average_5m),
                  fifteen: formatNumber(data.host.load_average_15m),
                },
              )}
              percent={data.host.cpu_usage_percent}
            />
            <MetricCard
              title={t("Host memory")}
              description={`${formatBytes(data.host.memory_used_bytes)} / ${formatBytes(
                data.host.memory_total_bytes,
              )}`}
              percent={data.host.memory_usage_percent}
            />
            <MetricCard
              title={t("Gateway CPU")}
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
                {queue && (
                  <UtilizationRow
                    label={t("Automatic disable")}
                    description={t("Upstream error events waiting for control-plane changes.")}
                    percent={queue.utilization_percent}
                    value={
                      queue.capacity > 0
                        ? `${formatInteger(queue.depth)} / ${formatInteger(queue.capacity)}`
                        : "—"
                    }
                  />
                )}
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
                      <Progress
                        aria-label={t("Idle upstream pool")}
                        value={data.websocket.idle_pool_utilization_percent}
                      />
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
          <RuntimeDiagnostics data={data} />
        </>
      ) : null}
    </div>
  );
}

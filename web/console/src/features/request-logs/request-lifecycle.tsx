import type { RequestLogDiagnostics } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { DetailField } from "@/components/shared/detail-field";
import { formatDateTime } from "@/lib/dates";
import { formatDurationMs } from "@/lib/formatters";

import {
  exclusion,
  failureKind,
  failureScope,
  halfOpen,
  pick,
  retry,
  routingLabel,
  routingStop,
  stopReason,
} from "./routing-labels";

type Lifecycle = NonNullable<RequestLogDiagnostics["lifecycle"]>;

const fields = "grid grid-cols-2 gap-3 rounded-lg border bg-muted/20 p-3 [&>div]:min-w-0";

export function RequestLifecycle({ life }: { life: Lifecycle }) {
  const { t } = useI18n();
  const excluded = Object.entries(life.excluded ?? {});
  const timestamp = (value: string) => <time dateTime={value}>{formatDateTime(value, true)}</time>;
  return (
    <>
      <section className="flex flex-col gap-1.5">
        <h3 className="text-xs font-medium text-muted-foreground">{t("Stage durations")}</h3>
        <dl className={fields}>
          <DetailField label={t("Preparation")} value={formatDurationMs(life.prepare_ms)} />
          <DetailField label={t("Upstream TTFB")} value={formatDurationMs(life.ttfb_ms)} />
          <DetailField label={t("Generation")} value={formatDurationMs(life.generation_ms)} />
          <DetailField label={t("Delivery")} value={formatDurationMs(life.delivery_ms)} />
          {life.drain_ms != null && (
            <DetailField label={t("Drain")} value={formatDurationMs(life.drain_ms)} />
          )}
          {life.drain_reason && (
            <DetailField label={t("Drain reason")} value={life.drain_reason} mono />
          )}
          {life.usage_source && (
            <DetailField label={t("Usage source")} value={life.usage_source} mono />
          )}
        </dl>
      </section>
      <details className="rounded-lg border bg-muted/20 p-3">
        <summary className="cursor-pointer text-xs font-medium text-muted-foreground">
          {t("Time from request start")}
        </summary>
        <dl className="mt-3 grid grid-cols-2 gap-3 [&>div]:min-w-0">
          <DetailField label={t("Admitted")} value={formatDurationMs(life.admitted_ms)} />
          <DetailField label={t("Routed")} value={formatDurationMs(life.routed_ms)} />
          <DetailField label={t("Dispatched")} value={formatDurationMs(life.dispatched_ms)} />
          <DetailField
            label={t("Headers received")}
            value={formatDurationMs(life.upstream_headers_ms)}
          />
          <DetailField label={t("First event (TTFE)")} value={formatDurationMs(life.ttfe_ms)} />
          <DetailField label={t("First output (TTFT)")} value={formatDurationMs(life.ttft_ms)} />
          <DetailField
            label={t("First client write")}
            value={formatDurationMs(life.first_write_ms)}
          />
          <DetailField
            label={t("Upstream terminal")}
            value={formatDurationMs(life.upstream_terminal_ms)}
          />
          <DetailField label={t("Delivery ended")} value={formatDurationMs(life.delivery_end_ms)} />
        </dl>
      </details>
      {(life.routing_stop || life.earliest_retry_at || excluded.length > 0) && (
        <section className="flex flex-col gap-1.5">
          <h3 className="text-xs font-medium text-muted-foreground">{t("Routing decisions")}</h3>
          <dl className={fields}>
            {life.routing_stop && (
              <DetailField
                label={t("Why no attempt started")}
                value={t(routingLabel(routingStop, life.routing_stop))}
              />
            )}
            {life.earliest_retry_at && (
              <DetailField
                label={t("Earliest retry time among exclusions (not guaranteed)")}
                value={timestamp(life.earliest_retry_at)}
              />
            )}
            {excluded.length > 0 && (
              <DetailField
                className="col-span-2"
                label={t("Exclusions across all routing passes")}
                value={
                  <ul>
                    {excluded.map(([reason, count]) => (
                      <li key={reason} className="flex justify-between gap-2">
                        <span>{t(routingLabel(exclusion, reason))}</span>
                        <span className="tabular-nums">{count}</span>
                      </li>
                    ))}
                  </ul>
                }
              />
            )}
          </dl>
        </section>
      )}
      {life.attempts_truncated && (
        <p className="text-xs text-muted-foreground">
          {t("Only the first 15 attempts and the last attempt are shown.")}
        </p>
      )}
      {life.attempts.map((a) => (
        <section key={a.number} className="flex flex-col gap-1.5">
          <h3 className="text-xs font-medium text-muted-foreground">
            {t("Attempt {number}", { number: a.number })}
          </h3>
          <dl className={fields}>
            <DetailField label={t("Started")} value={formatDateTime(a.started_at)} />
            <DetailField label={t("Duration")} value={formatDurationMs(a.duration_ms)} />
            <DetailField label={t("Channel ID")} value={a.channel_id || "—"} mono />
            <DetailField label={t("Provider")} value={a.provider || "—"} />
            <DetailField label={t("Upstream model")} value={a.upstream_model || "—"} />
            <DetailField label={t("Transport")} value={a.transport || "—"} />
            {a.priority != null && <DetailField label={t("Priority")} value={a.priority} />}
            {a.pick && (
              <DetailField label={t("Selection method")} value={t(routingLabel(pick, a.pick))} />
            )}
            {a.half_open && (
              <DetailField
                label={t("Half-open trial")}
                value={t(routingLabel(halfOpen, a.half_open))}
              />
            )}
            <DetailField label={t("Dispatch state")} value={a.dispatch_state || "—"} mono />
            <DetailField label={t("Upstream status")} value={a.status_code ?? "—"} mono />
            {a.error_code && <DetailField label={t("Error code")} value={a.error_code} mono />}
            {a.failure_kind && (
              <DetailField
                label={t("Failure type")}
                value={t(routingLabel(failureKind, a.failure_kind))}
              />
            )}
            {a.failure_scope && (
              <DetailField
                label={t("Failure scope")}
                value={t(routingLabel(failureScope, a.failure_scope))}
              />
            )}
            {a.cooldown_until && (
              <DetailField label={t("Cooldown until")} value={timestamp(a.cooldown_until)} />
            )}
            {a.retry && (
              <DetailField label={t("Retry decision")} value={t(routingLabel(retry, a.retry))} />
            )}
            {a.stop_reason && (
              <DetailField
                label={t("Stop reason")}
                value={t(routingLabel(stopReason, a.stop_reason))}
              />
            )}
            {a.retry_reason && (
              <DetailField label={t("Retry reason")} value={a.retry_reason} mono />
            )}
          </dl>
        </section>
      ))}
    </>
  );
}

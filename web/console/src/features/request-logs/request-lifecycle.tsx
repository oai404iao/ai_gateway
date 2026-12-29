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
        <h3 className="text-xs font-medium text-muted-foreground">
          {t("Time from request start")}
        </h3>
        <dl className={fields}>
          <DetailField label="Admitted" value={formatDurationMs(life.admitted_ms)} />
          <DetailField label="Routed" value={formatDurationMs(life.routed_ms)} />
          <DetailField label="Dispatched" value={formatDurationMs(life.dispatched_ms)} />
          <DetailField
            label="Headers received"
            value={formatDurationMs(life.upstream_headers_ms)}
          />
          <DetailField label="First event (TTFE)" value={formatDurationMs(life.ttfe_ms)} />
          <DetailField label="First output (TTFT)" value={formatDurationMs(life.ttft_ms)} />
          <DetailField label="First client write" value={formatDurationMs(life.first_write_ms)} />
          <DetailField
            label="Upstream terminal"
            value={formatDurationMs(life.upstream_terminal_ms)}
          />
          <DetailField label="Delivery ended" value={formatDurationMs(life.delivery_end_ms)} />
        </dl>
      </section>
      <section className="flex flex-col gap-1.5">
        <h3 className="text-xs font-medium text-muted-foreground">{t("Stage durations")}</h3>
        <dl className={fields}>
          <DetailField label="Preparation" value={formatDurationMs(life.prepare_ms)} />
          <DetailField label="Upstream TTFB" value={formatDurationMs(life.ttfb_ms)} />
          <DetailField label="Generation" value={formatDurationMs(life.generation_ms)} />
          <DetailField label="Delivery" value={formatDurationMs(life.delivery_ms)} />
          <DetailField label="Drain" value={formatDurationMs(life.drain_ms)} />
          <DetailField label="Drain reason" value={life.drain_reason ?? "—"} mono />
          <DetailField label="Usage source" value={life.usage_source ?? "—"} mono />
        </dl>
      </section>
      {(life.routing_stop || life.earliest_retry_at || excluded.length > 0) && (
        <section className="flex flex-col gap-1.5">
          <h3 className="text-xs font-medium text-muted-foreground">{t("Routing decisions")}</h3>
          <dl className={fields}>
            {life.routing_stop && (
              <DetailField
                label="Why no attempt started"
                value={t(routingLabel(routingStop, life.routing_stop))}
              />
            )}
            {life.earliest_retry_at && (
              <DetailField
                label="Earliest retry time among exclusions (not guaranteed)"
                value={timestamp(life.earliest_retry_at)}
              />
            )}
            {excluded.length > 0 && (
              <DetailField
                className="col-span-2"
                label="Exclusions across all routing passes"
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
            <DetailField label="Started" value={formatDateTime(a.started_at)} />
            <DetailField label="Duration" value={formatDurationMs(a.duration_ms)} />
            <DetailField label="Channel ID" value={a.channel_id || "—"} mono />
            <DetailField label="Provider" value={a.provider || "—"} />
            <DetailField label="Upstream model" value={a.upstream_model || "—"} />
            <DetailField label="Transport" value={a.transport || "—"} />
            {a.priority != null && <DetailField label="Priority" value={a.priority} />}
            {a.pick && (
              <DetailField label="Selection method" value={t(routingLabel(pick, a.pick))} />
            )}
            {a.half_open && (
              <DetailField label="Half-open trial" value={t(routingLabel(halfOpen, a.half_open))} />
            )}
            <DetailField label="Dispatch state" value={a.dispatch_state || "—"} mono />
            <DetailField label="Upstream status" value={a.status_code ?? "—"} mono />
            <DetailField label="Error code" value={a.error_code ?? "—"} mono />
            {a.failure_kind && (
              <DetailField
                label="Failure type"
                value={t(routingLabel(failureKind, a.failure_kind))}
              />
            )}
            {a.failure_scope && (
              <DetailField
                label="Failure scope"
                value={t(routingLabel(failureScope, a.failure_scope))}
              />
            )}
            {a.cooldown_until && (
              <DetailField label="Cooldown until" value={timestamp(a.cooldown_until)} />
            )}
            {a.retry && (
              <DetailField label="Retry decision" value={t(routingLabel(retry, a.retry))} />
            )}
            {a.stop_reason && (
              <DetailField label="Stop reason" value={t(routingLabel(stopReason, a.stop_reason))} />
            )}
            <DetailField label="Retry reason" value={a.retry_reason ?? "—"} mono />
          </dl>
        </section>
      ))}
    </>
  );
}

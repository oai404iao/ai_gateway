import { ExternalLink } from "lucide-react";
import { Link } from "react-router";
import type { RequestLogView } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { DetailField } from "@/components/shared/detail-field";
import { Badge } from "@/components/ui/badge";
import { formatDateTime } from "@/lib/dates";
import { billingModeLabel } from "@/lib/billing-mode";
import { formatDecimal, formatDurationMs, formatExactDecimal } from "@/lib/formatters";
import { routeLabel, outcomeLabel, outcomeVariant } from "@/lib/permissions";
import { dispatchLabel } from "./request-logs-filters";
import {
  requestAmount,
  RequestCost,
  RequestDuration,
  RequestModel,
  RequestSession,
  requestProtocolLabel,
  TokenBreakdown,
} from "./request-logs-cells";

function LatencyBreakdown({ log }: { log: RequestLogView }) {
  const { t } = useI18n();
  const totalMs = log.total_duration_ms;
  if (totalMs == null || totalMs <= 0) return null;

  const ttftMs = log.ttft_ms != null && log.ttft_ms >= 0 ? Math.min(log.ttft_ms, totalMs) : null;

  return (
    <div className="mb-4 rounded-2xl border bg-muted/40 p-1">
      <div className="rounded-xl border bg-card p-3.5 shadow-xs">
        <div className="flex items-baseline justify-between gap-2">
          <span className="text-xs font-medium text-muted-foreground">
            {t("Latency breakdown")}
          </span>
          <span className="font-mono text-xs font-semibold tabular-nums text-foreground">
            {formatDurationMs(totalMs)}
          </span>
        </div>
        {ttftMs != null ? (
          <>
            <div
              className="mt-2.5 flex h-2 w-full overflow-hidden rounded-full bg-muted"
              aria-hidden="true"
            >
              <div
                className="h-full bg-primary"
                style={{ width: `${(ttftMs / totalMs) * 100}%` }}
              />
              <div className="h-full flex-1 bg-info/70" />
            </div>
            <div className="mt-2.5 flex flex-wrap items-center justify-between gap-x-3 gap-y-1 font-mono text-[11px] tabular-nums text-muted-foreground">
              <span className="inline-flex items-center gap-1.5">
                <span className="size-2 rounded-full bg-primary" aria-hidden="true" />
                {t("Recorded TTFT")}: {formatDurationMs(ttftMs)}
              </span>
              <span className="inline-flex items-center gap-1.5">
                <span className="size-2 rounded-full bg-info/70" aria-hidden="true" />
                {t("After TTFT")}: {formatDurationMs(totalMs - ttftMs)}
              </span>
            </div>
          </>
        ) : null}
      </div>
    </div>
  );
}

export function LogOverview({ log, isSystemView }: { log: RequestLogView; isSystemView: boolean }) {
  const { t } = useI18n();
  return (
    <>
      <LatencyBreakdown log={log} />
      <div className="rounded-2xl border bg-muted/40 p-1">
        <dl className="grid grid-cols-1 gap-x-3 gap-y-4 rounded-xl border bg-card p-4 shadow-xs sm:grid-cols-2 [&>div]:min-w-0">
          <DetailField label="Started" value={formatDateTime(log.started_at, true)} />
          <DetailField
            label="Model"
            value={
              <div className="flex flex-col items-start gap-1">
                <RequestModel log={log} />
                {isSystemView ? (
                  <Link
                    to={`/admin/models?q=${encodeURIComponent(log.client_model)}`}
                    className="inline-flex items-center gap-1 text-xs text-primary underline-offset-4 hover:underline"
                  >
                    {t("Inspect model")}
                    <ExternalLink className="size-3 shrink-0" aria-hidden />
                  </Link>
                ) : null}
              </div>
            }
          />
          <DetailField
            label="Operation"
            value={routeLabel(log.api_operation, log.target_operation)}
          />
          <DetailField label="Protocol" value={requestProtocolLabel(log.request_protocol, t)} />
          {log.dispatch && <DetailField label="Dispatch" value={dispatchLabel(log.dispatch)} />}
          {log.bridge_reason && (
            <DetailField label="Bridge decision" value={log.bridge_reason} mono />
          )}
          {log.bridge_finish_reason && (
            <DetailField label="Retention failure" value={log.bridge_finish_reason} mono />
          )}
          <DetailField label="Service tier" value={log.service_tier ?? "—"} mono />
          {log.requested_service_tier && log.requested_service_tier !== log.service_tier ? (
            <DetailField label="Requested service tier" value={log.requested_service_tier} mono />
          ) : null}
          <DetailField
            className="col-span-full"
            label="Client / session"
            value={<RequestSession log={log} />}
          />
          {isSystemView ? (
            <>
              <DetailField
                label="Channel"
                value={
                  log.channel_name ? (
                    <Link
                      to="/admin/routing/channels"
                      title={t("Inspect channel")}
                      className="inline-flex max-w-full items-center gap-1 text-primary underline-offset-4 hover:underline"
                    >
                      <span className="wrap-anywhere">{log.channel_name}</span>
                      <ExternalLink className="size-3 shrink-0" aria-hidden />
                    </Link>
                  ) : (
                    "—"
                  )
                }
              />
              <DetailField label="Credential" value={log.upstream_credential_id ?? "—"} mono />
              <DetailField label="Provider" value={log.provider_kind ?? "—"} />
              {log.allow_extra_credits != null ||
              log.expected_funding_source != null ||
              log.actual_funding_source != null ||
              log.credits_cost != null ||
              log.credits_unit != null ? (
                <>
                  <DetailField
                    label="Allow extra Credits"
                    value={
                      log.allow_extra_credits == null
                        ? "—"
                        : t(log.allow_extra_credits ? "Enabled" : "Disabled")
                    }
                  />
                  <DetailField
                    label="Routing basis"
                    value={
                      log.expected_funding_source
                        ? t(log.expected_funding_source.replaceAll("_", " "))
                        : "—"
                    }
                  />
                  <DetailField
                    label="Provider-reported source"
                    value={
                      log.actual_funding_source
                        ? t(log.actual_funding_source.replaceAll("_", " "))
                        : "—"
                    }
                  />
                  <DetailField
                    label="Provider-reported Credits cost"
                    value={
                      log.credits_cost == null && log.credits_unit == null
                        ? "—"
                        : [formatExactDecimal(log.credits_cost, ""), log.credits_unit]
                            .filter((part) => part != null && part !== "")
                            .join(" ")
                    }
                  />
                </>
              ) : null}
              <DetailField
                label="User"
                value={
                  log.user_name ? (
                    <Link
                      to={`/admin/users?q=${encodeURIComponent(log.user_name)}`}
                      title={t("Inspect user")}
                      className="inline-flex max-w-full items-center gap-1 text-primary underline-offset-4 hover:underline"
                    >
                      <span className="wrap-anywhere">{log.user_name}</span>
                      <ExternalLink className="size-3 shrink-0" aria-hidden />
                    </Link>
                  ) : (
                    "—"
                  )
                }
              />
            </>
          ) : null}
          <DetailField
            label="Outcome"
            value={<Badge variant={outcomeVariant(log.outcome)}>{outcomeLabel(log.outcome)}</Badge>}
          />
          <DetailField
            className="col-span-full"
            label="Tokens"
            value={<TokenBreakdown log={log} />}
          />
          {log.billing_mode && log.billing_mode !== "token" ? (
            <DetailField
              label={billingModeLabel(log.billing_mode)}
              value={`${formatDecimal(log.billable_units, { maximumFractionDigits: 6 })} × ${formatDecimal(log.flat_unit_price, { maximumFractionDigits: 12 })} USD`}
            />
          ) : null}
          {isSystemView && (
            <>
              <DetailField
                label="Upstream outcome"
                value={log.upstream_outcome ? t(log.upstream_outcome) : "—"}
              />
              <DetailField
                label="Delivery outcome"
                value={log.delivery_outcome ? t(log.delivery_outcome) : "—"}
              />
              <DetailField label="Upstream status" value={log.upstream_status_code ?? "—"} />
              <DetailField label="Usage state" value={log.usage_state ? t(log.usage_state) : "—"} />
              {log.calculated_amount != null &&
              formatExactDecimal(log.calculated_amount) !== formatExactDecimal(log.cost_amount) ? (
                <DetailField
                  label="Gateway estimate"
                  value={requestAmount(log.calculated_amount)}
                />
              ) : null}
            </>
          )}
          <DetailField
            label={isSystemView ? "Customer charge" : "Cost"}
            value={<RequestCost log={log} exact={isSystemView} />}
          />
          <DetailField label="Duration" value={<RequestDuration log={log} />} />
          <DetailField
            label={isSystemView ? "Client status" : "HTTP"}
            value={log.response_status_code ?? "—"}
          />
          {log.error_code?.trim() && <DetailField label="Error code" value={log.error_code} mono />}
          {log.error_summary?.trim() && (
            <DetailField
              className="col-span-full"
              label="Error detail"
              value={<span className="whitespace-pre-wrap wrap-anywhere">{log.error_summary}</span>}
            />
          )}
          <DetailField label="Completed" value={formatDateTime(log.completed_at, true)} />
        </dl>
      </div>
    </>
  );
}

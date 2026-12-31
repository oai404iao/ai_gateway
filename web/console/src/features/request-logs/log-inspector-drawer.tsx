import { useEffect, useId, useState } from "react";
import { Check, Copy, Download, ExternalLink } from "lucide-react";
import { Link } from "react-router";
import type { RequestLogDiagnostics, RequestLogView } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { AsyncResource } from "@/components/shared/async-resource";
import { ContextDrawer } from "@/components/shared/context-drawer";
import { DetailField } from "@/components/shared/detail-field";
import { EmptyState } from "@/components/shared/empty-state";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { useRequestLog, useRequestLogDiagnostics } from "@/features/request-logs/api";
import { formatDateTime } from "@/lib/dates";
import { billingModeLabel } from "@/lib/billing-mode";
import {
  formatBytes,
  formatDecimal,
  formatDurationMs,
  formatExactDecimal,
  formatInteger,
} from "@/lib/formatters";
import { routeLabel, outcomeLabel, outcomeVariant } from "@/lib/permissions";
import { useSession } from "@/lib/use-session";
import { RequestLifecycle } from "./request-lifecycle";
import {
  requestAmount,
  RequestCost,
  RequestDuration,
  RequestModel,
  RequestSession,
  requestProtocolLabel,
  TokenUsage,
} from "./request-logs-cells";

export interface LogInspectorDrawerProps {
  basePath: string;
  selectedId: string | null;
  isSystemView: boolean;
  index: number;
  totalCount: number;
  onClose: () => void;
  onPrevious: () => void;
  onNext: () => void;
}

function downloadDiagnosticsJson(record: RequestLogDiagnostics) {
  const blob = new Blob([JSON.stringify(record, null, 2)], { type: "application/json" });
  const url = URL.createObjectURL(blob);
  const anchor = document.createElement("a");
  anchor.href = url;
  anchor.download = `diagnostics-${record.request_id}.json`;
  anchor.click();
  URL.revokeObjectURL(url);
}

function DiagnosticHeaders({
  title,
  headers,
  emptyMessage,
}: {
  title: string;
  headers: RequestLogDiagnostics["upstream_headers"];
  emptyMessage: string;
}) {
  const { t } = useI18n();
  const titleId = useId();
  return (
    <section className="flex flex-col gap-1.5">
      <h3 id={titleId} className="text-xs font-medium text-muted-foreground">
        {title}
      </h3>
      {headers.length > 0 ? (
        <div className="max-h-48 overflow-auto rounded-md border">
          <table aria-labelledby={titleId} className="w-full border-collapse text-xs">
            <thead className="sticky top-0 bg-muted/80 text-left">
              <tr className="border-b">
                <th className="px-2.5 py-1.5 font-medium">{t("Name")}</th>
                <th className="px-2.5 py-1.5 font-medium">{t("Value")}</th>
              </tr>
            </thead>
            <tbody className="divide-y font-mono">
              {headers.map(([name, value], idx) => (
                <tr key={`${name}-${idx}`}>
                  <td className="px-2.5 py-1 align-top whitespace-nowrap text-muted-foreground">
                    {name}
                  </td>
                  <td className="px-2.5 py-1 align-top break-all whitespace-pre-wrap">{value}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        <p className="text-xs text-muted-foreground">{emptyMessage}</p>
      )}
    </section>
  );
}

function RequestLogDiagnosticsPanel({
  requestId,
  enabled,
}: {
  requestId: string | null;
  enabled: boolean;
}) {
  const { t } = useI18n();
  const query = useRequestLogDiagnostics(requestId, enabled);
  const [copiedBody, setCopiedBody] = useState(false);

  useEffect(() => {
    if (!copiedBody) return;
    const timer = window.setTimeout(() => setCopiedBody(false), 1_500);
    return () => window.clearTimeout(timer);
  }, [copiedBody]);

  const copyBody = async (text: string) => {
    try {
      if (!navigator.clipboard) return;
      await navigator.clipboard.writeText(text);
      setCopiedBody(true);
    } catch {
      // Clipboard may be unavailable in non-secure contexts.
    }
  };

  return (
    <AsyncResource
      isLoading={query.isLoading}
      error={query.error}
      fallback={
        <div className="flex flex-col gap-3">
          <Skeleton className="h-14 w-full" />
          <Skeleton className="h-32 w-full" />
        </div>
      }
    >
      {query.data === null || query.data === undefined ? (
        <EmptyState
          title={t("No raw response or anomaly diagnostics were recorded for this request.")}
        />
      ) : (
        <div className="flex flex-col gap-4">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-2">
              {query.data.trigger_kind !== "lifecycle" ? (
                <Badge variant="outline" className="font-mono text-xs">
                  {query.data.trigger_kind}
                </Badge>
              ) : null}
              {query.data.upstream_body_truncated ? (
                <Badge variant="destructive">{t("Truncated")}</Badge>
              ) : null}
            </div>
            <div className="flex items-center gap-1.5">
              {query.data.upstream_body ? (
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  onClick={() => void copyBody(query.data!.upstream_body!)}
                >
                  {copiedBody ? (
                    <Check className="size-3.5 text-emerald-500" data-icon="inline-start" />
                  ) : (
                    <Copy className="size-3.5" data-icon="inline-start" />
                  )}
                  {copiedBody ? t("Copied") : t("Copy body")}
                </Button>
              ) : null}
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => downloadDiagnosticsJson(query.data!)}
              >
                <Download className="size-3.5" data-icon="inline-start" />
                {t("Download JSON")}
              </Button>
            </div>
          </div>

          {query.data.lifecycle && <RequestLifecycle life={query.data.lifecycle} />}
          {query.data.trigger_kind !== "lifecycle" && (
            <>
              <dl className="grid grid-cols-2 gap-x-3 gap-y-3 rounded-lg border bg-muted/20 p-3">
                <DetailField label={t("Trigger kind")} value={query.data.trigger_kind} mono />
                <DetailField
                  label={t("Captured at")}
                  value={formatDateTime(query.data.captured_at)}
                />
                <DetailField
                  label={t("Upstream status")}
                  value={query.data.upstream_status ?? "—"}
                  mono
                />
                <DetailField
                  label={t("Response size")}
                  value={`${formatBytes(query.data.upstream_body_bytes)} (${formatInteger(query.data.upstream_body_bytes)} B)`}
                  mono
                />
              </dl>

              {query.data.request_headers && (
                <DiagnosticHeaders
                  title={t("Client request headers")}
                  headers={query.data.request_headers}
                  emptyMessage={t("No client request headers captured.")}
                />
              )}
              <DiagnosticHeaders
                title={t("Upstream response headers")}
                headers={query.data.upstream_headers}
                emptyMessage={t("No upstream headers captured.")}
              />

              <section className="flex flex-col gap-1.5">
                <div className="flex items-center justify-between gap-2">
                  <h3 className="text-xs font-medium text-muted-foreground">
                    {t("Upstream body")}
                  </h3>
                  {query.data.upstream_body_encoding === "base64" ? (
                    <Badge variant="secondary" className="font-mono text-[10px]">
                      base64
                    </Badge>
                  ) : null}
                </div>
                {query.data.upstream_body ? (
                  <pre className="max-h-72 overflow-auto rounded-md border bg-muted/30 p-3 font-mono text-xs break-all whitespace-pre-wrap">
                    {query.data.upstream_body}
                  </pre>
                ) : (
                  <p className="text-xs text-muted-foreground">{t("No upstream body captured.")}</p>
                )}
              </section>
            </>
          )}
          {query.data.terminal_frame ? (
            <section className="flex flex-col gap-1.5">
              <h3 className="text-xs font-medium text-muted-foreground">{t("Terminal frame")}</h3>
              <pre className="max-h-48 overflow-auto rounded-md border bg-muted/30 p-3 font-mono text-xs break-all whitespace-pre-wrap">
                {query.data.terminal_frame}
              </pre>
            </section>
          ) : null}

          {query.data.stream_tail ? (
            <section className="flex flex-col gap-1.5">
              <h3 className="text-xs font-medium text-muted-foreground">{t("Stream tail")}</h3>
              <pre className="max-h-48 overflow-auto rounded-md border bg-muted/30 p-3 font-mono text-xs break-all whitespace-pre-wrap">
                {query.data.stream_tail}
              </pre>
            </section>
          ) : null}

          {query.data.usage_diagnostic ? (
            <section className="flex flex-col gap-1.5">
              <h3 className="text-xs font-medium text-muted-foreground">{t("Usage diagnostic")}</h3>
              <pre className="max-h-48 overflow-auto rounded-md border bg-muted/30 p-3 font-mono text-xs break-all whitespace-pre-wrap">
                {JSON.stringify(query.data.usage_diagnostic, null, 2)}
              </pre>
            </section>
          ) : null}

          {query.data.request_body ? (
            <section className="flex flex-col gap-1.5">
              <div className="flex flex-wrap items-center gap-2">
                <h3 className="text-xs font-medium text-muted-foreground">{t("Request body")}</h3>
                {query.data.request_body_bytes != null ? (
                  <span className="text-xs text-muted-foreground">
                    {formatBytes(query.data.request_body_bytes)}
                  </span>
                ) : null}
                {query.data.request_body_truncated ? (
                  <Badge variant="destructive">{t("Request truncated")}</Badge>
                ) : null}
              </div>
              <p className="text-xs text-muted-foreground">
                {t(
                  "Client headers reflect the incoming request. Request multipliers use channel JSON after transforms and metadata filtering. The provider may still rewrite the request before sending it.",
                )}
              </p>
              <pre className="max-h-48 overflow-auto rounded-md border bg-muted/30 p-3 font-mono text-xs break-all whitespace-pre-wrap">
                {query.data.request_body}
              </pre>
            </section>
          ) : null}
        </div>
      )}
    </AsyncResource>
  );
}

function LatencyBreakdown({ log }: { log: RequestLogView }) {
  const { t } = useI18n();
  const totalMs = log.total_duration_ms;
  if (totalMs == null || totalMs <= 0) return null;

  const hasTtft = log.ttft_ms != null && log.ttft_ms >= 0;
  const ttftMs = hasTtft ? Math.min(log.ttft_ms!, totalMs) : null;
  const remainingMs = ttftMs != null ? Math.max(0, totalMs - ttftMs) : null;
  const ttftPercent = ttftMs != null ? Math.min(100, (ttftMs / totalMs) * 100) : 0;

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
        {ttftMs != null && remainingMs != null ? (
          <>
            <div
              className="mt-2.5 flex h-2 w-full overflow-hidden rounded-full bg-muted"
              aria-hidden="true"
            >
              <div className="h-full bg-primary" style={{ width: `${ttftPercent}%` }} />
              <div className="h-full flex-1 bg-info/70" />
            </div>
            <div className="mt-2.5 flex flex-wrap items-center justify-between gap-x-3 gap-y-1 font-mono text-[11px] tabular-nums text-muted-foreground">
              <span className="inline-flex items-center gap-1.5">
                <span className="size-2 rounded-full bg-primary" aria-hidden="true" />
                {t("Recorded TTFT")}: {formatDurationMs(ttftMs)}
              </span>
              <span className="inline-flex items-center gap-1.5">
                <span className="size-2 rounded-full bg-info/70" aria-hidden="true" />
                {t("After TTFT")}: {formatDurationMs(remainingMs)}
              </span>
            </div>
          </>
        ) : null}
      </div>
    </div>
  );
}

export function LogInspectorDrawer({
  basePath,
  selectedId,
  isSystemView,
  index,
  totalCount,
  onClose,
  onPrevious,
  onNext,
}: LogInspectorDrawerProps) {
  const { t } = useI18n();
  const { user } = useSession();
  const isAdmin = user?.role === "admin";
  const detail = useRequestLog(basePath, selectedId);
  const [copiedId, setCopiedId] = useState<string | null>(null);
  const [activeTab, setActiveTab] = useState<"overview" | "diagnostics">("overview");
  const currentTab = selectedId ? activeTab : "overview";
  const copied = selectedId !== null && copiedId === selectedId;

  const handleClose = () => {
    setActiveTab("overview");
    onClose();
  };

  useEffect(() => {
    if (!copiedId) return;
    const timer = window.setTimeout(() => setCopiedId(null), 1_500);
    return () => window.clearTimeout(timer);
  }, [copiedId]);

  const copyRequestId = async () => {
    if (!selectedId) return;
    try {
      await navigator.clipboard?.writeText(selectedId);
      setCopiedId(selectedId);
    } catch {
      // Clipboard may be unavailable in non-secure contexts.
    }
  };

  const overviewContent = (
    <AsyncResource
      isLoading={detail.isLoading}
      error={detail.error}
      fallback={
        <div className="grid grid-cols-2 gap-x-3 gap-y-4">
          {[0, 1, 2, 3, 4, 5].map((cell) => (
            <Skeleton key={cell} className="h-10 w-full" />
          ))}
        </div>
      }
    >
      {detail.data ? (
        <>
          <LatencyBreakdown log={detail.data} />
          <div className="rounded-2xl border bg-muted/40 p-1">
            <dl className="grid grid-cols-2 gap-x-3 gap-y-4 rounded-xl border bg-card p-4 shadow-xs [&>div]:min-w-0 [&>div:has(.whitespace-pre-wrap)]:col-span-2">
              <DetailField label={t("Started")} value={formatDateTime(detail.data.started_at)} />
              <DetailField
                label={t("Model")}
                value={
                  <div className="flex flex-col items-start gap-1">
                    <RequestModel log={detail.data} />
                    {isSystemView ? (
                      <Link
                        to={`/admin/models?q=${encodeURIComponent(detail.data.client_model)}`}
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
                label={t("Operation")}
                value={routeLabel(detail.data.api_operation, detail.data.target_operation)}
              />
              <DetailField
                label={t("Protocol")}
                value={[requestProtocolLabel(detail.data.request_protocol, t), detail.data.dispatch]
                  .filter(Boolean)
                  .join(" · ")}
              />
              <DetailField label={t("Service tier")} value={detail.data.service_tier ?? "—"} mono />
              {detail.data.requested_service_tier &&
              detail.data.requested_service_tier !== detail.data.service_tier ? (
                <DetailField
                  label={t("Requested service tier")}
                  value={detail.data.requested_service_tier}
                  mono
                />
              ) : null}
              <DetailField
                className="col-span-2"
                label={t("Client / session")}
                value={<RequestSession log={detail.data} />}
              />
              {isSystemView ? (
                <>
                  <DetailField
                    label={t("Channel")}
                    value={
                      detail.data.channel_name ? (
                        <Link
                          to="/admin/routing/channels"
                          title={t("Inspect channel")}
                          className="inline-flex items-center gap-1 text-primary underline-offset-4 hover:underline"
                        >
                          <span className="break-words">{detail.data.channel_name}</span>
                          <ExternalLink className="size-3 shrink-0" aria-hidden />
                        </Link>
                      ) : (
                        "—"
                      )
                    }
                  />
                  <DetailField
                    label={t("Credential")}
                    value={detail.data.upstream_credential_id ?? "—"}
                    mono
                  />
                  <DetailField label={t("Provider")} value={detail.data.provider_kind ?? "—"} />
                  {detail.data.allow_extra_credits != null ||
                  detail.data.expected_funding_source != null ||
                  detail.data.actual_funding_source != null ||
                  detail.data.credits_cost != null ||
                  detail.data.credits_unit != null ? (
                    <>
                      <DetailField
                        label={t("Allow extra Credits")}
                        value={
                          detail.data.allow_extra_credits == null
                            ? "—"
                            : t(detail.data.allow_extra_credits ? "Enabled" : "Disabled")
                        }
                      />
                      <DetailField
                        label={t("Routing basis")}
                        value={
                          detail.data.expected_funding_source
                            ? t(detail.data.expected_funding_source.replaceAll("_", " "))
                            : "—"
                        }
                      />
                      <DetailField
                        label={t("Provider-reported source")}
                        value={
                          detail.data.actual_funding_source
                            ? t(detail.data.actual_funding_source.replaceAll("_", " "))
                            : "—"
                        }
                      />
                      <DetailField
                        label={t("Provider-reported Credits cost")}
                        value={
                          detail.data.credits_cost == null && detail.data.credits_unit == null
                            ? "—"
                            : [
                                formatExactDecimal(detail.data.credits_cost, ""),
                                detail.data.credits_unit,
                              ]
                                .filter((part) => part != null && part !== "")
                                .join(" ")
                        }
                      />
                    </>
                  ) : null}
                  <DetailField
                    label={t("User")}
                    value={
                      detail.data.user_name ? (
                        <Link
                          to={`/admin/users?q=${encodeURIComponent(detail.data.user_name)}`}
                          title={t("Inspect user")}
                          className="inline-flex items-center gap-1 text-primary underline-offset-4 hover:underline"
                        >
                          <span className="break-words">{detail.data.user_name}</span>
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
                label={t("Outcome")}
                value={
                  <Badge variant={outcomeVariant(detail.data.outcome)}>
                    {outcomeLabel(detail.data.outcome)}
                  </Badge>
                }
              />
              <DetailField label={t("Tokens")} value={<TokenUsage log={detail.data} />} />
              {detail.data.billing_mode && detail.data.billing_mode !== "token" ? (
                <DetailField
                  label={t(billingModeLabel(detail.data.billing_mode))}
                  value={`${formatDecimal(detail.data.billable_units, { maximumFractionDigits: 6 })} × ${formatDecimal(detail.data.flat_unit_price, { maximumFractionDigits: 12 })} USD`}
                />
              ) : null}
              {isSystemView && (
                <>
                  <DetailField
                    label={t("Upstream outcome")}
                    value={detail.data.upstream_outcome ? t(detail.data.upstream_outcome) : "—"}
                  />
                  <DetailField
                    label={t("Delivery outcome")}
                    value={detail.data.delivery_outcome ? t(detail.data.delivery_outcome) : "—"}
                  />
                  <DetailField
                    label={t("Upstream status")}
                    value={detail.data.upstream_status_code ?? "—"}
                  />
                  <DetailField
                    label={t("Usage state")}
                    value={detail.data.usage_state ? t(detail.data.usage_state) : "—"}
                  />
                  {detail.data.calculated_amount != null &&
                  formatExactDecimal(detail.data.calculated_amount) !==
                    formatExactDecimal(detail.data.cost_amount) ? (
                    <DetailField
                      label={t("Gateway estimate")}
                      value={requestAmount(detail.data.calculated_amount)}
                    />
                  ) : null}
                </>
              )}
              <DetailField
                label={t(isSystemView ? "Customer charge" : "Cost")}
                value={<RequestCost log={detail.data} exact={isSystemView} />}
              />
              <DetailField label={t("Duration")} value={<RequestDuration log={detail.data} />} />
              <DetailField
                label={t(isSystemView ? "Client status" : "HTTP")}
                value={detail.data.response_status_code ?? "—"}
              />
              <DetailField label={t("Error code")} value={detail.data.error_code ?? "—"} mono />
              <DetailField
                label={t("Error detail")}
                value={
                  <span className="whitespace-pre-wrap break-words">
                    {detail.data.error_summary ?? "—"}
                  </span>
                }
              />
              <DetailField
                label={t("Completed")}
                value={formatDateTime(detail.data.completed_at)}
              />
            </dl>
          </div>
        </>
      ) : null}
    </AsyncResource>
  );

  return (
    <ContextDrawer
      open={Boolean(selectedId)}
      onClose={handleClose}
      title={t("Request log")}
      ariaLabel={t("Request log")}
      onPrevious={onPrevious}
      onNext={onNext}
      hasPrevious={index > 0}
      hasNext={index >= 0 && index + 1 < totalCount}
      positionLabel={index >= 0 && totalCount > 0 ? `${index + 1} / ${totalCount}` : undefined}
    >
      {selectedId ? (
        <div className="mb-4 flex items-start justify-between gap-2 rounded-md border bg-muted/20 px-2.5 py-2">
          <p
            className="min-w-0 font-mono text-xs break-all text-muted-foreground select-all"
            aria-label={t("Request ID")}
          >
            {selectedId}
          </p>
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            className="size-6 shrink-0"
            aria-label={copied ? t("Copied") : t("Copy request ID")}
            title={copied ? t("Copied") : t("Copy request ID")}
            onClick={() => void copyRequestId()}
          >
            {copied ? (
              <Check className="size-3.5 text-emerald-500" />
            ) : (
              <Copy className="size-3.5" />
            )}
          </Button>
        </div>
      ) : null}

      {isSystemView && isAdmin ? (
        <Tabs
          value={currentTab}
          onValueChange={(value) => setActiveTab(value as "overview" | "diagnostics")}
        >
          <TabsList className="mb-4 w-full">
            <TabsTrigger value="overview" className="flex-1">
              {t("Overview")}
            </TabsTrigger>
            <TabsTrigger value="diagnostics" className="flex-1">
              {t("Raw response / Diagnostics")}
            </TabsTrigger>
          </TabsList>
          <TabsContent value="overview">{overviewContent}</TabsContent>
          <TabsContent value="diagnostics">
            <RequestLogDiagnosticsPanel
              requestId={selectedId}
              enabled={Boolean(selectedId) && currentTab === "diagnostics"}
            />
          </TabsContent>
        </Tabs>
      ) : (
        overviewContent
      )}
    </ContextDrawer>
  );
}

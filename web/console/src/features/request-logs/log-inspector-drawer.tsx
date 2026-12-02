import { useEffect, useState } from "react";
import { Check, Copy, ExternalLink } from "lucide-react";
import { Link } from "react-router";
import type { RequestLogView } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { AsyncResource } from "@/components/shared/async-resource";
import { ContextDrawer } from "@/components/shared/context-drawer";
import { DetailField } from "@/components/shared/detail-field";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { useRequestLog } from "@/features/request-logs/api";
import { formatDateTime } from "@/lib/dates";
import { formatDurationMs } from "@/lib/formatters";
import { apiOperationLabel, outcomeLabel, outcomeVariant } from "@/lib/permissions";
import {
  RequestCost,
  RequestDuration,
  RequestModel,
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

function LatencyBreakdown({ log }: { log: RequestLogView }) {
  const { t } = useI18n();
  const totalMs = log.total_duration_ms;
  if (totalMs == null || totalMs <= 0) return null;

  const hasTtft = log.ttft_ms != null && log.ttft_ms >= 0;
  const ttftMs = hasTtft ? Math.min(log.ttft_ms!, totalMs) : null;
  const generationMs = ttftMs != null ? Math.max(0, totalMs - ttftMs) : null;
  const ttftPercent = ttftMs != null ? Math.min(100, (ttftMs / totalMs) * 100) : 0;

  return (
    <div className="mb-4 rounded-lg border bg-muted/30 p-3">
      <div className="flex items-baseline justify-between gap-2">
        <span className="text-xs font-medium text-muted-foreground">{t("Latency breakdown")}</span>
        <span className="font-mono text-xs font-medium tabular-nums text-foreground">
          {formatDurationMs(totalMs)}
        </span>
      </div>
      {ttftMs != null && generationMs != null ? (
        <>
          <div
            className="mt-2 flex h-2 w-full overflow-hidden rounded-full bg-muted"
            aria-hidden="true"
          >
            <div className="h-full bg-primary" style={{ width: `${ttftPercent}%` }} />
            <div className="h-full flex-1 bg-info/70" />
          </div>
          <div className="mt-2 flex flex-wrap items-center justify-between gap-x-3 gap-y-1 text-xs tabular-nums text-muted-foreground">
            <span className="inline-flex items-center gap-1.5">
              <span className="size-2 rounded-full bg-primary" aria-hidden="true" />
              {t("Time to first token")}: {formatDurationMs(ttftMs)}
            </span>
            <span className="inline-flex items-center gap-1.5">
              <span className="size-2 rounded-full bg-info/70" aria-hidden="true" />
              {t("Generation")}: {formatDurationMs(generationMs)}
            </span>
          </div>
        </>
      ) : null}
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
  const detail = useRequestLog(basePath, selectedId);
  const [copiedId, setCopiedId] = useState<string | null>(null);
  const copied = selectedId !== null && copiedId === selectedId;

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

  return (
    <ContextDrawer
      open={Boolean(selectedId)}
      onClose={onClose}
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
            <dl className="grid grid-cols-2 gap-x-3 gap-y-4 [&>div]:min-w-0 [&>div:has(.whitespace-pre-wrap)]:col-span-2">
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
                value={apiOperationLabel(detail.data.api_operation)}
              />
              <DetailField
                label={t("Protocol")}
                value={requestProtocolLabel(detail.data.request_protocol, t)}
              />
              <DetailField
                label={t("Channel group")}
                value={detail.data.channel_group_name ?? "—"}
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
              <DetailField label={t("Cost")} value={<RequestCost log={detail.data} />} />
              <DetailField label={t("Duration")} value={<RequestDuration log={detail.data} />} />
              <DetailField label={t("HTTP")} value={detail.data.response_status_code ?? "—"} />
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
          </>
        ) : null}
      </AsyncResource>
    </ContextDrawer>
  );
}

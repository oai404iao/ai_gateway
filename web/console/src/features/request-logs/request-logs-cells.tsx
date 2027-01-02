import { ArrowDown, ArrowUp, Copy } from "lucide-react";
import { toast } from "sonner";
import type { RequestLogView } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import {
  formatDecimal,
  formatDurationMs,
  formatExactTokens,
  formatTokens,
  formatTps,
  formatUsd,
} from "@/lib/formatters";
import { cn } from "@/lib/utils";
import { dispatchLabel } from "./request-logs-filters";

export function requestProtocolLabel(
  protocol: RequestLogView["request_protocol"],
  t: (value: string) => string,
) {
  switch (protocol) {
    case "non_stream":
      return t("Non-stream");
    case "sse":
      return "SSE";
    case "websocket":
      return t("WebSocket");
  }
}

export function RequestProtocol({ log }: { log: RequestLogView }) {
  const { t } = useI18n();
  return (
    <span className="flex max-w-full flex-col text-xs whitespace-normal wrap-anywhere text-muted-foreground">
      <span>
        {requestProtocolLabel(log.request_protocol, t)}
        {log.dispatch && ` · ${dispatchLabel(log.dispatch)}`}
      </span>
      {log.bridge_reason && (
        <span>
          {t("Bridge decision")}: {log.bridge_reason}
        </span>
      )}
      {log.bridge_finish_reason && (
        <span>
          {t("Retention failure")}: {log.bridge_finish_reason}
        </span>
      )}
    </span>
  );
}

export function TruncatedName({ value }: { value: string | null }) {
  if (!value) return "—";
  return (
    <Tooltip disableHoverablePopup>
      <TooltipTrigger
        render={
          <span
            tabIndex={0}
            className="block truncate outline-none focus-visible:ring-2 focus-visible:ring-ring"
          />
        }
      >
        {value}
      </TooltipTrigger>
      <TooltipContent className="break-words">{value}</TooltipContent>
    </Tooltip>
  );
}

export function RequestSession({
  log,
  compact = false,
}: {
  log: RequestLogView;
  compact?: boolean;
}) {
  const { t } = useI18n();
  const { client_kind: kind, session_source: source, session_id: id } = log;
  if (compact && !kind && !source && !id) return "—";

  async function copySessionId() {
    if (!id) return;
    try {
      await navigator.clipboard.writeText(id);
      toast.success(t("Copied"));
    } catch {
      toast.error(t("Copy failed"));
    }
  }

  const labelClass = compact ? "sr-only" : "text-xs text-muted-foreground";
  return (
    <div
      className={cn(
        "grid min-w-0 max-w-full items-center gap-x-2 gap-y-0.5 wrap-anywhere",
        compact && "max-md:grid-cols-[auto_minmax(0,1fr)]",
      )}
    >
      <span className={cn(compact && "truncate")} title={kind ?? undefined}>
        <span className={labelClass}>{t("Client kind")}: </span>
        <span className="font-medium">{kind ?? "—"}</span>
      </span>
      <span
        className={cn(compact && "truncate text-xs text-muted-foreground")}
        title={source ?? undefined}
      >
        <span className={labelClass}>{t("Session source")}: </span>
        <span>{source ?? "—"}</span>
      </span>
      <span className="col-span-full flex min-w-0 items-start gap-1">
        <span className={cn("text-xs leading-6", compact && "truncate")} title={id ?? undefined}>
          <span className={labelClass}>{t("Session ID")}: </span>
          <bdi className={cn("font-mono select-all", !compact && "whitespace-pre-wrap")}>
            {id ?? "—"}
          </bdi>
        </span>
        {id && (
          <Button
            type="button"
            variant="ghost"
            size="icon-xs"
            aria-label={t("Copy session ID")}
            title={t("Copy session ID")}
            onClick={copySessionId}
          >
            <Copy />
          </Button>
        )}
      </span>
    </div>
  );
}

function uncachedInputTokens(log: RequestLogView) {
  if (log.input_tokens == null) return null;
  return Math.max(
    0,
    log.input_tokens - (log.cached_input_tokens ?? 0) - (log.cache_write_tokens ?? 0),
  );
}

export function TokenBreakdown({ log }: { log: RequestLogView }) {
  const { t } = useI18n();
  const total =
    log.input_tokens == null || log.output_tokens == null
      ? null
      : log.input_tokens + log.output_tokens;
  const rows = [
    ["Input tokens", log.input_tokens],
    ["Uncached input", uncachedInputTokens(log), true],
    ["Cached input", log.cached_input_tokens, true],
    ["Cache write tokens", log.cache_write_tokens, true],
    ["Output tokens", log.output_tokens],
    ["Reasoning tokens", log.reasoning_tokens, true],
    ["Total tokens", total],
  ] as const;

  return (
    <dl className="flex flex-col gap-1 tabular-nums">
      {rows.map(([label, count, subset]) => (
        <div
          key={label}
          className={cn(
            "flex flex-wrap justify-between gap-x-2",
            subset ? "pl-3 text-muted-foreground" : "font-medium",
          )}
        >
          <dt>{t(label)}</dt>
          <dd>{formatExactTokens(count)}</dd>
        </div>
      ))}
    </dl>
  );
}

function TokenBadge({
  count,
  label,
  prefix,
  variant,
}: {
  count: number | null;
  label: string;
  prefix: string;
  variant: "success" | "outline" | "info";
}) {
  const { t } = useI18n();
  if (count == null || count <= 0) return null;
  const exact = `${label}: ${formatExactTokens(count)}`;
  return (
    <Badge variant={variant} className="max-w-full px-1.5" aria-label={exact} title={exact}>
      <span className="truncate">{t(prefix, { count: formatTokens(count) })}</span>
    </Badge>
  );
}

export function TokenUsage({ log }: { log: RequestLogView }) {
  const { t } = useI18n();
  const uncachedInput = uncachedInputTokens(log);
  const uncachedInputLabel = `${t("Uncached input")}: ${formatExactTokens(uncachedInput)}`;
  const outputLabel = `${t("Output tokens")}: ${formatExactTokens(log.output_tokens)}`;

  return (
    <span className="flex flex-col gap-1.5 tabular-nums">
      <span className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5">
        <span
          className="flex max-w-full items-center gap-1"
          aria-label={uncachedInputLabel}
          title={uncachedInputLabel}
        >
          <ArrowUp className="size-4 shrink-0 text-primary" aria-hidden />
          <span className="truncate">{formatTokens(uncachedInput)}</span>
        </span>
        <TokenBadge
          variant="success"
          count={log.cached_input_tokens}
          label={t("Cached input")}
          prefix="C {count}"
        />
        <TokenBadge
          variant="outline"
          count={log.cache_write_tokens}
          label={t("Cache write tokens")}
          prefix="W {count}"
        />
      </span>
      <span className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5">
        <span
          className="flex max-w-full items-center gap-1"
          aria-label={outputLabel}
          title={outputLabel}
        >
          <ArrowDown className="size-4 shrink-0 text-info" aria-hidden />
          <span className="truncate">{formatTokens(log.output_tokens)}</span>
        </span>
        <TokenBadge
          variant="info"
          count={log.reasoning_tokens}
          label={t("Reasoning tokens")}
          prefix="R {count}"
        />
      </span>
    </span>
  );
}

function reasoningEffortLabel(value: string): string {
  if (value === "xhigh") return "XHigh";
  return `${value.charAt(0).toUpperCase()}${value.slice(1)}`;
}

export function RequestModel({ log, compact = false }: { log: RequestLogView; compact?: boolean }) {
  const { t } = useI18n();
  const effort = log.reasoning_effort ? reasoningEffortLabel(log.reasoning_effort) : null;
  const serviceTier = log.service_tier ?? null;
  const requestedServiceTier = log.requested_service_tier ?? null;
  const serviceTierOverridden = Boolean(
    requestedServiceTier && serviceTier && requestedServiceTier !== serviceTier,
  );
  const showServiceTierBadge = Boolean(
    serviceTier && (serviceTier !== "default" || serviceTierOverridden),
  );
  const serviceTierLabel = serviceTierOverridden
    ? `${t("Service tier")}: ${requestedServiceTier} → ${serviceTier}`
    : `${t("Service tier")}: ${serviceTier}`;

  const upstream = log.upstream_model ?? "—";
  const response = log.response_model ?? "—";
  const showUpstream =
    !compact || (Boolean(log.upstream_model) && log.upstream_model !== log.client_model);
  const showResponse =
    !compact ||
    (Boolean(log.response_model) &&
      log.response_model !== (log.upstream_model ?? log.client_model));
  const labelClass = compact ? "sr-only" : "text-xs text-muted-foreground";

  return (
    <span className="flex min-w-0 max-w-full flex-col items-start gap-0.5 wrap-anywhere">
      <span
        className={cn(compact && "max-w-full truncate")}
        title={compact ? `${t("Requested model")}: ${log.client_model}` : undefined}
      >
        <span className={labelClass}>{t("Requested model")}: </span>
        <span className="font-medium">{log.client_model}</span>
      </span>
      {showUpstream || showResponse ? (
        <span
          className={cn(
            "flex max-w-full flex-col gap-0.5 text-xs",
            compact && "text-muted-foreground",
          )}
        >
          {showUpstream ? (
            <span
              className={cn(compact && "truncate")}
              title={compact ? `${t("Upstream model")}: ${upstream}` : undefined}
            >
              <span className={labelClass}>{t("Upstream model")}: </span>
              <span>{upstream}</span>
            </span>
          ) : null}
          {showResponse ? (
            <span
              className={cn(compact && "truncate")}
              title={compact ? `${t("Response model")}: ${response}` : undefined}
            >
              <span className={labelClass}>{t("Response model")}: </span>
              <span>{response}</span>
            </span>
          ) : null}
        </span>
      ) : null}
      {effort || showServiceTierBadge ? (
        <span className="flex max-w-full flex-wrap gap-1.5">
          {effort && (
            <Badge
              variant="warning"
              className="max-w-full"
              aria-label={`${t("Reasoning effort")}: ${effort}`}
              title={`${t("Reasoning effort")}: ${effort}`}
            >
              <span className="truncate">{effort}</span>
            </Badge>
          )}
          {showServiceTierBadge && serviceTier && (
            <Badge
              variant={serviceTierOverridden ? "warning" : "success"}
              className="max-w-full"
              aria-label={serviceTierLabel}
              title={serviceTierLabel}
            >
              <span className="truncate">{serviceTier}</span>
            </Badge>
          )}
        </span>
      ) : null}
    </span>
  );
}

export function RequestDuration({ log }: { log: RequestLogView }) {
  const { t } = useI18n();
  const ttft = formatDurationMs(log.ttft_ms);
  const total = formatDurationMs(log.total_duration_ms);
  const tps = formatTps(log.output_tokens_per_second);
  const ttftLabel = `${t("TTFT")}: ${ttft}`;
  const totalLabel = `${t("Total duration")}: ${total}`;
  const tpsLabel = `${t("TPS")}: ${tps}`;

  return (
    <span className="flex flex-col gap-0.5 tabular-nums in-[td]:*:truncate">
      <span className="text-xs text-muted-foreground" aria-label={ttftLabel} title={ttftLabel}>
        {ttft}
      </span>
      <span aria-label={totalLabel} title={totalLabel}>
        {total}
      </span>
      <span className="text-xs text-muted-foreground" aria-label={tpsLabel} title={tpsLabel}>
        {tps}
      </span>
    </span>
  );
}

export function requestAmount(amount: string | null | undefined) {
  return amount == null ? "—" : `${formatDecimal(amount, { maximumFractionDigits: 8 })} USD`;
}

export function RequestCost({ log, exact = false }: { log: RequestLogView; exact?: boolean }) {
  const { t } = useI18n();
  const amount = exact ? requestAmount(log.charged_amount) : formatUsd(log.charged_amount);

  return (
    <span className="flex flex-wrap items-center gap-1.5 wrap-anywhere tabular-nums">
      <span className="max-w-full in-[td]:truncate" title={amount}>
        {amount}
      </span>
      {log.peak_pricing ? (
        <Badge variant="warning" aria-label={t("Peak pricing")} title={t("Peak pricing")}>
          {t("Peak")}
        </Badge>
      ) : null}
    </span>
  );
}

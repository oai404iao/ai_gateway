import type { RequestLogView } from "@/api/types";
import type { Column } from "@/components/shared/resource-table";
import { Badge } from "@/components/ui/badge";
import { formatDateTime, formatRelative } from "@/lib/dates";
import { routeLabel, outcomeLabel, outcomeVariant } from "@/lib/permissions";
import {
  RequestCost,
  RequestDuration,
  RequestModel,
  RequestSession,
  requestProtocolLabel,
  TokenUsage,
  TruncatedName,
} from "./request-logs-cells";

export function buildRequestLogColumns({
  isSystemView,
  selectedId,
  t,
}: {
  isSystemView: boolean;
  selectedId: string | null;
  t: (value: string) => string;
}): Column<RequestLogView>[] {
  return [
    {
      key: "started",
      header: t("Started"),
      basis: 6.5,
      render: (log) => (
        <span className="flex flex-col">
          <span>{formatDateTime(log.started_at)}</span>
          <span className="text-xs text-muted-foreground">{formatRelative(log.started_at)}</span>
        </span>
      ),
    },
    {
      key: "model",
      header: t("Model"),
      basis: 10,
      render: (log) => (
        <div aria-current={selectedId === log.id || undefined}>
          <RequestModel log={log} compact />
        </div>
      ),
    },
    {
      key: "operation-protocol",
      header: t("Operation / protocol"),
      basis: 6,
      render: (log) => (
        <span className="flex flex-col items-start gap-1">
          <span className="font-medium">{routeLabel(log.api_operation, log.target_operation)}</span>
          <span className="text-xs text-muted-foreground">
            {[requestProtocolLabel(log.request_protocol, t), log.dispatch]
              .filter(Boolean)
              .join(" · ")}
          </span>
        </span>
      ),
    },
    {
      key: "client-session",
      header: t("Client / session"),
      basis: 7,
      render: (log) => <RequestSession log={log} compact />,
    },
    ...(isSystemView
      ? [
          {
            key: "channel",
            header: t("Channel"),
            basis: 4.25,
            render: (log: RequestLogView) => <TruncatedName value={log.channel_name ?? null} />,
          },
          {
            key: "user",
            header: t("User"),
            basis: 4.5,
            render: (log: RequestLogView) => <TruncatedName value={log.user_name} />,
          },
        ]
      : []),
    {
      key: "outcome",
      header: t("Outcome"),
      basis: 4,
      render: (log) => (
        <Badge variant={outcomeVariant(log.outcome)}>{outcomeLabel(log.outcome)}</Badge>
      ),
    },
    {
      key: "tokens",
      header: t("Tokens"),
      basis: 5.5,
      render: (log) => <TokenUsage log={log} />,
    },
    {
      key: "cost",
      header: t("Cost"),
      basis: 4.5,
      render: (log) => <RequestCost log={log} />,
    },
    {
      key: "duration",
      header: t("Duration"),
      basis: 4.5,
      className: "text-right",
      render: (log) => <RequestDuration log={log} />,
    },
  ];
}

export function buildCompactRequestLogColumns(
  t: (value: string) => string,
): Column<RequestLogView>[] {
  return [
    {
      key: "request",
      header: t("Request log"),
      basis: 8,
      render: (log) => (
        <div className="flex flex-col items-start gap-0.5">
          <div className="flex flex-wrap items-center gap-2">
            <time dateTime={log.started_at} className="text-xs text-muted-foreground">
              {formatDateTime(log.started_at)}
            </time>
            <Badge variant={outcomeVariant(log.outcome)}>{outcomeLabel(log.outcome)}</Badge>
          </div>
          <RequestModel log={log} compact />
          <RequestSession log={log} compact />
        </div>
      ),
    },
  ];
}

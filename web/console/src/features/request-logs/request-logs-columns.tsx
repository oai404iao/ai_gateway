import type { RequestLogView } from "@/api/types";
import type { Column } from "@/components/shared/resource-table";
import { Badge } from "@/components/ui/badge";
import { formatDateTime, formatRelative } from "@/lib/dates";
import { apiOperationLabel, outcomeLabel, outcomeVariant } from "@/lib/permissions";
import {
  RequestCost,
  RequestDuration,
  RequestModel,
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
      basis: 12.5,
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
          <span className="font-medium">{apiOperationLabel(log.api_operation)}</span>
          <span className="text-xs text-muted-foreground">
            {requestProtocolLabel(log.request_protocol, t)}
          </span>
        </span>
      ),
    },
    {
      key: "channel-group",
      header: t("Channel group"),
      basis: 4.5,
      render: (log) => <TruncatedName value={log.channel_group_name} />,
    },
    ...(isSystemView
      ? [
          {
            key: "channel",
            header: t("Channel"),
            basis: 4.25,
            render: (log: RequestLogView) => <TruncatedName value={log.channel_name} />,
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
        <div className="flex flex-col items-start gap-1">
          <time dateTime={log.started_at} className="text-xs text-muted-foreground">
            {formatDateTime(log.started_at)}
          </time>
          <RequestModel log={log} compact />
          <Badge variant={outcomeVariant(log.outcome)}>{outcomeLabel(log.outcome)}</Badge>
        </div>
      ),
    },
  ];
}

import type { RequestLogView } from "@/api/types";
import type { Column } from "@/components/shared/resource-table";
import { Badge } from "@/components/ui/badge";
import { formatDateTime, formatDateTimeLocalInput } from "@/lib/dates";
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
      basis: 7,
      className: "px-1 text-xs whitespace-nowrap tabular-nums",
      render: (log) => (
        <time dateTime={log.started_at} title={formatDateTime(log.started_at, true)}>
          {formatDateTimeLocalInput(log.started_at).replace("T", " ")}
        </time>
      ),
    },
    {
      key: "model",
      header: t("Model"),
      basis: 9,
      className: "px-1",
      render: (log) => (
        <div aria-current={selectedId === log.id || undefined}>
          <RequestModel log={log} compact />
        </div>
      ),
    },
    {
      key: "operation-protocol",
      header: t("Operation / protocol"),
      basis: 8,
      className: "px-1 text-xs whitespace-nowrap",
      render: (log) => (
        <span className="flex flex-col items-start gap-1 whitespace-normal wrap-normal">
          <span className="font-medium">{routeLabel(log.api_operation, log.target_operation)}</span>
          <span className="max-w-full wrap-anywhere text-muted-foreground">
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
      basis: 6,
      className: "px-1 whitespace-nowrap",
      render: (log) => <RequestSession log={log} compact />,
    },
    ...(isSystemView
      ? [
          {
            key: "channel",
            header: t("Channel"),
            basis: 3.75,
            className: "px-1 whitespace-nowrap",
            render: (log: RequestLogView) => <TruncatedName value={log.channel_name ?? null} />,
          },
          {
            key: "user",
            header: t("User"),
            basis: 3.25,
            className: "px-1 whitespace-nowrap",
            render: (log: RequestLogView) => <TruncatedName value={log.user_name} />,
          },
        ]
      : []),
    {
      key: "outcome",
      header: t("Outcome"),
      basis: 5.25,
      className: "px-1 whitespace-nowrap",
      render: (log) => (
        <Badge className="px-1.5" variant={outcomeVariant(log.outcome)}>
          {outcomeLabel(log.outcome)}
        </Badge>
      ),
    },
    {
      key: "tokens",
      header: t("Tokens"),
      basis: 5.25,
      className: "px-1 text-xs",
      render: (log) => <TokenUsage log={log} />,
    },
    {
      key: "cost",
      header: t("Cost"),
      basis: 5.75,
      className: "px-1 text-xs whitespace-nowrap",
      render: (log) => <RequestCost log={log} />,
    },
    {
      key: "duration",
      header: t("Duration"),
      basis: 4.25,
      className: "px-1 text-right text-xs whitespace-nowrap",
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

import type { LogicalChannelView } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { StatusBadge } from "@/components/shared/status-badge";
import { formatDateTime } from "@/lib/dates";
import { API_OPERATIONS, apiOperationLabel } from "@/lib/permissions";

const reasons: Partial<Record<string, string>> = {
  limit: "Usage limit",
  balance: "Balance",
  balance_expired: "Balance expired",
  quota_unknown: "Quota unknown, waiting for refresh",
  no_permitted_source: "No permitted quota source",
  threshold: "Local quota threshold reached",
  credits_backup: "Local threshold reached, Credits available as backup",
  credits_path_rejected: "Upstream rejected the Credits route",
  upstream_quota: "Upstream reported a quota error",
  health: "Upstream unhealthy",
  auth: "Authentication unavailable",
  subscription: "Upstream rejected subscription quota",
  model: "Model limit",
  rate_limit: "Rate limited",
  credits: "Credits unavailable",
  spend_cap: "Spending limit reached",
};

export function ChannelDecisions({
  channel,
}: {
  channel: Pick<LogicalChannelView, "route_decisions" | "enabled">;
}) {
  const { t } = useI18n();
  if (!channel.route_decisions.length)
    return (
      <span className="text-muted-foreground">
        {t(channel.enabled ? "No route in snapshot" : "Channel disabled")}
      </span>
    );
  return (
    <div className="flex min-w-48 flex-col gap-1 text-xs wrap-anywhere whitespace-normal">
      {channel.route_decisions.map(
        ({ state, reason, operation, model, funding_kind, retry_at }) => {
          const apiOperation = API_OPERATIONS.find((value) => value === operation);
          const reasonLabel =
            reason === "balance" && state === "unknown" ? "Balance unknown" : reasons[reason];
          const subscriptionExhausted = funding_kind === "subscription" && state === "exhausted";
          const label = subscriptionExhausted
            ? t("Paused: subscription exhausted")
            : state === "available"
              ? funding_kind === "extra_credits"
                ? t("Routed based on extra Credits")
                : funding_kind === "subscription"
                  ? t("Routed based on subscription")
                  : t("Routable")
              : t("Paused: {state}", { state: t(state) });
          return (
            <div
              key={JSON.stringify([model, operation])}
              className="flex flex-col items-start gap-0.5"
            >
              <StatusBadge
                value={state === "available"}
                label={label}
                variant={state === "available" ? "success" : "warning"}
              />
              <p className="text-muted-foreground">
                {[
                  model,
                  apiOperation ? apiOperationLabel(apiOperation) : t("Unknown"),
                  reasonLabel && t(reasonLabel),
                  retry_at && t("Retry at {time}", { time: formatDateTime(retry_at) }),
                ]
                  .filter(Boolean)
                  .join(" · ")}
              </p>
            </div>
          );
        },
      )}
    </div>
  );
}

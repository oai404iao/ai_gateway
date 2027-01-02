import type {
  QuotaSnapshot,
  QuotaScope,
  QuotaLimit,
  QuotaBalance,
  QuotaBenefit,
} from "@/api/types";
import { useI18n, translate } from "@/app/i18n";
import { Progress } from "@/components/ui/progress";
import { formatDateTime } from "@/lib/dates";
import { formatEstimatedQuotaTotal, formatExactDecimal, formatUsd } from "@/lib/formatters";
import { unitLabel, usageLabel } from "./format";

function scopeLabel(scope: QuotaScope) {
  return [
    scope.kind && translate(scope.kind),
    scope.metered_limit_name,
    scope.models?.join(", "),
    scope.operations?.join(", "),
  ]
    .filter(Boolean)
    .join(" · ");
}

function limitUsedPercent(limit: QuotaLimit): number | null {
  if (limit.used_ratio != null) {
    const ratio = Number(limit.used_ratio);
    if (Number.isFinite(ratio)) return ratio * 100;
  }
  if (limit.remaining_percent != null) {
    const remaining = Number(limit.remaining_percent);
    if (Number.isFinite(remaining)) return 100 - remaining;
  }
  return null;
}

function durationLabel(seconds?: number) {
  if (seconds == null) return "";
  if (seconds % 86_400 === 0) return `${seconds / 86_400}d`;
  if (seconds % 3_600 === 0) return `${seconds / 3_600}h`;
  return `${seconds}s`;
}

const progressColors = {
  available: undefined,
  draining: "[&_[data-slot=progress-indicator]]:bg-warning",
  exhausted: "[&_[data-slot=progress-indicator]]:bg-destructive",
  unknown: "[&_[data-slot=progress-indicator]]:bg-muted-foreground",
};

export function QuotaWindow({ limit }: { limit: QuotaLimit }) {
  const { t } = useI18n();
  const { period } = limit;
  const duration = durationLabel(period.duration_seconds);
  const label = limit.id === "spend_control" ? "Spending limit" : limit.label || limit.id;
  const durationOnly =
    period.kind === "rolling" &&
    duration &&
    (label === duration ||
      label === `${duration}-window` ||
      (duration === "7d" && label === "weekly-window"));
  const title = durationOnly ? t("{duration} rolling window", { duration }) : t(label);
  const details = [
    scopeLabel(limit.scope),
    !durationOnly && t(period.kind.replaceAll("_", " ")),
    !durationOnly && duration,
    period.start && formatDateTime(period.start),
    period.reset_at && t("Resets {time}", { time: formatDateTime(period.reset_at) }),
  ]
    .filter(Boolean)
    .join(" · ");
  const usedPercent = limitUsedPercent(limit);
  const progressValue = usedPercent != null ? Math.min(100, Math.max(0, usedPercent)) : null;
  return (
    <div className="flex min-w-44 flex-col gap-1">
      <div className="flex items-baseline justify-between gap-2">
        <p className="font-medium">
          {title} · {t(limit.state)}
        </p>
        <p className="text-xs tabular-nums">{usageLabel(limit)}</p>
      </div>
      {progressValue != null ? (
        <Progress
          className={progressColors[limit.state]}
          aria-label={title}
          value={progressValue}
        />
      ) : null}
      {details && <p className="text-xs text-muted-foreground">{details}</p>}
      {limit.cost_amount != null ? (
        <div className="flex flex-col gap-0.5 text-xs">
          <div className="flex items-center justify-between gap-3">
            <span className="text-muted-foreground">{t("Period spend")}</span>
            <span className="font-medium tabular-nums">{formatUsd(limit.cost_amount)}</span>
          </div>
          {usedPercent != null ? (
            <div className="flex items-center justify-between gap-3">
              <span className="text-muted-foreground">{t("Estimated total quota")}</span>
              <span className="font-medium tabular-nums">
                {formatEstimatedQuotaTotal(limit.cost_amount, usedPercent)}
              </span>
            </div>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

function QuotaBalanceRow({ balance }: { balance: QuotaBalance }) {
  const { t } = useI18n();
  const flags = [
    balance.has_credits ? t("Credits enabled") : null,
    balance.unlimited ? t("Unlimited") : null,
  ]
    .filter(Boolean)
    .join(" · ");
  return (
    <div>
      <p className="font-medium">
        {balance.label || (balance.id === "credits" ? "Credits" : balance.id)} · {t(balance.kind)}
      </p>
      <p>
        {formatExactDecimal(balance.remaining, t("Unknown"))} {unitLabel(balance.unit)}
      </p>
      <p className="text-muted-foreground">
        {[
          flags,
          scopeLabel(balance.scope),
          balance.expires_at && t("Expires {time}", { time: formatDateTime(balance.expires_at) }),
        ]
          .filter(Boolean)
          .join(" · ")}
      </p>
    </div>
  );
}

function QuotaBenefitRow({ benefit }: { benefit: QuotaBenefit }) {
  const { t } = useI18n();
  return (
    <p>
      {[
        benefit.kind === "quota_reset" ? t("Quota reset") : benefit.kind,
        benefit.available_count ?? t("Unknown"),
        t(benefit.status),
        benefit.id !== benefit.kind ? benefit.id : undefined,
        scopeLabel(benefit.scope),
        benefit.expires_at && t("Expires {time}", { time: formatDateTime(benefit.expires_at) }),
      ]
        .filter((v) => v !== undefined && v !== "")
        .join(" · ")}
    </p>
  );
}

export function QuotaSummary({ snapshot }: { snapshot: QuotaSnapshot }) {
  const { t } = useI18n();
  return (
    <div className="flex flex-col gap-2 tabular-nums">
      {snapshot.limits?.map((limit) => (
        <QuotaWindow key={limit.id} limit={limit} />
      ))}
      {snapshot.balances?.map((balance) => (
        <QuotaBalanceRow key={balance.id} balance={balance} />
      ))}
      {snapshot.benefits?.map((benefit) => (
        <QuotaBenefitRow key={benefit.id} benefit={benefit} />
      ))}
      {snapshot.funding?.map((source) => (
        <p key={source.id}>
          {[
            t(source.kind === "extra_credits" ? "Extra Credits" : source.kind),
            t(source.availability),
            scopeLabel(source.scope),
          ]
            .filter(Boolean)
            .join(" · ")}
        </p>
      ))}
      <p className="text-muted-foreground">
        {t("Observed {time}", { time: formatDateTime(snapshot.observed_at) })}
      </p>
    </div>
  );
}

import type {
  QuotaSnapshot,
  QuotaScope,
  QuotaLimit,
  QuotaBalance,
  QuotaBenefit,
} from "@/api/types";
import { useI18n, translate } from "@/app/i18n";
import { formatDateTime } from "@/lib/dates";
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

export function QuotaWindow({ limit }: { limit: QuotaLimit }) {
  const { t } = useI18n();
  const { period } = limit;
  return (
    <div>
      <p className="font-medium">
        {limit.id === "spend_control" ? t("Spending limit") : t(limit.label || limit.id)} ·{" "}
        {t(limit.state)}
      </p>
      <p>{usageLabel(limit)}</p>
      <p className="text-muted-foreground">
        {[
          scopeLabel(limit.scope),
          t(period.kind.replaceAll("_", " ")),
          period.duration_seconds != null &&
            (period.duration_seconds % 3600 === 0
              ? `${period.duration_seconds / 3600}h`
              : `${period.duration_seconds}s`),
          period.start && formatDateTime(period.start),
          period.reset_at && t("Resets {time}", { time: formatDateTime(period.reset_at) }),
        ]
          .filter(Boolean)
          .join(" · ")}
      </p>
    </div>
  );
}

function QuotaBalanceRow({ balance }: { balance: QuotaBalance }) {
  const { t } = useI18n();
  const flags = [
    balance.has_credits != null && `has_credits=${balance.has_credits}`,
    balance.unlimited != null && `unlimited=${balance.unlimited}`,
  ]
    .filter(Boolean)
    .join(" · ");
  return (
    <div>
      <p className="font-medium">
        {balance.label || (balance.id === "credits" ? "Credits" : balance.id)} · {t(balance.kind)}
      </p>
      <p>
        {balance.remaining ?? t("Unknown")} {unitLabel(balance.unit)}
      </p>
      <p className="text-muted-foreground">
        {[
          flags && t("Provider flags: {flags}", { flags }),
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

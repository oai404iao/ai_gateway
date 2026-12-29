import type { QuotaLimit, QuotaWindowPeriod, QuotaUnit } from "@/api/types";
import { translate } from "@/app/i18n";
import { formatNumber } from "@/lib/formatters";

export function unitLabel(unit: QuotaUnit) {
  if (unit.kind === "credit" && unit.credit_id === "codex") return "Codex Credits";
  return unit.currency ?? unit.credit_id ?? translate(unit.kind);
}

export function usageLabel(value: QuotaLimit | QuotaWindowPeriod) {
  const parts = [];
  if (value.used_ratio != null)
    parts.push(
      translate("{percent}% used", {
        percent: formatNumber(Number(value.used_ratio) * 100, { maximumFractionDigits: 2 }),
      }),
    );
  const capacity =
    "unlimited" in value && value.unlimited ? translate("Unlimited") : value.capacity;
  if (value.used != null || capacity != null)
    parts.push(`${value.used ?? "—"} / ${capacity ?? "—"} ${unitLabel(value.unit)}`);
  if ("remaining" in value && value.remaining != null)
    parts.push(
      translate("{value} remaining", { value: `${value.remaining} ${unitLabel(value.unit)}` }),
    );
  if ("remaining_percent" in value && value.remaining_percent != null)
    parts.push(translate("{value} remaining", { value: `${value.remaining_percent}%` }));
  return parts.join(" · ") || "—";
}

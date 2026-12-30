import { Badge } from "@/components/ui/badge";
import type { ServiceTierConfig } from "@/api/types";
import { formatExactDecimal } from "@/lib/formatters";

export function ServiceTierBadges({
  tiers,
  compact = false,
  empty,
}: {
  tiers?: readonly ServiceTierConfig[];
  compact?: boolean;
  empty?: string;
}) {
  const enabledTiers = (tiers ?? []).filter((tier) => tier.id !== "auto" && tier.enabled !== false);
  if (enabledTiers.length === 0) return empty ?? null;

  return (
    <span className="flex flex-wrap gap-1">
      {enabledTiers.map((tier) => (
        <Badge
          key={tier.id}
          variant="outline"
          className={compact ? "px-1.5 py-0 font-mono text-[11px]" : "font-mono text-xs"}
        >
          {tier.id} {formatExactDecimal(tier.multiplier)}×
        </Badge>
      ))}
    </span>
  );
}

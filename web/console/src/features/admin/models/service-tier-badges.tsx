import { Badge } from "@/components/ui/badge";
import type { ServiceTierConfig } from "@/api/types";

export function ServiceTierBadges({
  tiers,
  compact = false,
}: {
  tiers?: readonly ServiceTierConfig[];
  compact?: boolean;
}) {
  const enabledTiers = (tiers ?? []).filter((tier) => tier.enabled !== false);
  if (enabledTiers.length === 0) return null;

  return (
    <span className="flex flex-wrap gap-1">
      {enabledTiers.map((tier) => (
        <Badge
          key={tier.id}
          variant="outline"
          className={compact ? "px-1.5 py-0 font-mono text-[11px]" : "font-mono text-xs"}
        >
          {tier.id} {tier.multiplier}×
        </Badge>
      ))}
    </span>
  );
}

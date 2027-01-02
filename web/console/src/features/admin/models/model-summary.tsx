import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { formatInteger } from "@/lib/formatters";
import { DetailField } from "@/components/shared/detail-field";
import { StatusBadge } from "@/components/shared/status-badge";
import type { ControlPlaneModel } from "@/api/types";
import { formatDateTime } from "@/lib/dates";
import { useI18n } from "@/app/i18n";
import { ServiceTierBadges } from "./service-tier-badges";
import { billingModeUnitLabel, normalizeBillingMode } from "@/lib/billing-mode";
import { formatPricingTokens } from "./pricing-tokens";
import { formatUnitPrice, PRICE_FIELDS } from "./model-pricing-schema";

export function ModelSummary({ model }: { model: ControlPlaneModel }) {
  const { t } = useI18n();
  const savedMode = normalizeBillingMode(model.billing_mode);
  return (
    <Card>
      <CardHeader className="wrap-anywhere">
        <CardTitle>{model.display_name}</CardTitle>
        {model.source_model_id !== model.display_name && (
          <CardDescription className="font-mono">{model.source_model_id}</CardDescription>
        )}
      </CardHeader>
      <CardContent>
        <dl className="grid grid-cols-1 gap-4">
          <DetailField label={t("Enabled")} value={<StatusBadge value={model.enabled} />} />
          <DetailField label={t("Provider")} value={model.provider_name ?? "—"} />
          {savedMode === "token" ? (
            <>
              <DetailField
                label={t("Base prices")}
                value={t("{currency} / {tokens} tokens", {
                  currency: "USD",
                  tokens: formatPricingTokens(model.price_unit_tokens),
                })}
              />
              {PRICE_FIELDS.map(({ key, label }) => (
                <DetailField
                  key={key}
                  label={t(label)}
                  value={<span className="tabular-nums">{formatUnitPrice(model[key])}</span>}
                />
              ))}
            </>
          ) : (
            <DetailField
              label={t(billingModeUnitLabel(savedMode))}
              value={formatUnitPrice(model.flat_unit_price)}
            />
          )}
          <DetailField label={t("Effective")} value={formatDateTime(model.price_effective_at)} />
          {savedMode === "token" && (
            <DetailField
              label={t("Long-context tiers")}
              value={
                <span className="tabular-nums">
                  {formatInteger(model.advanced_billing.long_context_tiers.length)}
                </span>
              }
            />
          )}
          <DetailField
            label={t("Request multipliers")}
            value={
              <span className="tabular-nums">
                {formatInteger(model.advanced_billing.request_multipliers.length)}
              </span>
            }
          />
          <DetailField
            label={t("UTC price windows")}
            value={
              <span className="tabular-nums">
                {formatInteger(model.advanced_billing.time_multipliers?.length ?? 0)}
              </span>
            }
          />
          <DetailField
            label={t("Service tiers")}
            value={
              <ServiceTierBadges tiers={model.advanced_billing.service_tiers} compact empty="—" />
            }
          />
        </dl>
      </CardContent>
    </Card>
  );
}

import { useId } from "react";
import type { BillingMode } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { Field, FieldDescription, FieldTitle } from "@/components/ui/field";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { BILLING_MODES, billingModeLabel, billingModeUnitLabel } from "@/lib/billing-mode";

export function BillingModeField({
  value,
  onChange,
}: {
  value: BillingMode;
  onChange: (mode: BillingMode) => void;
}) {
  const { t } = useI18n();
  const label = useId();
  return (
    <Field className="col-span-full">
      <FieldTitle id={label}>{t("Billing mode")}</FieldTitle>
      <ToggleGroup
        aria-labelledby={label}
        variant="outline"
        size="sm"
        className="flex-wrap"
        value={[value]}
        onValueChange={([selected]) => {
          const mode = BILLING_MODES.find((item) => item === selected);
          if (mode) onChange(mode);
        }}
      >
        {BILLING_MODES.map((mode) => (
          <ToggleGroupItem key={mode} value={mode}>
            {t(billingModeLabel(mode))}
          </ToggleGroupItem>
        ))}
      </ToggleGroup>
      <FieldDescription>
        {value === "token"
          ? t(
              "Enter USD rates per token unit. Uncached input excludes cache reads and writes. The cache write price is the full rate, not a surcharge.",
            )
          : t("Flat unit price in {unit}. Multipliers still apply.", {
              unit: t(billingModeUnitLabel(value)),
            })}
      </FieldDescription>
    </Field>
  );
}

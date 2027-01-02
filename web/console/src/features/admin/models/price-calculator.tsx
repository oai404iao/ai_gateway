import { useId, useState } from "react";
import { type UseFormReturn, Controller } from "react-hook-form";
import { Calculator, ChevronDown } from "lucide-react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { FieldGroup } from "@/components/ui/field";
import { DecimalField } from "@/components/shared/decimal-field";
import { useI18n } from "@/app/i18n";
import { multiplyDecimal } from "@/lib/decimal";
import { cn } from "@/lib/utils";
import { PRICE_FIELDS, type CalculatorForm, type PricingForm } from "./model-pricing-schema";

export function PriceCalculator({
  visible,
  form,
  calculator,
  formDisabled,
}: {
  visible: boolean;
  form: UseFormReturn<PricingForm>;
  calculator: UseFormReturn<CalculatorForm>;
  formDisabled: boolean;
}) {
  const { t } = useI18n();
  const calculatorPanelId = useId();
  const [calculatorOpen, setCalculatorOpen] = useState(false);
  if (!visible) return null;

  const fillBasePrices = calculator.handleSubmit((values) => {
    for (const field of PRICE_FIELDS) {
      form.setValue(
        field.key,
        multiplyDecimal(values[field.referenceKey], values.calculator_multiplier),
        { shouldDirty: true, shouldValidate: true },
      );
    }
    toast.success(t("Calculated prices filled"), { position: "top-center" });
  });

  const copyBaseToReference = () => {
    const values = form.getValues();
    for (const field of PRICE_FIELDS) {
      calculator.setValue(field.referenceKey, values[field.key], {
        shouldDirty: true,
        shouldValidate: true,
      });
    }
  };

  return (
    <Card variant="section">
      <CardHeader>
        <CardTitle className="hidden lg:block">
          <h2>{t("Multiplier calculator")}</h2>
        </CardTitle>
        <Button
          type="button"
          variant="ghost"
          className="justify-between lg:hidden"
          aria-expanded={calculatorOpen}
          aria-controls={calculatorPanelId}
          onClick={() => setCalculatorOpen(!calculatorOpen)}
        >
          {t("Multiplier calculator")}
          <ChevronDown data-icon="inline-end" className="group-aria-expanded/button:rotate-180" />
        </Button>
      </CardHeader>
      <CardContent id={calculatorPanelId} className={cn(!calculatorOpen && "hidden lg:block")}>
        <form onSubmit={fillBasePrices}>
          <fieldset className="flex min-w-0 flex-col gap-5" disabled={formDisabled}>
            <p className="text-sm text-muted-foreground">
              {t(
                "Multiply four reference prices and fill the base-price fields. Calculation changes stay local until you save.",
              )}
            </p>
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="self-start"
              onClick={copyBaseToReference}
            >
              {t("Copy base prices")}
            </Button>
            <FieldGroup>
              {PRICE_FIELDS.map((field) => (
                <Controller
                  key={field.referenceKey}
                  control={calculator.control}
                  name={field.referenceKey}
                  render={({ field: controlled, fieldState }) => (
                    <DecimalField
                      label={t(`Reference ${field.label.toLowerCase()}`)}
                      value={controlled.value}
                      onChange={controlled.onChange}
                      error={fieldState.error ? t(fieldState.error.message ?? "") : undefined}
                      required
                    />
                  )}
                />
              ))}
              <Controller
                control={calculator.control}
                name="calculator_multiplier"
                render={({ field, fieldState }) => (
                  <DecimalField
                    label={t("Calculator multiplier")}
                    value={field.value}
                    onChange={field.onChange}
                    error={fieldState.error ? t(fieldState.error.message ?? "") : undefined}
                    description={t("For example, 1.2 adds a 20% markup and 0.5 halves prices.")}
                    required
                  />
                )}
              />
            </FieldGroup>
            <Button type="submit" variant="secondary" className="h-auto min-h-8 whitespace-normal">
              <Calculator data-icon="inline-start" />
              {t("Calculate and fill base prices")}
            </Button>
          </fieldset>
        </form>
      </CardContent>
    </Card>
  );
}

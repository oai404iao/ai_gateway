import { useId, useState } from "react";
import { ChevronDown } from "lucide-react";
import type { BillingMode, ControlPlaneModel } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { DecimalInput } from "@/components/shared/decimal-field";
import { Button } from "@/components/ui/button";
import { FieldError } from "@/components/ui/field";
import { cn } from "@/lib/utils";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { useModels } from "@/features/admin/api";
import { isNonNegativeDecimal, multiplyDecimal } from "@/lib/decimal";
import { formatUsd } from "@/lib/formatters";
import { billingModeUnitLabel, normalizeBillingMode } from "@/lib/billing-mode";
import { modelLabel } from "./model-label";
import { formatUnitPrice, isStoredPrice, type BaseRates } from "./model-pricing-schema";

const buckets = [
  ["input_unit_price", "Uncached input"],
  ["cached_input_unit_price", "Cached input"],
  ["cache_write_unit_price", "Cache write"],
  ["output_unit_price", "Output"],
] as const;
const sampleLabels = {
  per_image: "Sample images",
  per_second: "Sample seconds",
  per_request: "Sample requests",
};

function validQuantity(mode: BillingMode, value: string) {
  if (mode === "per_second")
    return isNonNegativeDecimal(value) && /^\d{1,18}(?:\.\d{1,6})?$/.test(value);
  return /^\d+$/.test(value) && Number.isSafeInteger(Number(value));
}

export function ModelPriceComparison({
  model,
  draft,
}: {
  model: ControlPlaneModel;
  draft: BaseRates;
}) {
  const { t } = useI18n();
  const models = useModels();
  const [expanded, setExpanded] = useState(false);
  const panelId = useId();
  const [otherId, setOtherId] = useState("");
  const [samples, setSamples] = useState({
    token: ["10000", "0", "0", "2000"],
    per_image: ["1"],
    per_second: ["1"],
    per_request: ["1"],
  });
  const mode = normalizeBillingMode(draft.billing_mode);
  const workload = samples[mode];
  const validWorkload = workload.every((value) => validQuantity(mode, value));
  const sampleFields =
    mode === "token"
      ? buckets.map(([, label]) => t("{bucket} tokens", { bucket: t(label) }))
      : [t(sampleLabels[mode])];
  const options = [model, ...(models.data ?? []).filter((item) => item.id !== model.id)].filter(
    (item) => normalizeBillingMode(item.billing_mode) === mode,
  );
  const comparison = options.find((item) => item.id === otherId) ?? options[0];
  const estimate = (rates: BaseRates) => {
    if (mode !== "token") {
      const rate = rates.flat_unit_price ?? "";
      const validRate = isStoredPrice(rate);
      const units = mode === "per_second" ? workload[0] : String(Number(workload[0]));
      return {
        total: validWorkload && validRate ? multiplyDecimal(rate, units, 18) : null,
        lines: [
          {
            label: t(billingModeUnitLabel(mode)),
            value: formatUnitPrice(rate),
          },
        ],
      };
    }
    if (
      !validWorkload ||
      !Number.isSafeInteger(rates.price_unit_tokens) ||
      rates.price_unit_tokens <= 0 ||
      !buckets.every(([key]) => isStoredPrice(rates[key]))
    )
      return null;
    const costs = buckets.map(
      ([key], i) => (Number(rates[key]) * Number(workload[i])) / rates.price_unit_tokens,
    );
    return {
      total: costs.reduce((a, b) => a + b, 0),
      lines: buckets.map(([, label], i) => ({ label: t(label), value: formatUsd(costs[i]) })),
    };
  };
  const prices = [estimate(draft), comparison && estimate(comparison)];

  return (
    <section aria-label={t("Request cost comparison")} className="border-y">
      <Button
        type="button"
        variant="ghost"
        size="sm"
        className="w-full justify-between lg:hidden"
        aria-expanded={expanded}
        aria-controls={panelId}
        onClick={() => setExpanded(!expanded)}
      >
        {t("Request cost comparison")}
        <ChevronDown data-icon="inline-end" />
      </Button>
      <div id={panelId} className={cn(!expanded && "hidden lg:block")}>
        <header className="flex flex-wrap items-center justify-between gap-2 border-b py-2">
          <h2 className="text-sm font-semibold">{t("Request cost comparison")}</h2>
          {comparison && (
            <Select value={comparison.id} onValueChange={setOtherId}>
              <SelectTrigger aria-label={t("Comparison model")} size="sm" className="max-w-full">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  {options.map((m) => (
                    <SelectItem key={m.id} value={m.id}>
                      {modelLabel(m.display_name, m.source_model_id)}
                    </SelectItem>
                  ))}
                </SelectGroup>
              </SelectContent>
            </Select>
          )}
        </header>
        <div className="grid min-w-0 lg:grid-cols-[minmax(0,1fr)_minmax(17rem,.48fr)]">
          <div className="grid min-w-0 grid-cols-2 divide-x py-3">
            {[model, comparison].map((item, i) => {
              const costs = prices[i];
              return (
                <div key={i} className="min-w-0 px-3 first:pl-0">
                  <p className="text-xs text-muted-foreground">
                    {t(i === 0 ? "Draft base rates" : "Saved base rates")}
                  </p>
                  {item ? (
                    <p className="my-1 break-all font-mono text-xs">{item.source_model_id}</p>
                  ) : models.error ? null : (
                    <p className="my-1 text-xs">
                      {models.isLoading
                        ? t("Loading…")
                        : t("No saved model uses this billing mode.")}
                    </p>
                  )}
                  <output
                    aria-label={t(i === 0 ? "Draft estimate" : "Comparison estimate")}
                    className="block break-all text-xl font-semibold tabular-nums"
                  >
                    {formatUsd(costs?.total)}
                  </output>
                  <dl className="mt-2 grid gap-1 text-xs">
                    {costs?.lines.map(({ label, value }) => (
                      <div key={label} className="flex flex-wrap justify-between gap-x-2">
                        <dt className="text-muted-foreground">{label}</dt>
                        <dd className="tabular-nums">{value}</dd>
                      </div>
                    ))}
                  </dl>
                </div>
              );
            })}
          </div>
          <fieldset className="grid min-w-0 grid-cols-2 gap-2 border-t bg-muted/25 p-3 lg:border-t-0 lg:border-l">
            <legend className="sr-only">{t("Sample usage")}</legend>
            {sampleFields.map((label, i) => (
              <label
                key={label}
                className={cn(
                  "grid min-w-0 content-start gap-1 text-xs text-muted-foreground",
                  mode !== "token" && "col-span-2",
                )}
              >
                {label}
                <DecimalInput
                  type="number"
                  min={0}
                  step={mode === "per_second" ? "0.000001" : 1}
                  inputMode={mode === "per_second" ? "decimal" : "numeric"}
                  value={workload[i]}
                  aria-invalid={!validQuantity(mode, workload[i])}
                  aria-describedby={
                    !validQuantity(mode, workload[i]) ? `${panelId}-error` : undefined
                  }
                  onChange={(e) =>
                    setSamples({
                      ...samples,
                      [mode]: workload.map((n, j) => (j === i ? e.target.value : n)),
                    })
                  }
                />
              </label>
            ))}
            {!validWorkload && (
              <FieldError id={`${panelId}-error`} className="col-span-2 text-xs">
                {mode === "per_second"
                  ? t("Enter non-negative seconds with up to 6 decimal places.")
                  : t("Enter a whole, non-negative count.")}
              </FieldError>
            )}
          </fieldset>
        </div>
        <p className="border-t py-2 text-xs text-muted-foreground">
          {mode === "token" &&
            t("Count each input token once: uncached input, cache read, or cache write.")}{" "}
          {t("Estimated USD at base rates, before any tiers or multipliers.")}
        </p>
        {models.error && (
          <FieldError className="pb-2 text-xs">
            {t("Comparison models could not be loaded.")}
          </FieldError>
        )}
      </div>
    </section>
  );
}

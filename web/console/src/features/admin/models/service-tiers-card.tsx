import type { UseFieldArrayReturn, UseFormReturn } from "react-hook-form";
import { Controller } from "react-hook-form";
import { Layers, Plus, Trash2 } from "lucide-react";
import { toast } from "sonner";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Field, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { DecimalField } from "@/components/shared/decimal-field";
import { EmptyState } from "@/components/shared/empty-state";
import { useI18n } from "@/app/i18n";
import { SERVICE_TIER_PRESETS, type PricingForm } from "./model-pricing-schema";

export function ServiceTiersCard({
  form,
  serviceTiers,
  watchedServiceTiers,
}: {
  form: UseFormReturn<PricingForm>;
  serviceTiers: UseFieldArrayReturn<PricingForm, "service_tiers">;
  watchedServiceTiers: PricingForm["service_tiers"];
}) {
  const { t } = useI18n();

  const applyPreset = (id: string, multiplier: string) => {
    const existingIndex = watchedServiceTiers.findIndex((tier) => tier.id === id);
    if (existingIndex >= 0) {
      form.setValue(`service_tiers.${existingIndex}.multiplier`, multiplier, {
        shouldDirty: true,
        shouldValidate: true,
      });
      form.setValue(`service_tiers.${existingIndex}.enabled`, true, {
        shouldDirty: true,
        shouldValidate: true,
      });
      toast.success(t("Updated tier {tier}", { tier: `${id} ${multiplier}×` }));
      return;
    }
    if (serviceTiers.fields.length >= 32) return;
    serviceTiers.append({
      id,
      enabled: true,
      multiplier,
      description: "",
    });
  };

  const addCustomTier = () => {
    if (serviceTiers.fields.length >= 32) return;
    serviceTiers.append({
      id: "",
      enabled: true,
      multiplier: "1",
      description: "",
    });
  };

  const tierCollectionErrors = form.formState.errors.service_tiers as
    | { message?: string; root?: { message?: string } }
    | undefined;
  const collectionError = tierCollectionErrors?.message ?? tierCollectionErrors?.root?.message;

  return (
    <Card variant="section" className="min-w-0 lg:col-start-1 lg:row-start-2">
      <CardHeader>
        <CardTitle>{t("Service tiers")}</CardTitle>
        <CardDescription>
          {t(
            "Configure allowed service_tier values and actual-tier billing multipliers. Requests for unconfigured or disabled tiers are rejected with HTTP 400.",
          )}
        </CardDescription>
        <div className="mt-2 flex flex-wrap gap-2">
          {SERVICE_TIER_PRESETS.map((preset) => (
            <Button
              key={preset.label}
              type="button"
              variant="outline"
              size="sm"
              className="font-mono"
              onClick={() => applyPreset(preset.id, preset.multiplier)}
            >
              <Plus data-icon="inline-start" />
              {preset.label}
            </Button>
          ))}
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={serviceTiers.fields.length >= 32}
            onClick={addCustomTier}
          >
            <Plus data-icon="inline-start" />
            {t("Add custom tier")}
          </Button>
        </div>
        {collectionError ? (
          <FieldError tabIndex={-1} data-window-error="">
            {t(collectionError)}
          </FieldError>
        ) : null}
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {serviceTiers.fields.length === 0 ? (
          <EmptyState
            media={<Layers />}
            title={t("No per-model service tiers configured")}
            description={t(
              "Only default (or legacy /service_tier request multipliers) are accepted until service tiers are added.",
            )}
          />
        ) : (
          serviceTiers.fields.map((tier, index) => {
            const errors = form.formState.errors.service_tiers?.[index];
            const current = watchedServiceTiers[index];
            const tierLabel = current?.id || t("Service tier {number}", { number: index + 1 });
            return (
              <Card key={tier.id} size="sm">
                <CardHeader>
                  <CardTitle className="font-mono wrap-anywhere">{tierLabel}</CardTitle>
                  <CardAction className="flex items-center gap-2">
                    <Badge variant={current?.enabled ? "secondary" : "outline"}>
                      {current?.enabled ? t("Enabled") : t("Disabled")}
                    </Badge>
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon-sm"
                      aria-label={t("Remove {label}", { label: tierLabel })}
                      onClick={() => serviceTiers.remove(index)}
                    >
                      <Trash2 />
                    </Button>
                  </CardAction>
                </CardHeader>
                <CardContent>
                  <FieldGroup className="grid gap-4 md:grid-cols-2">
                    <Field data-invalid={Boolean(errors?.id)}>
                      <FieldLabel htmlFor={`service_tier_${index}_id`}>
                        {t("Service tier ID")}
                      </FieldLabel>
                      <Input
                        id={`service_tier_${index}_id`}
                        className="font-mono"
                        placeholder="priority"
                        aria-invalid={Boolean(errors?.id)}
                        {...form.register(`service_tiers.${index}.id`)}
                      />
                      {errors?.id ? <FieldError>{t(errors.id.message ?? "")}</FieldError> : null}
                    </Field>
                    <Controller
                      control={form.control}
                      name={`service_tiers.${index}.multiplier`}
                      render={({ field, fieldState }) => (
                        <DecimalField
                          label={t("Tier multiplier")}
                          value={field.value}
                          onChange={field.onChange}
                          error={fieldState.error ? t(fieldState.error.message ?? "") : undefined}
                          required
                        />
                      )}
                    />
                    <Field data-invalid={Boolean(errors?.description)}>
                      <FieldLabel htmlFor={`service_tier_${index}_description`}>
                        {t("Description (optional)")}
                      </FieldLabel>
                      <Input
                        id={`service_tier_${index}_description`}
                        aria-invalid={Boolean(errors?.description)}
                        {...form.register(`service_tiers.${index}.description`)}
                      />
                      {errors?.description ? (
                        <FieldError>{t(errors.description.message ?? "")}</FieldError>
                      ) : null}
                    </Field>
                    <Controller
                      control={form.control}
                      name={`service_tiers.${index}.enabled`}
                      render={({ field }) => (
                        <Field orientation="horizontal" className="self-end pb-1">
                          <FieldLabel htmlFor={`service_tier_${index}_enabled`}>
                            {t("Enabled")}
                          </FieldLabel>
                          <Switch
                            id={`service_tier_${index}_enabled`}
                            checked={field.value}
                            onCheckedChange={(checked) => field.onChange(Boolean(checked))}
                          />
                        </Field>
                      )}
                    />
                  </FieldGroup>
                </CardContent>
              </Card>
            );
          })
        )}
      </CardContent>
    </Card>
  );
}

import { useEffect, useId, useRef, useState } from "react";
import { Controller, useFieldArray, useForm, useWatch } from "react-hook-form";
import { zodResolver } from "@hookform/resolvers/zod";
import { CheckCircle2, RotateCcw } from "lucide-react";
import { useParams, useSearchParams } from "react-router";
import { toast } from "sonner";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Field, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/ui/spinner";
import { DecimalField } from "@/components/shared/decimal-field";
import { DetailField } from "@/components/shared/detail-field";
import { ApiError } from "@/api/errors";
import type { BillingMode, ControlPlaneModel, ModelInput } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { safeAdminReturnPath } from "@/features/admin/model-setup/model-setup-navigation";
import { useModel, useUpdateModel } from "@/features/admin/api";
import { AdminDetailShell } from "@/features/admin/components/admin-detail-shell";
import { useConfigurationDraft } from "@/hooks/use-configuration-draft";
import { formatDateTime } from "@/lib/dates";
import { formatPricingTokens } from "./pricing-tokens";
import { billingModeUnitLabel } from "@/lib/billing-mode";
import { BillingModeField } from "./billing-mode-field";
import { ModelPriceComparison } from "./model-price-comparison";
import { ServiceTiersCard } from "./service-tiers-card";
import { ClientCapabilitiesCard } from "./client-capabilities-card";
import { ServiceTierBadges } from "./service-tier-badges";
import {
  ALL_WEEKDAYS,
  basePricesForModel,
  calculatorFormForModel,
  calculatorSchema,
  empty,
  emptyCalculator,
  formatUnitPrice,
  fromLocalInput,
  hasClientCapabilityOverrides,
  PRICE_FIELDS,
  pricingFormForModel,
  schema,
  serializeClientCapabilities,
  serializeServiceTiers,
  toLocalInput,
  type CalculatorForm,
  type PricingForm,
} from "./model-pricing-schema";
import { PriceWindowsCard, WeekdaySummary } from "./price-windows-card";
import { PriceCalculator } from "./price-calculator";

export function ModelPricingPage({
  id: propId,
  embedded = false,
  onDone,
}: { id?: string; embedded?: boolean; onDone?: () => void } = {}) {
  const params = useParams();
  const id = propId ?? params.id ?? "";
  const [searchParams] = useSearchParams();
  const returnTo = safeAdminReturnPath(searchParams.get("returnTo"), `/admin/models/${id}`);
  const { data, etag, isLoading, error, refetch } = useModel(id);
  const update = useUpdateModel(id);
  const { t } = useI18n();
  const pricingFormId = useId();
  const pricingForm = useRef<HTMLFormElement>(null);
  const [focusErrorCount, setFocusErrorCount] = useState(0);
  const [reloadRequired, setReloadRequired] = useState(false);
  const [isReloading, setIsReloading] = useState(false);
  const [syncedPricing, setSyncedPricing] = useState<{
    model: ControlPlaneModel;
    version: string;
  } | null>(null);
  const form = useForm<PricingForm>({
    resolver: zodResolver(schema),
    defaultValues: empty,
    shouldFocusError: false,
  });
  const calculator = useForm<CalculatorForm>({
    resolver: zodResolver(calculatorSchema),
    defaultValues: emptyCalculator,
  });
  const {
    reset: resetForm,
    formState: { isSubmitting },
  } = form;
  const [
    billingMode,
    flatUnitPrice,
    inputUnitPrice,
    cachedInputUnitPrice,
    cacheWriteUnitPrice,
    outputUnitPrice,
    priceUnitTokens,
    priceEffectiveAt,
    watchedWindows,
    watchedServiceTiers,
  ] = useWatch({
    control: form.control,
    name: [
      "billing_mode",
      "flat_unit_price",
      "input_unit_price",
      "cached_input_unit_price",
      "cache_write_unit_price",
      "output_unit_price",
      "price_unit_tokens",
      "price_effective_at",
      "time_multipliers",
      "service_tiers",
    ],
  });
  const { reset: resetCalculator } = calculator;
  const resetPricing = (model: ControlPlaneModel, version: string) => {
    setSyncedPricing({ model, version });
    setReloadRequired(false);
  };
  const serviceTiers = useFieldArray({
    control: form.control,
    name: "service_tiers",
  });
  const pricingIsDirty = form.formState.isDirty;
  const formIsDirty = pricingIsDirty || (billingMode === "token" && calculator.formState.isDirty);
  const { navigate, navigationGuard, markSaved } = useConfigurationDraft(isSubmitting, formIsDirty);

  if (
    data &&
    !formIsDirty &&
    (syncedPricing?.model !== data.data || syncedPricing?.version !== etag)
  ) {
    resetPricing(data.data, etag);
  }

  useEffect(() => {
    if (!focusErrorCount || isSubmitting) return;
    const invalid = pricingForm.current?.querySelector<HTMLElement>(
      'input[aria-invalid="true"], [aria-invalid="true"][role="group"] button, [data-window-error]',
    );
    if (invalid) {
      invalid.focus({ preventScroll: true });
      invalid.scrollIntoView({ block: "center" });
    }
  }, [focusErrorCount, isSubmitting]);

  useEffect(() => {
    if (!syncedPricing) return;
    resetForm(pricingFormForModel(syncedPricing.model));
    resetCalculator(calculatorFormForModel(syncedPricing.model));
  }, [syncedPricing, resetForm, resetCalculator]);

  const changeBillingMode = (mode: BillingMode) => {
    if (billingMode === "token") {
      form.resetField("price_unit_tokens");
      for (const { key } of PRICE_FIELDS) form.resetField(key);
    }
    const prices = basePricesForModel(syncedPricing?.model, mode);
    form.setValue("billing_mode", mode, { shouldDirty: true });
    form.setValue("flat_unit_price", prices.flat_unit_price, { shouldDirty: true });
    form.clearErrors("flat_unit_price");
  };

  const reloadLatest = async () => {
    setIsReloading(true);
    try {
      const refreshed = await refetch();
      if (refreshed.isSuccess && refreshed.data) {
        resetPricing(refreshed.data.data, refreshed.data.etag);
        toast.success(t("Latest model pricing loaded"));
      } else {
        toast.error(t("The latest model pricing could not be reloaded."));
      }
    } finally {
      setIsReloading(false);
    }
  };

  const submit = form.handleSubmit(
    async (values) => {
      if (!data || reloadRequired) return;
      const model = data.data;
      const serializedTiers = serializeServiceTiers(values.service_tiers);
      const serializedCapabilities = serializeClientCapabilities(
        values.client_capabilities,
        model.advanced_billing.client_capabilities,
      );
      const includeServiceTiers =
        serializedTiers.length > 0 || (model.advanced_billing.service_tiers?.length ?? 0) > 0;
      const input: ModelInput = {
        source_model_id: model.source_model_id,
        display_name: model.display_name,
        provider_name: model.provider_name,
        enabled: model.enabled,
        billing_mode: values.billing_mode,
        flat_unit_price: values.flat_unit_price,
        price_unit_tokens: values.price_unit_tokens,
        input_unit_price: values.input_unit_price,
        cached_input_unit_price: values.cached_input_unit_price,
        cache_write_unit_price: values.cache_write_unit_price,
        output_unit_price: values.output_unit_price,
        price_effective_at:
          values.price_effective_at === toLocalInput(model.price_effective_at)
            ? model.price_effective_at
            : fromLocalInput(values.price_effective_at),
        advanced_billing: {
          long_context_tiers: model.advanced_billing.long_context_tiers,
          request_multipliers: model.advanced_billing.request_multipliers,
          time_multipliers: values.time_multipliers,
          ...(includeServiceTiers ? { service_tiers: serializedTiers } : {}),
          ...(serializedCapabilities ? { client_capabilities: serializedCapabilities } : {}),
        },
      };
      try {
        await update.mutateAsync({ input, ifMatch: syncedPricing?.version ?? "" });
        const refreshed = await refetch();
        if (refreshed.isSuccess && refreshed.data) {
          resetPricing(refreshed.data.data, refreshed.data.etag);
          toast.success(t("Model pricing updated"));
          markSaved();
          if (embedded) onDone?.();
          else if (searchParams.has("returnTo")) navigate(returnTo, { replace: true });
        } else {
          setReloadRequired(true);
          toast.error(t("Pricing was saved, but the latest model version could not be reloaded."));
        }
      } catch (mutationError) {
        if (mutationError instanceof ApiError && mutationError.isConflict) {
          const refreshed = await refetch();
          if (refreshed.isSuccess && refreshed.data) {
            resetPricing(refreshed.data.data, refreshed.data.etag);
            toast.error(t("This pricing model was changed elsewhere. Reloading."));
          } else {
            setReloadRequired(true);
            toast.error(
              t(
                "This pricing model changed elsewhere, but the latest version could not be reloaded.",
              ),
            );
          }
        } else {
          toast.error(mutationError instanceof Error ? mutationError.message : t("Save failed"));
        }
      }
    },
    () => setFocusErrorCount((count) => count + 1),
  );

  const formDisabled = isSubmitting || update.isPending || isReloading;
  const configuredWeekdays = ALL_WEEKDAYS.filter((weekday) =>
    watchedWindows.some((window) => window.weekdays.includes(weekday)),
  );
  return (
    <AdminDetailShell
      embedded={embedded}
      inDrawer={embedded}
      navigationGuard={navigationGuard}
      title={data?.data.display_name || t("Model pricing")}
      backPath={returnTo}
      isLoading={isLoading}
      error={data ? null : error}
      hasData={Boolean(data)}
      editCard={
        data ? (
          <div className="flex min-w-0 flex-col gap-4">
            <ModelPriceComparison
              model={data.data}
              draft={{
                billing_mode: billingMode,
                flat_unit_price: flatUnitPrice,
                input_unit_price: inputUnitPrice,
                cached_input_unit_price: cachedInputUnitPrice,
                cache_write_unit_price: cacheWriteUnitPrice,
                output_unit_price: outputUnitPrice,
                price_unit_tokens: priceUnitTokens,
              }}
            />
            <div className="grid gap-3 [&_:is(input,button,[tabindex])]:scroll-my-24 lg:grid-cols-[minmax(0,2fr)_minmax(20rem,1fr)] lg:items-start">
              <form
                id={pricingFormId}
                ref={pricingForm}
                className="contents"
                noValidate
                onSubmit={submit}
              >
                <fieldset className="contents" disabled={formDisabled}>
                  <Card variant="section" className="min-w-0 lg:col-start-1 lg:row-start-1">
                    <CardHeader>
                      <CardTitle>{t("Base prices")}</CardTitle>
                    </CardHeader>
                    <CardContent>
                      <FieldGroup className="grid gap-5 md:grid-cols-2">
                        <BillingModeField value={billingMode} onChange={changeBillingMode} />
                        {billingMode === "token" ? (
                          <Field data-invalid={Boolean(form.formState.errors.price_unit_tokens)}>
                            <FieldLabel htmlFor="pricing_price_unit_tokens">
                              {t("Price unit tokens")}
                            </FieldLabel>
                            <Input
                              id="pricing_price_unit_tokens"
                              type="number"
                              min={1}
                              aria-invalid={Boolean(form.formState.errors.price_unit_tokens)}
                              {...form.register("price_unit_tokens", { valueAsNumber: true })}
                            />
                            {form.formState.errors.price_unit_tokens ? (
                              <FieldError>
                                {t(form.formState.errors.price_unit_tokens.message ?? "")}
                              </FieldError>
                            ) : null}
                          </Field>
                        ) : (
                          <Controller
                            control={form.control}
                            name="flat_unit_price"
                            render={({ field: controlled, fieldState }) => (
                              <DecimalField
                                label={t("Flat unit price ({unit})", {
                                  unit: t(billingModeUnitLabel(billingMode)),
                                })}
                                value={controlled.value}
                                onChange={controlled.onChange}
                                error={
                                  fieldState.error ? t(fieldState.error.message ?? "") : undefined
                                }
                                required
                              />
                            )}
                          />
                        )}
                        <Field data-invalid={Boolean(form.formState.errors.price_effective_at)}>
                          <FieldLabel htmlFor="pricing_price_effective_at">
                            {t("Price effective at")}
                          </FieldLabel>
                          <Input
                            id="pricing_price_effective_at"
                            type="datetime-local"
                            step={0.001}
                            aria-invalid={Boolean(form.formState.errors.price_effective_at)}
                            {...form.register("price_effective_at")}
                          />
                          {form.formState.errors.price_effective_at ? (
                            <FieldError>
                              {t(form.formState.errors.price_effective_at.message ?? "")}
                            </FieldError>
                          ) : null}
                        </Field>
                        {billingMode === "token"
                          ? PRICE_FIELDS.map((field) => (
                              <Controller
                                key={field.key}
                                control={form.control}
                                name={field.key}
                                render={({ field: controlled, fieldState }) => (
                                  <DecimalField
                                    label={t(field.label)}
                                    value={controlled.value}
                                    onChange={controlled.onChange}
                                    error={
                                      fieldState.error
                                        ? t(fieldState.error.message ?? "")
                                        : undefined
                                    }
                                    required
                                  />
                                )}
                              />
                            ))
                          : null}
                      </FieldGroup>
                    </CardContent>
                  </Card>

                  <ServiceTiersCard
                    form={form}
                    serviceTiers={serviceTiers}
                    watchedServiceTiers={watchedServiceTiers}
                  />

                  <PriceWindowsCard form={form} watchedWindows={watchedWindows} />

                  <ClientCapabilitiesCard
                    key={data.data.id}
                    form={form}
                    defaultOpen={hasClientCapabilityOverrides(
                      data.data.advanced_billing.client_capabilities,
                    )}
                  />
                </fieldset>
              </form>

              <div className="flex min-w-0 flex-col gap-6 lg:col-start-2 lg:row-span-4 lg:row-start-1">
                <PriceCalculator
                  visible={billingMode === "token"}
                  form={form}
                  calculator={calculator}
                  formDisabled={formDisabled}
                />

                <Card variant="section">
                  <CardHeader>
                    <CardTitle>{t("Review and save")}</CardTitle>
                  </CardHeader>
                  <CardContent>
                    <dl className="grid grid-cols-2 gap-4">
                      <DetailField label={t("Model")} value={data.data.source_model_id} mono />
                      {billingMode === "token" ? (
                        <DetailField
                          label={t("Price unit tokens")}
                          value={formatPricingTokens(priceUnitTokens)}
                        />
                      ) : (
                        <DetailField
                          label={t(billingModeUnitLabel(billingMode))}
                          value={formatUnitPrice(flatUnitPrice)}
                        />
                      )}
                      <DetailField label={t("Price windows")} value={watchedWindows.length} />
                      <DetailField
                        label={t("Window start weekdays")}
                        value={<WeekdaySummary days={configuredWeekdays} />}
                      />
                      <DetailField
                        label={t("Service tiers")}
                        value={
                          <ServiceTierBadges
                            tiers={watchedServiceTiers}
                            compact
                            empty={t("None")}
                          />
                        }
                        className="col-span-2"
                      />
                      <DetailField
                        label={t("Effective")}
                        value={formatDateTime(fromLocalInput(priceEffectiveAt))}
                        className="col-span-2"
                      />
                    </dl>
                  </CardContent>
                </Card>
              </div>

              <div className="bottom-[var(--console-dock-clearance,0px)] z-10 flex flex-wrap items-center justify-between gap-2 border-t bg-background py-2 pb-[max(--spacing(2),env(safe-area-inset-bottom))] lg:col-span-2 [@media(min-height:24rem)]:sticky">
                <Badge
                  variant={pricingIsDirty || reloadRequired ? "default" : "secondary"}
                  aria-live="polite"
                >
                  {reloadRequired
                    ? t("Reload required")
                    : pricingIsDirty
                      ? t("Unsaved changes")
                      : t("Saved")}
                </Badge>
                <div className="flex flex-wrap gap-2">
                  <Button
                    type="submit"
                    form={pricingFormId}
                    disabled={formDisabled || reloadRequired || !pricingIsDirty}
                  >
                    {isSubmitting || update.isPending ? (
                      <Spinner data-icon="inline-start" />
                    ) : (
                      <CheckCircle2 data-icon="inline-start" />
                    )}
                    {t("Save model pricing")}
                  </Button>
                  {reloadRequired ? (
                    <Button
                      type="button"
                      variant="secondary"
                      disabled={isReloading}
                      onClick={reloadLatest}
                    >
                      {isReloading ? (
                        <Spinner data-icon="inline-start" />
                      ) : (
                        <RotateCcw data-icon="inline-start" />
                      )}
                      {t("Reload latest model")}
                    </Button>
                  ) : (
                    <Button
                      type="button"
                      variant="ghost"
                      disabled={formDisabled || !pricingIsDirty}
                      onClick={() => resetPricing(data.data, etag)}
                    >
                      <RotateCcw data-icon="inline-start" />
                      {t("Discard pricing changes")}
                    </Button>
                  )}
                </div>
              </div>
            </div>
          </div>
        ) : null
      }
    />
  );
}

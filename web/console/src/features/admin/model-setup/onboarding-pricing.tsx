import { useState } from "react";
import type {
  ControlPlaneModel,
  ModelInput,
  ModelSyncPreviewModel,
  ModelSyncSource,
} from "@/api/types";
import { useI18n } from "@/app/i18n";
import { DecimalField } from "@/components/shared/decimal-field";
import { ErrorAlert } from "@/components/shared/async-resource";
import { JsonViewer } from "@/components/shared/json-viewer";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Field, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { useModelSyncPreview } from "@/features/admin/api";
import { CatalogSource } from "@/features/admin/catalog/catalog-source";
import { billingModeUnitLabel, normalizeBillingMode } from "@/lib/billing-mode";
import { BillingModeField } from "@/features/admin/models/billing-mode-field";
import { modelLabel } from "@/features/admin/models/model-label";
import {
  basePriceSchema,
  basePricesForModel,
  copyAdvancedBilling,
  formatUnitPrice,
  isStoredPrice,
  PRICE_FIELDS,
} from "@/features/admin/models/model-pricing-schema";
import { formatPricingTokens } from "@/features/admin/models/pricing-tokens";

import { existingSelection, type PricedSelection, type Quote } from "./onboarding-price";

export function PriceSummary({ quote }: { quote: Quote }) {
  const { t } = useI18n();
  const advanced = quote.advanced_billing;
  const mode = normalizeBillingMode(quote.billing_mode);
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <p className="text-sm font-medium">
        {mode === "token"
          ? t("Base prices · {currency} / {tokens} tokens", {
              currency: "USD",
              tokens: formatPricingTokens(quote.price_unit_tokens),
            })
          : t("Base prices · {unit}", { unit: t(billingModeUnitLabel(mode)) })}
      </p>
      {mode === "token" ? (
        <dl className="grid grid-cols-2 gap-3 sm:grid-cols-4">
          {PRICE_FIELDS.map(({ key, label }) => (
            <div className="min-w-0" key={key}>
              <dt className="text-xs text-muted-foreground">{t(label)}</dt>
              <dd className="wrap-anywhere text-sm tabular-nums">{formatUnitPrice(quote[key])}</dd>
            </div>
          ))}
        </dl>
      ) : (
        <p className="wrap-anywhere text-sm tabular-nums">
          {formatUnitPrice(quote.flat_unit_price)}
        </p>
      )}
      {advanced &&
      (advanced.long_context_tiers.length ||
        advanced.service_tiers?.length ||
        advanced.request_multipliers.length ||
        advanced.time_multipliers?.length) ? (
        <div className="text-sm">
          {t("Advanced billing")}
          <JsonViewer value={advanced} />
        </div>
      ) : null}
    </div>
  );
}

export function OnboardingPricing({
  models,
  onReview,
  onEdit,
  catalogRevision,
}: {
  models: ControlPlaneModel[];
  onReview: (selection: PricedSelection) => void;
  onEdit: () => void;
  catalogRevision: number;
}) {
  const { t } = useI18n();
  const [name, setName] = useState("");
  const [method, setMethod] = useState("manual");
  const [copy, setCopy] = useState<ControlPlaneModel | null>(null);
  const [catalog, setCatalog] = useState<{ row: ModelSyncPreviewModel; revision: number } | null>(
    null,
  );
  const [values, setValues] = useState({
    ...basePricesForModel(),
    input_unit_price: "",
    output_unit_price: "",
    price_unit_tokens: "1000000",
  });
  const [submitted, setSubmitted] = useState(false);
  const manual =
    values.billing_mode === "token"
      ? { ...values, price_unit_tokens: Number(values.price_unit_tokens), flat_unit_price: "0" }
      : {
          ...basePricesForModel(undefined, values.billing_mode),
          flat_unit_price: values.flat_unit_price,
        };
  function editPrices(change: Partial<typeof values>) {
    setValues({ ...values, ...change });
    onEdit();
  }
  function priceError(value: string) {
    return submitted && !isStoredPrice(value)
      ? t("Enter a non-negative decimal with at most 12 decimal places.")
      : undefined;
  }
  const id = name.trim();
  const local = models.find((model) => model.source_model_id === id);
  const catalogRow =
    catalog?.row.model_id === id && catalog.revision === catalogRevision ? catalog.row : null;
  const quote =
    local ??
    (method === "copy"
      ? copy
      : method === "catalog"
        ? catalogRow && { ...catalogRow, price_unit_tokens: 1000000 }
        : null);
  const complete =
    id && (quote || (method === "manual" && basePriceSchema.safeParse(manual).success));
  function review() {
    setSubmitted(true);
    if (!complete) return;
    if (local) return onReview(existingSelection(local));
    if (method === "catalog" && catalogRow && quote) {
      const { model_id, provider_id, preview_token, source } = catalogRow;
      return onReview({
        name: id,
        source: `${catalogRow.provider_name} · ${provider_id}`,
        quote,
        model: { catalog: { model_id, provider_id, preview_token, source } },
      });
    }
    const template = method === "copy" ? copy : null;
    const input: ModelInput = {
      source_model_id: id,
      display_name: id,
      enabled: true,
      provider_name: template?.provider_name ?? null,
      ...(template ? basePricesForModel(template) : manual),
      price_effective_at: new Date().toISOString(),
      advanced_billing: template?.advanced_billing,
    };
    onReview({
      name: id,
      source: template
        ? t("Copied from {model}", { model: template.source_model_id })
        : t("Enter prices"),
      quote: input,
      model: { create: input },
    });
  }
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("1 · Model and pricing")}</CardTitle>
      </CardHeader>
      <CardContent>
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault();
            review();
          }}
        >
          <Field>
            <FieldLabel htmlFor="onboard-name">{t("Client model id")}</FieldLabel>
            <Input
              id="onboard-name"
              required
              value={name}
              onChange={(e) => {
                setName(e.target.value);
                setCatalog(null);
                setSubmitted(false);
                onEdit();
              }}
            />
          </Field>
          {local ? (
            <p role="status" className="text-sm">
              {t("Use existing pricing without changes")}
            </p>
          ) : (
            <>
              <Field>
                <FieldLabel htmlFor="price-source">{t("Price source")}</FieldLabel>
                <Select
                  value={method}
                  onValueChange={(value) => {
                    setMethod(value);
                    setCatalog(null);
                    setSubmitted(false);
                    onEdit();
                  }}
                >
                  <SelectTrigger id="price-source">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectGroup>
                      <SelectItem value="manual">{t("Enter prices")}</SelectItem>
                      <SelectItem value="copy">{t("Copy local pricing")}</SelectItem>
                      <SelectItem value="catalog">{t("Import catalog pricing")}</SelectItem>
                    </SelectGroup>
                  </SelectContent>
                </Select>
              </Field>
              {method === "manual" && (
                <FieldGroup className="grid gap-4 sm:grid-cols-2">
                  <BillingModeField
                    value={values.billing_mode}
                    onChange={(mode) => {
                      setSubmitted(false);
                      editPrices({ billing_mode: mode, flat_unit_price: "" });
                    }}
                  />
                  {values.billing_mode === "token" ? (
                    <>
                      <Field className="sm:col-span-2">
                        <FieldLabel htmlFor="onboard-unit">{t("Price unit tokens")}</FieldLabel>
                        <Input
                          id="onboard-unit"
                          type="number"
                          min="1"
                          step="1"
                          required
                          value={values.price_unit_tokens}
                          onChange={(e) => editPrices({ price_unit_tokens: e.target.value })}
                        />
                      </Field>
                      {PRICE_FIELDS.map(({ key, label }) => (
                        <DecimalField
                          key={key}
                          label={`${t(label)} (USD)`}
                          value={values[key]}
                          required
                          error={priceError(values[key])}
                          onChange={(value) => editPrices({ [key]: value })}
                        />
                      ))}
                    </>
                  ) : (
                    <DecimalField
                      label={t("Flat unit price ({unit})", {
                        unit: t(billingModeUnitLabel(values.billing_mode)),
                      })}
                      value={values.flat_unit_price}
                      required
                      onChange={(value) => editPrices({ flat_unit_price: value })}
                      error={priceError(values.flat_unit_price)}
                    />
                  )}
                </FieldGroup>
              )}
              {method === "copy" && (
                <Field>
                  <FieldLabel htmlFor="onboard-copy">{t("Copy pricing from model")}</FieldLabel>
                  <Select
                    value={copy?.id ?? ""}
                    onValueChange={(value) => {
                      const source = models.find((m) => m.id === value);
                      setCopy(
                        source
                          ? {
                              ...source,
                              advanced_billing: copyAdvancedBilling(source.advanced_billing),
                            }
                          : null,
                      );
                      onEdit();
                    }}
                  >
                    <SelectTrigger id="onboard-copy" className="max-w-full">
                      <SelectValue placeholder={t("Choose a model")} />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectGroup>
                        {models.map((m) => (
                          <SelectItem key={m.id} value={m.id}>
                            {modelLabel(m.display_name, m.source_model_id)}
                          </SelectItem>
                        ))}
                      </SelectGroup>
                    </SelectContent>
                  </Select>
                </Field>
              )}
              {method === "catalog" && (
                <CatalogChoice
                  key={`${id}:${catalogRevision}`}
                  name={id}
                  selected={catalogRow}
                  onSelect={(row) => {
                    setCatalog(row && { row, revision: catalogRevision });
                    onEdit();
                  }}
                />
              )}
            </>
          )}
          {quote && <PriceSummary quote={quote} />}
          {submitted && !complete && (
            <FieldError>{t("Enter a model ID and confirm its pricing first.")}</FieldError>
          )}
          <Button type="submit" className="self-start">
            {t("Review routing candidates")}
          </Button>
        </form>
      </CardContent>
    </Card>
  );
}

function CatalogChoice({
  name,
  selected,
  onSelect,
}: {
  name: string;
  selected: ModelSyncPreviewModel | null;
  onSelect: (row: ModelSyncPreviewModel | null) => void;
}) {
  const { t } = useI18n();
  const preview = useModelSyncPreview();
  const [source, setSource] = useState<ModelSyncSource>(selected?.source ?? "models.dev");
  const rows =
    preview.data?.models.filter((row) => row.model_id === name && row.action === "import") ?? [];
  return (
    <div className="flex flex-col items-start gap-3">
      <CatalogSource
        value={source}
        disabled={preview.isPending}
        onChange={(next) => {
          setSource(next);
          preview.reset();
          onSelect(null);
        }}
      />
      <Button
        type="button"
        variant="outline"
        disabled={!name || preview.isPending}
        onClick={() => {
          onSelect(null);
          preview.mutate({ source, provider_ids: [] });
        }}
      >
        {t("Find exact catalog model")}
      </Button>
      {preview.error && <ErrorAlert error={preview.error} />}
      {preview.isSuccess && !rows.length && (
        <p role="status" className="text-sm">
          {t("No new catalog entry matches this model ID.")}
        </p>
      )}
      {!!rows.length && (
        <Field>
          <FieldLabel htmlFor="onboard-catalog">{t("Catalog entry")}</FieldLabel>
          <Select
            value={selected?.provider_id ?? ""}
            onValueChange={(provider) =>
              onSelect(rows.find((row) => row.provider_id === provider) ?? null)
            }
          >
            <SelectTrigger id="onboard-catalog">
              <SelectValue placeholder={t("Choose a provider")} />
            </SelectTrigger>
            <SelectContent>
              <SelectGroup>
                {rows.map((row) => (
                  <SelectItem key={row.provider_id} value={row.provider_id}>
                    {row.provider_name} · {row.provider_id}
                  </SelectItem>
                ))}
              </SelectGroup>
            </SelectContent>
          </Select>
        </Field>
      )}
    </div>
  );
}

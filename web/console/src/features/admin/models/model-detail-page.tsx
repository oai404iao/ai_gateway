import { useState } from "react";
import { useParams, useSearchParams } from "react-router";
import { useConfigurationDraft } from "@/hooks/use-configuration-draft";
import { ConfigurationSaveBar } from "@/features/admin/model-setup/configuration-save-bar";
import { NavigationLink } from "@/components/shared/navigation-link";
import { usePageOrigin, withReturnTo } from "@/lib/page-navigation";
import { Calculator, Copy } from "lucide-react";
import { z } from "zod";
import { toast } from "sonner";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldLabel, FieldSet } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { Switch } from "@/components/ui/switch";
import { Spinner } from "@/components/ui/spinner";
import { AdminDetailShell } from "@/features/admin/components/admin-detail-shell";
import { formatInteger } from "@/lib/formatters";
import { ConfirmDialog } from "@/components/shared/confirm-dialog";
import { DecimalField } from "@/components/shared/decimal-field";
import { DetailField } from "@/components/shared/detail-field";
import { StatusBadge } from "@/components/shared/status-badge";
import {
  useCreateModel,
  useDeleteModel,
  useModel,
  useRoutingProfiles,
  useUpdateModel,
} from "@/features/admin/api";
import { ApiError } from "@/api/errors";
import { parseModelJson } from "@/api/model-json";
import type { ModelInput } from "@/api/types";
import { formatDateTime } from "@/lib/dates";
import { useI18n } from "@/app/i18n";
import {
  adminPath,
  safeAdminReturnPath,
  validResourceId,
} from "@/features/admin/model-setup/model-setup-navigation";
import { ServiceTierBadges } from "./service-tier-badges";
import { billingModeUnitLabel, normalizeBillingMode } from "@/lib/billing-mode";
import { BillingModeField } from "./billing-mode-field";
import { formatPricingTokens } from "./pricing-tokens";
import {
  AUTO_TIER_ERROR,
  basePriceSchema,
  basePricesForModel,
  copyAdvancedBilling,
  formatUnitPrice,
  PRICE_FIELDS,
} from "./model-pricing-schema";

const schema = basePriceSchema.extend({
  source_model_id: z.string().min(1, "Client model id is required."),
  display_name: z.string().min(1, "Display name is required."),
  provider_name: z.string().nullable(),
  enabled: z.boolean(),
  price_effective_at: z.string().min(1),
  advanced_billing: z.string().min(1, "Advanced billing configuration is required."),
  source_payload: z.string(),
});

type FormState = z.infer<typeof schema>;

const empty: FormState = {
  source_model_id: "",
  display_name: "",
  provider_name: null,
  enabled: true,
  ...basePricesForModel(),
  price_effective_at: new Date().toISOString(),
  advanced_billing: JSON.stringify(
    { long_context_tiers: [], request_multipliers: [], time_multipliers: [] },
    null,
    2,
  ),
  source_payload: "",
};

function toLocalInput(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  const pad = (n: number) => (n < 10 ? `0${n}` : String(n));
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(
    date.getHours(),
  )}:${pad(date.getMinutes())}`;
}

function fromLocalInput(value: string): string {
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? value : date.toISOString();
}

export function ModelDetailPage({
  id: propId,
  copyFromId,
  embedded = false,
  inDrawer = false,
  onDone,
  onCopy,
}: {
  id?: string;
  copyFromId?: string | null;
  embedded?: boolean;
  inDrawer?: boolean;
  onDone?: () => void;
  onCopy?: (id: string) => void;
} = {}) {
  const params = useParams();
  const id = propId ?? params.id ?? "";
  return (
    <ModelEditor
      key={`${id}:${copyFromId ?? ""}`}
      id={id}
      copyFromId={copyFromId}
      embedded={embedded}
      inDrawer={inDrawer}
      onDone={onDone}
      onCopy={onCopy}
    />
  );
}

function ModelEditor({
  id,
  copyFromId,
  embedded = false,
  inDrawer = false,
  onDone,
  onCopy,
}: {
  id: string;
  copyFromId?: string | null;
  embedded?: boolean;
  inDrawer?: boolean;
  onDone?: () => void;
  onCopy?: (id: string) => void;
}) {
  const isNew = id === "new";
  const [searchParams] = useSearchParams();
  const copyFrom = isNew ? (copyFromId ?? validResourceId(searchParams.get("copyFrom"))) : null;
  const returnTo = safeAdminReturnPath(searchParams.get("returnTo"), "/admin/models");
  const origin = usePageOrigin();
  const { data, isLoading, error, refetch } = useModel(id);
  const copySource = useModel(copyFrom ?? "");
  const modelRules = useRoutingProfiles();
  const create = useCreateModel();
  const update = useUpdateModel(id);
  const remove = useDeleteModel(id);
  const { t } = useI18n();
  const [state, setState] = useState<FormState>(empty);
  const [submitting, setSubmitting] = useState(false);
  const [deleteOpen, setDeleteOpen] = useState(false);
  const [conflict, setConflict] = useState(false);
  const [discardOpen, setDiscardOpen] = useState(false);
  const [reloading, setReloading] = useState(false);
  const [baselineEtag, setBaselineEtag] = useState("");
  const pending = submitting || remove.isPending || reloading;
  const { dirty, markDirty, markSaved, navigate, navigationGuard } = useConfigurationDraft(pending);
  const [validation, setValidation] = useState<z.ZodError | null>(null);
  const [initializedCopyFrom, setInitializedCopyFrom] = useState<string | null>(null);
  const [prevSyncedData, setPrevSyncedData] = useState<typeof data>(undefined);
  const [prevCanSync, setPrevCanSync] = useState(false);
  const clientModelIdLocked =
    !isNew && modelRules.data?.some((rule) => rule.model_id === id) !== false;
  const copyInitialized = !copyFrom || initializedCopyFrom === copyFrom;
  const savedMode = normalizeBillingMode(data?.data.billing_mode);

  const canSync = Boolean(data && !dirty && !conflict);
  if (canSync && data && (data !== prevSyncedData || !prevCanSync)) {
    setPrevSyncedData(data);
    setPrevCanSync(true);
    setBaselineEtag(data.etag);
    setState({
      source_model_id: data.data.source_model_id,
      display_name: data.data.display_name,
      provider_name: data.data.provider_name,
      enabled: data.data.enabled,
      ...basePricesForModel(data.data),
      price_effective_at: data.data.price_effective_at,
      advanced_billing: JSON.stringify(data.data.advanced_billing, null, 2),
      source_payload: "",
    });
  } else if (!canSync && prevCanSync) {
    setPrevCanSync(false);
  }

  if (isNew && copyFrom && copySource.data && initializedCopyFrom !== copyFrom) {
    const source = copySource.data.data;
    setState({
      source_model_id: "",
      display_name: `${source.display_name} ${t("copy")}`,
      provider_name: source.provider_name,
      enabled: source.enabled,
      ...basePricesForModel(source),
      price_effective_at: source.price_effective_at,
      advanced_billing: JSON.stringify(
        {
          ...copyAdvancedBilling(source.advanced_billing),
          time_multipliers: source.advanced_billing.time_multipliers ?? [],
        },
        null,
        2,
      ),
      source_payload: "",
    });
    setInitializedCopyFrom(copyFrom);
  }

  const patch = (partial: Partial<FormState>) => {
    markDirty();
    setState((prev) => ({ ...prev, ...partial }));
  };

  const submit = async () => {
    if (conflict || pending) return;
    let payload: unknown = undefined;
    if (state.source_payload.trim()) {
      try {
        payload = JSON.parse(state.source_payload);
      } catch (error) {
        toast.error(
          t("Source payload is not valid JSON: {error}", {
            error: error instanceof Error ? error.message : String(error),
          }),
        );
        return;
      }
      if (typeof payload !== "object" || payload === null || Array.isArray(payload)) {
        toast.error(t("Source payload must be a JSON object."));
        return;
      }
    }
    let advancedBilling: ModelInput["advanced_billing"] = undefined;
    try {
      advancedBilling = parseModelJson(state.advanced_billing);
    } catch (error) {
      toast.error(
        t("Advanced billing is not valid JSON: {error}", {
          error: error instanceof Error ? error.message : String(error),
        }),
      );
      return;
    }
    if (
      typeof advancedBilling !== "object" ||
      advancedBilling === null ||
      Array.isArray(advancedBilling)
    ) {
      toast.error(t("Advanced billing must be a JSON object."));
      return;
    }
    if (
      Array.isArray(advancedBilling.service_tiers) &&
      advancedBilling.service_tiers.some((tier) => tier?.id === "auto")
    ) {
      toast.error(t(AUTO_TIER_ERROR));
      return;
    }
    const parsed = schema.safeParse(state);
    if (!parsed.success) {
      setValidation(parsed.error);
      return;
    }
    setValidation(null);
    setSubmitting(true);
    const input: ModelInput = {
      source_model_id: parsed.data.source_model_id,
      display_name: parsed.data.display_name,
      provider_name: parsed.data.provider_name,
      enabled: parsed.data.enabled,
      billing_mode: parsed.data.billing_mode,
      flat_unit_price: parsed.data.flat_unit_price,
      price_unit_tokens: parsed.data.price_unit_tokens,
      input_unit_price: parsed.data.input_unit_price,
      cached_input_unit_price: parsed.data.cached_input_unit_price,
      cache_write_unit_price: parsed.data.cache_write_unit_price,
      output_unit_price: parsed.data.output_unit_price,
      price_effective_at: fromLocalInput(parsed.data.price_effective_at),
      advanced_billing: advancedBilling,
      ...(payload === undefined ? {} : { source_payload: payload }),
    };
    try {
      if (isNew) {
        await create.mutateAsync(input);
        markSaved();
        toast.success(t("Client model created"));
        if (embedded) onDone?.();
        else navigate(returnTo, { replace: true });
      } else {
        await update.mutateAsync({ input, ifMatch: baselineEtag });
        markSaved();
        toast.success(t("Client model updated"));
        if (!embedded && searchParams.has("returnTo")) navigate(returnTo, { replace: true });
      }
    } catch (error) {
      if (!isNew && error instanceof ApiError && error.isConflict) {
        setConflict(true);
      } else {
        toast.error(error instanceof Error ? error.message : t("Save failed"));
      }
    } finally {
      setSubmitting(false);
    }
  };

  const fieldError = (path: string) => {
    const message = validation?.issues.find((issue) => issue.path.join(".") === path)?.message;
    return message ? t(message) : undefined;
  };

  const deleteModel = async () => {
    setDeleteOpen(false);
    try {
      await remove.mutateAsync({ ifMatch: baselineEtag });
      markSaved();
      toast.success(t("Client model deleted"));
      if (embedded) onDone?.();
      else navigate(returnTo, { replace: true });
    } catch (error) {
      if (error instanceof ApiError && error.isConflict) {
        setConflict(true);
      } else {
        toast.error(error instanceof Error ? error.message : t("Delete failed"));
      }
    }
  };

  const reloadLatest = async () => {
    setDiscardOpen(false);
    setReloading(true);
    try {
      const result = await refetch();
      if (result.isSuccess) {
        setValidation(null);
        setConflict(false);
        markSaved();
      }
    } finally {
      setReloading(false);
    }
  };

  return (
    <>
      <AdminDetailShell
        embedded={embedded}
        inDrawer={embedded}
        navigationGuard={navigationGuard}
        actionBar={
          <ConfigurationSaveBar dirty={dirty}>
            <Button type="submit" form="model-editor" disabled={pending || conflict}>
              {submitting ? <Spinner data-icon="inline-start" /> : null}
              {isNew
                ? t(copyFrom ? "Create copied model" : "Create client model")
                : t("Save client model")}
            </Button>
          </ConfigurationSaveBar>
        }
        title={
          copyFrom
            ? t("Copy client model")
            : isNew
              ? t("New client model")
              : state.display_name || t("Client model")
        }
        backPath={returnTo}
        isLoading={
          isLoading ||
          (Boolean(copyFrom) && (copySource.isLoading || (!copyInitialized && !copySource.error)))
        }
        error={(conflict && data ? undefined : error) ?? copySource.error}
        hasData={isNew ? !copyFrom || copyInitialized : Boolean(data)}
        headerActions={
          !isNew && data ? (
            embedded || inDrawer ? (
              onCopy ? (
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  aria-label={t("Copy {name}", {
                    name: data.data.display_name,
                  })}
                  onClick={() => onCopy(data.data.id)}
                >
                  <Copy data-icon="inline-start" />
                  {t("Copy model")}
                </Button>
              ) : null
            ) : (
              <>
                <NavigationLink
                  aria-label={t("Copy {name}", {
                    name: data.data.display_name,
                  })}
                  to={adminPath("/admin/models/new", { copyFrom: data.data.id, returnTo: origin })}
                >
                  <Copy data-icon="inline-start" />
                  {t("Copy model")}
                </NavigationLink>
                <NavigationLink
                  aria-label={t("Configure pricing for {model}", {
                    model: data.data.display_name,
                  })}
                  to={withReturnTo(`/admin/models/${id}/pricing`, origin)}
                >
                  <Calculator data-icon="inline-start" />
                  {t("Configure pricing")}
                </NavigationLink>
              </>
            )
          ) : null
        }
        detailCard={
          !isNew && data ? (
            <Card>
              <CardHeader className="wrap-anywhere">
                <CardTitle>{data.data.display_name}</CardTitle>
                {data.data.source_model_id !== data.data.display_name && (
                  <CardDescription className="font-mono">
                    {data.data.source_model_id}
                  </CardDescription>
                )}
              </CardHeader>
              <CardContent>
                <dl className="grid grid-cols-1 gap-4">
                  <DetailField
                    label={t("Enabled")}
                    value={<StatusBadge value={data.data.enabled} />}
                  />
                  <DetailField label={t("Provider")} value={data.data.provider_name ?? "—"} />
                  {savedMode === "token" ? (
                    <>
                      <DetailField
                        label={t("Base prices")}
                        value={t("{currency} / {tokens} tokens", {
                          currency: "USD",
                          tokens: formatPricingTokens(data.data.price_unit_tokens),
                        })}
                      />
                      {PRICE_FIELDS.map(({ key, label }) => (
                        <DetailField
                          key={key}
                          label={t(label)}
                          value={
                            <span className="tabular-nums">{formatUnitPrice(data.data[key])}</span>
                          }
                        />
                      ))}
                    </>
                  ) : (
                    <DetailField
                      label={t(billingModeUnitLabel(savedMode))}
                      value={formatUnitPrice(data.data.flat_unit_price)}
                    />
                  )}
                  <DetailField
                    label={t("Effective")}
                    value={formatDateTime(data.data.price_effective_at)}
                  />
                  {savedMode === "token" && (
                    <DetailField
                      label={t("Long-context tiers")}
                      value={
                        <span className="tabular-nums">
                          {formatInteger(data.data.advanced_billing.long_context_tiers.length)}
                        </span>
                      }
                    />
                  )}
                  <DetailField
                    label={t("Request multipliers")}
                    value={
                      <span className="tabular-nums">
                        {formatInteger(data.data.advanced_billing.request_multipliers.length)}
                      </span>
                    }
                  />
                  <DetailField
                    label={t("UTC price windows")}
                    value={
                      <span className="tabular-nums">
                        {formatInteger(data.data.advanced_billing.time_multipliers?.length ?? 0)}
                      </span>
                    }
                  />
                  <DetailField
                    label={t("Service tiers")}
                    value={
                      <ServiceTierBadges
                        tiers={data.data.advanced_billing.service_tiers}
                        compact
                        empty="—"
                      />
                    }
                  />
                </dl>
              </CardContent>
            </Card>
          ) : null
        }
        editCard={
          <Card>
            <CardHeader>
              <CardTitle>{isNew ? t("Create client model") : t("Edit client model")}</CardTitle>
            </CardHeader>
            <CardContent>
              <form
                id="model-editor"
                className="flex flex-col gap-4"
                onSubmit={(event) => {
                  event.preventDefault();
                  void submit();
                }}
              >
                {conflict && (
                  <Alert variant="destructive">
                    <AlertTitle>
                      {t("Model update conflict. Load the latest version to continue.")}
                    </AlertTitle>
                    {error && (
                      <AlertDescription>
                        {t("The latest version could not be loaded. Your draft has been kept.")}
                      </AlertDescription>
                    )}
                    <Button
                      type="button"
                      variant="outline"
                      className="justify-self-start"
                      disabled={pending}
                      onClick={() => (dirty ? setDiscardOpen(true) : void reloadLatest())}
                    >
                      {t("Load latest version")}
                    </Button>
                  </Alert>
                )}
                {copyFrom ? (
                  <Alert>
                    <Copy />
                    <AlertTitle>{t("Review the copied model")}</AlertTitle>
                    <AlertDescription>
                      {t(
                        "Pricing and provider settings were copied. Enter a unique client model ID; catalog source payload is not copied.",
                      )}
                    </AlertDescription>
                  </Alert>
                ) : null}
                <FieldSet disabled={pending} className="grid min-w-0 gap-5 xl:grid-cols-2">
                  <Field data-invalid={Boolean(fieldError("source_model_id"))}>
                    <FieldLabel htmlFor="source_model_id">{t("Client model id")}</FieldLabel>
                    <Input
                      id="source_model_id"
                      value={state.source_model_id}
                      disabled={clientModelIdLocked}
                      onChange={(event) => patch({ source_model_id: event.target.value })}
                      aria-invalid={Boolean(fieldError("source_model_id"))}
                    />
                    {clientModelIdLocked ? (
                      <FieldDescription>
                        {t("The client model ID cannot change after a model rule is created.")}
                      </FieldDescription>
                    ) : null}
                    {fieldError("source_model_id") ? (
                      <FieldError>{fieldError("source_model_id")}</FieldError>
                    ) : null}
                  </Field>
                  <Field data-invalid={Boolean(fieldError("display_name"))}>
                    <FieldLabel htmlFor="display_name">{t("Display name")}</FieldLabel>
                    <Input
                      id="display_name"
                      value={state.display_name}
                      onChange={(event) => patch({ display_name: event.target.value })}
                      aria-invalid={Boolean(fieldError("display_name"))}
                    />
                    {fieldError("display_name") ? (
                      <FieldError>{fieldError("display_name")}</FieldError>
                    ) : null}
                  </Field>
                  <Field>
                    <FieldLabel htmlFor="provider_name">{t("Provider name")}</FieldLabel>
                    <Input
                      id="provider_name"
                      value={state.provider_name ?? ""}
                      onChange={(event) => patch({ provider_name: event.target.value || null })}
                    />
                  </Field>
                  <BillingModeField
                    value={state.billing_mode}
                    onChange={(mode) => {
                      setValidation(null);
                      patch(basePricesForModel(copySource.data?.data ?? data?.data, mode));
                    }}
                  />
                  {state.billing_mode === "token" ? (
                    <>
                      <Field data-invalid={Boolean(fieldError("price_unit_tokens"))}>
                        <FieldLabel htmlFor="price_unit_tokens">
                          {t("Price unit tokens")}
                        </FieldLabel>
                        <Input
                          id="price_unit_tokens"
                          type="number"
                          min={1}
                          value={state.price_unit_tokens}
                          aria-invalid={Boolean(fieldError("price_unit_tokens"))}
                          onChange={(event) =>
                            patch({
                              price_unit_tokens: Math.max(1, Number(event.target.value) || 1),
                            })
                          }
                        />
                        {fieldError("price_unit_tokens") && (
                          <FieldError>{fieldError("price_unit_tokens")}</FieldError>
                        )}
                      </Field>
                      {PRICE_FIELDS.map(({ key, label }) => (
                        <DecimalField
                          key={key}
                          label={t(label)}
                          value={state[key]}
                          onChange={(value) => patch({ [key]: value })}
                          error={fieldError(key)}
                          required
                        />
                      ))}
                    </>
                  ) : (
                    <DecimalField
                      label={t("Flat unit price ({unit})", {
                        unit: t(billingModeUnitLabel(state.billing_mode)),
                      })}
                      value={state.flat_unit_price}
                      onChange={(value) => patch({ flat_unit_price: value })}
                      error={fieldError("flat_unit_price")}
                      required
                    />
                  )}
                  <Field
                    className="xl:col-span-2"
                    data-invalid={Boolean(fieldError("advanced_billing"))}
                  >
                    <FieldLabel htmlFor="advanced_billing">{t("Advanced billing")}</FieldLabel>
                    <Textarea
                      id="advanced_billing"
                      rows={12}
                      className="font-mono text-xs"
                      value={state.advanced_billing}
                      onChange={(event) => patch({ advanced_billing: event.target.value })}
                      aria-invalid={Boolean(fieldError("advanced_billing"))}
                    />
                    {state.billing_mode === "token" && (
                      <FieldDescription>
                        {t(
                          "Use long_context_tiers for whole-request input, cache, and optional output prices at token thresholds. Use request_multipliers for exact JSON Pointer matches on channel JSON after transforms and metadata filtering, before provider rewrites; all matches multiply the complete request cost. Use time_multipliers for non-overlapping weekly UTC windows selected at request start.",
                        )}
                      </FieldDescription>
                    )}
                    {fieldError("advanced_billing") ? (
                      <FieldError>{fieldError("advanced_billing")}</FieldError>
                    ) : null}
                  </Field>
                  <Field>
                    <FieldLabel htmlFor="price_effective_at">{t("Price effective at")}</FieldLabel>
                    <Input
                      id="price_effective_at"
                      type="datetime-local"
                      value={toLocalInput(state.price_effective_at)}
                      onChange={(event) =>
                        patch({ price_effective_at: fromLocalInput(event.target.value) })
                      }
                    />
                  </Field>
                  <Field orientation="horizontal">
                    <FieldLabel htmlFor="model_enabled">{t("Enabled")}</FieldLabel>
                    <Switch
                      id="model_enabled"
                      checked={state.enabled}
                      onCheckedChange={(checked) => patch({ enabled: Boolean(checked) })}
                    />
                  </Field>
                  <Field className="xl:col-span-2">
                    <FieldLabel htmlFor="source_payload">
                      {t("Source payload (JSON, optional)")}
                    </FieldLabel>
                    <Textarea
                      id="source_payload"
                      rows={4}
                      className="font-mono text-xs"
                      value={state.source_payload}
                      onChange={(event) => patch({ source_payload: event.target.value })}
                    />
                    {!isNew && (
                      <FieldDescription>
                        {t("Leave blank to keep the stored payload. Enter {} to clear it.")}
                      </FieldDescription>
                    )}
                  </Field>
                </FieldSet>
              </form>
            </CardContent>
          </Card>
        }
        dangerZone={
          !isNew && data ? (
            <Button
              type="button"
              variant="destructive"
              disabled={pending || conflict}
              onClick={() => setDeleteOpen(true)}
            >
              {remove.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("Delete client model")}
            </Button>
          ) : undefined
        }
      />
      <ConfirmDialog
        open={discardOpen}
        onOpenChange={setDiscardOpen}
        title={t("Discard unsaved changes?")}
        description={t(
          "Load the latest version before editing again. This will discard your draft.",
        )}
        confirmLabel={t("Discard changes")}
        destructive
        onConfirm={() => void reloadLatest()}
      />
      <ConfirmDialog
        open={deleteOpen}
        onOpenChange={setDeleteOpen}
        title={t("Delete client model?")}
        description={t(
          "This disables and hides every protocol rule for the model, clears scheduled test pricing references, and preserves request logs and audit history. This action cannot be undone.",
        )}
        confirmLabel={t("Delete client model")}
        destructive
        confirmDisabled={pending}
        onConfirm={() => void deleteModel()}
      />
    </>
  );
}

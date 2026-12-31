import { useEffect, useMemo, useRef, useState } from "react";
import { useParams, useSearchParams } from "react-router";
import { useForm, useWatch } from "react-hook-form";
import { zodResolver } from "@hookform/resolvers/zod";
import { z } from "zod";
import { toast } from "sonner";
import { AdminDetailShell } from "@/features/admin/components/admin-detail-shell";
import { ConfirmDialog } from "@/components/shared/confirm-dialog";
import { ErrorAlert } from "@/components/shared/async-resource";
import { DecimalField } from "@/components/shared/decimal-field";
import { StringListField } from "@/components/shared/string-list-field";
import { ChannelModelPickerDialog } from "@/features/admin/routing/channels/channel-model-picker-dialog";
import { NavigationLink } from "@/components/shared/navigation-link";
import { Button } from "@/components/ui/button";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { TransformDocumentEditor } from "@/features/admin/transforms/transform-document-editor";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { ApiError, controlPlaneMutationErrorMessage } from "@/api/errors";
import {
  useChannelCapability,
  useConfigTemplates,
  useCreateChannelCapability,
  useDeleteChannelCapability,
  useDiscoverChannelModels,
  useLogicalChannels,
  useModels,
  useRecoverCapability,
  useUpdateChannelCapability,
  useUpstreamAccesses,
  useUpstreamCredentials,
} from "@/features/admin/api";
import { useI18n } from "@/app/i18n";
import {
  GENERATION_OPERATIONS,
  API_OPERATIONS,
  REQUEST_COMPRESSIONS,
  apiOperationLabel,
} from "@/lib/permissions";
import type {
  ApiOperation,
  CapabilitySettings,
  ChannelCapabilityInput,
  RequestCompression,
} from "@/api/types";
import { usePageOrigin, useReturnPath, withReturnTo } from "@/lib/page-navigation";
import { useConfigurationDraft } from "@/hooks/use-configuration-draft";
import { useProviders, allowsCredential } from "@/features/admin/providers/api";
import { modelDiscoveryInput } from "./model-discovery-input";
import { modelLabel } from "@/features/admin/models/model-label";
import { resourceLabels } from "@/lib/resource-labels";

const NONE = "__none__";
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

function isJson(value: string): boolean {
  try {
    JSON.parse(value);
    return true;
  } catch {
    return false;
  }
}

const schema = z.object({
  channel_id: z.string().regex(UUID, "invalid"),
  operation: z.enum([
    "chat_completion",
    "responses",
    "responses-ws",
    "web_search",
    "images_generation",
    "images_edit",
    "anthropic_messages",
    "gemini_generate_content",
  ]),
  enabled: z.boolean(),
  available_models: z.array(z.string()),
  responses_continuation: z.enum(["off", "observe", "auto"]),
  request_compression: z.enum(["default", "zstd"]),
  test_model: z.string(),
  test_pricing_model_id: z.string().refine((value) => value === "" || UUID.test(value), "invalid"),
  auto_disable_allowed: z.boolean(),
  status_statistics_enabled: z.boolean(),
  config_template_id: z.string().refine((value) => value === "" || UUID.test(value), "invalid"),
  override_document: z.string().refine(isJson, "invalid JSON"),
  billing_multiplier: z.string().regex(/^\d+(?:\.\d+)?$/),
});
type FormValues = z.infer<typeof schema>;

const defaults: FormValues = {
  channel_id: "",
  operation: "responses",
  enabled: true,
  available_models: [],
  request_compression: "default",
  responses_continuation: "off",
  test_model: "",
  test_pricing_model_id: "",
  auto_disable_allowed: false,
  status_statistics_enabled: false,
  config_template_id: "",
  override_document: "{}",
  billing_multiplier: "1",
};

export function CapabilityDetailPage({
  capabilityId,
  channelId,
  embedded = false,
  inDrawer = false,
  onDone,
}: {
  capabilityId?: string;
  channelId?: string;
  embedded?: boolean;
  inDrawer?: boolean;
  onDone?: () => void;
} = {}) {
  const { id: routeId = "" } = useParams();
  const id = capabilityId ?? routeId;
  const isNew = id === "new";
  const origin = usePageOrigin();
  const [params] = useSearchParams();
  const { t } = useI18n();
  const query = useChannelCapability(id);
  const channels = useLogicalChannels();
  const credentials = useUpstreamCredentials();
  const accesses = useUpstreamAccesses();
  const providers = useProviders();
  const discover = useDiscoverChannelModels();
  const [pickingModels, setPickingModels] = useState(false);
  const templates = useConfigTemplates();
  const pricingModels = useModels();
  const create = useCreateChannelCapability();
  const update = useUpdateChannelCapability(id);
  const remove = useDeleteChannelCapability(id);
  const recover = useRecoverCapability(id);
  const [confirmingRecovery, setConfirmingRecovery] = useState(false);
  const [confirmingDelete, setConfirmingDelete] = useState(false);
  const form = useForm<FormValues>({
    resolver: zodResolver(schema),
    defaultValues: {
      ...defaults,
      channel_id: channelId ?? params.get("channel") ?? defaults.channel_id,
    },
  });
  const [
    watchedChannelId,
    watchedOperation,
    configTemplateId,
    overrideDocument,
    availableModels,
    requestCompression,
    continuation,
    enabled,
    autoDisableAllowed,
    statusStatisticsEnabled,
    billingMultiplier,
    probePriceId,
  ] = useWatch({
    control: form.control,
    name: [
      "channel_id",
      "operation",
      "config_template_id",
      "override_document",
      "available_models",
      "request_compression",
      "responses_continuation",
      "enabled",
      "auto_disable_allowed",
      "status_statistics_enabled",
      "billing_multiplier",
      "test_pricing_model_id",
    ],
  });
  const capability = query.data?.data;
  const selectedChannel = channels.data?.find((channel) => channel.id === watchedChannelId);
  const selectedAccess = accesses.data?.find((access) => access.id === selectedChannel?.access_id);
  const provider = providers.data?.find((item) => item.id === selectedAccess?.provider_kind);
  const kind = selectedChannel?.credential_id
    ? credentials.data?.find(
        (item) => item.id === selectedChannel.credential_id && item.provider_kind === provider?.id,
      )?.kind
    : null;
  const continuationSupported =
    watchedOperation === "responses" && provider?.id === "codex" && kind === "oauth";
  const operationSupported = allowsCredential(provider, kind, watchedOperation);
  const busy = create.isPending || update.isPending || remove.isPending || recover.isPending;
  const [transformError, setTransformError] = useState<string | null>(null);
  const draft = useConfigurationDraft(busy, form.formState.isDirty || Boolean(transformError));
  const parentId = channelId ?? capability?.channel_id ?? params.get("channel");
  const parentPath = parentId
    ? `/admin/routing/logical-channels/${parentId}?view=capabilities`
    : "/admin/routing/capabilities";
  const returnTo = useReturnPath(parentPath);
  const closeParams = new URLSearchParams(params);
  closeParams.delete("capability");
  const closePath = embedded
    ? `/admin/routing/logical-channels/${channelId}?${closeParams}`
    : returnTo;
  const channelNames = useMemo(() => resourceLabels(channels.data ?? []), [channels.data]);

  const discoverModels = async () => {
    if (!selectedChannel || !selectedAccess || transformError) return;
    const values = form.getValues();
    if (!isJson(values.override_document)) {
      form.setError("override_document", { message: "invalid JSON" });
      return;
    }
    try {
      await discover.mutateAsync(
        modelDiscoveryInput(
          selectedChannel,
          selectedAccess,
          values.operation,
          values.config_template_id || null,
          JSON.parse(values.override_document),
        ),
      );
      setPickingModels(true);
    } catch (error) {
      toast.error(t(controlPlaneMutationErrorMessage(error)));
    }
  };

  const baselineRef = useRef<typeof query.data>(undefined);

  useEffect(() => {
    baselineRef.current = undefined;
  }, [id]);

  useEffect(() => {
    if (query.data && query.data !== baselineRef.current && !form.formState.isDirty) {
      baselineRef.current = query.data;
      const loaded = query.data.data;
      const settings = loaded.settings;
      form.reset({
        channel_id: loaded.channel_id,
        operation: settings.operation,
        enabled: settings.enabled,
        available_models: settings.available_models,
        request_compression: settings.request_compression,
        responses_continuation: settings.responses_continuation ?? "off",
        test_model: settings.test_model ?? "",
        test_pricing_model_id: settings.test_pricing_model_id ?? "",
        auto_disable_allowed: settings.auto_disable_allowed,
        status_statistics_enabled: loaded.status_statistics_enabled,
        config_template_id: loaded.config_template_id ?? "",
        override_document: JSON.stringify(loaded.override_document ?? {}, null, 2),
        billing_multiplier: loaded.billing_multiplier,
      });
    }
  }, [query.data, form, form.formState.isDirty]);

  const submit = form.handleSubmit(async (values) => {
    if (!allowsCredential(provider, kind, values.operation)) return;
    if (transformError) return;
    const settings: CapabilitySettings = {
      operation: values.operation,
      enabled: values.enabled,
      available_models: values.available_models.map((model) => model.trim()).filter(Boolean),
      request_compression: values.request_compression,
      responses_continuation:
        continuationSupported || !isNew ? values.responses_continuation : "off",
      test_model: values.test_model.trim() === "" ? null : values.test_model.trim(),
      test_pricing_model_id:
        values.test_pricing_model_id === "" ? null : values.test_pricing_model_id,
      auto_disable_allowed: values.auto_disable_allowed,
    };
    const input: ChannelCapabilityInput = {
      channel_id: values.channel_id,
      settings,
      status_statistics_enabled: values.status_statistics_enabled,
      config_template_id: values.config_template_id === "" ? null : values.config_template_id,
      override_document: JSON.parse(values.override_document) as unknown,
      billing_multiplier: values.billing_multiplier,
    };
    try {
      if (isNew) {
        const result = await create.mutateAsync(input);
        draft.markSaved();
        if (onDone) {
          toast.success(t("Capability saved"));
          onDone();
          return;
        }
        draft.navigate(
          withReturnTo(
            `/admin/routing/logical-channels/${values.channel_id}?view=capabilities&capability=${result.id}`,
            embedded ? origin : returnTo,
          ),
          { replace: true },
        );
      } else {
        await update.mutateAsync({ input, ifMatch: query.etag });
        if (onDone) {
          form.reset(values);
          draft.markSaved();
          toast.success(t("Capability saved"));
          onDone();
          return;
        }
      }
      form.reset(values);
      draft.markSaved();
      toast.success(t("Capability saved"));
    } catch (error) {
      if (error instanceof ApiError && error.isConflict) {
        toast.error(t("This capability was changed elsewhere. Reloading."));
        await query.refetch();
      } else {
        toast.error(t(controlPlaneMutationErrorMessage(error, "Could not save capability.")));
      }
    }
  });

  const confirmDelete = async () => {
    try {
      await remove.mutateAsync({ ifMatch: query.etag });
      toast.success(t("Capability deleted"));
      draft.markSaved();
      if (onDone) onDone();
      else draft.navigate(closePath, { replace: true });
    } catch (error) {
      toast.error(t(controlPlaneMutationErrorMessage(error, "Could not delete capability.")));
    }
  };

  const confirmRecovery = async () => {
    try {
      await recover.mutateAsync({ ifMatch: query.etag });
      setConfirmingRecovery(false);
      toast.success(t("Capability recovered"));
    } catch (error) {
      if (error instanceof ApiError && error.isConflict) {
        toast.error(t("This capability was changed elsewhere. Reloading."));
        await query.refetch();
      } else {
        toast.error(t(controlPlaneMutationErrorMessage(error, "Could not recover capability.")));
      }
    }
  };

  const deleteAction = isNew ? undefined : (
    <div className="flex flex-col gap-3">
      <p className="text-sm text-muted-foreground">
        {t(
          "Deleting this capability removes its routing candidates and disables rules left without candidates.",
        )}
      </p>
      <Button
        type="button"
        variant="destructive"
        className="self-start"
        disabled={busy}
        onClick={() => setConfirmingDelete(true)}
      >
        {t("Delete capability")}
      </Button>
    </div>
  );
  const wrongChannel = Boolean(channelId && capability && capability.channel_id !== channelId);

  return (
    <>
      <AdminDetailShell
        embedded={embedded}
        inDrawer={inDrawer}
        title={isNew ? t("New capability") : t("Channel capability")}
        backPath={returnTo}
        isLoading={!isNew && query.isLoading}
        error={
          wrongChannel ? new Error(t("This capability belongs to another channel.")) : query.error
        }
        hasData={!wrongChannel && (isNew || Boolean(capability))}
        navigationGuard={draft.navigationGuard}
        editCard={
          <Card>
            <CardHeader>
              <CardTitle>{t("Capability settings")}</CardTitle>
              <CardDescription>
                {t(
                  "Configure routing separately for each operation. Channel access covers all its capabilities.",
                )}
              </CardDescription>
            </CardHeader>
            <CardContent>
              {capability?.auto_disabled && (
                <Alert className="mb-4">
                  <AlertTitle>{t("Automatically disabled")}</AlertTitle>
                  <AlertDescription>
                    {capability.auto_disable_reason && <p>{capability.auto_disable_reason}</p>}
                    {(!capability.settings.enabled ||
                      !capability.settings.test_model ||
                      !capability.settings.test_pricing_model_id ||
                      !GENERATION_OPERATIONS.includes(capability.settings.operation)) && (
                      <p>
                        {t(
                          "Scheduled tests cannot run with these settings. Recover this capability manually.",
                        )}
                      </p>
                    )}
                    <Button
                      variant="outline"
                      disabled={busy}
                      onClick={() => setConfirmingRecovery(true)}
                    >
                      {t("Recover capability")}
                    </Button>
                  </AlertDescription>
                </Alert>
              )}
              <form onSubmit={submit} className="flex flex-col gap-5">
                <FieldGroup>
                  <Field
                    data-disabled={!isNew || Boolean(channelId)}
                    data-invalid={Boolean(form.formState.errors.channel_id)}
                  >
                    <FieldLabel htmlFor="capability-channel">{t("Logical channel")}</FieldLabel>
                    <Select
                      disabled={!isNew || Boolean(channelId)}
                      value={watchedChannelId || NONE}
                      onValueChange={(value) =>
                        form.setValue("channel_id", value === NONE ? "" : value, {
                          shouldDirty: true,
                        })
                      }
                    >
                      <SelectTrigger
                        id="capability-channel"
                        aria-invalid={Boolean(form.formState.errors.channel_id)}
                      >
                        <SelectValue placeholder={t("Pick a channel")} />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectGroup>
                          <SelectItem value={NONE}>{t("Choose a channel")}</SelectItem>
                          {channels.data?.map((channel) => (
                            <SelectItem key={channel.id} value={channel.id}>
                              {channelNames.get(channel.id) ?? channel.name}
                            </SelectItem>
                          ))}
                        </SelectGroup>
                      </SelectContent>
                    </Select>
                    <FieldError errors={[form.formState.errors.channel_id]} />
                  </Field>
                  <Field data-disabled={!isNew}>
                    <FieldLabel htmlFor="capability-operation">{t("Operation")}</FieldLabel>
                    <Select
                      disabled={!isNew}
                      value={watchedOperation}
                      onValueChange={(value) =>
                        form.setValue("operation", value as ApiOperation, { shouldDirty: true })
                      }
                    >
                      <SelectTrigger id="capability-operation">
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectGroup>
                          {API_OPERATIONS.filter((operation) =>
                            allowsCredential(provider, kind, operation),
                          ).map((operation) => (
                            <SelectItem key={operation} value={operation}>
                              {apiOperationLabel(operation)}
                            </SelectItem>
                          ))}
                        </SelectGroup>
                      </SelectContent>
                    </Select>
                    {!operationSupported && (
                      <FieldDescription>
                        {t("The provider does not support this operation.")}
                      </FieldDescription>
                    )}
                  </Field>
                  {!isNew && GENERATION_OPERATIONS.includes(watchedOperation) && (
                    <Field>
                      <FieldLabel>{t("JS scripts")}</FieldLabel>
                      <div className="flex flex-wrap gap-2">
                        <NavigationLink
                          to={withReturnTo(`/admin/transforms/scripts/bindings/${id}`, origin)}
                        >
                          {t("Manage bindings")}
                        </NavigationLink>
                        <NavigationLink
                          to={withReturnTo(
                            `/admin/transforms/scripts/new?capability=${id}`,
                            origin,
                          )}
                        >
                          {t("New script")}
                        </NavigationLink>
                      </div>
                    </Field>
                  )}
                  <details className="rounded-lg border p-4">
                    <summary className="cursor-pointer text-sm font-medium">
                      {t("Body and header transforms")}
                    </summary>
                    <FieldGroup className="mt-4">
                      <FieldDescription>
                        {t(
                          "Transforms apply only to this channel operation. Template rules run before these overrides.",
                        )}
                      </FieldDescription>
                      <Field>
                        <FieldLabel htmlFor="capability-template">
                          {t("Config template")}
                        </FieldLabel>
                        <Select
                          value={configTemplateId || NONE}
                          onValueChange={(value) =>
                            form.setValue("config_template_id", value === NONE ? "" : value, {
                              shouldDirty: true,
                            })
                          }
                        >
                          <SelectTrigger id="capability-template">
                            <SelectValue placeholder={t("No template")} />
                          </SelectTrigger>
                          <SelectContent>
                            <SelectGroup>
                              <SelectItem value={NONE}>{t("No template")}</SelectItem>
                              {templates.data?.map((template) => (
                                <SelectItem key={template.id} value={template.id}>
                                  {template.name}
                                </SelectItem>
                              ))}
                            </SelectGroup>
                          </SelectContent>
                        </Select>
                      </Field>
                      <TransformDocumentEditor
                        value={overrideDocument}
                        onChange={(value) =>
                          form.setValue("override_document", value, { shouldDirty: true })
                        }
                        operation={watchedOperation}
                        onVisualValidationChange={setTransformError}
                      />
                    </FieldGroup>
                  </details>
                  {transformError && <FieldError>{transformError}</FieldError>}
                  <StringListField
                    id="capability-models"
                    label={t("Available models")}
                    description={t("Enter one upstream model ID per line.")}
                    value={availableModels}
                    onChange={(value) =>
                      form.setValue("available_models", value, { shouldDirty: true })
                    }
                  />
                  {selectedAccess &&
                    provider?.capabilities.model_discovery &&
                    operationSupported && (
                      <Button
                        type="button"
                        variant="outline"
                        disabled={discover.isPending || Boolean(transformError)}
                        onClick={() => void discoverModels()}
                      >
                        {t("Fetch models")}
                      </Button>
                    )}
                  <ChannelModelPickerDialog
                    open={pickingModels}
                    onOpenChange={setPickingModels}
                    models={discover.data?.models ?? []}
                    currentModels={availableModels}
                    onApply={(models) =>
                      form.setValue("available_models", models, { shouldDirty: true })
                    }
                  />
                  <Field>
                    <FieldLabel htmlFor="capability-compression">
                      {t("Request compression")}
                    </FieldLabel>
                    <Select
                      value={requestCompression}
                      onValueChange={(value) =>
                        form.setValue("request_compression", value as RequestCompression, {
                          shouldDirty: true,
                        })
                      }
                    >
                      <SelectTrigger id="capability-compression">
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectGroup>
                          {REQUEST_COMPRESSIONS.map((compression) => (
                            <SelectItem key={compression} value={compression}>
                              {compression === "default" ? t("Default") : "Zstandard (zstd)"}
                            </SelectItem>
                          ))}
                        </SelectGroup>
                      </SelectContent>
                    </Select>
                    <FieldDescription>
                      {t("Zstandard applies only to Responses HTTP JSON/SSE.")}
                    </FieldDescription>
                  </Field>
                  {(continuationSupported || (!isNew && continuation !== "off")) && (
                    <Field>
                      <FieldLabel htmlFor="continuation">{t("Upstream continuation")}</FieldLabel>
                      <Select
                        value={continuation}
                        onValueChange={(value) =>
                          form.setValue(
                            "responses_continuation",
                            value as FormValues["responses_continuation"],
                            { shouldDirty: true },
                          )
                        }
                      >
                        <SelectTrigger id="continuation">
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          <SelectGroup>
                            <SelectItem value="off">{t("Off")}</SelectItem>
                            <SelectItem value="observe" disabled={!continuationSupported}>
                              {t("Observe only")}
                            </SelectItem>
                            <SelectItem value="auto" disabled={!continuationSupported}>
                              {t("Automatic")}
                            </SelectItem>
                          </SelectGroup>
                        </SelectContent>
                      </Select>
                      <FieldDescription>
                        {!continuationSupported ||
                        !enabled ||
                        capability?.auto_disabled ||
                        !selectedChannel?.enabled ||
                        !selectedAccess?.enabled
                          ? t("Suspended until this Codex OAuth Responses route is available.")
                          : t(
                              "Observe uses HTTP only. Automatic can reuse verified history over WebSocket.",
                            )}
                      </FieldDescription>
                    </Field>
                  )}
                  <Field orientation="horizontal">
                    <FieldLabel htmlFor="capability-enabled">{t("Enabled")}</FieldLabel>
                    <Switch
                      id="capability-enabled"
                      checked={enabled}
                      onCheckedChange={(value) =>
                        form.setValue("enabled", value, { shouldDirty: true })
                      }
                    />
                  </Field>
                  <Field orientation="horizontal">
                    <FieldLabel htmlFor="capability-auto-disable">
                      {t("Allow automatic disable")}
                    </FieldLabel>
                    <Switch
                      id="capability-auto-disable"
                      checked={autoDisableAllowed}
                      onCheckedChange={(value) =>
                        form.setValue("auto_disable_allowed", value, { shouldDirty: true })
                      }
                    />
                  </Field>
                  <Field orientation="horizontal">
                    <FieldLabel htmlFor="capability-statistics">
                      {t("Status statistics")}
                    </FieldLabel>
                    <Switch
                      id="capability-statistics"
                      checked={statusStatisticsEnabled}
                      onCheckedChange={(value) =>
                        form.setValue("status_statistics_enabled", value, { shouldDirty: true })
                      }
                    />
                  </Field>
                  <DecimalField
                    id="capability-multiplier"
                    label={t("Billing multiplier")}
                    value={billingMultiplier}
                    onChange={(value) =>
                      form.setValue("billing_multiplier", value, { shouldDirty: true })
                    }
                    error={form.formState.errors.billing_multiplier?.message}
                  />
                  <Field data-invalid={Boolean(form.formState.errors.test_model)}>
                    <FieldLabel htmlFor="capability-test-model">{t("Probe test model")}</FieldLabel>
                    <Input
                      id="capability-test-model"
                      {...form.register("test_model")}
                      aria-invalid={Boolean(form.formState.errors.test_model)}
                    />
                  </Field>
                  <Field data-invalid={Boolean(form.formState.errors.test_pricing_model_id)}>
                    <FieldLabel htmlFor="capability-test-price">
                      {t("Probe pricing model")}
                    </FieldLabel>
                    <Select
                      value={probePriceId || NONE}
                      disabled={!pricingModels.data}
                      onValueChange={(value) =>
                        form.setValue("test_pricing_model_id", value === NONE ? "" : value, {
                          shouldDirty: true,
                        })
                      }
                    >
                      <SelectTrigger
                        id="capability-test-price"
                        aria-invalid={Boolean(form.formState.errors.test_pricing_model_id)}
                      >
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectGroup>
                          <SelectItem value={NONE}>{t("None")}</SelectItem>
                          {probePriceId &&
                            !pricingModels.data?.some((model) => model.id === probePriceId) && (
                              <SelectItem value={probePriceId} disabled>
                                {pricingModels.isLoading
                                  ? t("Loading…")
                                  : `${t("Unavailable")} · ${probePriceId}`}
                              </SelectItem>
                            )}
                          {pricingModels.data?.map((model) => (
                            <SelectItem key={model.id} value={model.id}>
                              {modelLabel(model.display_name, model.source_model_id)}
                            </SelectItem>
                          ))}
                        </SelectGroup>
                      </SelectContent>
                    </Select>
                    {pricingModels.error && <ErrorAlert error={pricingModels.error} />}
                    <FieldDescription>
                      {t(
                        "Set or clear both probe fields together. Scheduled tests support Responses HTTP, Chat Completions, Anthropic Messages, and Gemini generateContent.",
                      )}
                    </FieldDescription>
                    <FieldError errors={[form.formState.errors.test_pricing_model_id]} />
                  </Field>
                </FieldGroup>
                <Button
                  type="submit"
                  disabled={busy || !operationSupported || Boolean(transformError)}
                >
                  {t("Save capability")}
                </Button>
              </form>
              {embedded && !inDrawer && deleteAction && <div className="mt-6">{deleteAction}</div>}
            </CardContent>
          </Card>
        }
        dangerZone={deleteAction}
      />
      <ConfirmDialog
        open={confirmingDelete}
        onOpenChange={setConfirmingDelete}
        title={t("Delete this capability?")}
        description={t(
          "This deletes the capability and all routing candidates referencing it. Empty route rules are disabled. Channel authorization and billing history are preserved.",
        )}
        destructive
        confirmDisabled={busy}
        onConfirm={confirmDelete}
      />
      <ConfirmDialog
        open={confirmingRecovery}
        onOpenChange={setConfirmingRecovery}
        title={t("Recover capability")}
        description={t(
          "Clear only the automatic disable. Manual settings, API key grants and active cooldowns remain unchanged.",
        )}
        confirmLabel={t("Recover")}
        onConfirm={confirmRecovery}
        confirmDisabled={recover.isPending}
      />
    </>
  );
}

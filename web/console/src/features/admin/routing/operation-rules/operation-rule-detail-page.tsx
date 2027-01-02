import { useProviders, allowsCredential } from "@/features/admin/providers/api";
import { useEffect, useMemo, useRef, useState } from "react";
import { useParams } from "react-router";
import { z } from "zod";
import { toast } from "sonner";
import { AdminDetailShell } from "@/features/admin/components/admin-detail-shell";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Spinner } from "@/components/ui/spinner";
import { Switch } from "@/components/ui/switch";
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
  useChannelCapabilities,
  useCreateOperationRule,
  useLogicalChannels,
  useUpstreamAccesses,
  useUpstreamCredentials,
  useOperationRule,
  useOperationRules,
  useUpdateOperationRule,
  useRoutingProfiles,
  useCreateRoutingProfile,
} from "@/entities/routing";
import { useModels } from "@/entities/models";
import { useI18n } from "@/app/i18n";
import { supportsRoute, API_OPERATIONS, apiOperationLabel } from "@/lib/permissions";
import { modelLabel } from "@/features/admin/models/model-label";
import { resourceLabels } from "@/lib/resource-labels";
import type { ApiOperation, OperationRuleInput, OperationTierInput } from "@/api/types";
import { OperationRuleTierEditor } from "./operation-rule-tier-editor";
import { useConfigurationDraft } from "@/hooks/use-configuration-draft";
import { useReturnPath, withReturnTo } from "@/lib/page-navigation";

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

const candidateSchema = z.object({
  capability_id: z.string().regex(UUID, "Choose a capability."),
  upstream_model: z
    .string()
    .trim()
    .min(1, "Choose an upstream model.")
    .max(300, "Upstream model must be at most 300 characters."),
  weight: z.number().int().min(1).max(2_147_483_647),
});

const tierSchema = z
  .object({
    priority: z.number().int().min(0).max(2_147_483_647),
    selection_strategy: z.enum(["weighted_random", "weighted_round_robin"]),
    candidates: z.array(candidateSchema).min(1),
  })
  .superRefine((value, context) => {
    const pairs = new Set<string>();
    value.candidates.forEach((candidate, index) => {
      const key = `${candidate.capability_id}\u0000${candidate.upstream_model}`;
      if (pairs.has(key)) {
        context.addIssue({
          code: "custom",
          path: ["candidates", index, "upstream_model"],
          message: "A capability and upstream-model pair can appear only once in a tier.",
        });
      }
      pairs.add(key);
    });
  });

const schema = z
  .object({
    model_routing_profile_id: z.string().regex(UUID, "Enter a valid routing profile ID."),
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
    routing_tiers: z.array(tierSchema),
  })
  .superRefine((value, context) => {
    if (value.enabled && value.routing_tiers.length === 0) {
      context.addIssue({
        code: "custom",
        path: ["routing_tiers"],
        message: "Add a priority tier before enabling this rule.",
      });
    }
    const priorities = new Set<number>();
    value.routing_tiers.forEach((tier, tierIndex) => {
      if (priorities.has(tier.priority)) {
        context.addIssue({
          code: "custom",
          path: ["routing_tiers", tierIndex, "priority"],
          message: "Tier priorities must be unique.",
        });
      }
      priorities.add(tier.priority);
    });
  });

type FormState = z.infer<typeof schema>;

const empty: FormState = {
  model_routing_profile_id: "",
  operation: "responses",
  enabled: false,
  routing_tiers: [],
};

export function OperationRuleDetailPage({
  ruleId,
  modelId,
  onCreated,
  onDone,
  embedded = false,
  inDrawer = false,
}: {
  ruleId?: string;
  modelId?: string;
  onCreated?: (id: string) => void;
  onDone?: () => void;
  embedded?: boolean;
  inDrawer?: boolean;
} = {}) {
  const { id: pathId = "" } = useParams();
  const id = ruleId ?? pathId;
  const isNew = id === "new";
  const { t } = useI18n();
  const query = useOperationRule(id);
  const capabilities = useChannelCapabilities();
  const channels = useLogicalChannels();
  const accesses = useUpstreamAccesses();
  const credentials = useUpstreamCredentials();
  const providers = useProviders();
  const profiles = useRoutingProfiles();
  const canCreateProfile = isNew && !modelId;
  const models = useModels(canCreateProfile);
  const rules = useOperationRules();
  const createProfile = useCreateRoutingProfile();
  const [newProfileModel, setNewProfileModel] = useState("");
  const [createdProfileId, setCreatedProfileId] = useState("");
  const create = useCreateOperationRule();
  const update = useUpdateOperationRule(id);
  const [state, setState] = useState<FormState>(empty);
  const [validation, setValidation] = useState<z.ZodError | null>(null);
  const [conflict, setConflict] = useState(false);
  const [reloading, setReloading] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const rule = query.data?.data;
  const busy = submitting || create.isPending || update.isPending || createProfile.isPending;
  const draft = useConfigurationDraft(busy, undefined, embedded ? "q" : undefined);
  const savedProfile = profiles.data?.find(
    (profile) => profile.id === rule?.model_routing_profile_id,
  );
  const parentModelId = modelId ?? savedProfile?.model_id;
  const returnTo = useReturnPath(
    parentModelId ? `/admin/models?model=${parentModelId}` : "/admin/routing/operation-rules",
  );

  const addProfile = async () => {
    try {
      const result = await createProfile.mutateAsync({ model_id: newProfileModel });
      await profiles.refetch();
      setState((current) => ({ ...current, model_routing_profile_id: result.id }));
      setNewProfileModel("");
      toast.success(t("Routing profile created"));
    } catch (error) {
      toast.error(error instanceof Error ? error.message : t("Save failed"));
    }
  };

  const baselineRef = useRef<typeof query.data>(undefined);

  useEffect(() => {
    baselineRef.current = undefined;
  }, [id]);

  useEffect(() => {
    if (query.data && query.data !== baselineRef.current) {
      baselineRef.current = query.data;
      const loaded = query.data.data;
      setState({
        model_routing_profile_id: loaded.model_routing_profile_id,
        operation: loaded.operation,
        enabled: loaded.enabled,
        routing_tiers: loaded.routing_tiers,
      });
    }
  }, [query.data]);

  const modelProfile = profiles.data?.find((profile) => profile.model_id === modelId);
  const modelProfileId = modelProfile?.id ?? createdProfileId;
  const availableOperations = API_OPERATIONS.filter(
    (operation) =>
      !modelId ||
      !(rules.data ?? []).some(
        (existing) =>
          existing.model_routing_profile_id === modelProfileId && existing.operation === operation,
      ),
  );
  const effectiveProfileId = isNew && modelId ? modelProfileId : state.model_routing_profile_id;
  const effectiveOperation: ApiOperation =
    isNew && modelId && !draft.dirty && !availableOperations.includes(state.operation)
      ? (availableOperations[0] ?? state.operation)
      : state.operation;

  const channelNames = useMemo(() => resourceLabels(channels.data ?? []), [channels.data]);
  const operationCapabilities = (capabilities.data ?? []).filter((capability) =>
    supportsRoute(effectiveOperation, capability.settings.operation),
  );
  const accessById = new Map(accesses.data?.map((access) => [access.id, access]));
  const credentialById = new Map(
    credentials.data?.map((credential) => [credential.id, credential]),
  );
  const providerById = new Map(providers.data?.map((provider) => [provider.id, provider]));
  const channelById = new Map(channels.data?.map((channel) => [channel.id, channel]));
  const availableIds = new Set(
    operationCapabilities
      .filter((cap) => {
        const channel = channelById.get(cap.channel_id);
        if (!channel || cap.deleted_at || channel.deleted_at) return false;
        const access = accessById.get(channel.access_id);
        if (!access || access.deleted_at) return false;
        const credential = channel.credential_id ? credentialById.get(channel.credential_id) : null;
        if (credential && credential.provider_kind !== access.provider_kind) return false;
        return allowsCredential(
          providerById.get(access.provider_kind),
          credential === null ? null : credential?.kind,
          cap.settings.operation,
        );
      })
      .map((cap) => cap.id),
  );
  const unavailableCandidate = state.routing_tiers.some((tier) =>
    tier.candidates.some(
      (candidate) => candidate.capability_id && !availableIds.has(candidate.capability_id),
    ),
  );

  const patch = (partial: Partial<FormState>) => {
    draft.markDirty();
    setState((current) => ({
      ...current,
      model_routing_profile_id: effectiveProfileId,
      operation: effectiveOperation,
      ...partial,
    }));
  };
  const fieldError = (path: string | Array<string | number>) => {
    const normalized = Array.isArray(path) ? path.join(".") : path;
    const message = validation?.issues.find(
      (issue) => issue.path.join(".") === normalized,
    )?.message;
    return message ? t(message) : undefined;
  };

  const submit = async () => {
    if (unavailableCandidate) return;
    if (isNew && modelId && !availableOperations.includes(effectiveOperation)) {
      setValidation(
        new z.ZodError([
          {
            code: "custom",
            path: ["operation"],
            message: "This operation is already configured. Choose another operation.",
          },
        ]),
      );
      return;
    }
    const parsed = schema.safeParse({
      ...state,
      operation: effectiveOperation,
      model_routing_profile_id: modelId && !modelProfileId ? modelId : effectiveProfileId,
    });
    if (!parsed.success) {
      setValidation(parsed.error);
      return;
    }
    setValidation(null);
    setSubmitting(true);
    try {
      const input: OperationRuleInput = parsed.data;
      if (isNew && modelId && !modelProfileId) {
        const profile = await createProfile.mutateAsync({ model_id: modelId });
        setCreatedProfileId(profile.id);
        input.model_routing_profile_id = profile.id;
        setState((current) => ({ ...current, model_routing_profile_id: profile.id }));
        await profiles.refetch();
      }
      if (isNew) {
        const result = await create.mutateAsync(input);
        await rules.refetch();
        toast.success(t("Operation rule created"));
        draft.markSaved();
        if (onCreated) onCreated(result.id);
        else if (inDrawer || onDone) onDone?.();
        else
          draft.navigate(withReturnTo(`/admin/routing/operation-rules/${result.id}`, returnTo), {
            replace: true,
          });
      } else {
        await update.mutateAsync({ input, ifMatch: query.etag });
        setConflict(false);
        draft.markSaved();
        toast.success(t("Operation rule saved"));
        if (inDrawer) onDone?.();
      }
    } catch (error) {
      if (error instanceof ApiError && error.isConflict) {
        if (isNew) {
          toast.error(t("This rule was changed elsewhere. Reloading."));
          await Promise.all([profiles.refetch(), rules.refetch()]);
        } else {
          setConflict(true);
        }
      } else {
        toast.error(t(controlPlaneMutationErrorMessage(error, "Could not save operation rule.")));
      }
    } finally {
      setSubmitting(false);
    }
  };

  const reloadLatest = async () => {
    setReloading(true);
    try {
      const result = await query.refetch();
      if (result.data) {
        setState({
          model_routing_profile_id: result.data.data.model_routing_profile_id,
          operation: result.data.data.operation,
          enabled: result.data.data.enabled,
          routing_tiers: result.data.data.routing_tiers,
        });
        setConflict(false);
        draft.markSaved();
      }
    } finally {
      setReloading(false);
    }
  };

  const routingTiers: OperationTierInput[] = state.routing_tiers;

  return (
    <AdminDetailShell
      embedded={embedded}
      inDrawer={inDrawer}
      canDelete={false}
      conflict={conflict ? { onReload: () => void reloadLatest(), reloading } : null}
      navigationGuard={draft.navigationGuard}
      title={isNew ? t("New operation rule") : t("Operation rule")}
      backPath={returnTo}
      isLoading={
        (!isNew && query.isLoading) ||
        capabilities.isLoading ||
        channels.isLoading ||
        profiles.isLoading ||
        (canCreateProfile && models.isLoading) ||
        rules.isLoading
      }
      error={
        query.error ??
        capabilities.error ??
        channels.error ??
        (embedded
          ? null
          : (profiles.error ?? (canCreateProfile ? models.error : null) ?? rules.error))
      }
      hasData={isNew || Boolean(rule)}
      detailCard={
        rule ? (
          <Card size="sm">
            <CardHeader>
              <CardTitle>{apiOperationLabel(rule.operation)}</CardTitle>
              {savedProfile && <CardDescription>{savedProfile.client_model}</CardDescription>}
            </CardHeader>
          </Card>
        ) : null
      }
      editCard={
        <Card variant="section">
          <CardHeader>
            <CardTitle>{t("Routing graph")}</CardTitle>
            <CardDescription>
              {t("The routing profile and operation are immutable after creation.")}
            </CardDescription>
          </CardHeader>
          <CardContent>
            <form
              onSubmit={(event) => {
                event.preventDefault();
                void submit();
              }}
            >
              <FieldGroup>
                {!modelId && (
                  <Field data-invalid={Boolean(fieldError("model_routing_profile_id"))}>
                    <FieldLabel htmlFor="operation-rule-profile">
                      {t("Model routing profile")}
                    </FieldLabel>
                    <Select
                      value={state.model_routing_profile_id}
                      items={(profiles.data ?? []).map((profile) => ({
                        value: profile.id,
                        label: modelLabel(profile.model_display_name, profile.client_model),
                      }))}
                      disabled={!isNew}
                      onValueChange={(value) => patch({ model_routing_profile_id: value ?? "" })}
                    >
                      <SelectTrigger
                        id="operation-rule-profile"
                        aria-invalid={Boolean(fieldError("model_routing_profile_id"))}
                      >
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectGroup>
                          {(profiles.data ?? []).map((profile) => (
                            <SelectItem key={profile.id} value={profile.id}>
                              {modelLabel(profile.model_display_name, profile.client_model)}
                            </SelectItem>
                          ))}
                        </SelectGroup>
                      </SelectContent>
                    </Select>
                    <FieldDescription>
                      {t("One routing profile exists per priced client model.")}
                    </FieldDescription>
                    {fieldError("model_routing_profile_id") ? (
                      <FieldError>{fieldError("model_routing_profile_id")}</FieldError>
                    ) : null}
                  </Field>
                )}
                {canCreateProfile ? (
                  <Field>
                    <FieldLabel htmlFor="profile-model">
                      {t("Create profile for pricing model")}
                    </FieldLabel>
                    <Select
                      value={newProfileModel}
                      onValueChange={(value) => setNewProfileModel(value ?? "")}
                      items={(models.data ?? []).map((model) => ({
                        value: model.id,
                        label: modelLabel(model.display_name, model.source_model_id),
                      }))}
                    >
                      <SelectTrigger id="profile-model">
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectGroup>
                          {(models.data ?? [])
                            .filter(
                              (model) =>
                                model.enabled &&
                                !profiles.data?.some((profile) => profile.model_id === model.id),
                            )
                            .map((model) => (
                              <SelectItem key={model.id} value={model.id}>
                                {modelLabel(model.display_name, model.source_model_id)}
                              </SelectItem>
                            ))}
                        </SelectGroup>
                      </SelectContent>
                    </Select>
                    <FieldDescription>
                      {t(
                        "Creating a profile binds model identity without creating routes or authorization.",
                      )}
                    </FieldDescription>
                    <Button
                      type="button"
                      variant="outline"
                      disabled={!newProfileModel || busy}
                      onClick={() => void addProfile()}
                    >
                      {t("Create routing profile")}
                    </Button>
                  </Field>
                ) : null}
                <Field data-invalid={Boolean(fieldError("operation"))}>
                  <FieldLabel htmlFor="operation-rule-operation">{t("Operation")}</FieldLabel>
                  <Select
                    value={effectiveOperation}
                    items={API_OPERATIONS.map((operation) => ({
                      value: operation,
                      label: apiOperationLabel(operation),
                    }))}
                    disabled={!isNew}
                    onValueChange={(value) =>
                      patch({ operation: value as ApiOperation, routing_tiers: [] })
                    }
                  >
                    <SelectTrigger
                      id="operation-rule-operation"
                      aria-invalid={Boolean(fieldError("operation"))}
                    >
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectGroup>
                        {(isNew ? availableOperations : API_OPERATIONS).map((operation) => (
                          <SelectItem key={operation} value={operation}>
                            {apiOperationLabel(operation)}
                          </SelectItem>
                        ))}
                      </SelectGroup>
                    </SelectContent>
                  </Select>
                  {fieldError("operation") && <FieldError>{fieldError("operation")}</FieldError>}
                </Field>
                <OperationRuleTierEditor
                  source={effectiveOperation}
                  value={routingTiers}
                  capabilities={operationCapabilities}
                  availableIds={availableIds}
                  channelNames={channelNames}
                  onChange={(next) => patch({ routing_tiers: next })}
                  errorFor={(path) => fieldError(path)}
                />
                <Field orientation="horizontal">
                  <FieldLabel htmlFor="operation-rule-enabled">{t("Enabled")}</FieldLabel>
                  <Switch
                    id="operation-rule-enabled"
                    checked={state.enabled}
                    onCheckedChange={(checked) => patch({ enabled: checked })}
                  />
                </Field>
                <Button type="submit" disabled={busy || unavailableCandidate}>
                  {busy ? <Spinner data-icon="inline-start" /> : null}
                  {isNew ? t("Create operation rule") : t("Save operation rule")}
                </Button>
              </FieldGroup>
            </form>
          </CardContent>
        </Card>
      }
    />
  );
}

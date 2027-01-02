import { useOAuthCredential } from "../../providers/oauth/api";
import { authLabels } from "../../providers/oauth/credential-helpers";
import { formatDateTime } from "@/lib/dates";
import { StatusBadge } from "@/components/shared/status-badge";
import { CredentialQuotaPanel } from "../../providers/quota/credential-quota";
import { TransportField, TransportLabel } from "../../providers/transport-field";
import { useEffect, useRef, useState } from "react";
import { Link, useParams, useSearchParams } from "react-router";
import { useForm, useWatch } from "react-hook-form";
import { zodResolver } from "@hookform/resolvers/zod";
import { z } from "zod";
import { toast } from "sonner";
import { AdminDetailShell } from "@/features/admin/components/admin-detail-shell";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Button } from "@/components/ui/button";
import { Switch } from "@/components/ui/switch";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { StringListField } from "@/components/shared/string-list-field";
import { ApiKeyValue } from "@/components/shared/api-key-value";
import { ConfirmDialog } from "@/components/shared/confirm-dialog";
import { ApiError, controlPlaneMutationErrorMessage } from "@/api/errors";
import {
  useLogicalChannels,
  useCreateUpstreamCredential,
  useDeleteUpstreamCredential,
  useUpdateUpstreamCredential,
  useUpstreamCredential,
} from "@/entities/routing";
import { useProxies } from "@/entities/network";
import { useI18n } from "@/app/i18n";
import { usePageOrigin, useReturnPath, withReturnTo } from "@/lib/page-navigation";
import { useConfigurationDraft } from "@/hooks/use-configuration-draft";
import { useProviders, supportsStaticCredential } from "@/features/admin/providers/api";

const schema = z
  .object({
    etag: z.string(),
    name: z.string().trim().min(1).max(100),
    kind: z.enum(["bearer", "header"]),
    provider_kind: z.string().regex(/^[a-z][a-z0-9_-]{0,63}$/),
    header_name: z.string(),
    secret: z.string(),
    allowed_base_urls: z.array(z.string().url()).min(1),
    transport_kind: z.enum(["go", "rust"]).nullable(),
    proxy_id: z.string(),
    enabled: z.boolean(),
    quota_threshold_percent: z.number().int().min(1).max(100),
    session_identity_mapping_enabled: z.boolean(),
  })
  .superRefine((value, context) => {
    if (value.kind === "header" && !value.header_name.trim()) {
      context.addIssue({
        code: "custom",
        path: ["header_name"],
        message: "A custom header name is required.",
      });
    }
  });
type FormValues = z.infer<typeof schema>;
const defaults: FormValues = {
  etag: "",
  name: "",
  kind: "bearer",
  provider_kind: "",
  header_name: "",
  secret: "",
  allowed_base_urls: [],
  transport_kind: null,
  proxy_id: "__none__",
  enabled: true,
  quota_threshold_percent: 95,
  session_identity_mapping_enabled: false,
};

export function CredentialDetailPage({
  id: propId,
  embedded = false,
  initialProvider,
  onDone,
}: { id?: string; embedded?: boolean; initialProvider?: string; onDone?: () => void } = {}) {
  const routeParams = useParams();
  const id = propId ?? routeParams.id ?? "";
  const isNew = id === "new";
  const origin = usePageOrigin();
  const { t } = useI18n();
  const query = useUpstreamCredential(id);
  const channels = useLogicalChannels();
  const proxies = useProxies();
  const providers = useProviders();
  const create = useCreateUpstreamCredential();
  const update = useUpdateUpstreamCredential(id);
  const remove = useDeleteUpstreamCredential(id);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [params] = useSearchParams();
  const form = useForm<FormValues>({
    resolver: zodResolver(schema),
    defaultValues: {
      ...defaults,
      provider_kind: isNew
        ? (initialProvider ?? params.get("provider") ?? defaults.provider_kind)
        : defaults.provider_kind,
    },
  });
  const [
    providerKind,
    kind,
    allowedBaseUrls,
    transportKind,
    proxyId,
    enabled,
    sessionIdentityMappingEnabled,
  ] = useWatch({
    control: form.control,
    name: [
      "provider_kind",
      "kind",
      "allowed_base_urls",
      "transport_kind",
      "proxy_id",
      "enabled",
      "session_identity_mapping_enabled",
    ],
  });
  const credential = query.data?.data;
  const oauth = useOAuthCredential(credential?.kind === "oauth" ? credential.id : "");
  const capabilities = providers.data?.find(
    (item) => item.id === credential?.provider_kind,
  )?.capabilities;
  const provider = providers.data?.find(
    (item) => item.id === providerKind && supportsStaticCredential(item),
  );
  const unavailable =
    credential &&
    providers.data &&
    !providers.data.some((item) => item.id === credential.provider_kind);
  const managed = credential?.provider_managed ?? false;
  const returnTo = useReturnPath(
    credential?.provider_managed
      ? `/admin/routing/upstream-credentials?provider=${encodeURIComponent(credential.provider_kind)}`
      : "/admin/routing/upstream-credentials",
  );
  const busy = create.isPending || update.isPending || remove.isPending;
  const { navigate, navigationGuard, markSaved } = useConfigurationDraft(
    busy,
    form.formState.isDirty,
  );
  const baselineRef = useRef<typeof query.data>(undefined);
  useEffect(() => {
    baselineRef.current = undefined;
    form.reset({
      ...defaults,
      provider_kind: isNew
        ? (initialProvider ?? params.get("provider") ?? defaults.provider_kind)
        : defaults.provider_kind,
    });
  }, [id, isNew, initialProvider, params, form]);
  useEffect(() => {
    if (!isNew) return;
    const selected = providerKind ? provider : providers.data?.find(supportsStaticCredential);
    if (!selected) return;
    if (!providerKind) form.setValue("provider_kind", selected.id);
    const first = selected.credential_kinds.find((value) => value !== "oauth");
    if (first && !selected.credential_kinds.includes(kind)) form.setValue("kind", first);
  }, [form, isNew, providerKind, provider, providers.data, kind]);
  useEffect(() => {
    if (
      query.data &&
      !query.data.data.provider_managed &&
      query.data !== baselineRef.current &&
      !form.formState.isDirty
    ) {
      baselineRef.current = query.data;
      const loaded = query.data.data;
      form.reset({
        etag: query.data.etag,
        name: loaded.name,
        kind: loaded.kind as "bearer" | "header",
        provider_kind: loaded.provider_kind,
        header_name: loaded.header_name ?? "",
        secret: "",
        allowed_base_urls: loaded.allowed_base_urls,
        transport_kind: loaded.transport_kind,
        proxy_id: loaded.proxy_id ?? "__none__",
        enabled: loaded.enabled,
        quota_threshold_percent: loaded.quota_threshold_percent,
        session_identity_mapping_enabled: loaded.session_identity_mapping_enabled,
      });
    }
  }, [query.data, form, form.formState.isDirty]);

  const fail = async (error: unknown) => {
    if (error instanceof ApiError && error.isConflict) {
      toast.error(t("This credential was changed elsewhere or is still in use. Reloading."));
      await query.refetch();
      form.reset();
    } else {
      toast.error(
        t(controlPlaneMutationErrorMessage(error, "Could not save upstream credential.")),
      );
    }
  };
  const submit = form.handleSubmit(async (values) => {
    if (!provider?.credential_kinds.includes(values.kind)) return;
    if ((isNew || values.secret !== "") && !values.secret.trim()) {
      form.setError("secret", { message: t("A credential secret is required.") });
      return;
    }
    const input = {
      name: values.name,
      kind: values.kind,
      provider_kind: provider.id,
      header_name: values.kind === "header" ? values.header_name.trim() : null,
      allowed_base_urls: values.allowed_base_urls,
      transport_kind: values.transport_kind,
      proxy_id: values.proxy_id === "__none__" ? null : values.proxy_id,
      enabled: values.enabled,
      session_identity_mapping_enabled: values.session_identity_mapping_enabled,
      ...(provider.capabilities.quota_read
        ? { quota_threshold_percent: values.quota_threshold_percent }
        : {}),
    };
    try {
      if (isNew) {
        const result = await create.mutateAsync({ ...input, secret: values.secret });
        markSaved();
        if (embedded) onDone?.();
        else
          navigate(withReturnTo(`/admin/routing/upstream-credentials/${result.id}`, returnTo), {
            replace: true,
          });
      } else {
        await update.mutateAsync({
          input: { ...input, ...(values.secret !== "" ? { secret: values.secret } : {}) },
          ifMatch: values.etag,
        });
      }
      form.reset({ ...values, secret: "" });
      markSaved();
      toast.success(t("Credential saved"));
    } catch (error) {
      await fail(error);
    }
  });

  return (
    <AdminDetailShell
      embedded={embedded}
      inDrawer={embedded}
      title={isNew ? t("New credential") : (credential?.name ?? t("Upstream credential"))}
      description={
        unavailable
          ? `${credential.provider_kind} · ${t("Unavailable")}`
          : t("Rotating or disabling this credential affects every channel that uses it.")
      }
      backPath={returnTo}
      isLoading={!isNew && query.isLoading}
      error={query.error}
      hasData={isNew || Boolean(credential)}
      navigationGuard={navigationGuard}
      detailCard={
        credential ? (
          <div className="flex min-w-0 flex-col gap-4">
            {managed && (
              <div className="flex flex-wrap items-center gap-2 text-sm">
                <StatusBadge value={credential.enabled} />
                <span>
                  {t("Transport")}: <TransportLabel value={credential.transport_kind} />
                </span>
                {oauth.error && <span role="alert">{oauth.error.message}</span>}
                {oauth.data && (
                  <>
                    <span>{t(authLabels[oauth.data.data.auth_status])}</span>
                    <span>
                      {t("Token expires {time}", {
                        time: formatDateTime(oauth.data.data.access_token_expires_at),
                      })}
                    </span>
                  </>
                )}
              </div>
            )}
            {capabilities?.quota_read && (
              <Card>
                <CardHeader>
                  <CardTitle>{t("Provider quota")}</CardTitle>
                </CardHeader>
                <CardContent>
                  <CredentialQuotaPanel
                    id={credential.id}
                    label={credential.name}
                    canReset={capabilities.quota_reset}
                  />
                </CardContent>
              </Card>
            )}
            <Card>
              <CardHeader>
                <CardTitle>{t("Referencing channels")}</CardTitle>
                <CardDescription>
                  {t("Disabled channels also retain their credential binding.")}
                </CardDescription>
              </CardHeader>
              <CardContent className="flex flex-col gap-3">
                {credential.channel_ids.length === 0 ? (
                  <p>{t("No referencing channels.")}</p>
                ) : (
                  credential.channel_ids.map((channelId) => {
                    const channel = channels.data?.find((value) => value.id === channelId);
                    const path = `/admin/routing/logical-channels/${channelId}`;
                    return (
                      <Link
                        key={channelId}
                        to={withReturnTo(path, origin)}
                        className="underline underline-offset-4"
                      >
                        {channel?.name ?? t("Unknown channel")}
                      </Link>
                    );
                  })
                )}
                {credential.secret ? (
                  <ApiKeyValue value={credential.secret} className="min-w-0 w-full" />
                ) : null}
              </CardContent>
            </Card>
          </div>
        ) : null
      }
      editCard={
        !managed ? (
          <Card>
            <CardHeader>
              <CardTitle>{t("Credential settings")}</CardTitle>
              <CardDescription>
                {t("Enter each allowed Base URL in full, including its path.")}
              </CardDescription>
            </CardHeader>
            <CardContent>
              <form onSubmit={submit} className="flex flex-col gap-5">
                <FieldGroup>
                  <Field data-invalid={Boolean(form.formState.errors.name)}>
                    <FieldLabel htmlFor="credential-name">{t("Name")}</FieldLabel>
                    <Input
                      id="credential-name"
                      {...form.register("name")}
                      aria-invalid={Boolean(form.formState.errors.name)}
                    />
                    <FieldError errors={[form.formState.errors.name]} />
                  </Field>
                  <Field data-disabled={!isNew}>
                    <FieldLabel htmlFor="credential-provider">{t("Provider")}</FieldLabel>
                    <Select
                      value={providerKind}
                      disabled={!isNew}
                      onValueChange={(value) => {
                        if (value !== null)
                          form.setValue("provider_kind", value, { shouldDirty: true });
                      }}
                    >
                      <SelectTrigger id="credential-provider">
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectGroup>
                          {providers.data
                            ?.filter((item) => supportsStaticCredential(item))
                            .map((item) => (
                              <SelectItem key={item.id} value={item.id}>
                                {t(item.display_name)}
                              </SelectItem>
                            ))}
                        </SelectGroup>
                      </SelectContent>
                    </Select>
                    <FieldDescription>
                      {provider
                        ? t("Built in")
                        : t(
                            providers.isLoading
                              ? "Loading…"
                              : providers.error
                                ? "Provider registry unavailable."
                                : "Choose an available provider.",
                          )}
                    </FieldDescription>
                  </Field>
                  <Field>
                    <FieldLabel htmlFor="credential-kind">{t("Authentication type")}</FieldLabel>
                    <Select
                      value={kind}
                      disabled={!isNew}
                      onValueChange={(value) =>
                        form.setValue("kind", value as FormValues["kind"], { shouldDirty: true })
                      }
                    >
                      <SelectTrigger id="credential-kind">
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectGroup>
                          {provider?.credential_kinds.includes("bearer") && (
                            <SelectItem value="bearer">Bearer</SelectItem>
                          )}
                          {provider?.credential_kinds.includes("header") && (
                            <SelectItem value="header">{t("Custom header")}</SelectItem>
                          )}
                        </SelectGroup>
                      </SelectContent>
                    </Select>
                  </Field>
                  {kind === "header" ? (
                    <Field data-invalid={Boolean(form.formState.errors.header_name)}>
                      <FieldLabel htmlFor="credential-header">{t("Header name")}</FieldLabel>
                      <Input
                        id="credential-header"
                        {...form.register("header_name")}
                        aria-invalid={Boolean(form.formState.errors.header_name)}
                      />
                      <FieldError errors={[form.formState.errors.header_name]} />
                    </Field>
                  ) : null}
                  <Field data-invalid={Boolean(form.formState.errors.secret)}>
                    <FieldLabel htmlFor="credential-secret">{t("Credential secret")}</FieldLabel>
                    <Input
                      id="credential-secret"
                      type="password"
                      autoComplete="new-password"
                      {...form.register("secret")}
                      aria-invalid={Boolean(form.formState.errors.secret)}
                    />
                    {!isNew ? (
                      <FieldDescription>
                        {t("Leave blank to preserve the current secret.")}
                      </FieldDescription>
                    ) : null}
                    <FieldError errors={[form.formState.errors.secret]} />
                  </Field>
                  <TransportField
                    allowDefault
                    label={t("Transport")}
                    description={t(
                      "All linked channels and maintenance requests use this transport.",
                    )}
                    value={transportKind}
                    onChange={(value) =>
                      form.setValue("transport_kind", value, { shouldDirty: true })
                    }
                  />
                  <Field>
                    <FieldLabel htmlFor="credential-proxy">{t("Proxy")}</FieldLabel>
                    <Select
                      value={proxyId}
                      onValueChange={(value) => {
                        if (value !== null) form.setValue("proxy_id", value, { shouldDirty: true });
                      }}
                    >
                      <SelectTrigger id="credential-proxy">
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectGroup>
                          <SelectItem value="__none__">{t("No proxy")}</SelectItem>
                          {proxies.data?.map((proxy) => (
                            <SelectItem key={proxy.id} value={proxy.id} disabled={!proxy.enabled}>
                              {proxy.name}
                            </SelectItem>
                          ))}
                        </SelectGroup>
                      </SelectContent>
                    </Select>
                    {proxies.error ? (
                      <FieldDescription>{t("Could not load proxies.")}</FieldDescription>
                    ) : null}
                  </Field>
                  <StringListField
                    id="credential-targets"
                    label={t("Allowed Base URLs")}
                    value={allowedBaseUrls}
                    onChange={(value) =>
                      form.setValue("allowed_base_urls", value, {
                        shouldDirty: true,
                        shouldValidate: true,
                      })
                    }
                    error={
                      form.formState.errors.allowed_base_urls
                        ? t("Enter one or more valid Base URLs.")
                        : undefined
                    }
                    placeholder="https://api.example.test"
                  />
                  {provider?.capabilities.quota_read && (
                    <Field>
                      <FieldLabel htmlFor="credential-threshold">
                        {t("Quota threshold (%)")}
                      </FieldLabel>
                      <Input
                        id="credential-threshold"
                        type="number"
                        min={1}
                        max={100}
                        required
                        {...form.register("quota_threshold_percent", { valueAsNumber: true })}
                      />
                      <FieldDescription>
                        {t(
                          "The threshold applies to matching model and operation limits. It cannot prevent extra charges.",
                        )}
                      </FieldDescription>
                    </Field>
                  )}
                  <Field>
                    <div className="flex items-center justify-between gap-3">
                      <FieldLabel htmlFor="credential-session-identity-mapping">
                        {t("Enable session identity mapping")}
                      </FieldLabel>
                      <Switch
                        id="credential-session-identity-mapping"
                        aria-describedby="credential-session-identity-mapping-description"
                        checked={sessionIdentityMappingEnabled}
                        onCheckedChange={(value) =>
                          form.setValue("session_identity_mapping_enabled", value, {
                            shouldDirty: true,
                          })
                        }
                      />
                    </div>
                    <FieldDescription id="credential-session-identity-mapping-description">
                      {t(
                        "Assign persistent upstream session identities for client session IDs. Requests sharing this credential always reuse the same mapped identity.",
                      )}
                    </FieldDescription>
                  </Field>
                  <Field orientation="horizontal">
                    <FieldLabel htmlFor="credential-enabled">{t("Enabled")}</FieldLabel>
                    <Switch
                      id="credential-enabled"
                      checked={enabled}
                      onCheckedChange={(value) =>
                        form.setValue("enabled", value, { shouldDirty: true })
                      }
                    />
                  </Field>
                </FieldGroup>
                <Button type="submit" disabled={busy || !provider?.credential_kinds.includes(kind)}>
                  {t("Save credential")}
                </Button>
              </form>
            </CardContent>
          </Card>
        ) : null
      }
      dangerZone={
        !isNew && !managed ? (
          <>
            <Button
              variant="destructive"
              disabled={busy || !provider || Boolean(credential?.channel_ids.length)}
              onClick={() => setConfirmDelete(true)}
            >
              {t("Delete credential")}
            </Button>
            <ConfirmDialog
              open={confirmDelete}
              onOpenChange={setConfirmDelete}
              title={t("Delete credential?")}
              description={t(
                "The secret will be erased permanently. Referencing channels must be unbound first.",
              )}
              confirmLabel={t("Delete credential")}
              destructive
              onConfirm={() => {
                void remove
                  .mutateAsync(query.etag)
                  .then(() => {
                    markSaved();
                    if (embedded) onDone?.();
                    else navigate(returnTo, { replace: true });
                  })
                  .catch(fail);
              }}
            />
          </>
        ) : null
      }
    />
  );
}

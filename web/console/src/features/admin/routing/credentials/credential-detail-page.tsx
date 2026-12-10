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
} from "@/features/admin/api";
import { useI18n } from "@/app/i18n";
import { usePageOrigin, useReturnPath, withReturnTo } from "@/lib/page-navigation";
import { useConfigurationDraft } from "@/hooks/use-configuration-draft";
import { useConnectorPlugins } from "@/features/admin/connectors/api";

const schema = z
  .object({
    name: z.string().trim().min(1).max(100),
    kind: z.enum(["bearer", "header"]),
    connector_kind: z.string().regex(/^[a-z][a-z0-9_-]{0,63}$/),
    header_name: z.string(),
    secret: z.string(),
    allowed_base_urls: z.array(z.string().url()).min(1),
    enabled: z.boolean(),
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
  name: "",
  kind: "bearer",
  connector_kind: "general",
  header_name: "",
  secret: "",
  allowed_base_urls: [],
  enabled: true,
};

export function CredentialDetailPage({
  id: propId,
  embedded = false,
  initialConnector,
  onDone,
}: { id?: string; embedded?: boolean; initialConnector?: string; onDone?: () => void } = {}) {
  const routeParams = useParams();
  const id = propId ?? routeParams.id ?? "";
  const isNew = id === "new";
  const origin = usePageOrigin();
  const { t } = useI18n();
  const query = useUpstreamCredential(id);
  const channels = useLogicalChannels();
  const connectors = useConnectorPlugins();
  const create = useCreateUpstreamCredential();
  const update = useUpdateUpstreamCredential(id);
  const remove = useDeleteUpstreamCredential(id);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [params] = useSearchParams();
  const form = useForm<FormValues>({
    resolver: zodResolver(schema),
    defaultValues: {
      ...defaults,
      connector_kind: isNew
        ? (initialConnector ?? params.get("connector") ?? defaults.connector_kind)
        : defaults.connector_kind,
    },
  });
  const [connectorKind, kind, allowedBaseUrls, enabled] = useWatch({
    control: form.control,
    name: ["connector_kind", "kind", "allowed_base_urls", "enabled"],
  });
  const credential = query.data?.data;
  const connector = connectors.data?.find(
    (item) => item.id === connectorKind && item.id !== "codex",
  );
  const managed = credential?.provider_managed ?? false;
  const returnTo = useReturnPath(
    credential?.provider_managed
      ? `/admin/routing/upstream-credentials?connector=${encodeURIComponent(credential.connector_kind)}`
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
      connector_kind: isNew
        ? (params.get("connector") ?? defaults.connector_kind)
        : defaults.connector_kind,
    });
  }, [id, isNew, params, form]);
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
        name: loaded.name,
        kind: loaded.kind as "bearer" | "header",
        connector_kind: loaded.connector_kind,
        header_name: loaded.header_name ?? "",
        secret: "",
        allowed_base_urls: loaded.allowed_base_urls,
        enabled: loaded.enabled,
      });
    }
  }, [query.data, form, form.formState.isDirty]);

  const fail = async (error: unknown) => {
    if (error instanceof ApiError && error.isConflict) {
      toast.error(t("This credential was changed elsewhere or is still in use. Reloading."));
      await query.refetch();
    } else {
      toast.error(
        t(controlPlaneMutationErrorMessage(error, "Could not save upstream credential.")),
      );
    }
  };
  const submit = form.handleSubmit(async (values) => {
    if (!connector) return;
    if ((isNew || values.secret !== "") && !values.secret.trim()) {
      form.setError("secret", { message: t("A credential secret is required.") });
      return;
    }
    const input = {
      name: values.name,
      kind: values.kind,
      connector_kind: values.connector_kind,
      header_name: values.kind === "header" ? values.header_name.trim() : null,
      allowed_base_urls: values.allowed_base_urls,
      enabled: values.enabled,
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
          ifMatch: query.etag,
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
      description={t("Rotating or disabling this credential affects every channel that uses it.")}
      backPath={returnTo}
      isLoading={!isNew && query.isLoading}
      error={query.error}
      hasData={isNew || Boolean(credential)}
      navigationGuard={navigationGuard}
      detailCard={
        credential ? (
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
                    <FieldLabel htmlFor="credential-connector">{t("Connector")}</FieldLabel>
                    <Select
                      value={connectorKind}
                      disabled={!isNew}
                      onValueChange={(value) => {
                        if (value !== null)
                          form.setValue("connector_kind", value, { shouldDirty: true });
                      }}
                    >
                      <SelectTrigger id="credential-connector">
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectGroup>
                          {connectors.data
                            ?.filter((item) => item.id !== "codex")
                            .map((item) => (
                              <SelectItem key={item.id} value={item.id}>
                                {item.id === "general" ? t("General") : item.id}
                              </SelectItem>
                            ))}
                        </SelectGroup>
                      </SelectContent>
                    </Select>
                    <FieldDescription>
                      {connector
                        ? `${connector.id} · ${connector.version} · ${connector.built_in ? t("Built in") : t("Native plugin")}`
                        : t(
                            connectors.isLoading
                              ? "Loading…"
                              : connectors.error
                                ? "Connector registry unavailable."
                                : "Choose an available connector.",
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
                          <SelectItem value="bearer">Bearer</SelectItem>
                          <SelectItem value="header">{t("Custom header")}</SelectItem>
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
                <Button type="submit" disabled={busy || !connector}>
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
              disabled={busy || Boolean(credential?.channel_ids.length)}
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

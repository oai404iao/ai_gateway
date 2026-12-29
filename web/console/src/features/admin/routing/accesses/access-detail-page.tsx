import { TransportField } from "@/features/admin/providers/transport-field";
import { useCallback, useEffect, useRef } from "react";
import { useParams } from "react-router";
import { useForm, useWatch } from "react-hook-form";
import { zodResolver } from "@hookform/resolvers/zod";
import { z } from "zod";
import { toast } from "sonner";
import { AdminDetailShell } from "@/features/admin/components/admin-detail-shell";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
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
import { ApiError, controlPlaneMutationErrorMessage } from "@/api/errors";
import {
  useCreateUpstreamAccess,
  useProxies,
  useUpdateUpstreamAccess,
  useUpstreamAccess,
} from "@/features/admin/api";
import { useI18n } from "@/app/i18n";
import { useReturnPath, withReturnTo } from "@/lib/page-navigation";
import { useConfigurationDraft } from "@/hooks/use-configuration-draft";
import { useProviders } from "@/features/admin/providers/api";

const timeout = z
  .string()
  .regex(/^(?:[1-9][0-9]*)?$/)
  .refine((value) => value === "" || Number(value) <= 2147483647);
const schema = z.object({
  name: z.string().trim().min(1).max(100),
  provider_kind: z.string().regex(/^[a-z][a-z0-9_-]{0,63}$/),
  transport_kind: z.enum(["go", "rust"]),
  base_url: z.string().trim().url(),
  proxy_id: z.string(),
  connect_timeout_ms: timeout,
  response_header_timeout_ms: timeout,
  stream_idle_timeout_ms: timeout,
  enabled: z.boolean(),
});
type FormValues = z.infer<typeof schema>;
const defaults: FormValues = {
  name: "",
  provider_kind: "",
  transport_kind: "go",
  base_url: "",
  proxy_id: "__none__",
  connect_timeout_ms: "",
  response_header_timeout_ms: "",
  stream_idle_timeout_ms: "",
  enabled: false,
};
const timeoutFields = [
  ["connect_timeout_ms", "Connect timeout (ms)"],
  ["response_header_timeout_ms", "Response header timeout (ms)"],
  ["stream_idle_timeout_ms", "Stream idle timeout (ms)"],
] as const;
const optionalTimeout = (value: string) => (value === "" ? null : Number(value));

export function AccessDetailPage({
  id: propId,
  embedded = false,
  onDone,
}: { id?: string; embedded?: boolean; onDone?: () => void } = {}) {
  const params = useParams();
  const id = propId ?? params.id ?? "";
  const isNew = id === "new";
  const returnTo = useReturnPath("/admin/routing/accesses");
  const { t } = useI18n();
  const query = useUpstreamAccess(id);
  const proxies = useProxies();
  const providers = useProviders();
  const create = useCreateUpstreamAccess();
  const update = useUpdateUpstreamAccess(id);
  const form = useForm<FormValues>({ resolver: zodResolver(schema), defaultValues: defaults });
  const [providerKind, transportKind, proxyId, enabled] = useWatch({
    control: form.control,
    name: ["provider_kind", "transport_kind", "proxy_id", "enabled"],
  });
  const access = query.data?.data;
  const provider = providers.data?.find((item) => item.id === providerKind);
  const busy = form.formState.isSubmitting || create.isPending || update.isPending;
  const { navigate, navigationGuard, markSaved } = useConfigurationDraft(
    busy,
    form.formState.isDirty,
  );
  const baselineRef = useRef<typeof query.data>(undefined);
  useEffect(() => {
    baselineRef.current = undefined;
    form.reset(defaults);
  }, [id, form]);
  const loadDraft = useCallback(
    (detail: NonNullable<typeof query.data>) => {
      baselineRef.current = detail;
      const loaded = detail.data;
      form.reset({
        name: loaded.name,
        provider_kind: loaded.provider_kind,
        transport_kind: loaded.transport_kind,
        base_url: loaded.base_url,
        proxy_id: loaded.proxy_id ?? "__none__",
        enabled: loaded.enabled,
        connect_timeout_ms: loaded.connect_timeout_ms?.toString() ?? "",
        response_header_timeout_ms: loaded.response_header_timeout_ms?.toString() ?? "",
        stream_idle_timeout_ms: loaded.stream_idle_timeout_ms?.toString() ?? "",
      });
    },
    [form],
  );
  useEffect(() => {
    if (query.data && query.data !== baselineRef.current && !form.formState.isDirty) {
      loadDraft(query.data);
    }
  }, [query.data, loadDraft, form.formState.isDirty]);
  useEffect(() => {
    const first = providers.data?.[0];
    if (isNew && first && !providerKind) {
      form.setValue("provider_kind", first.id);
      if (!form.getValues("base_url")) form.setValue("base_url", first.default_base);
    }
  }, [form, isNew, providerKind, providers.data]);
  const submit = async (values: FormValues) => {
    if (!provider || values.provider_kind !== provider.id) return;
    const input = {
      name: values.name,
      provider_kind: values.provider_kind,
      transport_kind: values.transport_kind,
      base_url: values.base_url,
      proxy_id: values.proxy_id === "__none__" ? null : values.proxy_id,
      connect_timeout_ms: optionalTimeout(values.connect_timeout_ms),
      response_header_timeout_ms: optionalTimeout(values.response_header_timeout_ms),
      stream_idle_timeout_ms: optionalTimeout(values.stream_idle_timeout_ms),
      enabled: values.enabled,
    };
    try {
      if (isNew) {
        const result = await create.mutateAsync(input);
        markSaved();
        if (embedded) onDone?.();
        else
          navigate(withReturnTo(`/admin/routing/accesses/${result.id}`, returnTo), {
            replace: true,
          });
      } else {
        const baseline = baselineRef.current;
        if (!baseline || baseline.data.id !== id) return;
        await update.mutateAsync({ input, ifMatch: baseline.etag });
      }
      form.reset(values);
      markSaved();
      toast.success(t("Access saved"));
    } catch (error) {
      if (error instanceof ApiError && error.isConflict) {
        toast.error(t("This access was changed elsewhere. Reloading."));
        const latest = await query.refetch();
        if (latest.isSuccess && baselineRef.current?.data.id === id) loadDraft(latest.data);
      } else {
        toast.error(t(controlPlaneMutationErrorMessage(error, "Could not save upstream access.")));
      }
    }
  };
  return (
    <AdminDetailShell
      embedded={embedded}
      inDrawer={embedded}
      title={isNew ? t("New access") : (access?.name ?? t("Upstream access"))}
      description={
        isNew
          ? undefined
          : t(
              "All channels using this access share its network settings. Each credential must allow the Base URL.",
            )
      }
      backPath={returnTo}
      isLoading={!isNew && query.isLoading}
      error={query.error}
      hasData={isNew || Boolean(access)}
      navigationGuard={navigationGuard}
      editCard={
        <Card>
          <CardHeader>
            <CardTitle>{t("Access settings")}</CardTitle>
          </CardHeader>
          <CardContent>
            <form
              onSubmit={(event) => void form.handleSubmit(submit)(event)}
              className="flex flex-col gap-5"
            >
              <FieldGroup>
                <Field data-invalid={Boolean(form.formState.errors.name)}>
                  <FieldLabel htmlFor="access-name">{t("Name")}</FieldLabel>
                  <Input
                    id="access-name"
                    {...form.register("name")}
                    aria-invalid={Boolean(form.formState.errors.name)}
                  />
                  <FieldError errors={[form.formState.errors.name]} />
                </Field>
                <Field data-disabled={!isNew}>
                  <FieldLabel htmlFor="access-provider">{t("Provider")}</FieldLabel>
                  <Select
                    value={providerKind}
                    disabled={!isNew}
                    onValueChange={(value) => {
                      const next = providers.data?.find((item) => item.id === value);
                      if (!next) return;
                      form.setValue("provider_kind", next.id, { shouldDirty: true });
                      if (
                        !form.getValues("base_url") ||
                        form.getValues("base_url") === provider?.default_base
                      )
                        form.setValue("base_url", next.default_base, { shouldDirty: true });
                    }}
                  >
                    <SelectTrigger id="access-provider">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectGroup>
                        {providers.data?.map((item) => (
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
                      : providers.data && providerKind
                        ? `${providerKind} · ${t("Unavailable")}`
                        : t("Provider registry unavailable.")}
                  </FieldDescription>
                </Field>
                <TransportField
                  label={t("Transport")}
                  value={transportKind}
                  onChange={(value) =>
                    form.setValue("transport_kind", value, { shouldDirty: true })
                  }
                />
                <Field data-invalid={Boolean(form.formState.errors.base_url)}>
                  <FieldLabel htmlFor="access-url">Base URL</FieldLabel>
                  <Input
                    id="access-url"
                    {...form.register("base_url")}
                    aria-invalid={Boolean(form.formState.errors.base_url)}
                  />
                  <FieldError errors={[form.formState.errors.base_url]} />
                </Field>
                <Field>
                  <FieldLabel htmlFor="access-proxy">{t("Proxy")}</FieldLabel>
                  <Select
                    value={proxyId}
                    onValueChange={(value) => {
                      if (value !== null) form.setValue("proxy_id", value, { shouldDirty: true });
                    }}
                  >
                    <SelectTrigger id="access-proxy">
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
                {timeoutFields.map(([field, label]) => (
                  <Field key={field} data-invalid={Boolean(form.formState.errors[field])}>
                    <FieldLabel htmlFor={`access-${field}`}>{t(label)}</FieldLabel>
                    <Input
                      id={`access-${field}`}
                      inputMode="numeric"
                      {...form.register(field)}
                      aria-invalid={Boolean(form.formState.errors[field])}
                    />
                    <FieldDescription>
                      {t("Leave blank to use the operation default.")}
                    </FieldDescription>
                    <FieldError errors={[form.formState.errors[field]]} />
                  </Field>
                ))}
                <Field orientation="horizontal">
                  <FieldLabel htmlFor="access-enabled">{t("Enabled")}</FieldLabel>
                  <Switch
                    id="access-enabled"
                    checked={enabled}
                    onCheckedChange={(value) =>
                      form.setValue("enabled", value, { shouldDirty: true })
                    }
                  />
                </Field>
              </FieldGroup>
              <Button type="submit" disabled={busy || !provider}>
                {t("Save access")}
              </Button>
            </form>
          </CardContent>
        </Card>
      }
    />
  );
}

import { useState } from "react";
import { useParams } from "react-router";
import { useReturnPath } from "@/lib/page-navigation";
import { useConfigurationDraft } from "@/hooks/use-configuration-draft";
import { z } from "zod";
import { toast } from "sonner";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Button } from "@/components/ui/button";
import { Field, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Spinner } from "@/components/ui/spinner";
import { AdminDetailShell } from "@/features/admin/components/admin-detail-shell";
import { useDetailDraft, type DetailEditorProps } from "@/features/admin/use-detail-draft";
import { DetailField } from "@/components/shared/detail-field";
import { StringListField } from "@/components/shared/string-list-field";
import { StatusBadge } from "@/components/shared/status-badge";
import { useCreateProxy, useProxy, useTestProxy, useUpdateProxy } from "@/entities/network";
import { ApiError, controlPlaneMutationErrorMessage } from "@/api/errors";
import type { ProxyCreateInput, ProxyInput, ProxyTestInput, ProxyTestResponse } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { formatBoolean, formatDurationMs } from "@/lib/formatters";

function isAllowedProxyUrl(value: string): boolean {
  try {
    const url = new URL(value);
    return (
      ["http:", "https:", "socks4:", "socks4a:", "socks5:", "socks5h:"].includes(url.protocol) &&
      Boolean(url.hostname) &&
      !url.username &&
      !url.password &&
      (url.pathname === "" || url.pathname === "/") &&
      !url.search &&
      !url.hash
    );
  } catch {
    return false;
  }
}

const schema = z.object({
  name: z.string().min(1, "Name is required.").max(100),
  proxy_url: z
    .string()
    .trim()
    .refine(
      isAllowedProxyUrl,
      "Enter an HTTP(S) or SOCKS proxy URL without embedded credentials, path, query, or fragment.",
    ),
  username: z.string().nullable(),
  password: z.string().nullable(),
  no_proxy_hosts: z.array(z.string()),
  enabled: z.boolean(),
});
const testSchema = schema.pick({ proxy_url: true });

type FormState = z.infer<typeof schema>;

const empty: FormState = {
  name: "",
  proxy_url: "",
  username: null,
  password: null,
  no_proxy_hosts: [],
  enabled: true,
};

export function ProxyDetailPage(props: Partial<DetailEditorProps> = {}) {
  const params = useParams();
  const id = props.id ?? params.id ?? "";
  return <ProxyDetail key={id} {...props} id={id} />;
}

function ProxyDetail({ id, embedded = false, onDone }: DetailEditorProps) {
  const isNew = id === "new";
  const returnTo = useReturnPath("/admin/network/proxies");
  const detail = useProxy(id);
  const { data, isLoading } = detail;
  const create = useCreateProxy();
  const update = useUpdateProxy(id);
  const testProxy = useTestProxy();
  const { t } = useI18n();
  const [state, setState] = useState<FormState>(empty);
  const [submitting, setSubmitting] = useState(false);
  const [validation, setValidation] = useState<z.ZodError | null>(null);
  const draft = useConfigurationDraft(submitting);
  const editor = useDetailDraft(detail, draft.dirty, submitting, (record) => {
    setState({
      name: record.name,
      proxy_url: record.proxy_url,
      username: null,
      password: null,
      no_proxy_hosts: record.no_proxy_hosts,
      enabled: record.enabled,
    });
    setValidation(null);
    testProxy.reset();
    draft.markSaved();
  });

  const patch = (partial: Partial<FormState>) => {
    draft.markDirty();
    setState((prev) => ({ ...prev, ...partial }));
    testProxy.reset();
  };

  const runTest = () => {
    const parsed = testSchema.safeParse(state);
    if (!parsed.success) {
      setValidation(parsed.error);
      return;
    }
    setValidation(null);
    const input: ProxyTestInput = {
      proxy_url: parsed.data.proxy_url,
    };
    if (!isNew) input.proxy_id = id;
    if (state.username !== null) input.username = state.username;
    if (state.password !== null) input.password = state.password;

    testProxy.mutate(input, {
      onSuccess: () => toast.success(t("Proxy test succeeded")),
      onError: (error) => {
        if (error instanceof ApiError && error.code === "proxy_test_invalid_configuration") {
          toast.error(t("The proxy settings are invalid."));
        } else if (error instanceof ApiError && error.code === "proxy_test_credentials_required") {
          toast.error(t("Re-enter credentials before testing a changed proxy endpoint."));
        } else if (error instanceof ApiError && error.code === "proxy_test_rate_limited") {
          toast.error(t("ip-api.com rate limit reached. Try again after the reset window."));
        } else if (error instanceof ApiError && error.code === "proxy_test_timeout") {
          toast.error(t("The proxy test timed out."));
        } else {
          toast.error(t("Proxy test failed. Verify the proxy endpoint and credentials."));
        }
      },
    });
  };

  const submit = async () => {
    if (editor.blocked) return;
    const parsed = schema.safeParse(state);
    if (!parsed.success) {
      setValidation(parsed.error);
      return;
    }
    setValidation(null);
    setSubmitting(true);
    try {
      if (isNew) {
        const input: ProxyCreateInput = {
          name: parsed.data.name,
          proxy_url: parsed.data.proxy_url,
          username: parsed.data.username,
          password: parsed.data.password,
          no_proxy_hosts: parsed.data.no_proxy_hosts,
          enabled: parsed.data.enabled,
        };
        await create.mutateAsync(input);
        toast.success(t("Proxy created"));
        draft.markSaved();
        if (embedded) onDone?.();
        else draft.navigate(returnTo, { replace: true });
      } else if (editor.baseline) {
        // On edit, omit blank credentials to keep current values.
        const input: ProxyInput = {
          name: parsed.data.name,
          proxy_url: parsed.data.proxy_url,
          no_proxy_hosts: parsed.data.no_proxy_hosts,
          enabled: parsed.data.enabled,
        };
        if (parsed.data.username !== null) input.username = parsed.data.username;
        if (parsed.data.password !== null) input.password = parsed.data.password;
        await update.mutateAsync({ input, ifMatch: editor.baseline.etag });
        draft.markSaved();
        await editor.refreshAfterSave();
        toast.success(t("Proxy updated"));
      }
    } catch (error) {
      if (!isNew && error instanceof ApiError && error.isConflict) {
        editor.showConflict();
      } else {
        toast.error(controlPlaneMutationErrorMessage(error, t("Save failed")));
      }
    } finally {
      setSubmitting(false);
    }
  };

  const fieldError = (path: string) => {
    const message = validation?.issues.find((issue) => issue.path.join(".") === path)?.message;
    return message ? t(message) : undefined;
  };

  return (
    <AdminDetailShell
      embedded={embedded}
      inDrawer={embedded}
      title={isNew ? t("New proxy") : state.name || t("Proxy")}
      backPath={returnTo}
      navigationGuard={draft.navigationGuard}
      isLoading={isLoading}
      error={editor.error}
      hasData={isNew || Boolean(editor.baseline)}
      detailCard={
        <>
          {!isNew && data ? (
            <Card>
              <CardHeader>
                <CardTitle>{data.data.name}</CardTitle>
                <CardDescription className="font-mono">{data.data.proxy_url}</CardDescription>
              </CardHeader>
              <CardContent>
                <dl className="grid grid-cols-1 gap-4">
                  <DetailField
                    label={t("Enabled")}
                    value={<StatusBadge value={data.data.enabled} />}
                  />
                  <DetailField
                    label={t("Credential configured")}
                    value={data.data.credential_configured ? t("yes") : t("no")}
                  />
                </dl>
              </CardContent>
            </Card>
          ) : null}
          {testProxy.data ? <ProxyTestResultCard result={testProxy.data} /> : null}
        </>
      }
      editCard={
        <Card>
          <CardHeader>
            <CardTitle>{isNew ? t("Create proxy") : t("Edit proxy")}</CardTitle>
            {!isNew && (
              <CardDescription>
                {t("Leave credential fields blank to keep current values.")}
              </CardDescription>
            )}
          </CardHeader>
          <CardContent>
            <form
              className="flex flex-col gap-4"
              onSubmit={(event) => {
                event.preventDefault();
                void submit();
              }}
            >
              {editor.conflict}
              <FieldGroup className="grid gap-5 xl:grid-cols-2" inert={editor.pending}>
                <Field data-invalid={Boolean(fieldError("name"))}>
                  <FieldLabel htmlFor="name">{t("Name")}</FieldLabel>
                  <Input
                    id="name"
                    value={state.name}
                    onChange={(event) => patch({ name: event.target.value })}
                    aria-invalid={Boolean(fieldError("name"))}
                  />
                  {fieldError("name") ? <FieldError>{fieldError("name")}</FieldError> : null}
                </Field>
                <Field data-invalid={Boolean(fieldError("proxy_url"))}>
                  <FieldLabel htmlFor="proxy_url">{t("Proxy URL")}</FieldLabel>
                  <Input
                    id="proxy_url"
                    value={state.proxy_url}
                    onChange={(event) => patch({ proxy_url: event.target.value })}
                    placeholder="https://proxy.example:1080"
                    aria-invalid={Boolean(fieldError("proxy_url"))}
                  />
                  {fieldError("proxy_url") ? (
                    <FieldError>{fieldError("proxy_url")}</FieldError>
                  ) : null}
                </Field>
                <Field>
                  <FieldLabel htmlFor="username">{t("Username")}</FieldLabel>
                  <Input
                    id="username"
                    value={state.username ?? ""}
                    onChange={(event) => patch({ username: event.target.value || null })}
                    autoComplete="off"
                  />
                </Field>
                <Field>
                  <FieldLabel htmlFor="password">{t("Password")}</FieldLabel>
                  <Input
                    id="password"
                    type="password"
                    value={state.password ?? ""}
                    onChange={(event) => patch({ password: event.target.value || null })}
                    autoComplete="new-password"
                  />
                </Field>
                <StringListField
                  label={t("No-proxy hosts")}
                  description={t("Hosts that bypass the proxy.")}
                  value={state.no_proxy_hosts}
                  onChange={(value) => patch({ no_proxy_hosts: value })}
                  placeholder="example.com, .internal"
                />
                <Field orientation="horizontal">
                  <FieldLabel htmlFor="proxy_enabled">{t("Enabled")}</FieldLabel>
                  <Switch
                    id="proxy_enabled"
                    checked={state.enabled}
                    onCheckedChange={(checked) => patch({ enabled: Boolean(checked) })}
                  />
                </Field>
              </FieldGroup>
              <Alert>
                <AlertTitle>{t("ip-api.com diagnostic")}</AlertTitle>
                <AlertDescription>
                  {t(
                    "The test sends a fixed IP lookup through this proxy. The free ip-api.com endpoint is HTTP-only and restricted to non-commercial use; treat the result as diagnostic information.",
                  )}
                </AlertDescription>
              </Alert>
              <div className="flex flex-wrap gap-2 self-start">
                <Button type="submit" disabled={editor.blocked || testProxy.isPending}>
                  {submitting ? <Spinner data-icon="inline-start" /> : null}
                  {isNew ? t("Create proxy") : t("Save proxy")}
                </Button>
                <Button
                  type="button"
                  variant="outline"
                  onClick={runTest}
                  disabled={editor.pending || testProxy.isPending}
                >
                  {testProxy.isPending ? <Spinner data-icon="inline-start" /> : null}
                  {t("Test proxy")}
                </Button>
              </div>
            </form>
          </CardContent>
        </Card>
      }
    />
  );
}

function ProxyTestResultCard({ result }: { result: ProxyTestResponse }) {
  const { t } = useI18n();
  const location =
    joinPresent([
      result.city,
      result.district,
      result.region_name,
      result.country_code
        ? `${result.country ?? ""} (${result.country_code})`.trim()
        : result.country,
    ]) || "—";
  const coordinates =
    result.latitude !== null && result.longitude !== null
      ? `${result.latitude}, ${result.longitude}`
      : "—";
  const timezone =
    joinPresent([result.timezone, formatUtcOffset(result.utc_offset_seconds)]) || "—";
  const autonomousSystem =
    joinPresent([result.autonomous_system, result.autonomous_system_name]) || "—";
  const providerQuota =
    result.rate_limit_remaining === null
      ? "—"
      : result.rate_limit_reset_seconds === null
        ? String(result.rate_limit_remaining)
        : t("{remaining} remaining; reset in {seconds}s", {
            remaining: result.rate_limit_remaining,
            seconds: result.rate_limit_reset_seconds,
          });

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("Proxy test result")}</CardTitle>
        <CardDescription>
          {t("Observed through ip-api.com in {duration}.", {
            duration: formatDurationMs(result.latency_ms),
          })}
        </CardDescription>
      </CardHeader>
      <CardContent>
        <dl className="grid grid-cols-1 gap-4 sm:grid-cols-2 xl:grid-cols-3">
          <DetailField label={t("IP address")} value={result.ip} mono />
          <DetailField label={t("Location")} value={location} />
          <DetailField label={t("Coordinates")} value={coordinates} mono />
          <DetailField label={t("Timezone")} value={timezone} />
          <DetailField label={t("ISP")} value={result.isp ?? "—"} />
          <DetailField label={t("Organization")} value={result.organization ?? "—"} />
          <DetailField label={t("Autonomous system")} value={autonomousSystem} />
          <DetailField label={t("Mobile network")} value={formatBoolean(result.mobile)} />
          <DetailField label={t("Proxy detected")} value={formatBoolean(result.proxy)} />
          <DetailField label={t("Hosting network")} value={formatBoolean(result.hosting)} />
          <DetailField label={t("Provider quota")} value={providerQuota} />
        </dl>
      </CardContent>
    </Card>
  );
}

function joinPresent(values: Array<string | null>): string {
  return values.filter((value): value is string => Boolean(value)).join(", ");
}

function formatUtcOffset(seconds: number | null): string | null {
  if (seconds === null) return null;
  const sign = seconds < 0 ? "-" : "+";
  const absolute = Math.abs(seconds);
  const hours = Math.floor(absolute / 3_600);
  const minutes = Math.floor((absolute % 3_600) / 60);
  return `UTC${sign}${String(hours).padStart(2, "0")}:${String(minutes).padStart(2, "0")}`;
}

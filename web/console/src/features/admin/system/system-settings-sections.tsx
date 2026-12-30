import { TransportField } from "@/features/admin/providers/transport-field";
import { type Control, type UseFormReturn } from "react-hook-form";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import { StringListField } from "@/components/shared/string-list-field";
import { SessionAffinityCard } from "@/features/admin/system/session-affinity-card";
import { useI18n } from "@/app/i18n";
import type { ScheduledTestingMode } from "@/api/types";
import { useFormState, useWatch, get } from "react-hook-form";
import { settingsLabels } from "./settings-labels";
import type { SettingsSection } from "./settings-sections";
import type { SystemSettingsValues } from "./system-settings-schema";

export function SettingsChanges({ control }: { control: Control<SystemSettingsValues> }) {
  const { t } = useI18n();
  const values = useWatch({ control });
  const { defaultValues: original } = useFormState({ control });
  const changes = Object.entries(settingsLabels).flatMap(([field, label]) => {
    const before: unknown = get(original, field),
      after: unknown = get(values, field);
    return JSON.stringify(before) === JSON.stringify(after) ? [] : [{ label, before, after }];
  });
  if (!changes.length) return null;
  const display = (value: unknown) =>
    typeof value === "boolean" ? t(value ? "Yes" : "No") : String(value);
  return (
    <aside
      aria-label={t("Pending settings changes")}
      className="min-w-0 border-t bg-muted/25 px-3 py-3 lg:border-t-0 lg:border-l"
    >
      <h2 className="text-sm font-semibold">{t("Pending settings changes")}</h2>
      <ul className="mt-2 grid divide-y text-xs">
        {changes.map(({ label, before, after }) => (
          <li key={label} className="grid gap-1 py-2">
            <span>{t(label)}</span>
            {["number", "boolean"].includes(typeof before) && typeof after === typeof before ? (
              <span>
                <del className="text-muted-foreground">{display(before)}</del> →{" "}
                <strong>
                  {typeof after === "number" && !Number.isFinite(after) ? "—" : display(after)}
                </strong>
              </span>
            ) : (
              <span className="text-muted-foreground">{t("Modified")}</span>
            )}
          </li>
        ))}
      </ul>
      <p className="mt-2 text-xs text-muted-foreground">
        {t("Changes apply to new requests once published.")}
      </p>
    </aside>
  );
}

interface SystemSettingsFormSectionsProps {
  section: SettingsSection;
  form: UseFormReturn<SystemSettingsValues>;
  fieldsLocked: boolean;
  errorMessage: (message: string | undefined) => string | undefined;
}

export function SystemSettingsFormSections({
  section,
  form,
  fieldsLocked,
  errorMessage,
}: SystemSettingsFormSectionsProps) {
  const { t } = useI18n();
  return (
    <>
      {section === "general" ? (
        <Card variant="section">
          <CardContent>
            <FieldGroup>
              <StringListField
                id="api_hosts"
                label={t(settingsLabels["api_hosts"])}
                value={form.watch("api_hosts")}
                onChange={(value) =>
                  form.setValue("api_hosts", value, {
                    shouldDirty: true,
                    shouldValidate: true,
                  })
                }
                placeholder="https://api.example.com/v1"
                description={t(
                  "One HTTP(S) base URL per line. Paths are allowed; credentials, query strings, and fragments are not.",
                )}
                error={errorMessage(form.formState.errors.api_hosts?.message)}
              />
            </FieldGroup>
          </CardContent>
        </Card>
      ) : null}

      {section === "upstream" ? (
        <Card variant="section">
          <CardHeader>
            <CardDescription>
              {t("Access timeouts override these defaults. Set each timeout in whole seconds.")}
            </CardDescription>
          </CardHeader>
          <CardContent>
            <FieldGroup>
              <TransportField
                label={t(settingsLabels["upstream.default_transport"])}
                description={t(
                  "Anonymous channels and credentials set to System default use this transport.",
                )}
                disabled={fieldsLocked}
                value={form.watch("upstream.default_transport")}
                onChange={(value) =>
                  form.setValue("upstream.default_transport", value, { shouldDirty: true })
                }
              />
              <Field
                data-invalid={Boolean(form.formState.errors.upstream?.connect_timeout_seconds)}
              >
                <FieldLabel htmlFor="connect_timeout_seconds">
                  {t(settingsLabels["upstream.connect_timeout_seconds"])}
                </FieldLabel>
                <Input
                  id="connect_timeout_seconds"
                  type="number"
                  min={1}
                  aria-invalid={Boolean(form.formState.errors.upstream?.connect_timeout_seconds)}
                  {...form.register("upstream.connect_timeout_seconds", { valueAsNumber: true })}
                />
                {form.formState.errors.upstream?.connect_timeout_seconds ? (
                  <FieldError>
                    {errorMessage(form.formState.errors.upstream.connect_timeout_seconds.message)}
                  </FieldError>
                ) : null}
              </Field>
              <Field
                data-invalid={Boolean(
                  form.formState.errors.upstream?.response_header_timeout_seconds,
                )}
              >
                <FieldLabel htmlFor="response_header_timeout_seconds">
                  {t(settingsLabels["upstream.response_header_timeout_seconds"])}
                </FieldLabel>
                <Input
                  id="response_header_timeout_seconds"
                  type="number"
                  min={1}
                  aria-invalid={Boolean(
                    form.formState.errors.upstream?.response_header_timeout_seconds,
                  )}
                  {...form.register("upstream.response_header_timeout_seconds", {
                    valueAsNumber: true,
                  })}
                />
                {form.formState.errors.upstream?.response_header_timeout_seconds ? (
                  <FieldError>
                    {errorMessage(
                      form.formState.errors.upstream.response_header_timeout_seconds.message,
                    )}
                  </FieldError>
                ) : null}
              </Field>
              <Field
                data-invalid={Boolean(
                  form.formState.errors.upstream?.images_response_header_timeout_seconds,
                )}
              >
                <FieldLabel htmlFor="images_response_header_timeout_seconds">
                  {t(settingsLabels["upstream.images_response_header_timeout_seconds"])}
                </FieldLabel>
                <Input
                  id="images_response_header_timeout_seconds"
                  type="number"
                  min={1}
                  aria-invalid={Boolean(
                    form.formState.errors.upstream?.images_response_header_timeout_seconds,
                  )}
                  {...form.register("upstream.images_response_header_timeout_seconds", {
                    valueAsNumber: true,
                  })}
                />
                {form.formState.errors.upstream?.images_response_header_timeout_seconds ? (
                  <FieldError>
                    {errorMessage(
                      form.formState.errors.upstream.images_response_header_timeout_seconds.message,
                    )}
                  </FieldError>
                ) : null}
              </Field>
              <Field
                data-invalid={Boolean(
                  form.formState.errors.upstream
                    ?.standalone_web_search_response_header_timeout_seconds,
                )}
              >
                <FieldLabel htmlFor="standalone_web_search_response_header_timeout_seconds">
                  {t(
                    settingsLabels[
                      "upstream.standalone_web_search_response_header_timeout_seconds"
                    ],
                  )}
                </FieldLabel>
                <Input
                  id="standalone_web_search_response_header_timeout_seconds"
                  type="number"
                  min={1}
                  aria-invalid={Boolean(
                    form.formState.errors.upstream
                      ?.standalone_web_search_response_header_timeout_seconds,
                  )}
                  {...form.register(
                    "upstream.standalone_web_search_response_header_timeout_seconds",
                    { valueAsNumber: true },
                  )}
                />
                {form.formState.errors.upstream
                  ?.standalone_web_search_response_header_timeout_seconds ? (
                  <FieldError>
                    {errorMessage(
                      form.formState.errors.upstream
                        .standalone_web_search_response_header_timeout_seconds.message,
                    )}
                  </FieldError>
                ) : null}
              </Field>
              <Field
                data-invalid={Boolean(form.formState.errors.upstream?.stream_idle_timeout_seconds)}
              >
                <FieldLabel htmlFor="stream_idle_timeout_seconds">
                  {t(settingsLabels["upstream.stream_idle_timeout_seconds"])}
                </FieldLabel>
                <Input
                  id="stream_idle_timeout_seconds"
                  type="number"
                  min={1}
                  aria-invalid={Boolean(
                    form.formState.errors.upstream?.stream_idle_timeout_seconds,
                  )}
                  {...form.register("upstream.stream_idle_timeout_seconds", {
                    valueAsNumber: true,
                  })}
                />
                {form.formState.errors.upstream?.stream_idle_timeout_seconds ? (
                  <FieldError>
                    {errorMessage(
                      form.formState.errors.upstream.stream_idle_timeout_seconds.message,
                    )}
                  </FieldError>
                ) : null}
              </Field>
            </FieldGroup>
          </CardContent>
        </Card>
      ) : null}

      {section === "reliability" ? (
        <Card variant="section">
          <CardHeader>
            <CardTitle>{t("Request failover")}</CardTitle>
            <CardDescription>
              {t(
                "Automatically retry replayable requests on another candidate when upstream dispatch fails or returns a retryable status.",
              )}
            </CardDescription>
          </CardHeader>
          <CardContent>
            <FieldGroup>
              <Field orientation="horizontal">
                <FieldContent>
                  <FieldLabel htmlFor="request_retry_enabled">
                    {t(settingsLabels["request_retry.enabled"])}
                  </FieldLabel>
                  <FieldDescription>
                    {t("Skips already-failed capabilities and network paths when retrying.")}
                  </FieldDescription>
                </FieldContent>
                <Switch
                  id="request_retry_enabled"
                  disabled={fieldsLocked}
                  checked={form.watch("request_retry.enabled")}
                  onCheckedChange={(checked) =>
                    form.setValue("request_retry.enabled", Boolean(checked), {
                      shouldDirty: true,
                      shouldValidate: true,
                    })
                  }
                />
              </Field>
              <Field data-invalid={Boolean(form.formState.errors.request_retry?.max_retries)}>
                <FieldLabel htmlFor="request_retry_max_retries">
                  {t(settingsLabels["request_retry.max_retries"])}
                </FieldLabel>
                <Input
                  id="request_retry_max_retries"
                  type="number"
                  min={1}
                  aria-invalid={Boolean(form.formState.errors.request_retry?.max_retries)}
                  {...form.register("request_retry.max_retries", {
                    valueAsNumber: true,
                  })}
                />
                <FieldDescription>
                  {t(
                    "Does not include the initial request. A value of 1 allows one automatic failover.",
                  )}
                </FieldDescription>
                {form.formState.errors.request_retry?.max_retries ? (
                  <FieldError>
                    {errorMessage(form.formState.errors.request_retry.max_retries.message)}
                  </FieldError>
                ) : null}
              </Field>
              <Field
                data-invalid={Boolean(form.formState.errors.request_retry?.retryable_status_codes)}
              >
                <FieldLabel htmlFor="request_retry_status_codes">
                  {t(settingsLabels["request_retry.retryable_status_codes"])}
                </FieldLabel>
                <Input
                  id="request_retry_status_codes"
                  placeholder="429, 502, 503, 504"
                  aria-invalid={Boolean(
                    form.formState.errors.request_retry?.retryable_status_codes,
                  )}
                  {...form.register("request_retry.retryable_status_codes")}
                />
                <FieldDescription>
                  {t(
                    "Comma-separated 4xx/5xx status codes. Leave blank to retry unsent requests only.",
                  )}
                </FieldDescription>
                {form.formState.errors.request_retry?.retryable_status_codes ? (
                  <FieldError>
                    {errorMessage(
                      form.formState.errors.request_retry.retryable_status_codes.message,
                    )}
                  </FieldError>
                ) : null}
              </Field>
            </FieldGroup>
          </CardContent>
        </Card>
      ) : null}

      {section === "reliability" ? (
        <Card variant="section">
          <CardHeader>
            <CardTitle>{t("Passive health")}</CardTitle>
            <CardDescription>
              {t(
                "Network paths and model executions count consecutive failures separately. At the threshold, routing pauses for that scope. After cooldown, one incoming request can test it. Response headers prove reachability, but execution requires a complete successful response.",
              )}
            </CardDescription>
          </CardHeader>
          <CardContent>
            <FieldGroup>
              <Field
                data-invalid={Boolean(
                  form.formState.errors.passive_health?.connection_failure_threshold,
                )}
              >
                <FieldLabel htmlFor="connection_failure_threshold">
                  {t(settingsLabels["passive_health.connection_failure_threshold"])}
                </FieldLabel>
                <Input
                  id="connection_failure_threshold"
                  type="number"
                  min={1}
                  aria-invalid={Boolean(
                    form.formState.errors.passive_health?.connection_failure_threshold,
                  )}
                  {...form.register("passive_health.connection_failure_threshold", {
                    valueAsNumber: true,
                  })}
                />
                {form.formState.errors.passive_health?.connection_failure_threshold ? (
                  <FieldError>
                    {errorMessage(
                      form.formState.errors.passive_health.connection_failure_threshold.message,
                    )}
                  </FieldError>
                ) : null}
              </Field>
              <Field data-invalid={Boolean(form.formState.errors.passive_health?.cooldown_seconds)}>
                <FieldLabel htmlFor="cooldown_seconds">
                  {t(settingsLabels["passive_health.cooldown_seconds"])}
                </FieldLabel>
                <Input
                  id="cooldown_seconds"
                  type="number"
                  min={1}
                  aria-invalid={Boolean(form.formState.errors.passive_health?.cooldown_seconds)}
                  {...form.register("passive_health.cooldown_seconds", {
                    valueAsNumber: true,
                  })}
                />
                {form.formState.errors.passive_health?.cooldown_seconds ? (
                  <FieldError>
                    {errorMessage(form.formState.errors.passive_health.cooldown_seconds.message)}
                  </FieldError>
                ) : null}
              </Field>
            </FieldGroup>
          </CardContent>
        </Card>
      ) : null}

      {section === "reliability" ? (
        <Card variant="section">
          <CardHeader>
            <CardTitle>{t("Automatic capability disable")}</CardTitle>
          </CardHeader>
          <CardContent>
            <FieldGroup>
              <Field orientation="horizontal">
                <FieldContent>
                  <FieldLabel htmlFor="automatic_disable_enabled">
                    {t(settingsLabels["automatic_disable.enabled"])}
                  </FieldLabel>
                  <FieldDescription>
                    {t(
                      "Automatically disable a capability on repeated matching errors (excludes auth, rate-limit, and quota errors).",
                    )}
                  </FieldDescription>
                </FieldContent>
                <Switch
                  id="automatic_disable_enabled"
                  disabled={fieldsLocked}
                  checked={form.watch("automatic_disable.enabled")}
                  onCheckedChange={(checked) =>
                    form.setValue("automatic_disable.enabled", Boolean(checked), {
                      shouldDirty: true,
                      shouldValidate: true,
                    })
                  }
                />
              </Field>
              <Field
                data-invalid={Boolean(form.formState.errors.automatic_disable?.error_status_codes)}
              >
                <FieldLabel htmlFor="automatic_disable_error_status_codes">
                  {t(settingsLabels["automatic_disable.error_status_codes"])}
                </FieldLabel>
                <Input
                  id="automatic_disable_error_status_codes"
                  aria-invalid={Boolean(
                    form.formState.errors.automatic_disable?.error_status_codes,
                  )}
                  {...form.register("automatic_disable.error_status_codes")}
                />
                <FieldDescription>
                  {t(
                    "Separate codes with commas. Only scheduled tests report 3xx. With both system and capability switches on, one matching 5xx can disable the entire capability until recovery. Prefer passive health for transient errors.",
                  )}
                </FieldDescription>
                {form.formState.errors.automatic_disable?.error_status_codes ? (
                  <FieldError>
                    {errorMessage(
                      form.formState.errors.automatic_disable.error_status_codes.message,
                    )}
                  </FieldError>
                ) : null}
              </Field>
              <StringListField
                id="automatic_disable_error_message_keywords"
                variant="tokens"
                label={t(settingsLabels["automatic_disable.error_message_keywords"])}
                value={form.watch("automatic_disable.error_message_keywords")}
                onChange={(value) =>
                  form.setValue("automatic_disable.error_message_keywords", value, {
                    shouldDirty: true,
                    shouldValidate: true,
                  })
                }
                placeholder={t("Enter an error keyword")}
                description={t(
                  "For fully parsed errors with error.param absent or null, use error.code if it is a nonempty string. Otherwise use error.type. Match substrings case-insensitively in identifiers of 1–100 ASCII letters, digits, underscores, dots or hyphens. A dot or hyphen cannot come first. Free text and partial samples are ignored.",
                )}
                error={errorMessage(
                  form.formState.errors.automatic_disable?.error_message_keywords?.message,
                )}
              />
            </FieldGroup>
          </CardContent>
        </Card>
      ) : null}

      {section === "testing" ? (
        <Card variant="section">
          <CardHeader>
            <CardDescription>
              {t(
                "Scheduled tests call each capability’s test model using the system administrator key.",
              )}
            </CardDescription>
          </CardHeader>
          <CardContent>
            <FieldGroup>
              <Field data-disabled={fieldsLocked}>
                <FieldLabel htmlFor="scheduled_testing_mode">
                  {t(settingsLabels["scheduled_testing.mode"])}
                </FieldLabel>
                <Select
                  disabled={fieldsLocked}
                  value={form.watch("scheduled_testing.mode")}
                  onValueChange={(value) =>
                    form.setValue("scheduled_testing.mode", value as ScheduledTestingMode, {
                      shouldDirty: true,
                      shouldValidate: true,
                    })
                  }
                >
                  <SelectTrigger
                    id="scheduled_testing_mode"
                    aria-describedby="scheduled_testing_help"
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectGroup>
                      <SelectItem value="off">{t("Off")}</SelectItem>
                      <SelectItem value="global">{t("Global")}</SelectItem>
                      <SelectItem value="failure_only">{t("Failures only")}</SelectItem>
                    </SelectGroup>
                  </SelectContent>
                </Select>
                <FieldDescription id="scheduled_testing_help">
                  {t(
                    "Off stops new scheduled tests. Global tests all eligible capabilities. Failures only targets automatically disabled capabilities. Both enabled modes can incur upstream charges.",
                  )}
                </FieldDescription>
              </Field>
              <Field
                data-invalid={Boolean(form.formState.errors.scheduled_testing?.interval_minutes)}
              >
                <FieldLabel htmlFor="scheduled_testing_interval_minutes">
                  {t(settingsLabels["scheduled_testing.interval_minutes"])}
                </FieldLabel>
                <Input
                  id="scheduled_testing_interval_minutes"
                  type="number"
                  min={1}
                  aria-invalid={Boolean(form.formState.errors.scheduled_testing?.interval_minutes)}
                  {...form.register("scheduled_testing.interval_minutes", {
                    valueAsNumber: true,
                  })}
                />
                {form.formState.errors.scheduled_testing?.interval_minutes ? (
                  <FieldError>
                    {errorMessage(form.formState.errors.scheduled_testing.interval_minutes.message)}
                  </FieldError>
                ) : null}
              </Field>
              <Field data-invalid={Boolean(form.formState.errors.scheduled_testing?.prompt)}>
                <FieldLabel htmlFor="scheduled_testing_prompt">
                  {t(settingsLabels["scheduled_testing.prompt"])}
                </FieldLabel>
                <Textarea
                  id="scheduled_testing_prompt"
                  rows={3}
                  aria-invalid={Boolean(form.formState.errors.scheduled_testing?.prompt)}
                  {...form.register("scheduled_testing.prompt")}
                />
                {form.formState.errors.scheduled_testing?.prompt ? (
                  <FieldError>
                    {errorMessage(form.formState.errors.scheduled_testing.prompt.message)}
                  </FieldError>
                ) : null}
              </Field>
              <Field orientation="horizontal">
                <FieldContent>
                  <FieldLabel htmlFor="scheduled_testing_auto_recover">
                    {t(settingsLabels["scheduled_testing.auto_recover"])}
                  </FieldLabel>
                  <FieldDescription>
                    {t(
                      "A successful scheduled test can clear the current automatic disable, not resource cooldowns. If testing is unavailable, recover the capability manually.",
                    )}
                  </FieldDescription>
                </FieldContent>
                <Switch
                  id="scheduled_testing_auto_recover"
                  disabled={fieldsLocked}
                  checked={form.watch("scheduled_testing.auto_recover")}
                  onCheckedChange={(checked) =>
                    form.setValue("scheduled_testing.auto_recover", Boolean(checked), {
                      shouldDirty: true,
                      shouldValidate: true,
                    })
                  }
                />
              </Field>
            </FieldGroup>
          </CardContent>
        </Card>
      ) : null}

      {section === "websocket" ? (
        <div>
          <Card variant="section">
            <CardHeader>
              <CardDescription>
                {t(
                  "WebSocket forwarding is enabled per channel via the responses-ws capability. Pool settings apply process-wide.",
                )}
              </CardDescription>
            </CardHeader>
            <CardContent>
              <FieldGroup>
                <div className="grid gap-4 md:grid-cols-3">
                  <Field
                    data-invalid={Boolean(form.formState.errors.websocket?.max_idle_connections)}
                  >
                    <FieldLabel htmlFor="websocket_max_idle_connections">
                      {t(settingsLabels["websocket.max_idle_connections"])}
                    </FieldLabel>
                    <Input
                      id="websocket_max_idle_connections"
                      type="number"
                      min={0}
                      max={4096}
                      aria-invalid={Boolean(form.formState.errors.websocket?.max_idle_connections)}
                      {...form.register("websocket.max_idle_connections", {
                        valueAsNumber: true,
                      })}
                    />
                    <FieldDescription>
                      {t("Set to zero to disable upstream connection reuse.")}
                    </FieldDescription>
                    {form.formState.errors.websocket?.max_idle_connections ? (
                      <FieldError>
                        {errorMessage(form.formState.errors.websocket.max_idle_connections.message)}
                      </FieldError>
                    ) : null}
                  </Field>

                  <Field
                    data-invalid={Boolean(form.formState.errors.websocket?.idle_timeout_seconds)}
                  >
                    <FieldLabel htmlFor="websocket_idle_timeout_seconds">
                      {t(settingsLabels["websocket.idle_timeout_seconds"])}
                    </FieldLabel>
                    <Input
                      id="websocket_idle_timeout_seconds"
                      type="number"
                      min={1}
                      max={3600}
                      aria-invalid={Boolean(form.formState.errors.websocket?.idle_timeout_seconds)}
                      {...form.register("websocket.idle_timeout_seconds", {
                        valueAsNumber: true,
                      })}
                    />
                    {form.formState.errors.websocket?.idle_timeout_seconds ? (
                      <FieldError>
                        {errorMessage(form.formState.errors.websocket.idle_timeout_seconds.message)}
                      </FieldError>
                    ) : null}
                  </Field>

                  <Field
                    data-invalid={Boolean(
                      form.formState.errors.websocket?.max_connection_age_seconds,
                    )}
                  >
                    <FieldLabel htmlFor="websocket_max_connection_age_seconds">
                      {t(settingsLabels["websocket.max_connection_age_seconds"])}
                    </FieldLabel>
                    <Input
                      id="websocket_max_connection_age_seconds"
                      type="number"
                      min={1}
                      max={3600}
                      aria-invalid={Boolean(
                        form.formState.errors.websocket?.max_connection_age_seconds,
                      )}
                      {...form.register("websocket.max_connection_age_seconds", {
                        valueAsNumber: true,
                      })}
                    />
                    {form.formState.errors.websocket?.max_connection_age_seconds ? (
                      <FieldError>
                        {errorMessage(
                          form.formState.errors.websocket.max_connection_age_seconds.message,
                        )}
                      </FieldError>
                    ) : null}
                  </Field>
                </div>
              </FieldGroup>
            </CardContent>
          </Card>
        </div>
      ) : null}

      {section === "request-limits" ? (
        <Card variant="section">
          <CardHeader>
            <CardDescription>
              {t(
                "Limits apply to incoming proxy requests and take effect immediately after saving.",
              )}
            </CardDescription>
          </CardHeader>
          <CardContent>
            <FieldGroup>
              <div className="grid gap-4 md:grid-cols-2">
                <Field
                  data-invalid={Boolean(form.formState.errors.request_limits?.proxy_body_bytes)}
                >
                  <FieldLabel htmlFor="request_limits_proxy_body_bytes">
                    {t(settingsLabels["request_limits.proxy_body_bytes"])}
                  </FieldLabel>
                  <Input
                    id="request_limits_proxy_body_bytes"
                    type="number"
                    min={1}
                    max={1_073_741_824}
                    aria-invalid={Boolean(form.formState.errors.request_limits?.proxy_body_bytes)}
                    {...form.register("request_limits.proxy_body_bytes", {
                      valueAsNumber: true,
                    })}
                  />
                  <FieldDescription>
                    {t(
                      "Range: 1 B – 1 GiB (1,073,741,824 bytes). Default: 128 MiB (134,217,728). Applies to both compressed and decompressed sizes for Responses zstd requests.",
                    )}
                  </FieldDescription>
                  {form.formState.errors.request_limits?.proxy_body_bytes ? (
                    <FieldError>
                      {errorMessage(form.formState.errors.request_limits.proxy_body_bytes.message)}
                    </FieldError>
                  ) : null}
                </Field>

                <Field
                  data-invalid={Boolean(
                    form.formState.errors.request_limits?.websocket_message_bytes,
                  )}
                >
                  <FieldLabel htmlFor="request_limits_websocket_message_bytes">
                    {t(settingsLabels["request_limits.websocket_message_bytes"])}
                  </FieldLabel>
                  <Input
                    id="request_limits_websocket_message_bytes"
                    type="number"
                    min={1}
                    max={1_073_741_824}
                    aria-invalid={Boolean(
                      form.formState.errors.request_limits?.websocket_message_bytes,
                    )}
                    {...form.register("request_limits.websocket_message_bytes", {
                      valueAsNumber: true,
                    })}
                  />
                  <FieldDescription>
                    {t(
                      "Range: 1 B – 1 GiB (1,073,741,824 bytes). Default: 16 MiB (16,777,216). Applies to newly established WebSocket connections only.",
                    )}
                  </FieldDescription>
                  {form.formState.errors.request_limits?.websocket_message_bytes ? (
                    <FieldError>
                      {errorMessage(
                        form.formState.errors.request_limits.websocket_message_bytes.message,
                      )}
                    </FieldError>
                  ) : null}
                </Field>

                <Field
                  data-invalid={Boolean(
                    form.formState.errors.request_limits?.image_edit_body_bytes,
                  )}
                >
                  <FieldLabel htmlFor="request_limits_image_edit_body_bytes">
                    {t(settingsLabels["request_limits.image_edit_body_bytes"])}
                  </FieldLabel>
                  <Input
                    id="request_limits_image_edit_body_bytes"
                    type="number"
                    min={1}
                    max={1_073_741_824}
                    aria-invalid={Boolean(
                      form.formState.errors.request_limits?.image_edit_body_bytes,
                    )}
                    {...form.register("request_limits.image_edit_body_bytes", {
                      valueAsNumber: true,
                    })}
                  />
                  <FieldDescription>
                    {t("Range: 1 B – 1 GiB (1,073,741,824 bytes). Default: 128 MiB (134,217,728).")}
                  </FieldDescription>
                  {form.formState.errors.request_limits?.image_edit_body_bytes ? (
                    <FieldError>
                      {errorMessage(
                        form.formState.errors.request_limits.image_edit_body_bytes.message,
                      )}
                    </FieldError>
                  ) : null}
                </Field>

                <Field
                  data-invalid={Boolean(
                    form.formState.errors.request_limits?.image_edit_file_bytes,
                  )}
                >
                  <FieldLabel htmlFor="request_limits_image_edit_file_bytes">
                    {t(settingsLabels["request_limits.image_edit_file_bytes"])}
                  </FieldLabel>
                  <Input
                    id="request_limits_image_edit_file_bytes"
                    type="number"
                    min={1}
                    max={1_073_741_824}
                    aria-invalid={Boolean(
                      form.formState.errors.request_limits?.image_edit_file_bytes,
                    )}
                    {...form.register("request_limits.image_edit_file_bytes", {
                      valueAsNumber: true,
                    })}
                  />
                  <FieldDescription>
                    {t("Range: 1 B – 1 GiB (1,073,741,824 bytes). Default: 128 MiB (134,217,728).")}
                  </FieldDescription>
                  {form.formState.errors.request_limits?.image_edit_file_bytes ? (
                    <FieldError>
                      {errorMessage(
                        form.formState.errors.request_limits.image_edit_file_bytes.message,
                      )}
                    </FieldError>
                  ) : null}
                </Field>
              </div>
            </FieldGroup>
          </CardContent>
        </Card>
      ) : null}

      {section === "affinity" ? (
        <div>
          <SessionAffinityCard
            value={form.watch("session_affinity")}
            disabled={fieldsLocked}
            onChange={(session_affinity) =>
              form.setValue("session_affinity", session_affinity, {
                shouldDirty: true,
                shouldValidate: true,
              })
            }
            errors={{
              maxEntries: errorMessage(
                form.formState.errors.session_affinity?.max_entries?.message,
              ),
              defaultTtl: errorMessage(
                form.formState.errors.session_affinity?.default_ttl_seconds?.message,
              ),
              rules: errorMessage(form.formState.errors.session_affinity?.rules?.message),
            }}
          />
        </div>
      ) : null}

      {section === "diagnostics" ? (
        <Card variant="section">
          <CardHeader>
            <CardDescription>
              {t(
                "Only administrators can view diagnostics. Both capture options exclude Authorization and save all other client request headers unredacted. Configure [diagnostics].directory on the gateway host to save captures.",
              )}
            </CardDescription>
          </CardHeader>
          <CardContent>
            <FieldGroup>
              <Field orientation="horizontal">
                <FieldContent>
                  <FieldLabel htmlFor="diagnostics_capture_anomalies">
                    {t(settingsLabels["diagnostics.capture_anomalies"])}
                  </FieldLabel>
                  <FieldDescription id="diagnostics_anomalies_help">
                    {t(
                      "Anomaly capture can save unredacted request and response bodies even if raw upstream response capture is off. Triggers include HTTP errors, stream errors, and missing or clamped usage.",
                    )}
                  </FieldDescription>
                </FieldContent>
                <Switch
                  id="diagnostics_capture_anomalies"
                  aria-describedby="diagnostics_anomalies_help"
                  disabled={fieldsLocked}
                  checked={form.watch("diagnostics.capture_anomalies")}
                  onCheckedChange={(checked) =>
                    form.setValue("diagnostics.capture_anomalies", Boolean(checked), {
                      shouldDirty: true,
                      shouldValidate: true,
                    })
                  }
                />
              </Field>

              <Field orientation="horizontal">
                <FieldContent>
                  <FieldLabel htmlFor="diagnostics_capture_upstream_response">
                    {t(settingsLabels["diagnostics.capture_upstream_response"])}
                  </FieldLabel>
                  <FieldDescription id="diagnostics_upstream_help">
                    {t(
                      "Save unredacted JSON requests, upstream response headers and bodies for completed requests. Turn off both capture options to avoid saving raw bodies.",
                    )}
                  </FieldDescription>
                </FieldContent>
                <Switch
                  id="diagnostics_capture_upstream_response"
                  aria-describedby="diagnostics_upstream_help"
                  disabled={fieldsLocked}
                  checked={form.watch("diagnostics.capture_upstream_response")}
                  onCheckedChange={(checked) =>
                    form.setValue("diagnostics.capture_upstream_response", Boolean(checked), {
                      shouldDirty: true,
                      shouldValidate: true,
                    })
                  }
                />
              </Field>

              <Field orientation="horizontal">
                <FieldContent>
                  <FieldLabel htmlFor="diagnostics_skip_image_operations">
                    {t(settingsLabels["diagnostics.skip_image_operations"])}
                  </FieldLabel>
                  <FieldDescription>
                    {t("Skip diagnostic capture for image generation and image editing.")}
                  </FieldDescription>
                </FieldContent>
                <Switch
                  id="diagnostics_skip_image_operations"
                  disabled={fieldsLocked}
                  checked={form.watch("diagnostics.skip_image_operations")}
                  onCheckedChange={(checked) =>
                    form.setValue("diagnostics.skip_image_operations", Boolean(checked), {
                      shouldDirty: true,
                      shouldValidate: true,
                    })
                  }
                />
              </Field>

              <div className="grid gap-4 md:grid-cols-2">
                <Field
                  data-invalid={Boolean(form.formState.errors.diagnostics?.max_response_body_bytes)}
                >
                  <FieldLabel htmlFor="diagnostics_max_response_body_bytes">
                    {t(settingsLabels["diagnostics.max_response_body_bytes"])}
                  </FieldLabel>
                  <Input
                    id="diagnostics_max_response_body_bytes"
                    type="number"
                    min={1}
                    max={67_108_864}
                    aria-invalid={Boolean(
                      form.formState.errors.diagnostics?.max_response_body_bytes,
                    )}
                    {...form.register("diagnostics.max_response_body_bytes", {
                      valueAsNumber: true,
                    })}
                  />
                  <FieldDescription>
                    {t(
                      "Applies to each JSON request and response separately. Range: 1 B to 64 MiB. Default: 4 MiB.",
                    )}
                  </FieldDescription>
                  {form.formState.errors.diagnostics?.max_response_body_bytes ? (
                    <FieldError>
                      {errorMessage(
                        form.formState.errors.diagnostics.max_response_body_bytes.message,
                      )}
                    </FieldError>
                  ) : null}
                </Field>

                <Field data-invalid={Boolean(form.formState.errors.diagnostics?.stream_tail_bytes)}>
                  <FieldLabel htmlFor="diagnostics_stream_tail_bytes">
                    {t(settingsLabels["diagnostics.stream_tail_bytes"])}
                  </FieldLabel>
                  <Input
                    id="diagnostics_stream_tail_bytes"
                    type="number"
                    min={1}
                    max={4_194_304}
                    aria-invalid={Boolean(form.formState.errors.diagnostics?.stream_tail_bytes)}
                    {...form.register("diagnostics.stream_tail_bytes", {
                      valueAsNumber: true,
                    })}
                  />
                  <FieldDescription>
                    {t("Range: 1 B – 4 MiB (4,194,304 bytes). Default: 64 KiB (65,536).")}
                  </FieldDescription>
                  {form.formState.errors.diagnostics?.stream_tail_bytes ? (
                    <FieldError>
                      {errorMessage(form.formState.errors.diagnostics.stream_tail_bytes.message)}
                    </FieldError>
                  ) : null}
                </Field>

                <Field data-invalid={Boolean(form.formState.errors.diagnostics?.retention_days)}>
                  <FieldLabel htmlFor="diagnostics_retention_days">
                    {t(settingsLabels["diagnostics.retention_days"])}
                  </FieldLabel>
                  <Input
                    id="diagnostics_retention_days"
                    type="number"
                    min={1}
                    max={3_650}
                    aria-invalid={Boolean(form.formState.errors.diagnostics?.retention_days)}
                    {...form.register("diagnostics.retention_days", {
                      valueAsNumber: true,
                    })}
                  />
                  <FieldDescription>
                    {t(
                      "Range: 1 – 3,650 days. Default: 7. Applied during periodic background cleanup.",
                    )}
                  </FieldDescription>
                  {form.formState.errors.diagnostics?.retention_days ? (
                    <FieldError>
                      {errorMessage(form.formState.errors.diagnostics.retention_days.message)}
                    </FieldError>
                  ) : null}
                </Field>
              </div>
            </FieldGroup>
          </CardContent>
        </Card>
      ) : null}

      {section === "models-sync" ? (
        <Card variant="section">
          <CardHeader>
            <CardDescription>
              {t(
                "Controls remote catalog fetches and selection bounds for models.dev preview and import.",
              )}
            </CardDescription>
          </CardHeader>
          <CardContent>
            <FieldGroup>
              <Field data-invalid={Boolean(form.formState.errors.models_sync?.api_url)}>
                <FieldLabel htmlFor="models_sync_api_url">
                  {t(settingsLabels["models_sync.api_url"])}
                </FieldLabel>
                <Input
                  id="models_sync_api_url"
                  type="url"
                  placeholder="https://models.dev/api.json"
                  aria-invalid={Boolean(form.formState.errors.models_sync?.api_url)}
                  {...form.register("models_sync.api_url")}
                />
                <FieldDescription>
                  {t(
                    "HTTPS URL without credentials or fragments. Default: https://models.dev/api.json.",
                  )}
                </FieldDescription>
                {form.formState.errors.models_sync?.api_url ? (
                  <FieldError>
                    {errorMessage(form.formState.errors.models_sync.api_url.message)}
                  </FieldError>
                ) : null}
              </Field>

              <Field data-invalid={Boolean(form.formState.errors.models_sync?.vercel_api_url)}>
                <FieldLabel htmlFor="models_sync_vercel_api_url">
                  {t(settingsLabels["models_sync.vercel_api_url"])}
                </FieldLabel>
                <Input
                  id="models_sync_vercel_api_url"
                  type="url"
                  placeholder="https://ai-gateway.vercel.sh/v1/models"
                  aria-invalid={Boolean(form.formState.errors.models_sync?.vercel_api_url)}
                  {...form.register("models_sync.vercel_api_url")}
                />
                <FieldDescription>
                  {t(
                    "HTTPS URL without credentials or fragments. Default: https://ai-gateway.vercel.sh/v1/models.",
                  )}
                </FieldDescription>
                {form.formState.errors.models_sync?.vercel_api_url ? (
                  <FieldError>
                    {errorMessage(form.formState.errors.models_sync.vercel_api_url.message)}
                  </FieldError>
                ) : null}
              </Field>

              <Field data-invalid={Boolean(form.formState.errors.models_sync?.litellm_api_url)}>
                <FieldLabel htmlFor="models_sync_litellm_api_url">
                  {t(settingsLabels["models_sync.litellm_api_url"])}
                </FieldLabel>
                <Input
                  id="models_sync_litellm_api_url"
                  type="url"
                  placeholder="https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json"
                  aria-invalid={Boolean(form.formState.errors.models_sync?.litellm_api_url)}
                  {...form.register("models_sync.litellm_api_url")}
                />
                <FieldDescription>
                  {t(
                    "HTTPS URL without credentials or fragments. Default: https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json.",
                  )}
                </FieldDescription>
                {form.formState.errors.models_sync?.litellm_api_url ? (
                  <FieldError>
                    {errorMessage(form.formState.errors.models_sync.litellm_api_url.message)}
                  </FieldError>
                ) : null}
              </Field>

              <div className="grid gap-4 md:grid-cols-2">
                <Field
                  data-invalid={Boolean(form.formState.errors.models_sync?.request_timeout_seconds)}
                >
                  <FieldLabel htmlFor="models_sync_request_timeout_seconds">
                    {t(settingsLabels["models_sync.request_timeout_seconds"])}
                  </FieldLabel>
                  <Input
                    id="models_sync_request_timeout_seconds"
                    type="number"
                    min={1}
                    max={300}
                    aria-invalid={Boolean(
                      form.formState.errors.models_sync?.request_timeout_seconds,
                    )}
                    {...form.register("models_sync.request_timeout_seconds", {
                      valueAsNumber: true,
                    })}
                  />
                  <FieldDescription>{t("Range: 1 – 300 seconds. Default: 15.")}</FieldDescription>
                  {form.formState.errors.models_sync?.request_timeout_seconds ? (
                    <FieldError>
                      {errorMessage(
                        form.formState.errors.models_sync.request_timeout_seconds.message,
                      )}
                    </FieldError>
                  ) : null}
                </Field>

                <Field
                  data-invalid={Boolean(form.formState.errors.models_sync?.max_response_bytes)}
                >
                  <FieldLabel htmlFor="models_sync_max_response_bytes">
                    {t(settingsLabels["models_sync.max_response_bytes"])}
                  </FieldLabel>
                  <Input
                    id="models_sync_max_response_bytes"
                    type="number"
                    min={1}
                    max={134_217_728}
                    aria-invalid={Boolean(form.formState.errors.models_sync?.max_response_bytes)}
                    {...form.register("models_sync.max_response_bytes", {
                      valueAsNumber: true,
                    })}
                  />
                  <FieldDescription>
                    {t("Range: 1 B – 128 MiB (134,217,728 bytes). Default: 10 MiB (10,485,760).")}
                  </FieldDescription>
                  {form.formState.errors.models_sync?.max_response_bytes ? (
                    <FieldError>
                      {errorMessage(form.formState.errors.models_sync.max_response_bytes.message)}
                    </FieldError>
                  ) : null}
                </Field>

                <Field
                  data-invalid={Boolean(
                    form.formState.errors.models_sync?.max_model_metadata_bytes,
                  )}
                >
                  <FieldLabel htmlFor="models_sync_max_model_metadata_bytes">
                    {t(settingsLabels["models_sync.max_model_metadata_bytes"])}
                  </FieldLabel>
                  <Input
                    id="models_sync_max_model_metadata_bytes"
                    type="number"
                    min={1}
                    max={16_777_216}
                    aria-invalid={Boolean(
                      form.formState.errors.models_sync?.max_model_metadata_bytes,
                    )}
                    {...form.register("models_sync.max_model_metadata_bytes", {
                      valueAsNumber: true,
                    })}
                  />
                  <FieldDescription>
                    {t("Range: 1 B – 16 MiB (16,777,216 bytes). Default: 64 KiB (65,536).")}
                  </FieldDescription>
                  {form.formState.errors.models_sync?.max_model_metadata_bytes ? (
                    <FieldError>
                      {errorMessage(
                        form.formState.errors.models_sync.max_model_metadata_bytes.message,
                      )}
                    </FieldError>
                  ) : null}
                </Field>

                <Field data-invalid={Boolean(form.formState.errors.models_sync?.max_selections)}>
                  <FieldLabel htmlFor="models_sync_max_selections">
                    {t(settingsLabels["models_sync.max_selections"])}
                  </FieldLabel>
                  <Input
                    id="models_sync_max_selections"
                    type="number"
                    min={1}
                    max={10_000}
                    aria-invalid={Boolean(form.formState.errors.models_sync?.max_selections)}
                    {...form.register("models_sync.max_selections", {
                      valueAsNumber: true,
                    })}
                  />
                  <FieldDescription>
                    {t("Range: 1 – 10,000 models. Default: 100.")}
                  </FieldDescription>
                  {form.formState.errors.models_sync?.max_selections ? (
                    <FieldError>
                      {errorMessage(form.formState.errors.models_sync.max_selections.message)}
                    </FieldError>
                  ) : null}
                </Field>
              </div>
            </FieldGroup>
          </CardContent>
        </Card>
      ) : null}
    </>
  );
}

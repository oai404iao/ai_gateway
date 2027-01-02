import { useI18n } from "@/app/i18n";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import type { ScheduledTestingMode } from "@/api/types";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Textarea } from "@/components/ui/textarea";
import { StringListField } from "@/components/shared/string-list-field";
import { settingsLabels } from "./settings-labels";
import { type SettingsFormProps, SettingInput, SettingSwitch } from "./settings-fields";

export function ReliabilitySettings({ form, fieldsLocked }: SettingsFormProps) {
  const { t } = useI18n();
  return (
    <>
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
            <SettingSwitch
              form={form}
              fieldsLocked={fieldsLocked}
              name="request_retry.enabled"
              description="Skips already-failed capabilities and network paths when retrying."
            />
            <SettingInput
              form={form}
              name="request_retry.max_retries"
              type="number"
              description="Does not include the initial request. A value of 1 allows one automatic failover."
            />
            <SettingInput
              form={form}
              name="request_retry.retryable_status_codes"
              placeholder="429, 502, 503, 504"
              description="Comma-separated 4xx/5xx status codes. Leave blank to retry unsent requests only."
            />
          </FieldGroup>
        </CardContent>
      </Card>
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
            <SettingInput
              form={form}
              name="passive_health.connection_failure_threshold"
              type="number"
            />
            <SettingInput form={form} name="passive_health.cooldown_seconds" type="number" />
          </FieldGroup>
        </CardContent>
      </Card>
      <Card variant="section">
        <CardHeader>
          <CardTitle>{t("Automatic capability disable")}</CardTitle>
        </CardHeader>
        <CardContent>
          <FieldGroup>
            <SettingSwitch
              form={form}
              fieldsLocked={fieldsLocked}
              name="automatic_disable.enabled"
              description="Automatically disable a capability on repeated matching errors (excludes auth, rate-limit, and quota errors)."
            />
            <SettingInput
              form={form}
              name="automatic_disable.error_status_codes"
              description="Separate codes with commas. Only scheduled tests report 3xx. With both system and capability switches on, one matching 5xx can disable the entire capability until recovery. Prefer passive health for transient errors."
            />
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
              error={form.formState.errors.automatic_disable?.error_message_keywords?.message}
            />
          </FieldGroup>
        </CardContent>
      </Card>
    </>
  );
}

export function TestingSettings({ form, fieldsLocked }: SettingsFormProps) {
  const { t } = useI18n();
  return (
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
              <SelectTrigger id="scheduled_testing_mode" aria-describedby="scheduled_testing_help">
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
          <SettingInput form={form} name="scheduled_testing.interval_minutes" type="number" />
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
            <FieldError>{form.formState.errors.scheduled_testing?.prompt?.message}</FieldError>
          </Field>
          <SettingSwitch
            form={form}
            fieldsLocked={fieldsLocked}
            name="scheduled_testing.auto_recover"
            description="A successful scheduled test can clear the current automatic disable, not resource cooldowns. If testing is unavailable, recover the capability manually."
          />
        </FieldGroup>
      </CardContent>
    </Card>
  );
}

export function DiagnosticsSettings({ form, fieldsLocked }: SettingsFormProps) {
  const { t } = useI18n();
  return (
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
          <SettingSwitch
            form={form}
            fieldsLocked={fieldsLocked}
            name="diagnostics.capture_anomalies"
            description="Anomaly capture can save unredacted request and response bodies even if raw upstream response capture is off. Triggers include HTTP errors, stream errors, and missing or clamped usage."
          />

          <SettingSwitch
            form={form}
            fieldsLocked={fieldsLocked}
            name="diagnostics.capture_upstream_response"
            description="Save unredacted JSON requests, upstream response headers and bodies for completed requests. Turn off both capture options to avoid saving raw bodies."
          />

          <SettingSwitch
            form={form}
            fieldsLocked={fieldsLocked}
            name="diagnostics.skip_image_operations"
            description="Skip diagnostic capture for image generation and image editing."
          />

          <div className="grid gap-4 @lg/field-group:grid-cols-2">
            <SettingInput
              form={form}
              name="diagnostics.max_response_body_bytes"
              type="number"
              max={67_108_864}
              description="Applies to each JSON request and response separately. Range: 1 B to 64 MiB. Default: 4 MiB."
            />

            <SettingInput
              form={form}
              name="diagnostics.stream_tail_bytes"
              type="number"
              max={4_194_304}
              description="Range: 1 B – 4 MiB (4,194,304 bytes). Default: 64 KiB (65,536)."
            />

            <SettingInput
              form={form}
              name="diagnostics.retention_days"
              type="number"
              max={3_650}
              description="Range: 1 – 3,650 days. Default: 7. Applied during periodic background cleanup."
            />
          </div>
        </FieldGroup>
      </CardContent>
    </Card>
  );
}

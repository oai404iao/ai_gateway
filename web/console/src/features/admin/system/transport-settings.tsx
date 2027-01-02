import { useI18n } from "@/app/i18n";
import { Card, CardContent, CardDescription, CardHeader } from "@/components/ui/card";
import { FieldGroup } from "@/components/ui/field";
import { TransportField } from "@/features/admin/providers/transport-field";
import { StringListField } from "@/components/shared/string-list-field";
import { settingsLabels } from "./settings-labels";
import { type SettingsFormProps, SettingInput } from "./settings-fields";

export function ApiHostsSettings({ form }: SettingsFormProps) {
  const { t } = useI18n();
  return (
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
            error={form.formState.errors.api_hosts?.message}
          />
        </FieldGroup>
      </CardContent>
    </Card>
  );
}

export function TransportSettings({ form, fieldsLocked }: SettingsFormProps) {
  const { t } = useI18n();
  return (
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
          <SettingInput form={form} name="upstream.connect_timeout_seconds" type="number" />
          <SettingInput form={form} name="upstream.response_header_timeout_seconds" type="number" />
          <SettingInput
            form={form}
            name="upstream.images_response_header_timeout_seconds"
            type="number"
          />
          <SettingInput
            form={form}
            name="upstream.standalone_web_search_response_header_timeout_seconds"
            type="number"
          />
          <SettingInput form={form} name="upstream.stream_idle_timeout_seconds" type="number" />
        </FieldGroup>
      </CardContent>
    </Card>
  );
}

export function WebSocketSettings({ form }: SettingsFormProps) {
  const { t } = useI18n();
  return (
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
          <div className="grid gap-4 @2xl/field-group:grid-cols-3">
            <SettingInput
              form={form}
              name="websocket.max_idle_connections"
              type="number"
              min={0}
              max={4096}
              description="Set to zero to disable upstream connection reuse."
            />

            <SettingInput
              form={form}
              name="websocket.idle_timeout_seconds"
              type="number"
              max={3600}
            />

            <SettingInput
              form={form}
              name="websocket.max_connection_age_seconds"
              type="number"
              max={3600}
            />
          </div>
        </FieldGroup>
      </CardContent>
    </Card>
  );
}

export function RequestLimitSettings({ form }: SettingsFormProps) {
  const { t } = useI18n();
  return (
    <Card variant="section">
      <CardHeader>
        <CardDescription>
          {t("Limits apply to incoming proxy requests and take effect immediately after saving.")}
        </CardDescription>
      </CardHeader>
      <CardContent>
        <FieldGroup>
          <div className="grid gap-4 @lg/field-group:grid-cols-2">
            <SettingInput
              form={form}
              name="request_limits.proxy_body_bytes"
              type="number"
              max={1_073_741_824}
              description="Range: 1 B – 1 GiB (1,073,741,824 bytes). Default: 128 MiB (134,217,728). Applies to both compressed and decompressed sizes for Responses zstd requests."
            />

            <SettingInput
              form={form}
              name="request_limits.websocket_message_bytes"
              type="number"
              max={1_073_741_824}
              description="Range: 1 B – 1 GiB (1,073,741,824 bytes). Default: 16 MiB (16,777,216). Applies to newly established WebSocket connections only."
            />

            <SettingInput
              form={form}
              name="request_limits.image_edit_body_bytes"
              type="number"
              max={1_073_741_824}
              description="Range: 1 B – 1 GiB (1,073,741,824 bytes). Default: 128 MiB (134,217,728)."
            />

            <SettingInput
              form={form}
              name="request_limits.image_edit_file_bytes"
              type="number"
              max={1_073_741_824}
              description="Range: 1 B – 1 GiB (1,073,741,824 bytes). Default: 128 MiB (134,217,728)."
            />
          </div>
        </FieldGroup>
      </CardContent>
    </Card>
  );
}

import { useI18n } from "@/app/i18n";
import { Card, CardContent, CardDescription, CardHeader } from "@/components/ui/card";
import { FieldGroup } from "@/components/ui/field";
import { type SettingsFormProps, SettingInput } from "./settings-fields";

export function ModelSyncSettings({ form }: SettingsFormProps) {
  const { t } = useI18n();
  return (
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
          <SettingInput
            form={form}
            name="models_sync.api_url"
            type="url"
            placeholder="https://models.dev/api.json"
            description="HTTPS URL without credentials or fragments. Default: https://models.dev/api.json."
          />

          <SettingInput
            form={form}
            name="models_sync.vercel_api_url"
            type="url"
            placeholder="https://ai-gateway.vercel.sh/v1/models"
            description="HTTPS URL without credentials or fragments. Default: https://ai-gateway.vercel.sh/v1/models."
          />

          <SettingInput
            form={form}
            name="models_sync.litellm_api_url"
            type="url"
            placeholder="https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json"
            description="HTTPS URL without credentials or fragments. Default: https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json."
          />

          <div className="grid gap-4 @lg/field-group:grid-cols-2">
            <SettingInput
              form={form}
              name="models_sync.request_timeout_seconds"
              type="number"
              max={300}
              description="Range: 1 – 300 seconds. Default: 15."
            />

            <SettingInput
              form={form}
              name="models_sync.max_response_bytes"
              type="number"
              max={134_217_728}
              description="Range: 1 B – 128 MiB (134,217,728 bytes). Default: 10 MiB (10,485,760)."
            />

            <SettingInput
              form={form}
              name="models_sync.max_model_metadata_bytes"
              type="number"
              max={16_777_216}
              description="Range: 1 B – 16 MiB (16,777,216 bytes). Default: 64 KiB (65,536)."
            />

            <SettingInput
              form={form}
              name="models_sync.max_selections"
              type="number"
              max={10_000}
              description="Range: 1 – 10,000 models. Default: 100."
            />
          </div>
        </FieldGroup>
      </CardContent>
    </Card>
  );
}

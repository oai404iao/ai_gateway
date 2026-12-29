import { useI18n } from "@/app/i18n";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { NO_PROXY, type CredentialSettingsState } from "./credential-helpers";

export function ProxyField({
  value,
  onChange,
  proxies,
}: {
  value: string;
  onChange: (value: string) => void;
  proxies: Array<{ id: string; name: string }>;
}) {
  const { t } = useI18n();
  return (
    <Field>
      <FieldLabel>{t("Maintenance proxy")}</FieldLabel>
      <Select
        value={value || NO_PROXY}
        onValueChange={(next) => onChange(next === NO_PROXY ? "" : next)}
      >
        <SelectTrigger>
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          <SelectGroup>
            <SelectItem value={NO_PROXY}>{t("Direct")}</SelectItem>
            {proxies.map((proxy) => (
              <SelectItem key={proxy.id} value={proxy.id}>
                {proxy.name}
              </SelectItem>
            ))}
          </SelectGroup>
        </SelectContent>
      </Select>
    </Field>
  );
}

export function SettingsFields({
  quota,
  state,
  onChange,
  proxies,
}: {
  quota: boolean;
  state: CredentialSettingsState;
  onChange: (patch: Partial<CredentialSettingsState>) => void;
  proxies: Array<{ id: string; name: string }>;
}) {
  const { t } = useI18n();
  return (
    <FieldGroup>
      <Field>
        <FieldLabel htmlFor="oauth-label">{t("Label")}</FieldLabel>
        <Input
          id="oauth-label"
          value={state.label}
          onChange={(event) => onChange({ label: event.target.value })}
          placeholder={t("Personal account")}
        />
      </Field>
      <ProxyField
        value={state.proxy_id}
        onChange={(proxy_id) => onChange({ proxy_id })}
        proxies={proxies}
      />
      {quota && (
        <Field>
          <FieldLabel htmlFor="oauth-threshold">{t("Quota threshold (%)")}</FieldLabel>
          <Input
            id="oauth-threshold"
            type="number"
            min={1}
            max={100}
            value={state.quota_threshold_percent}
            onChange={(event) => onChange({ quota_threshold_percent: event.target.value })}
          />
          <FieldDescription>
            {t(
              "The threshold applies to matching model and operation limits. It cannot prevent extra charges.",
            )}
          </FieldDescription>
        </Field>
      )}
    </FieldGroup>
  );
}

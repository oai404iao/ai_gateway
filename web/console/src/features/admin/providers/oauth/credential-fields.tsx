import { useId } from "react";
import type { ProxyView } from "@/api/types";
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
import { TransportField } from "../transport-field";

export function ProxyImpact({ editing = false }: { editing?: boolean }) {
  const { t } = useI18n();
  return (
    <>
      {t(
        "This proxy handles model requests on all linked channels, token refreshes, and quota checks.",
      )}{" "}
      {editing
        ? t("Direct removes the proxy from this credential.")
        : t(
            "With no proxy selected, verification runs directly. New credentials connect directly. Existing credentials keep their proxy.",
          )}
    </>
  );
}

function ProxyField({
  value,
  onChange,
  proxies,
  editing,
}: {
  value: string;
  onChange: (value: string) => void;
  proxies: ProxyView[];
  editing: boolean;
}) {
  const { t } = useI18n();
  const id = useId();
  return (
    <Field>
      <FieldLabel htmlFor={id}>{t("Outbound proxy")}</FieldLabel>
      <Select
        value={value || NO_PROXY}
        onValueChange={(next) => onChange(next === NO_PROXY ? "" : next)}
      >
        <SelectTrigger id={id} aria-describedby={`${id}-impact`}>
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          <SelectGroup>
            <SelectItem value={NO_PROXY}>
              {editing ? t("Direct") : t("No proxy selected")}
            </SelectItem>
            {proxies.map((proxy) => (
              <SelectItem key={proxy.id} value={proxy.id} disabled={!proxy.enabled}>
                {proxy.name}
              </SelectItem>
            ))}
          </SelectGroup>
        </SelectContent>
      </Select>
      <FieldDescription id={`${id}-impact`}>
        <ProxyImpact editing={editing} />
      </FieldDescription>
    </Field>
  );
}

export function SettingsFields({
  quota,
  state,
  onChange,
  proxies,
  editing = false,
}: {
  quota: boolean;
  state: CredentialSettingsState;
  onChange: (patch: Partial<CredentialSettingsState>) => void;
  proxies: ProxyView[];
  editing?: boolean;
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
      <TransportField
        allowDefault
        label={t("Transport")}
        value={state.transport_kind}
        onChange={(transport_kind) => onChange({ transport_kind })}
        description={
          editing
            ? t("All linked channels and maintenance requests use this transport.")
            : t(
                "With System default, authorization and validation use the system setting. New credentials inherit it. Existing credentials keep their transport.",
              )
        }
      />
      <ProxyField
        value={state.proxy_id}
        onChange={(proxy_id) => onChange({ proxy_id })}
        proxies={proxies}
        editing={editing}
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

import { useId } from "react";
import { useI18n } from "@/app/i18n";
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import type { CredentialTransport, TransportKind } from "@/api/types";

const transportNames = { go: "Go", rust: "Rust" } satisfies Record<TransportKind, string>;
const SYSTEM_DEFAULT = "__default__";

export function TransportLabel({ value }: { value: CredentialTransport }) {
  const { t } = useI18n();
  return value ? transportNames[value] : t("System default");
}

type TransportFieldProps = {
  label: string;
  description?: string;
  disabled?: boolean;
  inline?: boolean;
} & (
  | {
      allowDefault: true;
      value: CredentialTransport;
      onChange: (value: CredentialTransport) => void;
    }
  | {
      allowDefault?: false;
      value: TransportKind;
      onChange: (value: TransportKind) => void;
    }
);

export function TransportField({
  label,
  description,
  disabled,
  inline,
  ...choice
}: TransportFieldProps) {
  const { t } = useI18n();
  const id = useId();
  const descriptionId = description ? `${id}-description` : undefined;
  return (
    <Field data-disabled={disabled}>
      <FieldLabel htmlFor={id} className={inline ? "sr-only" : undefined}>
        {label}
      </FieldLabel>
      <Select
        value={choice.value ?? SYSTEM_DEFAULT}
        disabled={disabled}
        onValueChange={(next) => {
          if (next === "go" || next === "rust") choice.onChange(next);
          else if (next === SYSTEM_DEFAULT && choice.allowDefault) choice.onChange(null);
        }}
      >
        <SelectTrigger id={id} aria-describedby={descriptionId}>
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          <SelectGroup>
            {choice.allowDefault && (
              <SelectItem value={SYSTEM_DEFAULT}>{t("System default")}</SelectItem>
            )}
            <SelectItem value="go">{transportNames.go}</SelectItem>
            <SelectItem value="rust">{transportNames.rust}</SelectItem>
          </SelectGroup>
        </SelectContent>
      </Select>
      {description && (
        <FieldDescription id={descriptionId}>
          {description}
          {choice.value === "rust" &&
            ` ${t("Rust requires a running gateway-transport service. There is no automatic fallback to Go.")}`}
        </FieldDescription>
      )}
    </Field>
  );
}

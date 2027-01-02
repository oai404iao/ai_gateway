import { useId } from "react";
import type { FieldPathByValue, UseFormReturn } from "react-hook-form";
import { type KnownI18nKey, useI18n } from "@/app/i18n";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldLabel,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { settingsLabels } from "./settings-labels";
import type { SystemSettingsValues } from "./system-settings-schema";

export interface SettingsFormProps {
  form: UseFormReturn<SystemSettingsValues>;
  fieldsLocked: boolean;
}

type SettingName<T> = keyof typeof settingsLabels & FieldPathByValue<SystemSettingsValues, T>;

type InputProps = {
  form: SettingsFormProps["form"];
  description?: KnownI18nKey;
} & (
  | { type: "number"; name: SettingName<number>; min?: number; max?: number }
  | { type?: "text" | "url"; name: SettingName<string>; placeholder?: string }
);

export function SettingInput(props: InputProps) {
  const { form, name, description } = props;
  const { t } = useI18n();
  const id = useId();
  const { error } = form.getFieldState(name, form.formState);
  return (
    <Field data-invalid={Boolean(error)}>
      <FieldLabel htmlFor={id}>{t(settingsLabels[name])}</FieldLabel>
      <Input
        id={id}
        type={props.type}
        aria-invalid={Boolean(error)}
        aria-describedby={description ? `${id}-help` : undefined}
        {...(props.type === "number"
          ? { min: props.min ?? 1, max: props.max, ...form.register(name, { valueAsNumber: true }) }
          : { placeholder: props.placeholder, ...form.register(name) })}
      />
      {description && <FieldDescription id={`${id}-help`}>{t(description)}</FieldDescription>}
      <FieldError>{error?.message}</FieldError>
    </Field>
  );
}

export function SettingSwitch({
  form,
  fieldsLocked,
  name,
  description,
}: SettingsFormProps & {
  name: SettingName<boolean>;
  description: KnownI18nKey;
}) {
  const { t } = useI18n();
  const id = useId();
  return (
    <Field orientation="horizontal" data-disabled={fieldsLocked}>
      <FieldContent>
        <FieldLabel htmlFor={id}>{t(settingsLabels[name])}</FieldLabel>
        <FieldDescription id={`${id}-help`}>{t(description)}</FieldDescription>
      </FieldContent>
      <Switch
        id={id}
        aria-describedby={`${id}-help`}
        disabled={fieldsLocked}
        checked={form.watch(name)}
        onCheckedChange={(checked) =>
          form.setValue(name, checked, { shouldDirty: true, shouldValidate: true })
        }
      />
    </Field>
  );
}

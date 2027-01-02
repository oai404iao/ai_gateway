import type { ReactNode } from "react";
import { useController, type Control, type UseFormReturn } from "react-hook-form";
import type { ApiKeyPolicyView, UserGroupView } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { ROLES, roleLabel } from "@/lib/permissions";
import { Field, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import type { AccountValues } from "./user-detail-schema";

function AccountSelect({
  control,
  name,
  defaultValue,
  label,
  children,
}: {
  control: Control<AccountValues>;
  name: "role" | "user_group_id" | "default_api_key_policy_id";
  defaultValue: string;
  label: string;
  children: ReactNode;
}) {
  const policy = name === "default_api_key_policy_id";
  const { field, fieldState } = useController({ control, name, defaultValue });
  return (
    <Field data-invalid={fieldState.invalid}>
      <FieldLabel htmlFor={name}>{label}</FieldLabel>
      <Select
        value={policy && !field.value ? "__inherit__" : field.value}
        onValueChange={(value) => field.onChange(policy && value === "__inherit__" ? "" : value)}
      >
        <SelectTrigger id={name} aria-invalid={fieldState.invalid}>
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          <SelectGroup>{children}</SelectGroup>
        </SelectContent>
      </Select>
      {fieldState.error ? <FieldError>{fieldState.error.message}</FieldError> : null}
    </Field>
  );
}

export function UserAccountFields({
  form,
  values,
  groups,
  policies,
}: {
  form: UseFormReturn<AccountValues>;
  values: AccountValues;
  groups: UserGroupView[];
  policies: ApiKeyPolicyView[];
}) {
  const { t } = useI18n();
  const {
    control,
    register,
    formState: { errors },
  } = form;
  return (
    <FieldGroup className="grid gap-5 xl:grid-cols-2">
      <Field data-invalid={Boolean(errors.display_name)}>
        <FieldLabel htmlFor="display_name">{t("Display name")}</FieldLabel>
        <Input
          id="display_name"
          aria-invalid={Boolean(errors.display_name)}
          {...register("display_name")}
        />
        {errors.display_name ? <FieldError>{errors.display_name.message}</FieldError> : null}
      </Field>
      <Field data-invalid={Boolean(errors.email)}>
        <FieldLabel htmlFor="email">{t("Email")}</FieldLabel>
        <Input
          id="email"
          type="email"
          aria-invalid={Boolean(errors.email)}
          {...register("email")}
        />
        {errors.email ? <FieldError>{errors.email.message}</FieldError> : null}
      </Field>
      <AccountSelect control={control} name="role" defaultValue={values.role} label={t("Role")}>
        {ROLES.map((role) => (
          <SelectItem key={role} value={role}>
            {roleLabel(role)}
          </SelectItem>
        ))}
      </AccountSelect>
      <AccountSelect
        control={control}
        name="user_group_id"
        defaultValue={values.user_group_id}
        label={t("User group")}
      >
        {groups.map((group) => (
          <SelectItem key={group.id} value={group.id}>
            {group.name}
          </SelectItem>
        ))}
      </AccountSelect>
      <AccountSelect
        control={control}
        name="default_api_key_policy_id"
        defaultValue={values.default_api_key_policy_id}
        label={t("API policy override")}
      >
        <SelectItem value="__inherit__">{t("Inherit group policy")}</SelectItem>
        {policies
          .filter((policy) => policy.enabled || policy.id === values.default_api_key_policy_id)
          .map((policy) => (
            <SelectItem key={policy.id} value={policy.id}>
              {policy.name}
            </SelectItem>
          ))}
      </AccountSelect>
    </FieldGroup>
  );
}

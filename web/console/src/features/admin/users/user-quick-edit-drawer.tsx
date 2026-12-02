import { useState } from "react";
import { Controller, useForm } from "react-hook-form";
import { zodResolver } from "@hookform/resolvers/zod";
import { z } from "zod";
import { toast } from "sonner";
import { ApiError } from "@/api/errors";
import { clearSession, getSession, setSession } from "@/api/session-store";
import type {
  ApiKeyPolicyView,
  ControlPlaneUser,
  UserGroupView,
  UserUpdateInput,
} from "@/api/types";
import { useI18n } from "@/app/i18n";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Spinner } from "@/components/ui/spinner";
import { StatusBadge } from "@/components/shared/status-badge";
import { useUpdateUser, useUser } from "@/features/admin/api";
import { formatRelative } from "@/lib/dates";
import { formatUsd } from "@/lib/formatters";
import { ROLES, roleLabel, userStatusLabel } from "@/lib/permissions";

const quickEditSchema = z.object({
  display_name: z.string().min(1, "Display name is required.").max(200),
  role: z.enum(["user", "admin"]),
  user_group_id: z.string().min(1, "Pick a user group."),
  status: z.enum(["active", "disabled", "suspended", "invited"]),
  default_api_key_policy_id: z.string(),
});

type QuickEditValues = z.infer<typeof quickEditSchema>;

const QUICK_EDIT_STATUSES = ["active", "disabled"] as const;
type KnownUserStatus = QuickEditValues["status"];

function isKnownUserStatus(value: string): value is KnownUserStatus {
  return value === "active" || value === "disabled" || value === "suspended" || value === "invited";
}

export interface UserQuickEditDrawerProps {
  user: ControlPlaneUser;
  groups: UserGroupView[];
  policies: ApiKeyPolicyView[];
  currentUserId?: string;
}

export function UserQuickEditDrawer({
  user,
  groups,
  policies,
  currentUserId,
}: UserQuickEditDrawerProps) {
  const { t } = useI18n();
  const { data, etag, isLoading, refetch } = useUser(user.id);
  const update = useUpdateUser(user.id);
  const [submitting, setSubmitting] = useState(false);

  const resolvedUser = data?.data ?? user;
  const knownStatus: KnownUserStatus = isKnownUserStatus(resolvedUser.status)
    ? resolvedUser.status
    : "active";
  const isInvited =
    resolvedUser.status === "invited" ||
    resolvedUser.can_reissue_invitation ||
    !isKnownUserStatus(resolvedUser.status);
  const isSelf = currentUserId === resolvedUser.id;

  const formValues: QuickEditValues = {
    display_name: resolvedUser.display_name,
    role: resolvedUser.role,
    user_group_id: resolvedUser.user_group_id,
    status: knownStatus,
    default_api_key_policy_id: resolvedUser.default_api_key_policy_id ?? "",
  };

  const form = useForm<QuickEditValues>({
    resolver: zodResolver(quickEditSchema),
    defaultValues: formValues,
    values: formValues,
    resetOptions: { keepDirtyValues: true },
  });

  const statusOptions =
    resolvedUser.status === "suspended"
      ? (["active", "disabled", "suspended"] as const)
      : QUICK_EDIT_STATUSES;

  const onSubmit = async (values: QuickEditValues) => {
    const input: UserUpdateInput = {};
    if (values.display_name !== resolvedUser.display_name) {
      input.display_name = values.display_name;
    }
    if (values.role !== resolvedUser.role) {
      input.role = values.role;
    }
    if (values.user_group_id !== resolvedUser.user_group_id) {
      input.user_group_id = values.user_group_id;
    }
    if (!isInvited && values.status !== resolvedUser.status && values.status !== "invited") {
      input.status = values.status;
    }
    if (values.default_api_key_policy_id !== (resolvedUser.default_api_key_policy_id ?? "")) {
      input.default_api_key_policy_id = values.default_api_key_policy_id || null;
    }

    if (Object.keys(input).length === 0) {
      toast.info(t("No changes to save."));
      return;
    }

    setSubmitting(true);
    try {
      await update.mutateAsync({ input, ifMatch: etag });
      form.reset(values);

      const activeUser = getSession().user;
      if (activeUser && isSelf && activeUser.id === resolvedUser.id) {
        if (input.role !== undefined || input.status !== undefined) {
          toast.success(t("Account updated. Sign in again to continue."));
          clearSession();
          return;
        }
        if (input.display_name !== undefined) {
          setSession({
            user: {
              ...activeUser,
              display_name: input.display_name,
            },
          });
        }
      }
      toast.success(t("User updated"));
    } catch (error) {
      if (error instanceof ApiError && error.isConflict) {
        toast.error(t("This user was changed elsewhere. Reloading."));
        await refetch();
      } else {
        toast.error(error instanceof Error ? error.message : t("Update failed"));
      }
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <div className="flex flex-col gap-5">
      <section className="flex flex-col gap-2">
        <div className="flex items-center justify-between gap-2">
          <h3 className="text-xs font-medium uppercase tracking-wider text-muted-foreground">
            {t("Overview")}
          </h3>
          <StatusBadge value={resolvedUser.status} />
        </div>
        <dl className="grid gap-2 rounded-md border bg-muted/30 p-3 text-sm">
          <div className="grid grid-cols-[5.5rem_minmax(0,1fr)] items-baseline gap-2">
            <dt className="text-xs text-muted-foreground">{t("Email")}</dt>
            <dd className="truncate font-medium">{resolvedUser.email ?? "—"}</dd>
          </div>
          <div className="grid grid-cols-[5.5rem_minmax(0,1fr)] items-baseline gap-2">
            <dt className="text-xs text-muted-foreground">{t("Balance")}</dt>
            <dd className="tabular-nums font-medium">{formatUsd(resolvedUser.balance_amount)}</dd>
          </div>
          <div className="grid grid-cols-[5.5rem_minmax(0,1fr)] items-baseline gap-2">
            <dt className="text-xs text-muted-foreground">{t("Updated")}</dt>
            <dd className="text-muted-foreground">{formatRelative(resolvedUser.updated_at)}</dd>
          </div>
        </dl>
      </section>

      <section className="flex flex-col gap-3">
        <div className="flex items-center justify-between gap-2">
          <h3 className="text-xs font-medium uppercase tracking-wider text-muted-foreground">
            {t("Quick edit")}
          </h3>
          {isLoading ? (
            <span className="inline-flex items-center gap-1.5 text-xs text-muted-foreground">
              <Spinner className="size-3" />
              {t("Loading user details…")}
            </span>
          ) : null}
        </div>
        <form
          onSubmit={form.handleSubmit(onSubmit, () =>
            toast.error(t("Review the highlighted account fields.")),
          )}
          className="flex flex-col gap-4"
        >
          <FieldGroup>
            <Field data-invalid={Boolean(form.formState.errors.display_name)}>
              <FieldLabel htmlFor="quick_edit_display_name">{t("Display name")}</FieldLabel>
              <Input
                id="quick_edit_display_name"
                aria-invalid={Boolean(form.formState.errors.display_name)}
                disabled={submitting}
                {...form.register("display_name")}
              />
              {form.formState.errors.display_name ? (
                <FieldError>{t(form.formState.errors.display_name.message ?? "")}</FieldError>
              ) : null}
            </Field>

            <Controller
              control={form.control}
              name="role"
              render={({ field, fieldState }) => (
                <Field data-invalid={fieldState.invalid}>
                  <FieldLabel htmlFor="quick_edit_role">{t("Role")}</FieldLabel>
                  <Select value={field.value} onValueChange={field.onChange} disabled={submitting}>
                    <SelectTrigger id="quick_edit_role" aria-invalid={fieldState.invalid}>
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectGroup>
                        {ROLES.map((role) => (
                          <SelectItem key={role} value={role}>
                            {roleLabel(role)}
                          </SelectItem>
                        ))}
                      </SelectGroup>
                    </SelectContent>
                  </Select>
                  {fieldState.error ? (
                    <FieldError>{t(fieldState.error.message ?? "")}</FieldError>
                  ) : null}
                </Field>
              )}
            />

            <Controller
              control={form.control}
              name="user_group_id"
              render={({ field, fieldState }) => (
                <Field data-invalid={fieldState.invalid}>
                  <FieldLabel htmlFor="quick_edit_user_group_id">{t("User group")}</FieldLabel>
                  <Select value={field.value} onValueChange={field.onChange} disabled={submitting}>
                    <SelectTrigger id="quick_edit_user_group_id" aria-invalid={fieldState.invalid}>
                      <SelectValue placeholder={t("Pick a user group")} />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectGroup>
                        {groups.map((group) => (
                          <SelectItem key={group.id} value={group.id}>
                            {group.name}
                          </SelectItem>
                        ))}
                      </SelectGroup>
                    </SelectContent>
                  </Select>
                  {fieldState.error ? (
                    <FieldError>{t(fieldState.error.message ?? "")}</FieldError>
                  ) : null}
                </Field>
              )}
            />

            <Controller
              control={form.control}
              name="status"
              render={({ field, fieldState }) => (
                <Field data-invalid={fieldState.invalid}>
                  <FieldLabel htmlFor="quick_edit_status">{t("Status")}</FieldLabel>
                  <Select
                    value={field.value}
                    onValueChange={field.onChange}
                    disabled={submitting || isInvited || isSelf}
                  >
                    <SelectTrigger id="quick_edit_status" aria-invalid={fieldState.invalid}>
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectGroup>
                        {isInvited ? (
                          <SelectItem value={knownStatus}>
                            {isKnownUserStatus(resolvedUser.status)
                              ? userStatusLabel(resolvedUser.status)
                              : resolvedUser.status}
                          </SelectItem>
                        ) : (
                          statusOptions.map((status) => (
                            <SelectItem key={status} value={status}>
                              {userStatusLabel(status)}
                            </SelectItem>
                          ))
                        )}
                      </SelectGroup>
                    </SelectContent>
                  </Select>
                  {isInvited ? (
                    <FieldDescription>
                      {t("Invited users must activate their invitation before changing status.")}
                    </FieldDescription>
                  ) : null}
                  {fieldState.error ? (
                    <FieldError>{t(fieldState.error.message ?? "")}</FieldError>
                  ) : null}
                </Field>
              )}
            />

            <Controller
              control={form.control}
              name="default_api_key_policy_id"
              render={({ field, fieldState }) => (
                <Field data-invalid={fieldState.invalid}>
                  <FieldLabel htmlFor="quick_edit_default_api_key_policy_id">
                    {t("API policy override")}
                  </FieldLabel>
                  <Select
                    value={field.value || "__inherit__"}
                    onValueChange={(value) => field.onChange(value === "__inherit__" ? "" : value)}
                    disabled={submitting}
                  >
                    <SelectTrigger
                      id="quick_edit_default_api_key_policy_id"
                      aria-invalid={fieldState.invalid}
                    >
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectGroup>
                        <SelectItem value="__inherit__">{t("Inherit group policy")}</SelectItem>
                        {policies
                          .filter(
                            (policy) =>
                              policy.enabled ||
                              policy.id === (resolvedUser.default_api_key_policy_id ?? ""),
                          )
                          .map((policy) => (
                            <SelectItem key={policy.id} value={policy.id}>
                              {policy.name}
                            </SelectItem>
                          ))}
                      </SelectGroup>
                    </SelectContent>
                  </Select>
                  {fieldState.error ? (
                    <FieldError>{t(fieldState.error.message ?? "")}</FieldError>
                  ) : null}
                </Field>
              )}
            />
          </FieldGroup>

          <Button
            type="submit"
            disabled={submitting || isLoading || !form.formState.isDirty}
            className="w-full"
          >
            {submitting ? <Spinner data-icon="inline-start" /> : null}
            {t("Save changes")}
          </Button>
        </form>
      </section>
    </div>
  );
}

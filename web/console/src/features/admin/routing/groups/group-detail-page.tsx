import { useEffect, useRef, useState } from "react";
import { useParams } from "react-router";
import { useForm, useWatch } from "react-hook-form";
import { zodResolver } from "@hookform/resolvers/zod";
import { z } from "zod";
import { toast } from "sonner";
import { AdminDetailShell } from "@/features/admin/components/admin-detail-shell";
import { ConfirmDialog } from "@/components/shared/confirm-dialog";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Field, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { ApiError, controlPlaneMutationErrorMessage } from "@/api/errors";
import {
  useCreateRoutingGroup,
  useDeleteRoutingGroup,
  useRoutingGroup,
  useUpdateRoutingGroup,
} from "@/features/admin/api";
import { useI18n } from "@/app/i18n";
import type { RoutingGroupInput } from "@/api/types";
import { useReturnPath, withReturnTo } from "@/lib/page-navigation";
import { useConfigurationDraft } from "@/hooks/use-configuration-draft";

const schema = z.object({
  name: z.string().trim().min(1).max(100),
  enabled: z.boolean(),
});
type FormValues = z.infer<typeof schema>;
const defaults: FormValues = { name: "", enabled: true };

export function GroupDetailPage({
  id: propId,
  embedded = false,
  onDone,
}: { id?: string; embedded?: boolean; onDone?: () => void } = {}) {
  const params = useParams();
  const id = propId ?? params.id ?? "";
  const isNew = id === "new";
  const returnTo = useReturnPath("/admin/routing/channels?view=groups");
  const { t } = useI18n();
  const query = useRoutingGroup(id);
  const create = useCreateRoutingGroup();
  const update = useUpdateRoutingGroup(id);
  const remove = useDeleteRoutingGroup(id);
  const [confirmingDelete, setConfirmingDelete] = useState(false);
  const form = useForm<FormValues>({ resolver: zodResolver(schema), defaultValues: defaults });
  const enabled = useWatch({ control: form.control, name: "enabled" });
  const group = query.data?.data;
  const busy = create.isPending || update.isPending || remove.isPending;
  const { navigate, navigationGuard, markSaved } = useConfigurationDraft(
    busy,
    form.formState.isDirty,
  );
  const baselineRef = useRef<typeof query.data>(undefined);

  useEffect(() => {
    baselineRef.current = undefined;
    form.reset(defaults);
  }, [id, form]);

  useEffect(() => {
    if (query.data && query.data !== baselineRef.current && !form.formState.isDirty) {
      baselineRef.current = query.data;
      form.reset({
        name: query.data.data.name,
        enabled: query.data.data.enabled,
      });
    }
  }, [query.data, form, form.formState.isDirty]);

  const submit = form.handleSubmit(async (values) => {
    const input: RoutingGroupInput = values;
    try {
      if (isNew) {
        const result = await create.mutateAsync(input);
        markSaved();
        if (embedded) onDone?.();
        else
          navigate(withReturnTo(`/admin/routing/groups/${result.id}`, returnTo), { replace: true });
      } else {
        await update.mutateAsync({ input, ifMatch: query.etag });
      }
      form.reset(values);
      markSaved();
      toast.success(t("Group saved"));
    } catch (error) {
      if (error instanceof ApiError && error.isConflict) {
        toast.error(t("This group was changed elsewhere. Reloading."));
        await query.refetch();
      } else {
        toast.error(t(controlPlaneMutationErrorMessage(error, "Could not save routing group.")));
      }
    }
  });

  const confirmDelete = async () => {
    try {
      await remove.mutateAsync({ ifMatch: query.etag });
      toast.success(t("Group deleted"));
      markSaved();
      if (embedded) onDone?.();
      else navigate(returnTo, { replace: true });
    } catch (error) {
      toast.error(t(controlPlaneMutationErrorMessage(error, "Could not delete routing group.")));
    }
  };

  return (
    <>
      <AdminDetailShell
        embedded={embedded}
        inDrawer={embedded}
        title={isNew ? t("New group") : (group?.name ?? t("Channel group"))}
        backPath={returnTo}
        isLoading={!isNew && query.isLoading}
        error={query.error}
        hasData={isNew || Boolean(group)}
        navigationGuard={navigationGuard}
        editCard={
          <Card>
            <CardHeader>
              <CardTitle>{t("Group settings")}</CardTitle>
            </CardHeader>
            <CardContent>
              <form onSubmit={submit} className="flex flex-col gap-5">
                <FieldGroup>
                  <Field data-invalid={Boolean(form.formState.errors.name)}>
                    <FieldLabel htmlFor="group-name">{t("Name")}</FieldLabel>
                    <Input
                      id="group-name"
                      {...form.register("name")}
                      aria-invalid={Boolean(form.formState.errors.name)}
                    />
                    <FieldError errors={[form.formState.errors.name]} />
                  </Field>
                  <Field orientation="horizontal">
                    <FieldLabel htmlFor="group-enabled">{t("Enabled")}</FieldLabel>
                    <Switch
                      id="group-enabled"
                      checked={enabled}
                      onCheckedChange={(value) =>
                        form.setValue("enabled", value, { shouldDirty: true })
                      }
                    />
                  </Field>
                </FieldGroup>
                <Button type="submit" disabled={busy}>
                  {t("Save group")}
                </Button>
              </form>
            </CardContent>
          </Card>
        }
        dangerZone={
          isNew ? undefined : (
            <div className="flex flex-col gap-3">
              <p className="text-sm text-muted-foreground">
                {t(
                  "Remove all channels from this group before deleting it, including disabled channels.",
                )}
              </p>
              <Button
                type="button"
                variant="destructive"
                className="self-start"
                disabled={busy}
                onClick={() => setConfirmingDelete(true)}
              >
                {t("Delete group")}
              </Button>
            </div>
          )
        }
      />
      <ConfirmDialog
        open={confirmingDelete}
        onOpenChange={setConfirmingDelete}
        title={t("Delete this routing group?")}
        description={t("The group will be removed from the channel list.")}
        destructive
        confirmDisabled={busy}
        onConfirm={confirmDelete}
      />
    </>
  );
}

import { useEffect, useRef, useState } from "react";
import { useParams, useSearchParams } from "react-router";
import { useForm, useWatch } from "react-hook-form";
import { ArrowLeft } from "lucide-react";
import { zodResolver } from "@hookform/resolvers/zod";
import { z } from "zod";
import { toast } from "sonner";
import { AdminDetailShell } from "@/features/admin/components/admin-detail-shell";
import { ConfirmDialog } from "@/components/shared/confirm-dialog";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Field, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { CapabilitiesPage } from "../capabilities/capabilities-page";
import { CapabilityDetailPage } from "../capabilities/capability-detail-page";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { ApiError, controlPlaneMutationErrorMessage } from "@/api/errors";
import {
  useCreateLogicalChannel,
  useDeleteLogicalChannel,
  useLogicalChannel,
  useLogicalChannelWorkspace,
  useRoutingGroups,
  useUpdateLogicalChannel,
  useUpstreamAccesses,
  useUpstreamCredentials,
} from "@/features/admin/api";
import { useI18n } from "@/app/i18n";
import type { LogicalChannelInput } from "@/api/types";
import { useReturnPath, withReturnTo } from "@/lib/page-navigation";
import { useConfigurationDraft } from "@/hooks/use-configuration-draft";

const NONE = "__none__";
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

const schema = z.object({
  group_id: z.string().regex(UUID, "invalid"),
  access_id: z.string().regex(UUID, "invalid"),
  credential_id: z.string().refine((value) => value === NONE || UUID.test(value), "invalid"),
  name: z.string().trim().min(1).max(100),
  enabled: z.boolean(),
});
type FormValues = z.infer<typeof schema>;
const defaults: FormValues = {
  group_id: "",
  access_id: "",
  credential_id: NONE,
  name: "",
  enabled: true,
};

export function LogicalChannelDetailPage({
  id: propId,
  embedded = false,
  onDone,
}: { id?: string; embedded?: boolean; onDone?: () => void } = {}) {
  const routeParams = useParams();
  const id = propId ?? routeParams.id ?? "";
  const isNew = id === "new";
  const returnTo = useReturnPath("/admin/routing/channels");
  const [params, setParams] = useSearchParams();
  const [localView, setLocalView] = useState<"settings" | "capabilities">("settings");
  const [drillCapabilityId, setDrillCapabilityId] = useState<string | null>(null);
  const [pendingTab, setPendingTab] = useState<"settings" | "capabilities" | null>(null);
  const view = embedded
    ? !isNew && localView === "capabilities"
      ? "capabilities"
      : "settings"
    : !isNew && params.get("view") === "capabilities"
      ? "capabilities"
      : "settings";
  const capabilityId = embedded ? drillCapabilityId : params.get("capability");
  const capabilityListParams = new URLSearchParams(params);
  capabilityListParams.delete("capability");
  const editingCapability = view === "capabilities" && Boolean(capabilityId);
  const { t } = useI18n();
  const workspace = useLogicalChannelWorkspace(embedded ? id : undefined);
  const query = useLogicalChannel(embedded ? "" : id);
  const groups = useRoutingGroups();
  const accesses = useUpstreamAccesses();
  const credentials = useUpstreamCredentials();
  const create = useCreateLogicalChannel();
  const update = useUpdateLogicalChannel(id);
  const remove = useDeleteLogicalChannel(id);
  const [confirmingDelete, setConfirmingDelete] = useState(false);
  const [conflict, setConflict] = useState(false);
  const [reloading, setReloading] = useState(false);
  const form = useForm<FormValues>({ resolver: zodResolver(schema), defaultValues: defaults });
  const [groupId, accessId, credentialId, enabled] = useWatch({
    control: form.control,
    name: ["group_id", "access_id", "credential_id", "enabled"],
  });
  const channel = embedded ? workspace.data?.channel : query.data?.data;
  const currentEtag = embedded ? (workspace.data?.channel_etag ?? "") : query.etag;
  const busy = create.isPending || update.isPending || remove.isPending;
  const { navigate, navigationGuard, markSaved } = useConfigurationDraft(
    busy,
    form.formState.isDirty,
  );
  const baselineRef = useRef<unknown>(undefined);
  const access = accesses.data?.find((item) => item.id === accessId);
  const compatibleCredentials = credentials.data?.filter(
    (credential) =>
      credential.id === credentialId ||
      (credential.connector_kind === access?.connector_kind &&
        credential.allowed_base_urls.some(
          (url) => url.replace(/\/+$/, "") === access?.base_url.replace(/\/+$/, ""),
        )),
  );

  useEffect(() => {
    baselineRef.current = undefined;
    form.reset(defaults);
  }, [id, form]);

  useEffect(() => {
    if (!channel) return;
    if (baselineRef.current !== channel) {
      baselineRef.current = channel;
      form.reset({
        group_id: channel.group_id,
        access_id: channel.access_id,
        credential_id: channel.credential_id ?? NONE,
        name: channel.name,
        enabled: channel.enabled,
      });
    }
  }, [channel, form]);

  const switchTab = (nextView: "settings" | "capabilities") => {
    if (nextView === view) return;
    if (view === "settings" && form.formState.isDirty) {
      setPendingTab(nextView);
      return;
    }
    if (embedded) {
      setLocalView(nextView);
      setDrillCapabilityId(null);
    } else {
      setParams((current) => {
        const next = new URLSearchParams(current);
        next.set("view", nextView);
        next.delete("capability");
        next.delete("page");
        return next;
      });
    }
  };

  const reloadLatest = async () => {
    setReloading(true);
    try {
      if (embedded) {
        const result = await workspace.refetch();
        if (result.data) {
          const loaded = result.data.channel;
          baselineRef.current = loaded;
          form.reset({
            group_id: loaded.group_id,
            access_id: loaded.access_id,
            credential_id: loaded.credential_id ?? NONE,
            name: loaded.name,
            enabled: loaded.enabled,
          });
          setConflict(false);
          markSaved();
        }
      } else {
        const result = await query.refetch();
        if (result.data) {
          const loaded = result.data.data;
          baselineRef.current = loaded;
          form.reset({
            group_id: loaded.group_id,
            access_id: loaded.access_id,
            credential_id: loaded.credential_id ?? NONE,
            name: loaded.name,
            enabled: loaded.enabled,
          });
          setConflict(false);
          markSaved();
        }
      }
    } finally {
      setReloading(false);
    }
  };

  const submit = form.handleSubmit(async (values) => {
    const input: LogicalChannelInput = {
      group_id: values.group_id,
      access_id: values.access_id,
      credential_id: values.credential_id === NONE ? null : values.credential_id,
      name: values.name,
      enabled: values.enabled,
    };
    try {
      if (isNew) {
        const result = await create.mutateAsync(input);
        markSaved();
        if (embedded) onDone?.();
        else
          navigate(withReturnTo(`/admin/routing/logical-channels/${result.id}`, returnTo), {
            replace: true,
          });
      } else {
        await update.mutateAsync({ input, ifMatch: currentEtag });
        setConflict(false);
        if (embedded) void workspace.refetch();
      }
      form.reset(values);
      markSaved();
      toast.success(t("Channel saved"));
    } catch (error) {
      if (error instanceof ApiError && error.isConflict) {
        setConflict(true);
      } else {
        toast.error(t(controlPlaneMutationErrorMessage(error, "Could not save logical channel.")));
      }
    }
  });

  const confirmDelete = async () => {
    try {
      await remove.mutateAsync({ ifMatch: currentEtag });
      toast.success(t("Channel deleted"));
      markSaved();
      if (embedded) onDone?.();
      else navigate(returnTo, { replace: true });
    } catch (error) {
      if (error instanceof ApiError && error.isConflict) {
        setConfirmingDelete(false);
        setConflict(true);
      } else {
        toast.error(
          t(controlPlaneMutationErrorMessage(error, "Could not delete logical channel.")),
        );
      }
    }
  };

  return (
    <>
      <AdminDetailShell
        embedded={embedded}
        inDrawer={embedded}
        title={isNew ? t("New channel") : (channel?.name ?? t("Logical channel"))}
        backPath={
          editingCapability
            ? `/admin/routing/logical-channels/${id}?${capabilityListParams}`
            : returnTo
        }
        backLabel={editingCapability ? t("Back to capabilities") : undefined}
        isLoading={!isNew && (embedded ? workspace.isLoading : query.isLoading)}
        error={embedded ? workspace.error : query.error}
        hasData={isNew || Boolean(channel)}
        conflict={conflict ? { onReload: () => void reloadLatest(), reloading } : null}
        navigationGuard={navigationGuard}
        editCard={
          <Tabs
            value={view}
            onValueChange={(value) => switchTab(value as "settings" | "capabilities")}
          >
            <TabsList>
              <TabsTrigger value="settings">{t("Channel settings")}</TabsTrigger>
              <TabsTrigger value="capabilities" disabled={isNew}>
                {t("Channel capabilities")}
              </TabsTrigger>
            </TabsList>
            <TabsContent value="settings">
              <Card>
                <CardHeader>
                  <CardTitle>{t("Channel settings")}</CardTitle>
                  {!isNew && (
                    <CardDescription>
                      <button
                        type="button"
                        className="block underline underline-offset-4 hover:text-foreground"
                        onClick={() => switchTab("capabilities")}
                      >
                        {t("Configure body and header transforms")}
                      </button>
                    </CardDescription>
                  )}
                </CardHeader>
                <CardContent>
                  <form onSubmit={submit} className="flex flex-col gap-5">
                    <FieldGroup>
                      <Field data-invalid={Boolean(form.formState.errors.name)}>
                        <FieldLabel htmlFor="channel-name">{t("Name")}</FieldLabel>
                        <Input
                          id="channel-name"
                          {...form.register("name")}
                          aria-invalid={Boolean(form.formState.errors.name)}
                        />
                        <FieldError errors={[form.formState.errors.name]} />
                      </Field>
                      <Field data-invalid={Boolean(form.formState.errors.group_id)}>
                        <FieldLabel htmlFor="channel-group">{t("Channel group")}</FieldLabel>
                        <Select
                          value={groupId || NONE}
                          onValueChange={(value) =>
                            form.setValue("group_id", value === NONE ? "" : value, {
                              shouldDirty: true,
                            })
                          }
                        >
                          <SelectTrigger
                            id="channel-group"
                            aria-invalid={Boolean(form.formState.errors.group_id)}
                          >
                            <SelectValue placeholder={t("Pick a group")} />
                          </SelectTrigger>
                          <SelectContent>
                            <SelectGroup>
                              <SelectItem value={NONE}>{t("Choose a group")}</SelectItem>
                              {groups.data?.map((group) => (
                                <SelectItem key={group.id} value={group.id}>
                                  {group.name}
                                  {!group.enabled ? ` · ${t("Disabled")}` : ""}
                                </SelectItem>
                              ))}
                            </SelectGroup>
                          </SelectContent>
                        </Select>
                        <FieldError errors={[form.formState.errors.group_id]} />
                      </Field>
                      <Field data-invalid={Boolean(form.formState.errors.access_id)}>
                        <FieldLabel htmlFor="channel-access">{t("Upstream access")}</FieldLabel>
                        <Select
                          value={accessId || NONE}
                          onValueChange={(value) => {
                            form.setValue("access_id", value === NONE ? "" : value, {
                              shouldDirty: true,
                            });
                            form.setValue("credential_id", NONE, { shouldDirty: true });
                          }}
                        >
                          <SelectTrigger
                            id="channel-access"
                            aria-invalid={Boolean(form.formState.errors.access_id)}
                          >
                            <SelectValue placeholder={t("Pick an access")} />
                          </SelectTrigger>
                          <SelectContent>
                            <SelectGroup>
                              <SelectItem value={NONE}>{t("Choose an access")}</SelectItem>
                              {accesses.data?.map((access) => (
                                <SelectItem key={access.id} value={access.id}>
                                  {access.name} (
                                  {access.connector_kind === "general"
                                    ? t("General")
                                    : access.connector_kind}
                                  ){!access.enabled ? ` · ${t("Disabled")}` : ""}
                                </SelectItem>
                              ))}
                            </SelectGroup>
                          </SelectContent>
                        </Select>
                        <FieldError errors={[form.formState.errors.access_id]} />
                      </Field>
                      <Field data-invalid={Boolean(form.formState.errors.credential_id)}>
                        <FieldLabel htmlFor="channel-credential">{t("Credential")}</FieldLabel>
                        <Select
                          value={credentialId}
                          onValueChange={(value) =>
                            form.setValue("credential_id", value, { shouldDirty: true })
                          }
                        >
                          <SelectTrigger
                            id="channel-credential"
                            aria-invalid={Boolean(form.formState.errors.credential_id)}
                          >
                            <SelectValue placeholder={t("Choose a credential")} />
                          </SelectTrigger>
                          <SelectContent>
                            <SelectGroup>
                              <SelectItem value={NONE}>
                                {access?.connector_kind === "codex"
                                  ? t("Choose a credential")
                                  : t("No authentication")}
                              </SelectItem>
                              {compatibleCredentials?.map((credential) => (
                                <SelectItem key={credential.id} value={credential.id}>
                                  {credential.name}
                                  {!credential.enabled ? ` · ${t("Disabled")}` : ""}
                                </SelectItem>
                              ))}
                            </SelectGroup>
                          </SelectContent>
                        </Select>
                        <FieldError errors={[form.formState.errors.credential_id]} />
                      </Field>
                      <Field orientation="horizontal">
                        <FieldLabel htmlFor="channel-enabled">{t("Enabled")}</FieldLabel>
                        <Switch
                          id="channel-enabled"
                          checked={enabled}
                          onCheckedChange={(value) =>
                            form.setValue("enabled", value, { shouldDirty: true })
                          }
                        />
                      </Field>
                    </FieldGroup>
                    <Button type="submit" disabled={busy}>
                      {t("Save channel")}
                    </Button>
                  </form>
                </CardContent>
              </Card>
            </TabsContent>
            {!isNew && (
              <TabsContent value="capabilities" className="flex flex-col gap-5">
                {capabilityId ? (
                  <>
                    {embedded ? (
                      <Button
                        type="button"
                        variant="ghost"
                        size="xs"
                        className="self-start"
                        onClick={() => setDrillCapabilityId(null)}
                      >
                        <ArrowLeft className="size-3.5" data-icon="inline-start" />
                        {t("Back to capabilities")}
                      </Button>
                    ) : null}
                    <CapabilityDetailPage
                      key={`${id}:${capabilityId}`}
                      embedded
                      inDrawer={embedded}
                      channelId={id}
                      capabilityId={capabilityId}
                      onDone={
                        embedded
                          ? () => {
                              setDrillCapabilityId(null);
                              void workspace.refetch();
                            }
                          : undefined
                      }
                    />
                  </>
                ) : (
                  <CapabilitiesPage
                    channelId={id}
                    capabilities={embedded ? workspace.data?.capabilities : undefined}
                    onEditCapability={embedded ? (capId) => setDrillCapabilityId(capId) : undefined}
                    onCreateCapability={embedded ? () => setDrillCapabilityId("new") : undefined}
                  />
                )}
              </TabsContent>
            )}
          </Tabs>
        }
        dangerZone={
          isNew || view !== "settings" ? undefined : (
            <div className="flex flex-col gap-3">
              <p className="text-sm text-muted-foreground">
                {t(
                  "Delete this channel's capabilities first. Their routing candidates are removed automatically.",
                )}
              </p>
              <Button
                type="button"
                variant="destructive"
                className="self-start"
                disabled={busy}
                onClick={() => setConfirmingDelete(true)}
              >
                {t("Delete channel")}
              </Button>
            </div>
          )
        }
      />
      <ConfirmDialog
        open={confirmingDelete}
        onOpenChange={setConfirmingDelete}
        title={t("Delete this logical channel?")}
        description={t("Shared accesses and credentials are kept.")}
        destructive
        confirmDisabled={busy}
        onConfirm={confirmDelete}
      />
      <ConfirmDialog
        open={pendingTab !== null}
        onOpenChange={(nextOpen) => {
          if (!nextOpen) setPendingTab(null);
        }}
        title={t("Discard unsaved changes?")}
        description={t("Your edits on this page will be lost.")}
        confirmLabel={t("Discard changes")}
        destructive
        onConfirm={() => {
          const nextView = pendingTab;
          setPendingTab(null);
          markSaved();
          if (channel) {
            form.reset({
              group_id: channel.group_id,
              access_id: channel.access_id,
              credential_id: channel.credential_id ?? NONE,
              name: channel.name,
              enabled: channel.enabled,
            });
          }
          if (nextView) {
            if (embedded) {
              setLocalView(nextView);
              setDrillCapabilityId(null);
            } else {
              setParams((current) => {
                const next = new URLSearchParams(current);
                next.set("view", nextView);
                next.delete("capability");
                next.delete("page");
                return next;
              });
            }
          }
        }}
      />
    </>
  );
}

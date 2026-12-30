import { allowsCredential, useProviders } from "@/features/admin/providers/api";
import { useEffect, useRef, useState } from "react";
import { useParams, useSearchParams } from "react-router";
import { useForm, useWatch } from "react-hook-form";
import { ArrowLeft, Copy } from "lucide-react";
import { zodResolver } from "@hookform/resolvers/zod";
import { toast } from "sonner";
import { AdminDetailShell } from "@/features/admin/components/admin-detail-shell";
import { ConfirmDialog } from "@/components/shared/confirm-dialog";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import {
  Field,
  FieldDescription,
  FieldError,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "@/components/ui/field";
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
  useChannelCapabilities,
} from "@/features/admin/api";
import { useI18n } from "@/app/i18n";
import { NavigationLink } from "@/components/shared/navigation-link";
import { adminPath, validResourceId } from "@/features/admin/model-setup/model-setup-navigation";
import { ChannelPolicyFields } from "./channel-policy";
import {
  NONE,
  channelSchema,
  defaults,
  channelInput,
  channelValues,
  type FormValues,
} from "./channel-form";
import { usePageOrigin, useReturnPath, withReturnTo } from "@/lib/page-navigation";
import { useConfigurationDraft } from "@/hooks/use-configuration-draft";

type ChannelDetailProps = { id?: string; embedded?: boolean; onDone?: () => void };

export function LogicalChannelDetailPage(props: ChannelDetailProps = {}) {
  const { id: routeId } = useParams();
  const [params] = useSearchParams();
  const id = props.id ?? routeId ?? "";
  const copyFrom = id === "new" && !props.embedded ? validResourceId(params.get("copyFrom")) : null;
  return <ChannelEditor key={`${id}:${copyFrom ?? ""}`} {...props} id={id} copyFrom={copyFrom} />;
}

function ChannelEditor({
  id,
  embedded = false,
  onDone,
  copyFrom,
}: ChannelDetailProps & { id: string; copyFrom: string | null }) {
  const origin = usePageOrigin();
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
  const query = useLogicalChannel(embedded ? "" : (copyFrom ?? id));
  const groups = useRoutingGroups();
  const accesses = useUpstreamAccesses();
  const providers = useProviders();
  const capabilities = useChannelCapabilities(!embedded && !isNew);
  const credentials = useUpstreamCredentials();
  const create = useCreateLogicalChannel();
  const update = useUpdateLogicalChannel(id);
  const remove = useDeleteLogicalChannel(id);
  const [confirmingDelete, setConfirmingDelete] = useState(false);
  const [reloadReason, setReloadReason] = useState<"conflict" | "refresh" | null>(null);
  const [reloading, setReloading] = useState(false);
  const form = useForm<FormValues>({
    resolver: zodResolver(channelSchema(credentials.data)),
    defaultValues: defaults,
  });
  const [groupId, accessId, credentialId, enabled, allowExtraCredits] = useWatch({
    control: form.control,
    name: ["group_id", "access_id", "credential_id", "enabled", "allow_extra_credits"],
  });
  const channel = embedded ? workspace.data?.channel : query.data?.data;
  const currentEtag = embedded ? (workspace.data?.channel_etag ?? "") : query.etag;
  const updating = !isNew && (form.formState.isSubmitting || reloading);
  const busy = create.isPending || updating || remove.isPending;
  const locked = create.isPending || updating || reloadReason === "refresh";
  const { navigate, navigationGuard, markSaved, dirty } = useConfigurationDraft(
    busy,
    form.formState.isDirty,
  );
  const loadedEtag = useRef("");
  const access = accesses.data?.find((item) => item.id === accessId);
  const provider = providers.data?.find((item) => item.id === access?.provider_kind);
  const existing = embedded ? workspace.data?.capabilities : capabilities.data;
  const compatible = (kind: NonNullable<typeof credentials.data>[number]["kind"] | null) =>
    allowsCredential(provider, kind) &&
    (isNew ||
      existing?.every(
        (cap) =>
          cap.channel_id !== id ||
          cap.deleted_at ||
          allowsCredential(provider, kind, cap.settings.operation),
      ));
  const anonymous = compatible(null);
  const compatibleCredentials = credentials.data?.filter(
    (credential) =>
      credential.provider_kind === provider?.id &&
      compatible(credential.kind) &&
      credential.allowed_base_urls.some(
        (url) => url.replace(/\/+$/, "") === access?.base_url.replace(/\/+$/, ""),
      ),
  );
  const validBinding =
    credentialId === NONE
      ? anonymous
      : compatibleCredentials?.some((item) => item.id === credentialId);
  const selectedCredential = credentials.data?.find((item) => item.id === credentialId);

  useEffect(() => {
    if (!channel || dirty || busy || reloadReason || loadedEtag.current === currentEtag) return;
    const values = channelValues(channel);
    form.reset(copyFrom ? { ...values, name: "" } : values);
    loadedEtag.current = currentEtag;
  }, [channel, copyFrom, currentEtag, dirty, busy, reloadReason, form]);

  const headerError = form.formState.errors.upstream_session_header;
  useEffect(() => {
    if (!locked && headerError?.type === "server") headerError.ref?.focus?.();
  }, [locked, headerError]);

  const changeCredential = (value: string | null) => {
    form.setValue("credential_id", value ?? NONE, { shouldDirty: true });
    if (form.formState.errors.upstream_user_agent) {
      void form.trigger("upstream_user_agent");
    }
  };

  const switchTab = (nextView: "settings" | "capabilities") => {
    if (nextView === view || updating) return;
    if (view === "settings" && dirty) {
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
      const result = embedded ? await workspace.refetch() : await query.refetch();
      const latest = result.isSuccess ? result.data : null;
      const etag = latest && ("channel_etag" in latest ? latest.channel_etag : latest.etag);
      if (!latest || !etag) {
        if (reloadReason)
          toast.error(t("Could not reload the channel. Your edits are still here."));
        else setReloadReason("refresh");
        return false;
      }
      form.reset(channelValues("channel" in latest ? latest.channel : latest.data));
      loadedEtag.current = etag;
      setReloadReason(null);
      markSaved();
      return true;
    } finally {
      setReloading(false);
    }
  };

  const submit = async (values: FormValues) => {
    if (!validBinding || busy || reloadReason) return;
    const input = channelInput(values);
    try {
      if (isNew) {
        const result = await create.mutateAsync(input);
        markSaved();
        if (embedded) onDone?.();
        else
          navigate(withReturnTo(`/admin/routing/logical-channels/${result.id}`, returnTo), {
            replace: true,
          });
        form.reset(values);
      } else {
        await update.mutateAsync({ input, ifMatch: loadedEtag.current });
        if (!(await reloadLatest())) return;
      }
      toast.success(t("Channel saved"));
    } catch (error) {
      if (!isNew && error instanceof ApiError && error.isConflict) {
        setReloadReason("conflict");
      } else if (
        error instanceof ApiError &&
        error.isValidation &&
        error.code === "invalid routing configuration" &&
        input.upstream_session_header
      ) {
        form.setError("upstream_session_header", {
          type: "server",
          message:
            "Invalid routing configuration. Check for a reserved header or a conflict with the credential, provider or transforms.",
        });
      } else {
        toast.error(t(controlPlaneMutationErrorMessage(error, "Could not save logical channel.")));
      }
    }
  };

  const confirmDelete = async () => {
    try {
      await remove.mutateAsync({ ifMatch: loadedEtag.current });
      toast.success(t("Channel deleted"));
      markSaved();
      if (embedded) onDone?.();
      else navigate(returnTo, { replace: true });
    } catch (error) {
      if (error instanceof ApiError && error.isConflict) {
        setConfirmingDelete(false);
        setReloadReason("conflict");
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
        title={
          copyFrom
            ? t("Copy channel")
            : isNew
              ? t("New channel")
              : (channel?.name ?? t("Logical channel"))
        }
        headerActions={
          !isNew && channel && view === "settings" ? (
            <NavigationLink
              to={adminPath("/admin/routing/logical-channels/new", {
                copyFrom: channel.id,
                returnTo: origin,
              })}
            >
              <Copy data-icon="inline-start" /> {t("Copy channel")}
            </NavigationLink>
          ) : null
        }
        description={
          copyFrom
            ? t(
                "Enter a new name. Only the saved channel settings are copied, not capabilities or session bindings.",
              )
            : undefined
        }
        backPath={
          editingCapability
            ? `/admin/routing/logical-channels/${id}?${capabilityListParams}`
            : returnTo
        }
        backLabel={editingCapability ? t("Back to capabilities") : undefined}
        isLoading={embedded ? workspace.isLoading : query.isLoading}
        error={reloadReason && channel ? null : embedded ? workspace.error : query.error}
        hasData={(isNew && !copyFrom) || Boolean(channel)}
        conflict={
          reloadReason
            ? {
                title: reloadReason === "refresh" ? t("Channel saved") : undefined,
                description:
                  reloadReason === "refresh"
                    ? t("Could not reload the channel. Your edits are still here.")
                    : undefined,
                onReload: () => void reloadLatest(),
                reloading,
              }
            : null
        }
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
                  <form
                    onSubmit={(event) => void form.handleSubmit(submit)(event)}
                    className="flex flex-col gap-5"
                  >
                    <FieldSet
                      disabled={locked}
                      inert={locked}
                      className="min-w-0 gap-5 @container/field-group"
                    >
                      <FieldLegend className="sr-only">{t("Channel settings")}</FieldLegend>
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
                            changeCredential(NONE);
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
                                <SelectItem
                                  key={access.id}
                                  value={access.id}
                                  disabled={
                                    !providers.data?.some(
                                      (item) => item.id === access.provider_kind,
                                    )
                                  }
                                >
                                  {access.name} (
                                  {providers.data?.find((item) => item.id === access.provider_kind)
                                    ?.display_name ??
                                    `${access.provider_kind} · ${t("Unavailable")}`}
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
                        <Select value={credentialId} onValueChange={changeCredential}>
                          <SelectTrigger
                            id="channel-credential"
                            aria-invalid={Boolean(form.formState.errors.credential_id)}
                          >
                            <SelectValue placeholder={t("Choose a credential")} />
                          </SelectTrigger>
                          <SelectContent>
                            <SelectGroup>
                              <SelectItem value={NONE}>
                                {!anonymous ? t("Choose a credential") : t("No authentication")}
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
                      <Field>
                        <div className="flex items-center justify-between gap-3">
                          <FieldLabel>{t("Session identity mapping")}</FieldLabel>
                          <span
                            className="text-sm text-muted-foreground"
                            data-testid="channel-session-identity-mapping-status"
                          >
                            {credentialId === NONE
                              ? t("Not supported (no credential)")
                              : (selectedCredential?.session_identity_mapping_enabled ??
                                  channel?.session_identity_mapping_enabled)
                                ? t("Enabled")
                                : t("Disabled")}
                          </span>
                        </div>
                        <FieldDescription>
                          {t("Inherited from the bound upstream credential (read-only).")}
                        </FieldDescription>
                      </Field>
                      <ChannelPolicyFields form={form} codex={access?.provider_kind === "codex"} />
                      <Field>
                        <div className="flex items-center justify-between gap-3">
                          <FieldLabel htmlFor="channel-credits">
                            {t("Allow extra Credits")}
                          </FieldLabel>
                          <Switch
                            id="channel-credits"
                            aria-describedby="channel-credits-description"
                            checked={allowExtraCredits}
                            onCheckedChange={(value) =>
                              form.setValue("allow_extra_credits", value, { shouldDirty: true })
                            }
                          />
                        </div>
                        <FieldDescription id="channel-credits-description">
                          {t(
                            provider?.capabilities.quota_read === false
                              ? "This switch cannot check Credits availability in advance. The provider determines actual charges."
                              : "When enabled with Credits available, new sessions still route based on the subscription at the local threshold. Routing can switch to Credits if the subscription runs out or is cooling down. The provider determines actual charges.",
                          )}
                        </FieldDescription>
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
                    </FieldSet>
                    <Button type="submit" disabled={busy || !!reloadReason || !validBinding}>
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
                disabled={busy || !!reloadReason}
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
            form.reset(channelValues(channel));
            loadedEtag.current = currentEtag;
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

import { useCallback, useEffect, useId, useRef, useState } from "react";
import { Link } from "react-router";
import { zodResolver } from "@hookform/resolvers/zod";
import { useForm } from "react-hook-form";
import { useConfigurationDraft } from "@/hooks/use-configuration-draft";
import { z } from "zod";
import { toast } from "sonner";
import { ChevronDown, RefreshCw, RotateCcw, Save } from "lucide-react";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { FieldSet } from "@/components/ui/field";
import { Spinner } from "@/components/ui/spinner";
import { AsyncResource } from "@/components/shared/async-resource";
import { ConfirmDialog } from "@/components/shared/confirm-dialog";
import { PageHeader } from "@/components/shared/page-header";
import { DetailField } from "@/components/shared/detail-field";
import { ApiError } from "@/api/errors";
import {
  type SystemSettingsPatch,
  usePatchSystemSettingsSection,
  useReload,
  useResetSystemSettingsSection,
  useSystemSettings,
} from "@/entities/system";
import { useI18n } from "@/app/i18n";
import { cn } from "@/lib/utils";
import { SETTINGS_NAV_GROUPS, type SettingsSection } from "./settings-sections";
import {
  parseStatusCodes,
  systemSettingsSchema,
  settingsToFormValues,
  type SystemSettingsValues,
  type SystemSettingsVersion,
} from "./system-settings-schema";
import { SettingsChanges } from "./settings-changes";
import {
  ApiHostsSettings,
  TransportSettings,
  WebSocketSettings,
  RequestLimitSettings,
} from "./transport-settings";
import { ReliabilitySettings, TestingSettings, DiagnosticsSettings } from "./health-settings";
import { SessionAffinityCard } from "./session-affinity-card";
import { ModelSyncSettings } from "./model-sync-settings";
import type { SettingsFormProps } from "./settings-fields";

function fieldEditor<S extends SettingsSection, K extends keyof SystemSettingsValues>(
  section: S,
  Form: React.ComponentType<SettingsFormProps>,
  key: K,
) {
  return {
    Form,
    schema: z.object({ [key]: systemSettingsSchema.shape[key] }),
    patch: (values: SystemSettingsValues) => ({ section, input: values[key] }),
  };
}

function sectionEditor(section: SettingsSection): {
  Form: React.ComponentType<SettingsFormProps>;
  schema: z.ZodObject;
  patch: (values: SystemSettingsValues) => SystemSettingsPatch;
} | null {
  switch (section) {
    case "general":
      return {
        Form: ApiHostsSettings,
        schema: systemSettingsSchema.pick({ api_hosts: true }),
        patch: ({ api_hosts }) => ({ section, input: { api_hosts } }),
      };
    case "upstream":
      return fieldEditor(section, TransportSettings, "upstream");
    case "websocket":
      return fieldEditor(section, WebSocketSettings, "websocket");
    case "request-limits":
      return fieldEditor(section, RequestLimitSettings, "request_limits");
    case "reliability":
      return {
        Form: ReliabilitySettings,
        schema: systemSettingsSchema.pick({
          request_retry: true,
          passive_health: true,
          automatic_disable: true,
        }),
        patch: ({ request_retry, passive_health, automatic_disable }) => ({
          section,
          input: {
            request_retry: {
              ...request_retry,
              retryable_status_codes: parseStatusCodes(request_retry.retryable_status_codes),
            },
            passive_health,
            automatic_disable: {
              ...automatic_disable,
              error_status_codes: parseStatusCodes(automatic_disable.error_status_codes),
            },
          },
        }),
      };
    case "testing":
      return fieldEditor(section, TestingSettings, "scheduled_testing");
    case "affinity":
      return fieldEditor(section, SessionAffinityCard, "session_affinity");
    case "diagnostics":
      return fieldEditor(section, DiagnosticsSettings, "diagnostics");
    case "models-sync":
      return fieldEditor(section, ModelSyncSettings, "models_sync");
    case "maintenance":
      return null;
  }
}

function SettingsNavigation({ section }: { section: SettingsSection }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const id = useId();
  return (
    <nav aria-label={t("System settings navigation")} className="min-w-0 lg:sticky lg:top-6">
      <Button
        type="button"
        variant="outline"
        className="w-full justify-between lg:hidden"
        aria-expanded={open}
        aria-controls={id}
        onClick={() => setOpen(!open)}
      >
        {t("System settings")}
        <ChevronDown data-icon="inline-end" className="group-aria-expanded/button:rotate-180" />
      </Button>
      <div
        id={id}
        className={cn("flex min-w-0 flex-col gap-4 max-lg:pt-4", !open && "max-lg:hidden")}
      >
        {SETTINGS_NAV_GROUPS.map((group) => (
          <div key={group.label} className="flex min-w-0 flex-col gap-1.5">
            <p className="px-2 text-xs font-medium text-muted-foreground">{t(group.label)}</p>
            <div className="flex flex-wrap gap-1.5 lg:flex-col lg:gap-0.5">
              {group.items.map((item) => (
                <Link
                  key={item.id}
                  to={`/admin/system/${item.id}`}
                  aria-current={item.id === section ? "page" : undefined}
                  className={cn(
                    "inline-flex items-center rounded-md px-2.5 py-1.5 text-sm font-medium transition-colors lg:w-full",
                    item.id === section
                      ? "bg-muted text-foreground"
                      : "text-muted-foreground hover:bg-muted/50 hover:text-foreground",
                  )}
                >
                  {t(item.label)}
                </Link>
              ))}
            </div>
          </div>
        ))}
      </div>
    </nav>
  );
}

export function SystemPage({ section, label }: { section: SettingsSection; label: string }) {
  const formId = useId();
  const { t } = useI18n();
  const settings = useSystemSettings();
  const patchSection = usePatchSystemSettingsSection();
  const resetSection = useResetSystemSettingsSection();
  const reload = useReload();
  const [correlation, setCorrelation] = useState<string | null>(null);
  const [conflict, setConflict] = useState(false);
  const [discardOpen, setDiscardOpen] = useState(false);
  const [resetOpen, setResetOpen] = useState(false);
  const [reloadingLatest, setReloadingLatest] = useState(false);
  const activeBaselineRef = useRef(settings.data);
  const [initialValues] = useState(() => settings.data && settingsToFormValues(settings.data.data));
  const editor = sectionEditor(section);
  const form = useForm<SystemSettingsValues>({
    resolver: editor
      ? (values, context, options) => {
          const schema = z
            .preprocess((input: SystemSettingsValues) => input, editor.schema)
            .transform((active) => ({ ...values, ...active }));
          return zodResolver(schema)(values, context, options);
        }
      : undefined,
    defaultValues: initialValues,
  });
  const {
    reset,
    formState: { defaultValues, isDirty, isSubmitting },
  } = form;
  const hasSettings = Boolean(settings.data && defaultValues && Object.keys(defaultValues).length);
  const SectionForm = hasSettings ? editor?.Form : null;
  const reloadRequired = conflict || Boolean(hasSettings && settings.error);
  const fieldsLocked = isSubmitting || reloadingLatest || resetSection.isPending;
  const writeBlocked =
    reloadRequired ||
    settings.isPending ||
    patchSection.isPending ||
    resetSection.isPending ||
    reloadingLatest;
  const draft = useConfigurationDraft(fieldsLocked, isDirty);

  const applyFormVersion = useCallback(
    (version: SystemSettingsVersion) => {
      reset(settingsToFormValues(version.data));
    },
    [reset],
  );

  useEffect(() => {
    if (
      settings.data &&
      settings.data !== activeBaselineRef.current &&
      !isDirty &&
      !conflict &&
      !reloadingLatest &&
      !isSubmitting &&
      !patchSection.isPending &&
      !resetSection.isPending
    ) {
      activeBaselineRef.current = settings.data;
      applyFormVersion(settings.data);
    }
  }, [
    settings.data,
    isDirty,
    conflict,
    reloadingLatest,
    isSubmitting,
    patchSection.isPending,
    resetSection.isPending,
    applyFormVersion,
  ]);

  const reloadLatest = async () => {
    setDiscardOpen(false);
    setReloadingLatest(true);
    try {
      const result = await settings.refetch();
      if (result.isSuccess) {
        activeBaselineRef.current = result.data;
        applyFormVersion(result.data);
        setConflict(false);
        draft.markSaved();
      }
    } finally {
      setReloadingLatest(false);
    }
  };

  const save = async (values: SystemSettingsValues) => {
    const activeBaseline = activeBaselineRef.current ?? settings.data;
    if (!editor || !activeBaseline || writeBlocked) return;
    try {
      await patchSection.mutateAsync({
        ...editor.patch(values),
        ifMatch: activeBaseline.etag,
      });
      form.reset(values);
      draft.markSaved();
      toast.success(t("System settings saved and applied."));
    } catch (error) {
      if (error instanceof ApiError && error.isConflict) {
        setConflict(true);
      } else {
        toast.error(error instanceof Error ? error.message : t("Save failed"));
      }
    }
  };

  const confirmReset = async () => {
    const activeBaseline = activeBaselineRef.current ?? settings.data;
    if (section === "maintenance" || !activeBaseline || writeBlocked) return;
    setReloadingLatest(true);
    try {
      const result = await resetSection.mutateAsync({
        section,
        ifMatch: activeBaseline.etag,
      });
      setResetOpen(false);
      const refreshed = await settings.refetch();
      if (refreshed.isSuccess) {
        activeBaselineRef.current = refreshed.data;
        applyFormVersion(refreshed.data);
        setConflict(false);
        draft.markSaved();
        toast.success(
          t("Section restored to defaults ({correlationId}).", {
            correlationId: result.correlation_id,
          }),
        );
      } else {
        toast.error(
          refreshed.error instanceof Error
            ? refreshed.error.message
            : t("The latest version could not be loaded. Your draft has been kept."),
        );
      }
    } catch (error) {
      setResetOpen(false);
      if (error instanceof ApiError && error.isConflict) {
        setConflict(true);
      } else {
        toast.error(error instanceof Error ? error.message : t("Restore defaults failed"));
      }
    } finally {
      setReloadingLatest(false);
    }
  };

  const run = async () => {
    try {
      const result = await reload.mutateAsync();
      setCorrelation(result.correlation_id);
      toast.success(t("Control plane reloaded"));
    } catch (error) {
      toast.error(error instanceof Error ? error.message : t("Reload failed"));
    }
  };

  return (
    <div className="flex min-w-0 flex-col gap-4 md:gap-6">
      {draft.navigationGuard}
      <PageHeader
        title={label}
        actions={
          SectionForm && (
            <>
              <Button
                type="button"
                variant="outline"
                disabled={fieldsLocked || writeBlocked}
                onClick={() => setResetOpen(true)}
              >
                {resetSection.isPending ? (
                  <Spinner data-icon="inline-start" />
                ) : (
                  <RotateCcw data-icon="inline-start" />
                )}
                {t("Restore defaults")}
              </Button>
              <Button
                type="submit"
                aria-label={t("Save system settings")}
                form={formId}
                disabled={fieldsLocked || writeBlocked}
              >
                {patchSection.isPending ? (
                  <Spinner data-icon="inline-start" />
                ) : (
                  <Save data-icon="inline-start" />
                )}
                {t("Save")}
              </Button>
            </>
          )
        }
      />
      <div className="grid min-w-0 items-start gap-4 md:gap-6 lg:grid-cols-[14rem_minmax(0,1fr)]">
        <SettingsNavigation section={section} />

        <div className="flex min-w-0 flex-col gap-6">
          <AsyncResource isLoading={settings.isLoading} error={SectionForm ? null : settings.error}>
            {SectionForm ? (
              <form
                id={formId}
                noValidate
                data-slot="system-settings-columns"
                onSubmit={(event) => {
                  void form.handleSubmit(save)(event);
                }}
                className="flex flex-col gap-6"
              >
                {reloadRequired ? (
                  <Alert variant="destructive">
                    {conflict ? (
                      <AlertTitle>
                        {t("System settings changed elsewhere. Your draft was not saved.")}
                      </AlertTitle>
                    ) : null}
                    <AlertDescription>
                      {settings.error
                        ? t("The latest version could not be loaded. Your draft has been kept.")
                        : t(
                            "Load the latest version before editing again. This will discard your draft.",
                          )}
                    </AlertDescription>
                    <Button
                      type="button"
                      variant="outline"
                      className="justify-self-start"
                      disabled={fieldsLocked}
                      onClick={() => (isDirty ? setDiscardOpen(true) : void reloadLatest())}
                    >
                      {reloadingLatest ? <Spinner data-icon="inline-start" /> : null}
                      {t("Load latest version")}
                    </Button>
                  </Alert>
                ) : null}
                <div className="grid min-w-0 items-start gap-3 xl:grid-cols-[minmax(0,1fr)_minmax(14rem,.35fr)]">
                  <FieldSet disabled={fieldsLocked} className="min-w-0 gap-3">
                    <SectionForm form={form} fieldsLocked={fieldsLocked} />
                  </FieldSet>
                  {isDirty && <SettingsChanges control={form.control} />}
                </div>
              </form>
            ) : null}
          </AsyncResource>

          {section === "maintenance" ? (
            <Card variant="section">
              <CardHeader>
                <CardTitle>{t("Reload control plane")}</CardTitle>
                <CardDescription>
                  {t(
                    "Apply the current configuration now instead of waiting for the next automatic reload.",
                  )}
                </CardDescription>
              </CardHeader>
              <CardContent>
                <div className="flex flex-col gap-4">
                  <Button
                    type="button"
                    className="self-start"
                    onClick={run}
                    disabled={reload.isPending}
                  >
                    {reload.isPending ? (
                      <Spinner data-icon="inline-start" />
                    ) : (
                      <RefreshCw data-icon="inline-start" />
                    )}
                    {t("Reload now")}
                  </Button>
                  {correlation ? (
                    <details className="text-sm">
                      <summary>{t("Operation details")}</summary>
                      <dl className="mt-2">
                        <DetailField label={t("Correlation id")} value={correlation} mono />
                      </dl>
                    </details>
                  ) : null}
                </div>
              </CardContent>
            </Card>
          ) : null}
        </div>
      </div>

      <ConfirmDialog
        open={discardOpen}
        onOpenChange={setDiscardOpen}
        title={t("Discard unsaved changes?")}
        description={t(
          "Load the latest version before editing again. This will discard your draft.",
        )}
        confirmLabel={t("Discard changes")}
        destructive
        onConfirm={() => void reloadLatest()}
      />

      <ConfirmDialog
        open={resetOpen}
        onOpenChange={setResetOpen}
        title={t("Restore {section} to defaults?", { section: t(label) })}
        description={
          section === "general"
            ? t(
                "This restores only this section to server defaults and clears all configured API hosts.",
              )
            : t("This restores only this section to server defaults.")
        }
        confirmLabel={t("Restore defaults")}
        destructive
        onConfirm={() => void confirmReset()}
      />
    </div>
  );
}

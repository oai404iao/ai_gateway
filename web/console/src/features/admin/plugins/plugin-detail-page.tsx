import { useState } from "react";
import { useParams } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { ApiError } from "@/api/errors";
import type { PluginSettingsValues, PluginView } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { AsyncResource } from "@/components/shared/async-resource";
import { PageHeader } from "@/components/shared/page-header";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { StatusBadge } from "@/components/shared/status-badge";
import { getPluginWorkspace, pluginKeys, updatePluginSettings } from "./api";
import { PluginAuthorizationDialog, type PluginAction } from "./authorization-dialog";
import { PluginSettingsForm } from "./settings-form";
import { CONNECTORS_KEY } from "@/features/admin/connectors/api";

export function PluginDetailPage({
  id: propId,
  inDrawer = false,
}: { id?: string; inDrawer?: boolean } = {}) {
  const { id: routeId = "" } = useParams();
  const id = propId ?? routeId;
  const { t } = useI18n();
  const client = useQueryClient();
  const [action, setAction] = useState<PluginAction | null>(null);
  const workspace = useQuery({
    queryKey: pluginKeys.workspace(id),
    queryFn: ({ signal }) => getPluginWorkspace(id, signal),
    enabled: Boolean(id),
    refetchOnWindowFocus: false,
  });
  const plugin = workspace.data?.plugin;
  const settings = workspace.data?.settings;
  const settingsEtag = workspace.data?.settings_etag;
  const save = (values: PluginSettingsValues) => {
    if (!settings || !settingsEtag) return;
    setAction({
      title: "Save plugin settings",
      run: async (token) => {
        try {
          await updatePluginSettings(
            id,
            { schema_version: settings.schema_version, values },
            settingsEtag,
            token,
          );
          toast.success(t("Plugin settings saved and applied."));
        } catch (error) {
          if (!(error instanceof ApiError)) throw error;
          if (error.isConflict) toast.error(t("Plugin changed elsewhere. Reloading."));
          else if (error.code === "settings_committed_reload_failed")
            toast.error(t("Settings saved, but the gateway could not apply them."));
          else throw error;
        }
        setAction(null);
        await Promise.all([
          client.invalidateQueries({ queryKey: pluginKeys.all }),
          client.invalidateQueries({ queryKey: CONNECTORS_KEY }),
        ]);
      },
    });
  };

  return (
    <div className="flex flex-col gap-6">
      {!inDrawer ? <PageHeader title={id} backTo="/admin/plugins" backLabel="Plugins" /> : null}
      <AsyncResource isLoading={workspace.isPending} error={workspace.error}>
        {plugin ? (
          <>
            <PluginVersionCard plugin={plugin} />
            {!plugin.built_in &&
            plugin.artifact_digest &&
            settings &&
            settingsEtag &&
            settings.artifact_digest === plugin.artifact_digest ? (
              <PluginSettingsForm
                key={`${id}:${settingsEtag}`}
                settings={settings}
                saving={Boolean(action)}
                onSave={save}
              />
            ) : null}
          </>
        ) : null}
      </AsyncResource>
      {workspace.error ? (
        <Button variant="outline" onClick={() => void workspace.refetch()}>
          {t("Retry")}
        </Button>
      ) : null}
      {action ? (
        <PluginAuthorizationDialog action={action} onClose={() => setAction(null)} />
      ) : null}
    </div>
  );
}

function PluginVersionCard({ plugin }: { plugin: PluginView }) {
  const { t } = useI18n();
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("Plugin version")}</CardTitle>
        <CardDescription>
          {plugin.built_in
            ? t("Built-in connector. Lifecycle and plugin settings are not editable.")
            : t(
                "The Codex executable is deployed with the gateway. Only its settings can be changed here.",
              )}
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <div className="flex flex-wrap gap-2">
          <StatusBadge value={plugin.status} />
          {plugin.version ? <Badge variant="outline">{plugin.version}</Badge> : null}
          <Badge variant="outline">
            {t("Revision")} {plugin.revision}
          </Badge>
        </div>
        {plugin.error_code ? (
          <Alert variant="destructive">
            <AlertTitle>{t("Plugin unavailable")}</AlertTitle>
            <AlertDescription>
              {plugin.error_code === "reload_failed"
                ? t("Settings saved, but the gateway could not apply them.")
                : plugin.error_code}
            </AlertDescription>
          </Alert>
        ) : null}
        {plugin.artifact_digest ? (
          <details className="text-xs text-muted-foreground">
            <summary className="w-fit cursor-pointer">{t("Executable digest")}</summary>
            <code className="mt-2 block break-all">{plugin.artifact_digest}</code>
          </details>
        ) : null}
      </CardContent>
    </Card>
  );
}

import { useEffect, useState } from "react";
import { useSearchParams } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { RefreshCw, Upload } from "lucide-react";
import { useI18n } from "@/app/i18n";
import { AsyncResource } from "@/components/shared/async-resource";
import { PageHeader } from "@/components/shared/page-header";
import { type Column } from "@/components/shared/resource-table";
import { ResourceDirectory } from "@/features/admin/components/resource-directory";
import { StatusBadge } from "@/components/shared/status-badge";
import { formatDateTime } from "@/lib/dates";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Field, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import type { PluginView } from "@/api/types";
import { discoverPlugins, getPluginJob, installPlugin, listPlugins, pluginKeys } from "./api";
import { PluginAuthorizationDialog, type PluginAction } from "./authorization-dialog";
import { PluginDetailPage } from "./plugin-detail-page";

export function PluginsPage() {
  const { t } = useI18n();
  const client = useQueryClient();
  const [params, setParams] = useSearchParams();
  const [file, setFile] = useState<File | null>(null);
  const [action, setAction] = useState<PluginAction | null>(null);
  const plugins = useQuery({
    queryKey: pluginKeys.all,
    queryFn: ({ signal }) => listPlugins(signal),
  });
  const jobId = params.get("job");
  const job = useQuery({
    queryKey: ["plugin-job", jobId],
    queryFn: ({ signal }) => getPluginJob(jobId!, signal),
    enabled: Boolean(jobId),
    refetchInterval: (query) =>
      ["queued", "running"].includes(query.state.data?.status ?? "") ? 1000 : false,
  });
  useEffect(() => {
    if (job.data?.status === "succeeded")
      void client.invalidateQueries({ queryKey: pluginKeys.all });
  }, [client, job.data?.status]);
  const running = job.data?.status === "queued" || job.data?.status === "running";
  const columns: Column<PluginView>[] = [
    {
      key: "id",
      header: t("Plugin"),
      render: (plugin) => (
        <span className="inline-flex items-center gap-2 font-medium">
          <span>{plugin.id}</span>
          {plugin.built_in ? <Badge variant="outline">{t("Built in")}</Badge> : null}
        </span>
      ),
    },
    {
      key: "version",
      header: t("Version"),
      className: "tabular-nums",
      render: (plugin) => plugin.version ?? "—",
    },
    {
      key: "status",
      header: t("Status"),
      render: (plugin) => <StatusBadge value={plugin.status} />,
    },
    {
      key: "revision",
      header: t("Revision"),
      className: "tabular-nums",
      render: (plugin) => plugin.revision,
    },
  ];
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title="Plugins"
        actions={
          <Button
            variant="outline"
            disabled={Boolean(action) || running}
            onClick={() =>
              setAction({
                title: "Discover plugins",
                run: async (token) => {
                  const result = await discoverPlugins(token);
                  setParams({ job: result.id });
                },
              })
            }
          >
            <RefreshCw data-icon="inline-start" />
            {t("Discover plugins")}
          </Button>
        }
      />
      <Alert>
        <AlertTitle>{t("Trusted native code only")}</AlertTitle>
        <AlertDescription>
          {t(
            "Plugins run with gateway privileges and may crash the process. Installing does not enable a plugin. Disabling does not unload its code.",
          )}
        </AlertDescription>
      </Alert>
      <Card>
        <CardHeader>
          <CardTitle>{t("Install plugin")}</CardTitle>
          <CardDescription>{t("Choose a reviewed .tar.gz package.")}</CardDescription>
        </CardHeader>
        <CardContent>
          <FieldGroup>
            <Field>
              <FieldLabel htmlFor="plugin-package">{t("Plugin package")}</FieldLabel>
              <Input
                id="plugin-package"
                type="file"
                accept=".tar.gz,.tgz,application/gzip"
                disabled={Boolean(action) || running}
                onChange={(event) => setFile(event.target.files?.[0] ?? null)}
              />
            </Field>
            <Button
              className="self-start"
              disabled={!file || Boolean(action) || running}
              onClick={() => {
                if (file)
                  setAction({
                    title: "Install plugin",
                    run: async (token) => {
                      const result = await installPlugin(file, token);
                      setParams({ job: result.id });
                    },
                  });
              }}
            >
              <Upload data-icon="inline-start" />
              {t("Install plugin")}
            </Button>
          </FieldGroup>
        </CardContent>
      </Card>
      {jobId ? (
        <Card>
          <CardHeader>
            <CardTitle>
              {t(
                job.data
                  ? job.data.operation === "install"
                    ? "Installation"
                    : "Discovery"
                  : "Plugin operation",
              )}
            </CardTitle>
            {job.data && (
              <CardDescription>
                {t("Updated")} · {formatDateTime(job.data.updated_at)}
              </CardDescription>
            )}
          </CardHeader>
          <CardContent aria-live="polite">
            <AsyncResource
              isLoading={job.isPending}
              error={job.error}
              onRetry={() => void job.refetch()}
            >
              {job.data ? (
                <div className="flex flex-col gap-2">
                  <StatusBadge
                    value={job.data.status}
                    label={t(job.data.status)}
                    className="self-start"
                  />
                  {job.data.error_code ? (
                    <p>{t("Plugin operation failed ({code}).", { code: job.data.error_code })}</p>
                  ) : null}
                  {job.data.plugin_id ? (
                    <Button
                      type="button"
                      variant="link"
                      className="h-auto self-start p-0 font-medium"
                      onClick={() => {
                        const pluginId = job.data?.plugin_id;
                        if (!pluginId) return;
                        setParams((current) => {
                          const next = new URLSearchParams(current);
                          next.set("edit", pluginId);
                          return next;
                        });
                      }}
                    >
                      {job.data.plugin_id}
                    </Button>
                  ) : null}
                </div>
              ) : null}
            </AsyncResource>
          </CardContent>
        </Card>
      ) : null}
      <AsyncResource
        isLoading={plugins.isPending}
        error={plugins.error}
        onRetry={() => void plugins.refetch()}
        isEmpty={plugins.data?.length === 0}
        emptyTitle="No installed plugins"
      >
        <section className="flex min-w-0 flex-col gap-3">
          <h2 className="text-lg font-semibold tracking-tight">{t("Installed plugins")}</h2>
          <ResourceDirectory
            rows={plugins.data ?? []}
            columns={columns}
            rowKey={(plugin) => plugin.id}
            rowName={(plugin) => plugin.id}
            drawerMode="edit"
            drawerSize="xl"
            editParam="edit"
            renderProperties={(plugin) => (
              <PluginDetailPage key={plugin.id} id={plugin.id} inDrawer />
            )}
          />
        </section>
      </AsyncResource>
      {action ? (
        <PluginAuthorizationDialog action={action} onClose={() => setAction(null)} />
      ) : null}
    </div>
  );
}

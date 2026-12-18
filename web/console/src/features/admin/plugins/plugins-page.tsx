import { useQuery } from "@tanstack/react-query";
import { RefreshCw } from "lucide-react";
import { useI18n } from "@/app/i18n";
import { AsyncResource } from "@/components/shared/async-resource";
import { PageHeader } from "@/components/shared/page-header";
import { type Column } from "@/components/shared/resource-table";
import { ResourceDirectory } from "@/features/admin/components/resource-directory";
import { StatusBadge } from "@/components/shared/status-badge";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import type { PluginView } from "@/api/types";
import { listPlugins, pluginKeys } from "./api";
import { PluginDetailPage } from "./plugin-detail-page";

export function PluginsPage() {
  const { t } = useI18n();
  const plugins = useQuery({
    queryKey: pluginKeys.all,
    queryFn: ({ signal }) => listPlugins(signal),
  });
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
      header: t("Version or digest"),
      className: "tabular-nums",
      render: (plugin) => plugin.version ?? plugin.artifact_digest?.slice(0, 12) ?? "—",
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
        description="The Codex executable is deployed with the gateway. Only its settings can be changed here."
        actions={
          <Button
            variant="outline"
            disabled={plugins.isFetching}
            onClick={() => void plugins.refetch()}
          >
            <RefreshCw data-icon="inline-start" />
            {t("Refresh")}
          </Button>
        }
      />
      <AsyncResource
        isLoading={plugins.isPending}
        error={plugins.error}
        onRetry={() => void plugins.refetch()}
        isEmpty={plugins.data?.length === 0}
        emptyTitle="No configured plugins"
      >
        <section className="flex min-w-0 flex-col gap-3">
          <h2 className="text-lg font-semibold tracking-tight">{t("Configured plugins")}</h2>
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
    </div>
  );
}

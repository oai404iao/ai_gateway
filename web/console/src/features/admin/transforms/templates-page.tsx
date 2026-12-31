import { NavigationLink } from "@/components/shared/navigation-link";
import { AdminListPage } from "@/features/admin/components/admin-list-page";
import { StatusBadge } from "@/components/shared/status-badge";
import { useConfigTemplates } from "@/features/admin/api";
import { formatRelative } from "@/lib/dates";
import { apiFormatLabel } from "@/lib/permissions";
import { useI18n } from "@/app/i18n";
import { ConfigTemplateDetailPage } from "./template-detail-page";

export function ConfigTemplatesPage() {
  const { data, isLoading, error } = useConfigTemplates();
  const { t } = useI18n();
  return (
    <AdminListPage
      title={t("Transform Templates")}
      headerActions={
        <NavigationLink to="/admin/transforms/scripts">{t("JS scripts")}</NavigationLink>
      }
      query={{ data, isLoading, error }}
      rowKey={(template) => template.id}
      rowName={(template) => template.name}
      createLabel={t("New template")}
      drawerSize="xl"
      renderEditor={(template, { close }) => (
        <ConfigTemplateDetailPage key={template.id} id={template.id} embedded onDone={close} />
      )}
      renderCreator={({ close }) => (
        <ConfigTemplateDetailPage key="new" id="new" embedded onDone={close} />
      )}
      columns={[
        {
          key: "name",
          header: t("Name"),
          render: (template) => <span className="font-medium">{template.name}</span>,
        },
        {
          key: "description",
          header: t("Description"),
          render: (template) => template.description ?? "—",
        },
        {
          key: "format",
          header: t("API format"),
          render: (template) =>
            template.api_format === null ? t("All formats") : apiFormatLabel(template.api_format),
        },
        {
          key: "enabled",
          header: t("Enabled"),
          render: (template) => <StatusBadge value={template.enabled} />,
        },
        {
          key: "updated",
          header: t("Updated"),
          render: (template) => formatRelative(template.updated_at),
        },
      ]}
    />
  );
}

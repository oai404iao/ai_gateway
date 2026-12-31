import { AdminListPage } from "@/features/admin/components/admin-list-page";
import { useI18n } from "@/app/i18n";
import { formatRelative } from "@/lib/dates";
import { library, useScripts } from "./api";

export default function ScriptsPage() {
  const query = useScripts();
  const { t } = useI18n();
  return (
    <AdminListPage
      title={t("JS scripts")}
      backTo="/admin/transforms/templates"
      query={query}
      rowKey={(s) => s.id}
      rowName={(s) => s.name}
      detailPath={(s) => `${library}/${s.id}`}
      createPath={`${library}/new`}
      createLabel={t("New script")}
      columns={[
        { key: "name", header: t("Name"), render: (s) => s.name },
        {
          key: "active",
          header: t("Active version"),
          render: (s) => (s.active_version ? `v${s.active_version}` : t("Inactive")),
        },
        {
          key: "draft",
          header: t("Draft"),
          render: (s) => (s.has_draft_changes ? t("Unpublished changes") : "—"),
        },
        { key: "refs", header: t("Bindings"), render: (s) => s.reference_count },
        { key: "updated", header: t("Updated"), render: (s) => formatRelative(s.updated_at) },
      ]}
    />
  );
}

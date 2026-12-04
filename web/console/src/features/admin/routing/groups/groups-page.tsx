import { AdminListPage } from "@/features/admin/components/admin-list-page";
import { useRoutingGroups } from "@/features/admin/api";
import { StatusBadge } from "@/components/shared/status-badge";
import { useI18n } from "@/app/i18n";
import { GroupDetailPage } from "./group-detail-page";

export function GroupsPage({ embedded = false }: { embedded?: boolean } = {}) {
  const query = useRoutingGroups();
  const { t } = useI18n();
  return (
    <AdminListPage
      embedded={embedded}
      title={t("Channel groups")}
      query={query}
      rowKey={(group) => group.id}
      rowName={(group) => group.name}
      createLabel={t("New group")}
      renderEditor={(group, { close }) => (
        <GroupDetailPage key={group.id} id={group.id} embedded onDone={close} />
      )}
      renderCreator={({ close }) => <GroupDetailPage key="new" id="new" embedded onDone={close} />}
      columns={[
        { key: "name", header: t("Name"), render: (group) => group.name },
        {
          key: "enabled",
          header: t("Enabled"),
          render: (group) => <StatusBadge value={group.enabled} />,
        },
      ]}
    />
  );
}

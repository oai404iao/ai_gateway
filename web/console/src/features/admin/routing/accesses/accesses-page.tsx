import { useProviders } from "@/features/admin/providers/api";
import { AdminListPage } from "@/features/admin/components/admin-list-page";
import { useUpstreamAccesses } from "@/features/admin/api";
import { StatusBadge } from "@/components/shared/status-badge";
import { useI18n } from "@/app/i18n";
import { AccessDetailPage } from "./access-detail-page";

export function AccessesPage() {
  const providers = useProviders();
  const query = useUpstreamAccesses();
  const { t } = useI18n();
  return (
    <AdminListPage
      title={t("Upstream accesses")}
      query={query}
      rowKey={(access) => access.id}
      rowName={(access) => access.name}
      searchText={(access) =>
        `${access.name} ${access.provider_kind} ${access.transport_kind} ${access.base_url}`
      }
      createLabel={t("New access")}
      renderEditor={(access, { close }) => (
        <AccessDetailPage key={access.id} id={access.id} embedded onDone={close} />
      )}
      renderCreator={({ close }) => <AccessDetailPage key="new" id="new" embedded onDone={close} />}
      columns={[
        { key: "name", header: t("Name"), render: (access) => access.name },
        {
          key: "provider",
          header: t("Provider"),
          render: (access) =>
            providers.data?.find((item) => item.id === access.provider_kind)?.display_name ??
            `${access.provider_kind} · ${t("Unavailable")}`,
        },
        {
          key: "transport",
          header: t("Transport"),
          render: (access) => (access.transport_kind === "rust" ? "Rust" : "Go"),
        },
        { key: "base-url", header: "Base URL", render: (access) => access.base_url },
        {
          key: "enabled",
          header: t("Enabled"),
          render: (access) => <StatusBadge value={access.enabled} />,
        },
      ]}
    />
  );
}

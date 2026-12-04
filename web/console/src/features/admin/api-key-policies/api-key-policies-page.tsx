import { AdminListPage } from "@/features/admin/components/admin-list-page";
import { StatusBadge } from "@/components/shared/status-badge";
import { useApiKeyPolicies } from "@/features/admin/api";
import { formatRelative } from "@/lib/dates";
import { formatInteger } from "@/lib/formatters";
import { useI18n } from "@/app/i18n";
import { ApiKeyPolicyDetailPage } from "./policy-detail-page";

export function ApiKeyPoliciesPage() {
  const { data, isLoading, error } = useApiKeyPolicies();
  const { t } = useI18n();
  return (
    <AdminListPage
      title={t("API Key Policies")}
      query={{ data, isLoading, error }}
      rowKey={(policy) => policy.id}
      rowName={(policy) => policy.name}
      createLabel={t("New policy")}
      renderEditor={(policy, { close }) => (
        <ApiKeyPolicyDetailPage key={policy.id} id={policy.id} embedded onDone={close} />
      )}
      renderCreator={({ close }) => (
        <ApiKeyPolicyDetailPage key="new" id="new" embedded onDone={close} />
      )}
      columns={[
        {
          key: "name",
          header: t("Name"),
          render: (policy) => <span className="font-medium">{policy.name}</span>,
        },
        {
          key: "groups",
          header: t("Channel groups"),
          className: "text-right tabular-nums",
          render: (policy) => formatInteger(policy.allowed_group_ids.length),
        },
        {
          key: "channels",
          header: t("Individual channels"),
          className: "text-right tabular-nums",
          render: (policy) => formatInteger(policy.allowed_channel_ids.length),
        },
        {
          key: "enabled",
          header: t("Enabled"),
          render: (policy) => <StatusBadge value={policy.enabled} />,
        },
        {
          key: "updated",
          header: t("Updated"),
          render: (policy) => formatRelative(policy.updated_at),
        },
      ]}
    />
  );
}

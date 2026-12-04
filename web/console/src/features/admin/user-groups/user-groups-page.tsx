import { Badge } from "@/components/ui/badge";
import { AdminListPage } from "@/features/admin/components/admin-list-page";
import { useApiKeyPolicies, useUserGroups } from "@/features/admin/api";
import { formatRelative } from "@/lib/dates";
import { roleLabel } from "@/lib/permissions";
import { useI18n } from "@/app/i18n";
import { UserGroupDetailPage } from "./user-group-detail-page";

export function UserGroupsPage() {
  const groups = useUserGroups();
  const policies = useApiKeyPolicies();
  const { t } = useI18n();

  const policyName = (id: string | null) =>
    id ? (policies.data?.find((policy) => policy.id === id)?.name ?? t("Unavailable")) : t("None");

  return (
    <AdminListPage
      title={t("User Groups")}
      query={{
        data: groups.data,
        isLoading: groups.isLoading || policies.isLoading,
        error: groups.error ?? policies.error,
      }}
      rowKey={(group) => group.id}
      rowName={(group) => group.name}
      createLabel={t("New user group")}
      renderEditor={(group, { close }) => (
        <UserGroupDetailPage key={group.id} id={group.id} embedded onDone={close} />
      )}
      renderCreator={({ close }) => (
        <UserGroupDetailPage key="new" id="new" embedded onDone={close} />
      )}
      columns={[
        {
          key: "name",
          header: t("Name"),
          render: (group) => (
            <span className="flex items-center gap-2">
              <span className="font-medium">{group.name}</span>
              {group.system_role ? (
                <Badge variant="secondary">
                  {t("Default for {role}", {
                    role: roleLabel(group.system_role),
                  })}
                </Badge>
              ) : null}
            </span>
          ),
        },
        {
          key: "members",
          header: t("Members"),
          render: (group) => group.member_count,
        },
        {
          key: "policy",
          header: t("Default API key policy"),
          render: (group) => policyName(group.default_api_key_policy_id),
        },
        {
          key: "updated",
          header: t("Updated"),
          render: (group) => formatRelative(group.updated_at),
        },
      ]}
    />
  );
}

import { AdminListPage } from "@/features/admin/components/admin-list-page";
import { useOperationRules, useRoutingProfiles } from "@/features/admin/api";
import { StatusBadge } from "@/components/shared/status-badge";
import { useI18n } from "@/app/i18n";
import { apiOperationLabel } from "@/lib/permissions";
import { OperationRuleDetailPage } from "./operation-rule-detail-page";

export function OperationRulesPage() {
  const query = useOperationRules();
  const profiles = useRoutingProfiles();
  const { t } = useI18n();
  const profileName = (profileId: string) =>
    profiles.data?.find((profile) => profile.id === profileId)?.model_display_name ??
    t("Unavailable");
  return (
    <AdminListPage
      title={t("Operation rules")}
      query={query}
      rowKey={(rule) => rule.id}
      rowName={(rule) =>
        `${profileName(rule.model_routing_profile_id)} · ${apiOperationLabel(rule.operation)}`
      }
      searchText={(rule) => `${profileName(rule.model_routing_profile_id)} ${rule.operation}`}
      drawerSize="xl"
      createLabel={t("New operation rule")}
      renderEditor={(rule, { close }) => (
        <OperationRuleDetailPage key={rule.id} ruleId={rule.id} inDrawer onDone={close} />
      )}
      renderCreator={({ close }) => (
        <OperationRuleDetailPage key="new" ruleId="new" inDrawer onDone={close} />
      )}
      columns={[
        {
          key: "profile",
          header: t("Routing profile"),
          render: (rule) => profileName(rule.model_routing_profile_id),
        },
        {
          key: "operation",
          header: t("Operation"),
          render: (rule) => apiOperationLabel(rule.operation),
        },
        {
          key: "tiers",
          header: t("Tiers"),
          render: (rule) => String(rule.routing_tiers.length),
        },
        {
          key: "candidates",
          header: t("Candidates"),
          render: (rule) =>
            String(rule.routing_tiers.reduce((count, tier) => count + tier.candidates.length, 0)),
        },
        {
          key: "enabled",
          header: t("Enabled"),
          render: (rule) => <StatusBadge value={rule.enabled} />,
        },
      ]}
    />
  );
}

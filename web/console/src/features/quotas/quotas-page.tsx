import { useState } from "react";
import { History } from "lucide-react";
import type { SelfQuotaCredentialView } from "@/api/types";
import { QuotaWindow } from "@/features/admin/providers/quota/quota-summary";
import { QuotaHistory } from "@/features/admin/providers/quota/quota-history";
import { useI18n } from "@/app/i18n";
import { AsyncResource } from "@/components/shared/async-resource";
import { PageHeader } from "@/components/shared/page-header";
import { ResourceTable, type Column } from "@/components/shared/resource-table";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { useOwnQuotas } from "./api";
import { formatDateTime } from "@/lib/dates";
import { resourceLabels } from "@/lib/resource-labels";

function formatPlanType(planType: string | null | undefined, fallback: string) {
  if (!planType) return fallback;
  return planType.charAt(0).toUpperCase() + planType.slice(1);
}

export function QuotasPage() {
  const { t } = useI18n();
  const quotas = useOwnQuotas();
  const [historyCredential, setHistoryCredential] = useState<{ id: string; label: string } | null>(
    null,
  );
  const accounts = quotas.data ?? [];
  const accountLabels = resourceLabels(
    accounts.map((account) => ({
      id: account.id,
      name:
        accounts.length > 1 && account.plan_type
          ? `${t("Subscription account")} · ${account.plan_type}`
          : t("Subscription account"),
    })),
  );
  const columns: Column<SelfQuotaCredentialView>[] = [
    {
      key: "name",
      header: t("Name"),
      render: (credential) => accountLabels.get(credential.id)!,
    },
    {
      key: "subscription",
      header: t("Subscription"),
      render: (credential) => (
        <Badge variant="secondary">{formatPlanType(credential.plan_type, t("Unknown"))}</Badge>
      ),
    },
    {
      key: "limits",
      header: t("Quota"),
      render: (credential) => (
        <div className="flex flex-col gap-2 text-sm whitespace-normal">
          {credential.limits.length
            ? credential.limits.map((limit) => <QuotaWindow key={limit.id} limit={limit} />)
            : t("Not checked")}
        </div>
      ),
    },
    {
      key: "last-checked",
      header: t("Last checked"),
      render: (credential) => {
        const isStale =
          credential.fresh_until != null &&
          Date.parse(credential.fresh_until) <= quotas.dataUpdatedAt;
        return (
          <div className="flex flex-wrap items-center gap-1.5">
            <span>{formatDateTime(credential.observed_at)}</span>
            {isStale ? <Badge variant="warning">{t("Stale")}</Badge> : null}
          </div>
        );
      },
    },
    {
      key: "actions",
      header: t("Quota history"),
      pinned: true,
      render: (credential) => {
        const label = accountLabels.get(credential.id)!;
        return (
          <Button
            size="sm"
            variant="outline"
            aria-label={t("View quota history for {name}", {
              name: label,
            })}
            onClick={() => setHistoryCredential({ id: credential.id, label })}
          >
            <History data-icon="inline-start" />
            {t("Quota history")}
          </Button>
        );
      },
    },
  ];

  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("Subscription quotas")} />
      <AsyncResource
        isLoading={quotas.isLoading}
        error={quotas.error}
        isEmpty={(quotas.data?.length ?? 0) === 0}
        emptyTitle={t("No subscription quota access")}
        emptyDescription={t(
          "Ask an administrator to give your user group access to a subscription quota group.",
        )}
      >
        <div className="flex flex-col gap-6">
          <Card variant="section" className="min-w-0">
            <CardHeader>
              <CardTitle>{t("Subscription accounts")}</CardTitle>
            </CardHeader>
            <CardContent>
              <ResourceTable
                columns={columns}
                rows={accounts}
                rowKey={(credential) => credential.id}
                pagination={false}
              />
            </CardContent>
          </Card>
        </div>
      </AsyncResource>
      {historyCredential && (
        <QuotaHistory personal {...historyCredential} onClose={() => setHistoryCredential(null)} />
      )}
    </div>
  );
}

import { useI18n } from "@/app/i18n";
import { AsyncResource } from "@/components/shared/async-resource";
import { ResourceTable } from "@/components/shared/resource-table";
import {
  Dialog,
  DialogContent,
  DialogTitle,
  DialogHeader,
  DialogDescription,
} from "@/components/ui/dialog";
import { formatDateTime } from "@/lib/dates";
import { formatEstimatedQuotaTotal, formatUsd } from "@/lib/formatters";
import { useQuotaHistory } from "./api";
import { usageLabel } from "./format";

export function QuotaHistory({
  personal = false,
  id,
  label,
  onClose,
}: {
  personal?: boolean;
  id: string;
  label: string;
  onClose: () => void;
}) {
  const { t } = useI18n();
  const history = useQuotaHistory(id, personal);
  const periods = history.data?.periods ?? [];
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="max-h-[calc(100svh-2rem)] overflow-y-auto sm:max-w-4xl">
        <DialogHeader>
          <DialogTitle>{t("Quota window history for {label}", { label })}</DialogTitle>
          <DialogDescription>
            {t("The latest 100 reported periods. Missing boundaries are unknown.")}
          </DialogDescription>
        </DialogHeader>
        <AsyncResource
          isLoading={history.isLoading}
          error={history.error}
          isEmpty={!periods.length}
          emptyTitle={t("No quota window history")}
        >
          <ResourceTable
            rows={periods}
            rowKey={(p) => JSON.stringify([p.resource_id, p.period_start, p.period_end])}
            columns={[
              { key: "resource", header: t("Resource"), render: (p) => p.resource_id },
              {
                key: "start",
                header: t("Period start"),
                render: (p) => formatDateTime(p.period_start),
              },
              { key: "end", header: t("Period end"), render: (p) => formatDateTime(p.period_end) },
              { key: "usage", header: t("Usage"), render: (p) => usageLabel(p) },
              {
                key: "spend",
                header: t("Period spend"),
                render: (p) => formatUsd(p.cost_amount),
              },
              {
                key: "estimated",
                header: t("Estimated total quota"),
                render: (p) =>
                  formatEstimatedQuotaTotal(
                    p.cost_amount,
                    p.used_ratio != null ? Number(p.used_ratio) * 100 : null,
                  ),
              },
              {
                key: "observed",
                header: t("Observed at"),
                render: (p) => formatDateTime(p.observed_at),
              },
            ]}
          />
        </AsyncResource>
      </DialogContent>
    </Dialog>
  );
}

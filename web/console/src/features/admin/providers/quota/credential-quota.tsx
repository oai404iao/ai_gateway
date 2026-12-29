import { useState } from "react";
import { formatDateTime } from "@/lib/dates";
import { History, RefreshCw, RotateCcw } from "lucide-react";
import { toast } from "sonner";
import { useI18n } from "@/app/i18n";
import { ConfirmDialog } from "@/components/shared/confirm-dialog";
import { Button } from "@/components/ui/button";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { useCredentialQuota, useRefreshCredentialQuota, useResetCredentialQuota } from "./api";
import { QuotaHistory } from "./quota-history";
import { QuotaSummary } from "./quota-summary";

export function CredentialQuotaPanel({
  id,
  label,
  canReset,
}: {
  id: string;
  label: string;
  canReset: boolean;
}) {
  const { t } = useI18n();
  const quota = useCredentialQuota(id);
  const refresh = useRefreshCredentialQuota(id);
  const reset = useResetCredentialQuota(id);
  const [historyOpen, setHistoryOpen] = useState(false);
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const snapshot = quota.data?.snapshot;
  const freshUntil = quota.data?.fresh_until;
  const resets = snapshot?.benefits?.filter((item) => item.kind === "quota_reset") ?? [];
  const benefit = resets.find((item) => item.id === selectedId);
  const busy = refresh.isPending || reset.isPending;
  const canRedeem = (item: typeof benefit, now: number) =>
    Boolean(
      item &&
      item.status === "available" &&
      (item.available_count ?? 0) > 0 &&
      (!item.expires_at || Date.parse(item.expires_at) > now) &&
      freshUntil &&
      Date.parse(freshUntil) > now &&
      !busy &&
      !quota.isError,
    );
  function redeem(now: number) {
    setSelectedId(null);
    if (!benefit || !canRedeem(benefit, now)) {
      toast.error(t("No reset credit is available."));
      return;
    }
    reset.mutate(benefit.id, {
      onError: () => toast.error(t("Redemption unconfirmed. Refresh quota before trying again.")),
      onSuccess: (result) => {
        if (result.outcome === "unknown") {
          toast.warning(t("Redemption unconfirmed. Refresh quota before trying again."));
          return;
        }
        const message =
          result.outcome === "reset"
            ? t("Reset credit consumed.")
            : result.outcome === "nothing_to_reset"
              ? t("No active quota window needed a reset.")
              : result.outcome === "no_credit"
                ? t("No reset credit is available.")
                : t("This reset request was already redeemed.");
        if (!result.quota_refreshed)
          toast.warning(t("{message} Refresh quota again to verify the result.", { message }));
        else if (result.outcome === "reset")
          toast.success(
            t("{message} {count} windows reset.", { message, count: result.windows_reset }),
          );
        else toast.info(message);
      },
    });
  }
  const actions = [
    {
      name: t("View quota history for {label}", { label }),
      icon: History,
      run: () => setHistoryOpen(true),
      disabled: false,
    },
    {
      name: t("Refresh quota for {label}", { label }),
      icon: RefreshCw,
      run: () =>
        refresh.mutate(undefined, {
          onSuccess: () => toast.success(t("Quota refreshed.")),
          onError: (error) => toast.error(error.message),
        }),
      disabled: busy,
    },
    ...(canReset
      ? resets.map((item) => ({
          name: t("Reset quota with a credit for {label}", {
            label: resets.length === 1 ? label : `${label} · ${item.id}`,
          }),
          icon: RotateCcw,
          run: () => setSelectedId(item.id),
          disabled: !canRedeem(item, quota.dataUpdatedAt),
        }))
      : []),
  ];
  return (
    <div className="flex min-w-48 flex-col gap-2 text-xs wrap-anywhere whitespace-normal">
      <div className="flex flex-wrap gap-1">
        {actions.map(({ name, icon: Icon, run, disabled }) => (
          <Tooltip key={name} disableHoverablePopup>
            <TooltipTrigger
              render={
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-sm"
                  aria-label={name}
                  disabled={disabled}
                  onClick={run}
                />
              }
            >
              <Icon />
            </TooltipTrigger>
            <TooltipContent>{name}</TooltipContent>
          </Tooltip>
        ))}
      </div>
      {quota.error ? (
        <p role="alert">{quota.error.message}</p>
      ) : snapshot ? (
        <QuotaSummary snapshot={snapshot} />
      ) : (
        <p>{t(quota.isLoading ? "Loading…" : "Not checked")}</p>
      )}
      {freshUntil && (
        <p className="text-muted-foreground">
          {t(
            Date.parse(freshUntil) <= quota.dataUpdatedAt
              ? "Snapshot stale since {time}"
              : "Snapshot fresh until {time}",
            { time: formatDateTime(freshUntil) },
          )}
        </p>
      )}
      {quota.data?.last_error_code && (
        <p className="text-destructive">{quota.data.last_error_code}</p>
      )}
      {historyOpen && <QuotaHistory id={id} label={label} onClose={() => setHistoryOpen(false)} />}
      <ConfirmDialog
        open={selectedId !== null}
        onOpenChange={(open) => {
          if (!open) setSelectedId(null);
        }}
        title={t("Consume a reset credit?")}
        description={t(
          "This may consume one reset credit for {label} and restart applicable windows. Available credits: {count}.",
          { label: `${label} · ${selectedId}`, count: benefit?.available_count ?? t("Unknown") },
        )}
        confirmLabel={t("Consume reset credit")}
        confirmDisabled={!canRedeem(benefit, quota.dataUpdatedAt)}
        onConfirm={() => redeem(Date.now())}
      />
    </div>
  );
}

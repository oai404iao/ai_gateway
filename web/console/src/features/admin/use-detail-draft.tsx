import { useEffectEvent, useLayoutEffect, useState } from "react";
import type { UseQueryResult } from "@tanstack/react-query";
import { useI18n } from "@/app/i18n";
import { ConfirmDialog } from "@/components/shared/confirm-dialog";
import { ConflictBanner } from "@/components/shared/conflict-banner";

export type DetailEditorProps = { id: string; embedded?: boolean; onDone?: () => void };

type Version<T> = { data: T; etag: string };

export function useDetailDraft<T>(
  { data, error, refetch }: Pick<UseQueryResult<Version<T>>, "data" | "error" | "refetch">,
  dirty: boolean,
  saving: boolean,
  reset: (record: T) => void,
) {
  const { t } = useI18n();
  const [baseline, setBaseline] = useState<Version<T>>();
  const [reloadReason, setReloadReason] = useState<"conflict" | "saved" | null>(null);
  const [discardOpen, setDiscardOpen] = useState(false);
  const [reloading, setReloading] = useState(false);
  const pending = saving || reloading;
  const blocked = pending || reloadReason !== null;

  if (data && data !== baseline && !dirty && !blocked) setBaseline(data);
  const resetFields = useEffectEvent(reset);
  useLayoutEffect(() => {
    if (baseline) resetFields(baseline.data);
  }, [baseline]);

  const reload = async (afterSave: boolean) => {
    setDiscardOpen(false);
    setReloading(true);
    try {
      const result = await refetch({ cancelRefetch: !afterSave });
      if (result.isSuccess) {
        if (result.data === baseline) reset(result.data.data);
        else setBaseline(result.data);
        setReloadReason(null);
      } else if (afterSave) {
        setReloadReason("saved");
      }
    } finally {
      setReloading(false);
    }
  };

  const conflict = reloadReason && (
    <>
      <ConflictBanner
        title={reloadReason === "saved" ? t("Reload required") : undefined}
        description={
          error || reloadReason === "saved"
            ? t("The latest version could not be loaded. Your draft has been kept.")
            : undefined
        }
        onReload={() => (dirty ? setDiscardOpen(true) : void reload(false))}
        reloading={reloading}
      />
      <ConfirmDialog
        open={discardOpen}
        onOpenChange={setDiscardOpen}
        title={t("Discard unsaved changes?")}
        description={t(
          "Load the latest version before editing again. This will discard your draft.",
        )}
        confirmLabel={t("Discard changes")}
        destructive
        onConfirm={() => void reload(false)}
      />
    </>
  );

  return {
    baseline,
    blocked,
    pending,
    conflict,
    error: reloadReason && data ? null : error,
    showConflict: () => setReloadReason("conflict"),
    refreshAfterSave: () => reload(true),
  };
}

import { useEffect, useState } from "react";
import { toast } from "sonner";
import { useI18n } from "@/app/i18n";

export function useLogCopy(requestId: string | null) {
  const { t } = useI18n();
  const [copiedId, setCopiedId] = useState<string | null>(null);
  useEffect(() => {
    if (!copiedId) return;
    const timer = window.setTimeout(() => setCopiedId(null), 1_500);
    return () => window.clearTimeout(timer);
  }, [copiedId]);

  async function copy(text: string) {
    try {
      await navigator.clipboard.writeText(text);
      setCopiedId(requestId);
    } catch {
      toast.error(t("Copy failed"));
    }
  }
  return { copied: requestId !== null && requestId === copiedId, copy };
}

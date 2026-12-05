import { AlertTriangle, RotateCw } from "lucide-react";
import { useI18n } from "@/app/i18n";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";

export interface ConflictBannerProps {
  title?: string;
  description?: string;
  onReload: () => void;
  reloading?: boolean;
}

export function ConflictBanner({
  title,
  description,
  onReload,
  reloading = false,
}: ConflictBannerProps) {
  const { t } = useI18n();
  return (
    <Alert variant="destructive" className="items-start">
      <AlertTriangle className="size-4" />
      <div className="flex flex-1 flex-col gap-2">
        <AlertTitle>{title ?? t("This record was updated elsewhere")}</AlertTitle>
        <AlertDescription>
          {description ??
            t(
              "Your edits are still preserved below. Reload the latest version to get the current ETag before saving again.",
            )}
        </AlertDescription>
        <div>
          <Button type="button" variant="outline" size="xs" disabled={reloading} onClick={onReload}>
            <RotateCw className="size-3" data-icon="inline-start" />
            {reloading ? t("Reloading…") : t("Reload latest")}
          </Button>
        </div>
      </div>
    </Alert>
  );
}

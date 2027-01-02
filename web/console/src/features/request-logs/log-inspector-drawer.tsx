import { useState } from "react";
import { Check, Copy } from "lucide-react";
import { useI18n } from "@/app/i18n";
import { AsyncResource } from "@/components/shared/async-resource";
import { ContextDrawer } from "@/components/shared/context-drawer";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { formatDateTime } from "@/lib/dates";
import { outcomeLabel } from "@/lib/permissions";
import { useSession } from "@/lib/use-session";
import { useRequestLog } from "./api";
import { RequestLogDiagnosticsPanel } from "./log-diagnostics-panel";
import { LogOverview } from "./log-overview";
import { useLogCopy } from "./use-log-copy";

export interface LogInspectorDrawerProps {
  basePath: string;
  selectedId: string | null;
  isSystemView: boolean;
  index: number;
  totalCount: number;
  onClose: () => void;
  onPrevious: () => void;
  onNext: () => void;
}

export function LogInspectorDrawer({
  basePath,
  selectedId,
  isSystemView,
  index,
  totalCount,
  onClose,
  onPrevious,
  onNext,
}: LogInspectorDrawerProps) {
  const { t } = useI18n();
  const { user } = useSession();
  const isAdmin = user?.role === "admin";
  const detail = useRequestLog(basePath, selectedId);
  const log = detail.data;
  const title = log ? `${t("Request log")} · ${log.client_model}` : t("Request log");
  const { copied, copy } = useLogCopy(selectedId);
  const [activeTab, setActiveTab] = useState<"overview" | "diagnostics">("overview");
  const currentTab = selectedId ? activeTab : "overview";
  const handleClose = () => {
    setActiveTab("overview");
    onClose();
  };

  const overviewContent = (
    <AsyncResource
      isLoading={detail.isLoading}
      error={detail.error}
      fallback={
        <div className="grid grid-cols-2 gap-x-3 gap-y-4">
          {[0, 1, 2, 3, 4, 5].map((cell) => (
            <Skeleton key={cell} className="h-10 w-full" />
          ))}
        </div>
      }
    >
      {log && <LogOverview log={log} isSystemView={isSystemView} />}
    </AsyncResource>
  );

  return (
    <ContextDrawer
      open={Boolean(selectedId)}
      onClose={handleClose}
      className="data-[side=right]:w-full"
      ariaLabel={title}
      title={
        <span className="line-clamp-3 whitespace-normal wrap-anywhere" title={title}>
          {title}
        </span>
      }
      subtitle={
        log && (
          <span className="flex flex-wrap gap-x-2 whitespace-normal">
            <span>{outcomeLabel(log.outcome)}</span>{" "}
            <time dateTime={log.started_at}>{formatDateTime(log.started_at, true)}</time>
          </span>
        )
      }
      onPrevious={onPrevious}
      onNext={onNext}
      hasPrevious={index > 0}
      hasNext={index >= 0 && index + 1 < totalCount}
      positionLabel={index >= 0 && totalCount > 0 ? `${index + 1} / ${totalCount}` : undefined}
    >
      {selectedId ? (
        <div className="mb-4 flex items-start justify-between gap-2 rounded-md border bg-muted/20 px-2.5 py-2">
          <p
            className="min-w-0 font-mono text-xs break-all text-muted-foreground select-all"
            aria-label={t("Request ID")}
          >
            {selectedId}
          </p>
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            className="size-6 shrink-0"
            aria-label={copied ? t("Copied") : t("Copy request ID")}
            title={copied ? t("Copied") : t("Copy request ID")}
            onClick={() => void copy(selectedId)}
          >
            {copied ? <Check className="size-3.5 text-primary" /> : <Copy className="size-3.5" />}
          </Button>
        </div>
      ) : null}

      {isSystemView && isAdmin ? (
        <Tabs
          value={currentTab}
          onValueChange={(value) => setActiveTab(value as "overview" | "diagnostics")}
        >
          <TabsList className="mb-4 w-full">
            <TabsTrigger value="overview" className="flex-1">
              {t("Overview")}
            </TabsTrigger>
            <TabsTrigger value="diagnostics" className="flex-1">
              {t("Raw response / Diagnostics")}
            </TabsTrigger>
          </TabsList>
          <TabsContent value="overview">{overviewContent}</TabsContent>
          <TabsContent value="diagnostics">
            <RequestLogDiagnosticsPanel
              requestId={selectedId}
              enabled={Boolean(selectedId) && currentTab === "diagnostics"}
            />
          </TabsContent>
        </Tabs>
      ) : (
        overviewContent
      )}
    </ContextDrawer>
  );
}

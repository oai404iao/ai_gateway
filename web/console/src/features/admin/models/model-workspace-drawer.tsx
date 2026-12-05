import { useState } from "react";
import { Plus } from "lucide-react";
import { useI18n } from "@/app/i18n";
import { AsyncResource } from "@/components/shared/async-resource";
import { useDrawerGuard } from "@/components/shared/drawer-guard";
import { EmptyState } from "@/components/shared/empty-state";
import { NavigationLink } from "@/components/shared/navigation-link";
import { StatusBadge } from "@/components/shared/status-badge";
import { Button } from "@/components/ui/button";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { useModelWorkspace } from "@/features/admin/api";
import { OperationRuleDetailPage } from "@/features/admin/routing/operation-rules/operation-rule-detail-page";
import { API_OPERATIONS, apiOperationLabel } from "@/lib/permissions";
import { ModelDetailPage } from "./model-detail-page";
import { ModelPricingPage } from "./model-pricing-page";

export function ModelWorkspaceEditor({
  modelId,
  copyFromId,
  initialTab = "settings",
  onDone,
  onCopy,
}: {
  modelId: string;
  copyFromId?: string | null;
  initialTab?: "settings" | "pricing" | "rules";
  onDone: () => void;
  onCopy?: (sourceModelId: string) => void;
}) {
  const { t } = useI18n();
  const drawerGuard = useDrawerGuard();
  const isNew = modelId === "new";
  const [tab, setTab] = useState<"settings" | "pricing" | "rules">(isNew ? "settings" : initialTab);
  const [selectedRuleId, setSelectedRuleId] = useState<string | null>(null);
  const switchTab = (nextTab: "settings" | "pricing" | "rules") => {
    if (nextTab === tab) return;
    if (drawerGuard) drawerGuard.runGuarded(() => setTab(nextTab));
    else setTab(nextTab);
  };
  const workspace = useModelWorkspace(isNew ? undefined : modelId);
  const rules = workspace.data?.operation_rules ?? [];
  const activeRuleId =
    selectedRuleId === "new"
      ? "new"
      : selectedRuleId && rules.some((rule) => rule.id === selectedRuleId)
        ? selectedRuleId
        : (rules[0]?.id ?? null);

  if (isNew) {
    return (
      <ModelDetailPage
        key={`new:${copyFromId ?? ""}`}
        id="new"
        copyFromId={copyFromId}
        embedded
        inDrawer
        onDone={onDone}
      />
    );
  }

  return (
    <Tabs
      value={tab}
      onValueChange={(value) => switchTab(value as "settings" | "pricing" | "rules")}
    >
      <TabsList className="mb-4 w-full">
        <TabsTrigger value="settings" className="flex-1">
          {t("Edit model")}
        </TabsTrigger>
        <TabsTrigger value="pricing" className="flex-1">
          {t("Configure pricing")}
        </TabsTrigger>
        <TabsTrigger value="rules" className="flex-1">
          {t("Operation routing")}
        </TabsTrigger>
      </TabsList>
      <TabsContent value="settings">
        <ModelDetailPage
          key={modelId}
          id={modelId}
          embedded
          inDrawer
          onDone={onDone}
          onCopy={onCopy}
        />
      </TabsContent>
      <TabsContent value="pricing">
        <ModelPricingPage key={modelId} id={modelId} embedded onDone={onDone} />
      </TabsContent>
      <TabsContent value="rules" className="flex flex-col gap-4">
        <AsyncResource isLoading={workspace.isLoading} error={workspace.error}>
          <div className="flex flex-wrap items-center gap-2">
            {rules.length ? (
              <ToggleGroup
                value={activeRuleId && activeRuleId !== "new" ? [activeRuleId] : []}
                variant="outline"
                className="flex-wrap"
                aria-label={t("Operation routing")}
                onValueChange={(values) => setSelectedRuleId(values[0] ?? null)}
              >
                {rules.map((rule) => (
                  <ToggleGroupItem key={rule.id} value={rule.id}>
                    {apiOperationLabel(rule.operation)}
                    <StatusBadge value={rule.enabled} />
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
            ) : activeRuleId !== "new" ? (
              <EmptyState title={t("No operations configured yet.")} className="py-4" />
            ) : null}
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={activeRuleId === "new" || rules.length >= API_OPERATIONS.length}
              onClick={() => setSelectedRuleId("new")}
            >
              <Plus data-icon="inline-start" />
              {t("Add operation")}
            </Button>
            <NavigationLink to={`/admin/models/${modelId}/onboarding`} variant="outline" size="sm">
              {t("Bulk configure routes")}
            </NavigationLink>
          </div>
          {activeRuleId ? (
            <OperationRuleDetailPage
              key={`${modelId}:${activeRuleId}`}
              embedded
              inDrawer
              modelId={modelId}
              ruleId={activeRuleId}
              onCreated={(createdId) => {
                setSelectedRuleId(createdId);
                void workspace.refetch();
              }}
              onDone={() => void workspace.refetch()}
            />
          ) : null}
        </AsyncResource>
      </TabsContent>
    </Tabs>
  );
}

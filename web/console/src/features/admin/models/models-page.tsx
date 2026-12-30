import { useState } from "react";
import { useSearchParams } from "react-router";
import { Plus } from "lucide-react";
import { useI18n } from "@/app/i18n";
import { AsyncResource, ErrorAlert } from "@/components/shared/async-resource";
import { ContextDrawer } from "@/components/shared/context-drawer";
import { NavigationLink } from "@/components/shared/navigation-link";
import { PageHeader } from "@/components/shared/page-header";
import { type Column } from "@/components/shared/resource-table";
import { StatusBadge } from "@/components/shared/status-badge";
import { Button } from "@/components/ui/button";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { useModels, useOperationRules, useRoutingProfiles } from "@/features/admin/api";
import { ResourceDirectory } from "@/features/admin/components/resource-directory";
import { CatalogPage } from "@/features/admin/catalog/catalog-page";
import type { ControlPlaneModel } from "@/api/types";
import { formatUsdAmount } from "@/lib/formatters";
import { formatPricingTokens } from "./pricing-tokens";
import { PRICE_FIELDS } from "./model-pricing-schema";
import { billingModeUnitLabel, normalizeBillingMode } from "@/lib/billing-mode";
import { ServiceTierBadges } from "./service-tier-badges";
import { ModelWorkspaceEditor } from "./model-workspace-drawer";

export function ModelsPage() {
  const { t } = useI18n();
  const [params, setParams] = useSearchParams();
  const models = useModels();
  const profiles = useRoutingProfiles();
  const rules = useOperationRules();
  const hasLists = Boolean(models.data && profiles.data && rules.data);
  const listError = models.error ?? profiles.error ?? rules.error;
  const view = params.get("view") === "prices" ? "prices" : "models";
  const [createCopyFrom, setCreateCopyFrom] = useState<string | null>(null);
  const [createOpen, setCreateOpen] = useState(false);

  const openCreate = (copyFromId: string | null = null) => {
    setCreateCopyFrom(copyFromId);
    setCreateOpen(true);
  };

  const closeCreate = () => {
    setCreateOpen(false);
    setCreateCopyFrom(null);
  };

  const ruleSummary = (modelId: string) => {
    const profile = profiles.data?.find((item) => item.model_id === modelId);
    if (!profile) return { total: 0, active: 0 };
    const matched = (rules.data ?? []).filter(
      (rule) => rule.model_routing_profile_id === profile.id,
    );
    return {
      total: matched.length,
      active: matched.filter((rule) => rule.enabled).length,
    };
  };

  const columns: Column<ControlPlaneModel>[] = [
    {
      key: "name",
      header: t("Model"),
      basis: 11,
      render: (model) => (
        <div className="flex min-w-0 flex-col gap-0.5">
          <span className="font-medium wrap-anywhere">{model.display_name}</span>
          {model.source_model_id !== model.display_name ? (
            <span className="truncate font-mono text-xs text-muted-foreground">
              {model.source_model_id}
            </span>
          ) : null}
          <ServiceTierBadges tiers={model.advanced_billing.service_tiers} compact />
        </div>
      ),
    },
    {
      key: "provider",
      header: t("Provider"),
      basis: 6,
      render: (model) => model.provider_name ?? t("Unspecified provider"),
    },
    {
      key: "prices",
      header: t("Base prices"),
      basis: 10,
      className: "tabular-nums",
      render: (model) => {
        const mode = normalizeBillingMode(model.billing_mode);
        if (mode !== "token") {
          return (
            <div className="flex flex-col gap-0.5 text-xs">
              <span className="text-muted-foreground">{t(billingModeUnitLabel(mode))}</span>
              <span>{formatUsdAmount(model.flat_unit_price)}</span>
            </div>
          );
        }
        const tokens = formatPricingTokens(model.price_unit_tokens);
        return (
          <div className="flex flex-col gap-0.5 text-xs">
            <span className="text-muted-foreground">
              {t("{currency} / {tokens} tokens", { currency: "USD", tokens })}
            </span>
            <span className="text-muted-foreground">
              {t("Uncached input / cache read / cache write / output")}
            </span>
            <span className="wrap-anywhere">
              {PRICE_FIELDS.map(({ key }) => formatUsdAmount(model[key])).join(" / ")}
            </span>
          </div>
        );
      },
    },
    {
      key: "rules",
      header: t("Operation rules"),
      basis: 6,
      className: "tabular-nums",
      render: (model) => {
        const { active, total } = ruleSummary(model.id);
        return total > 0
          ? t("{enabled} / {total} active", { enabled: active, total })
          : t("No routes configured");
      },
    },
    {
      key: "enabled",
      header: t("Status"),
      basis: 5,
      render: (model) => <StatusBadge value={model.enabled} />,
    },
  ];

  return (
    <div className="flex min-w-0 flex-col gap-6">
      <PageHeader
        title={t("Model configuration")}
        actions={
          <>
            <Button type="button" variant="outline" onClick={() => openCreate(null)}>
              <Plus data-icon="inline-start" />
              {t("New client model")}
            </Button>
            <NavigationLink to="/admin/models/onboarding" variant="default" size="default">
              <Plus data-icon="inline-start" />
              {t("Onboard model")}
            </NavigationLink>
          </>
        }
      />
      <Tabs
        value={view}
        onValueChange={(value) =>
          setParams(
            (current) => {
              const next = new URLSearchParams(current);
              next.set("view", String(value));
              next.delete("model");
              return next;
            },
            { replace: true },
          )
        }
      >
        <TabsList>
          <TabsTrigger value="models">{t("Client models")}</TabsTrigger>
          <TabsTrigger value="prices">{t("Price sync")}</TabsTrigger>
        </TabsList>
        <TabsContent value="prices">
          <CatalogPage embedded />
        </TabsContent>
        <TabsContent value="models" className="flex min-w-0 flex-col gap-3">
          {hasLists && listError ? <ErrorAlert error={listError} /> : null}
          <AsyncResource
            isLoading={models.isLoading || profiles.isLoading || rules.isLoading}
            error={hasLists ? null : listError}
          >
            <ResourceDirectory
              rows={models.data ?? []}
              columns={columns}
              rowKey={(model) => model.id}
              rowName={(model) => model.display_name}
              searchText={(model) =>
                `${model.display_name} ${model.source_model_id} ${model.provider_name ?? ""}`
              }
              drawerMode="edit"
              drawerSize="xl"
              editParam="model"
              renderProperties={(model, { close }) => (
                <ModelWorkspaceEditor
                  key={model.id}
                  modelId={model.id}
                  onDone={close}
                  onCopy={(sourceId) => {
                    close();
                    openCreate(sourceId);
                  }}
                />
              )}
            />
          </AsyncResource>
        </TabsContent>
      </Tabs>
      <ContextDrawer
        open={createOpen}
        onClose={closeCreate}
        title={createCopyFrom ? t("Copy client model") : t("New client model")}
        size="xl"
      >
        {createOpen ? (
          <ModelWorkspaceEditor
            key={`new:${createCopyFrom ?? ""}`}
            modelId="new"
            copyFromId={createCopyFrom}
            onDone={closeCreate}
          />
        ) : null}
      </ContextDrawer>
    </div>
  );
}

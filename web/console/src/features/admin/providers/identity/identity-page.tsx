import { useProviders } from "../api";
import { useParams } from "react-router";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { toast } from "sonner";
import { ApiError } from "@/api/errors";
import type { ProviderSettingsValues } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { AsyncResource } from "@/components/shared/async-resource";
import { PageHeader } from "@/components/shared/page-header";
import { Alert, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { getProviderSettings, updateProviderSettings } from "./api";
import { ProviderAuthorizationDialog, type ProviderAction } from "./authorization-dialog";
import { ProviderSettingsForm } from "./settings-form";

export function IdentityPage() {
  const { provider } = useParams();
  const registry = useProviders();
  const { t } = useI18n();
  const selected = registry.data?.find(
    (item) => item.id === provider && item.capabilities.settings,
  );
  if (registry.isLoading) return null;
  if (!selected) return <p role="status">{t("Unavailable")}</p>;
  return <SettingsPage key={selected.id} provider={selected.id} name={selected.display_name} />;
}
function SettingsPage({ provider, name }: { provider: string; name: string }) {
  const { t } = useI18n();
  const [action, setAction] = useState<ProviderAction | null>(null);
  const query = useQuery({
    queryKey: ["providers", provider, "settings"],
    queryFn: ({ signal }) => getProviderSettings(provider, signal),
    refetchOnWindowFocus: false,
  });
  const settings = query.data?.data;
  const settingsEtag = query.data?.etag;
  const save = (values: ProviderSettingsValues) => {
    if (!settings || !settingsEtag) return;
    setAction({
      title: "Save provider settings",
      run: async (token) => {
        try {
          await updateProviderSettings(
            provider,
            { schema_version: settings.schema_version, values },
            settingsEtag,
            token,
          );
          toast.success(t("Provider settings saved and applied."));
        } catch (error) {
          if (!(error instanceof ApiError)) throw error;
          if (error.isConflict) toast.error(t("Provider changed elsewhere. Reloading."));
          else if (error.code === "settings_committed_reload_failed")
            toast.error(t("Settings saved, but the gateway could not apply them."));
          else throw error;
        }
        setAction(null);
        await query.refetch();
      },
    });
  };

  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("{name} identity", { name })} />
      {settings?.reload_failed && (
        <Alert variant="destructive">
          <AlertTitle>{t("The saved settings are not active on this instance.")}</AlertTitle>
        </Alert>
      )}
      <AsyncResource isLoading={query.isPending} error={query.error}>
        {settings && (
          <ProviderSettingsForm
            key={settingsEtag}
            settings={settings}
            saving={Boolean(action)}
            onSave={save}
          />
        )}
      </AsyncResource>
      {query.error ? (
        <Button variant="outline" onClick={() => void query.refetch()}>
          {t("Retry")}
        </Button>
      ) : null}
      {action ? (
        <ProviderAuthorizationDialog action={action} onClose={() => setAction(null)} />
      ) : null}
    </div>
  );
}

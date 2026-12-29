import { useMemo, useState } from "react";
import {
  CheckCheck,
  Download,
  FileUp,
  KeyRound,
  Plus,
  Power,
  PowerOff,
  Trash2,
} from "lucide-react";
import { toast } from "sonner";
import type { ProviderView, OAuthCredentialImportInput, OAuthCredentialView } from "@/api/types";
import { ApiError } from "@/api/errors";
import { useI18n } from "@/app/i18n";
import { AsyncResource } from "@/components/shared/async-resource";
import { ConfirmDialog } from "@/components/shared/confirm-dialog";
import { ContextDrawer } from "@/components/shared/context-drawer";
import { PageHeader } from "@/components/shared/page-header";
import { ResourceTable } from "@/components/shared/resource-table";
import OAuthImportPage from "./import-page";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { useProxies } from "@/features/admin/api";
import {
  useBatchUpdateOAuthCredentials,
  useOAuthCredentials,
  useCompleteOAuth,
  useDeleteOAuthCredential,
  useExportOAuthCredentials,
  useImportOAuthCredential,
  useRefreshOAuthCredential,
  useStartOAuth,
} from "./api";

import { buildOAuthCredentialColumns } from "./credential-columns";
import { ConnectOAuthDialog, EditCredentialDialog, ImportTokensDialog } from "./credential-dialogs";
import {
  downloadJson,
  EMPTY_IMPORT,
  EMPTY_SETTINGS,
  errorMessage,
  MAX_BATCH_SIZE,
  parseSettings,
  type CredentialSettingsState,
  type ImportState,
} from "./credential-helpers";

export default function OAuthCredentialsPage({ provider }: { provider: ProviderView }) {
  const { capabilities } = provider;
  const { t } = useI18n();
  const proxiesQuery = useProxies();
  const credentials = useOAuthCredentials(provider.id);
  const startOauth = useStartOAuth(provider.id);
  const completeOauth = useCompleteOAuth(provider.id);
  const importCredential = useImportOAuthCredential();
  const exportCredentials = useExportOAuthCredentials();
  const batchUpdate = useBatchUpdateOAuthCredentials();
  const deleteCredential = useDeleteOAuthCredential();
  const refreshCredential = useRefreshOAuthCredential(provider.id);

  const [oauthOpen, setOauthOpen] = useState(false);
  const [oauthSettings, setOauthSettings] = useState<CredentialSettingsState>(EMPTY_SETTINGS);
  const [oauthFlow, setOauthFlow] = useState<{
    id: string;
    authorizationUrl: string;
    expiresAt: string;
  } | null>(null);
  const [callbackUrl, setCallbackUrl] = useState("");
  const [importOpen, setImportOpen] = useState(false);
  const [advancedImportOpen, setAdvancedImportOpen] = useState(false);
  const [exportIds, setExportIds] = useState<string[] | null>(null);
  const [importState, setImportState] = useState<ImportState>(EMPTY_IMPORT);
  const [editingId, setEditingId] = useState<string | null>(null);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [deleteTarget, setDeleteTarget] = useState<OAuthCredentialView | null>(null);
  const [batchDeleteOpen, setBatchDeleteOpen] = useState(false);

  const proxies = useMemo(
    () =>
      (proxiesQuery.data ?? []).map((proxy) => ({
        id: proxy.id,
        name: proxy.name,
      })),
    [proxiesQuery.data],
  );
  const selectedCredentials = useMemo(
    () => (credentials.data ?? []).filter((credential) => selected.has(credential.id)),
    [credentials.data, selected],
  );
  const allSelected =
    (credentials.data?.length ?? 0) > 0 && selectedCredentials.length === credentials.data?.length;
  const exceedsBatchLimit = selectedCredentials.length > MAX_BATCH_SIZE;
  const activeSelected = useMemo(
    () => new Set(selectedCredentials.map((credential) => credential.id)),
    [selectedCredentials],
  );

  const toggleCredential = (credential: OAuthCredentialView) => {
    setSelected((current) => {
      const next = new Set(current);
      if (next.has(credential.id)) next.delete(credential.id);
      else next.add(credential.id);
      return next;
    });
  };

  const closeOauth = () => {
    setOauthOpen(false);
    setOauthSettings(EMPTY_SETTINGS);
    setOauthFlow(null);
    setCallbackUrl("");
  };

  const beginOauth = async () => {
    const input = parseSettings(oauthSettings);
    if (!input) {
      toast.error(t("Enter a label and quota threshold from 1 to 100."));
      return;
    }
    try {
      const result = await startOauth.mutateAsync(input);
      setOauthFlow({
        id: result.flow_id,
        authorizationUrl: result.authorization_url,
        expiresAt: result.expires_at,
      });
    } catch (error) {
      toast.error(errorMessage(error, provider.id));
    }
  };

  const finishOauth = async () => {
    if (!oauthFlow || !callbackUrl.trim()) {
      toast.error(t("Paste the complete callback URL."));
      return;
    }
    try {
      await completeOauth.mutateAsync({
        flowId: oauthFlow.id,
        input: { callback_url: callbackUrl.trim() },
      });
      toast.success(t("OAuth credential connected."));
      closeOauth();
    } catch (error) {
      toast.error(errorMessage(error, provider.id));
    }
  };

  const importTokens = async () => {
    const settings = parseSettings(importState);
    if (!settings || !importState.access_token.trim() || !importState.refresh_token.trim()) {
      toast.error(t("Complete all required credential fields."));
      return;
    }
    const input: OAuthCredentialImportInput = {
      ...settings,
      provider_kind: provider.id,
      enabled: true,
      access_token: importState.access_token.trim(),
      refresh_token: importState.refresh_token.trim(),
      account_id: importState.account_id.trim() || null,
      user_id: importState.user_id.trim() || null,
    };
    if (importState.id_token.trim()) {
      input.id_token = importState.id_token.trim();
    }
    try {
      await importCredential.mutateAsync(input);
      toast.success(t("OAuth credential imported."));
      setImportOpen(false);
      setImportState(EMPTY_IMPORT);
    } catch (error) {
      toast.error(errorMessage(error, provider.id));
    }
  };

  const exportSelectedCredentials = async () => {
    if (exportIds === null || !credentials.data?.length) return;
    try {
      const bundle = await exportCredentials.mutateAsync({
        provider_kind: provider.id,
        credential_ids: exportIds,
        version: 4,
        include_proxies: true,
      });
      downloadJson(
        bundle,
        `${provider.id}-credentials-${new Date().toISOString().slice(0, 10)}.json`,
      );
      toast.success(t("OAuth credentials exported."));
      setExportIds(null);
    } catch (error) {
      toast.error(errorMessage(error, provider.id));
    }
  };

  const runBatch = async (operation: "enable" | "disable" | "delete") => {
    if (selectedCredentials.length === 0) return;
    if (exceedsBatchLimit) {
      toast.error(
        t("Batch actions support up to {count} selected credentials.", {
          count: MAX_BATCH_SIZE,
        }),
      );
      return;
    }
    try {
      const result = await batchUpdate.mutateAsync({
        items: selectedCredentials.map((credential) => ({
          id: credential.id,
          updated_at: credential.updated_at,
        })),
        operation,
      });
      const message =
        operation === "enable"
          ? "Enabled {count} credentials."
          : operation === "disable"
            ? "Disabled {count} credentials."
            : "Deleted {count} credentials.";
      toast.success(t(message, { count: result.updated_ids.length }));
      setSelected(new Set());
      setBatchDeleteOpen(false);
    } catch (error) {
      if (error instanceof ApiError && error.isConflict) {
        await credentials.refetch();
      }
      toast.error(errorMessage(error, provider.id));
    }
  };

  const deleteSingleCredential = async () => {
    const target = deleteTarget;
    if (!target) return;
    try {
      await deleteCredential.mutateAsync({
        id: target.id,
        ifMatch: `"${target.updated_at}"`,
      });
      toast.success(t("Deleted {label}.", { label: target.label }));
      setDeleteTarget(null);
    } catch (error) {
      if (error instanceof ApiError && error.isConflict) {
        await credentials.refetch();
      }
      toast.error(errorMessage(error, provider.id));
    }
  };

  const managementEnabled = !credentials.error;

  return (
    <div className="flex min-w-0 flex-col gap-6">
      <PageHeader
        embedded
        title={provider.display_name}
        actions={
          <>
            <Button
              variant="outline"
              disabled={
                !managementEnabled || !credentials.data?.length || exportCredentials.isPending
              }
              onClick={() => setExportIds([])}
            >
              <Download data-icon="inline-start" />
              {t("Export credentials")}
            </Button>
            {capabilities.credential_import && (
              <>
                <Button
                  variant="outline"
                  disabled={!managementEnabled}
                  onClick={() => setAdvancedImportOpen(true)}
                >
                  <FileUp data-icon="inline-start" />
                  {t("Advanced import")}
                </Button>
                <Button
                  variant="outline"
                  disabled={!managementEnabled}
                  onClick={() => setImportOpen(true)}
                >
                  <KeyRound data-icon="inline-start" /> {t("Import tokens")}
                </Button>
              </>
            )}
            {capabilities.oauth && (
              <Button disabled={!managementEnabled} onClick={() => setOauthOpen(true)}>
                <Plus data-icon="inline-start" /> {t("Connect account")}
              </Button>
            )}
          </>
        }
      />

      <div className="grid gap-4 sm:grid-cols-3">
        <Card>
          <CardHeader>
            <CardDescription>{t("Credentials")}</CardDescription>
            <CardTitle className="text-2xl">{credentials.data?.length ?? "—"}</CardTitle>
          </CardHeader>
        </Card>
        <Card>
          <CardHeader>
            <CardDescription>{t("Enabled credentials")}</CardDescription>
            <CardTitle className="text-2xl">
              {credentials.data?.filter((credential) => credential.enabled).length ?? "—"}
            </CardTitle>
          </CardHeader>
        </Card>
        <Card>
          <CardHeader>
            <CardDescription>{t("Authentication needs attention")}</CardDescription>
            <CardTitle className="text-2xl">
              {credentials.data?.filter((credential) => credential.auth_status !== "valid")
                .length ?? "—"}
            </CardTitle>
          </CardHeader>
        </Card>
      </div>

      <Card className="min-w-0">
        <CardHeader>
          <CardTitle>{t("Managed credentials")}</CardTitle>
          {capabilities.quota_read && (
            <CardDescription>
              {t(
                "Quota snapshots guide routing but do not guarantee successful requests. The provider determines actual charges.",
              )}
            </CardDescription>
          )}
        </CardHeader>
        <CardContent>
          <AsyncResource
            isLoading={credentials.isLoading}
            error={credentials.error}
            isEmpty={(credentials.data?.length ?? 0) === 0}
            emptyTitle={t("No OAuth credentials")}
            emptyDescription={capabilities.oauth ? t("Connect account") : undefined}
          >
            <div className="mb-4 flex flex-wrap items-center gap-2">
              <Button
                variant="outline"
                onClick={() => {
                  if (allSelected) setSelected(new Set());
                  else {
                    setSelected(
                      new Set((credentials.data ?? []).map((credential) => credential.id)),
                    );
                  }
                }}
              >
                <CheckCheck data-icon="inline-start" />
                {allSelected ? t("Clear selection") : t("Select all")}
              </Button>
              <Button
                variant="outline"
                disabled={
                  selectedCredentials.length === 0 ||
                  selectedCredentials.length > 1000 ||
                  exportCredentials.isPending
                }
                onClick={() => setExportIds(selectedCredentials.map((credential) => credential.id))}
              >
                <Download data-icon="inline-start" />
                {t("Export selected ({count})", {
                  count: selectedCredentials.length,
                })}
              </Button>
              <Button
                variant="outline"
                disabled={
                  selectedCredentials.length === 0 || exceedsBatchLimit || batchUpdate.isPending
                }
                onClick={() => void runBatch("enable")}
              >
                <Power data-icon="inline-start" />
                {t("Enable")}
              </Button>
              <Button
                variant="outline"
                disabled={
                  selectedCredentials.length === 0 || exceedsBatchLimit || batchUpdate.isPending
                }
                onClick={() => void runBatch("disable")}
              >
                <PowerOff data-icon="inline-start" />
                {t("Disable")}
              </Button>
              <Button
                variant="destructive"
                disabled={
                  selectedCredentials.length === 0 || exceedsBatchLimit || batchUpdate.isPending
                }
                onClick={() => setBatchDeleteOpen(true)}
              >
                <Trash2 data-icon="inline-start" />
                {t("Delete selected")}
              </Button>
              <span
                className={
                  exceedsBatchLimit ? "text-sm text-destructive" : "text-sm text-muted-foreground"
                }
              >
                {t("{count} selected", { count: selectedCredentials.length })}
                {exceedsBatchLimit
                  ? ` · ${t("Batch actions support up to {count} selected credentials.", {
                      count: MAX_BATCH_SIZE,
                    })}`
                  : ""}
              </span>
            </div>
            <ResourceTable
              columns={buildOAuthCredentialColumns({
                t,
                capabilities,
                selected: activeSelected,
                allSelected,
                proxies,
                refreshCredentialPending: refreshCredential.isPending,
                deleteCredentialPending: deleteCredential.isPending,
                onToggleAll: () => {
                  if (allSelected) setSelected(new Set());
                  else {
                    setSelected(
                      new Set((credentials.data ?? []).map((credential) => credential.id)),
                    );
                  }
                },
                onToggleCredential: toggleCredential,
                onEdit: setEditingId,
                onRefresh: (credential) =>
                  refreshCredential.mutate(credential.id, {
                    onSuccess: () => toast.success(t("Token refreshed.")),
                    onError: (error) => toast.error(errorMessage(error, provider.id)),
                  }),
                onDelete: setDeleteTarget,
              })}
              rows={credentials.data ?? []}
              rowKey={(credential) => credential.id}
            />
          </AsyncResource>
        </CardContent>
      </Card>

      <ConnectOAuthDialog
        provider={provider}
        open={oauthOpen}
        onOpenChange={(open) => (open ? setOauthOpen(true) : closeOauth())}
        oauthFlow={oauthFlow}
        callbackUrl={callbackUrl}
        onCallbackUrlChange={setCallbackUrl}
        oauthSettings={oauthSettings}
        onOauthSettingsChange={(patch) => setOauthSettings((current) => ({ ...current, ...patch }))}
        proxies={proxies}
        isPending={startOauth.isPending || completeOauth.isPending}
        onBegin={() => void beginOauth()}
        onFinish={() => void finishOauth()}
      />

      <ImportTokensDialog
        quota={capabilities.quota_read}
        open={importOpen}
        onOpenChange={setImportOpen}
        importState={importState}
        onImportStateChange={(patch) => setImportState((current) => ({ ...current, ...patch }))}
        proxies={proxies}
        isPending={importCredential.isPending}
        onImport={() => void importTokens()}
      />
      <EditCredentialDialog
        canReset={capabilities.quota_reset}
        provider={provider.id}
        quota={capabilities.quota_read}
        credentialId={editingId}
        proxies={proxies}
        onClose={() => setEditingId(null)}
      />

      <ContextDrawer
        open={advancedImportOpen}
        onClose={() => setAdvancedImportOpen(false)}
        title={t("Advanced OAuth import")}
        size="xl"
      >
        {advancedImportOpen ? <OAuthImportPage embedded provider={provider} /> : null}
      </ContextDrawer>

      <ConfirmDialog
        open={exportIds !== null}
        onOpenChange={(open) => {
          if (!open) setExportIds(null);
        }}
        title={t("Export OAuth credentials?")}
        description={t(
          "The downloaded JSON contains raw ID, access, refresh, and proxy credentials. Store it as a secret and delete it when no longer needed.",
        )}
        confirmLabel={exportIds?.length ? t("Export selected") : t("Export all")}
        confirmDisabled={exportCredentials.isPending}
        onConfirm={() => void exportSelectedCredentials()}
      />

      <ConfirmDialog
        open={deleteTarget !== null}
        onOpenChange={(open) => {
          if (!open) setDeleteTarget(null);
        }}
        title={t("Delete OAuth credential?")}
        description={
          deleteTarget
            ? t(
                "{label} will stop receiving requests and its stored OAuth tokens will be cleared. This cannot be undone.",
                { label: deleteTarget.label },
              )
            : ""
        }
        confirmLabel={t("Delete credential")}
        destructive
        confirmDisabled={deleteCredential.isPending}
        onConfirm={() => void deleteSingleCredential()}
      />

      <ConfirmDialog
        open={batchDeleteOpen}
        onOpenChange={setBatchDeleteOpen}
        title={t("Delete selected OAuth credentials?")}
        description={t(
          "{count} credentials will stop receiving requests and their stored OAuth tokens will be cleared. This cannot be undone.",
          { count: selectedCredentials.length },
        )}
        confirmLabel={t("Delete selected")}
        destructive
        confirmDisabled={batchUpdate.isPending}
        onConfirm={() => void runBatch("delete")}
      />
    </div>
  );
}

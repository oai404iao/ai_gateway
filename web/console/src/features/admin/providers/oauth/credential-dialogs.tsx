import { CredentialQuotaPanel } from "../quota/credential-quota";
import { useState } from "react";
import { ExternalLink } from "lucide-react";
import { toast } from "sonner";
import type { ProviderView, OAuthCredentialUpdateInput, ProxyView } from "@/api/types";
import { ApiError } from "@/api/errors";
import { useI18n } from "@/app/i18n";
import { AsyncResource } from "@/components/shared/async-resource";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import { formatDateTime } from "@/lib/dates";
import { useOAuthCredential, useUpdateOAuthCredential } from "./api";
import { SettingsFields } from "./credential-fields";
import {
  authLabels,
  EMPTY_IMPORT,
  EMPTY_SETTINGS,
  errorMessage,
  parseSettings,
  type EditState,
  type ImportState,
  type CredentialSettingsState,
} from "./credential-helpers";

export interface ConnectOAuthDialogProps {
  provider: ProviderView;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  oauthFlow: { authorizationUrl: string; expiresAt: string } | null;
  callbackUrl: string;
  onCallbackUrlChange: (value: string) => void;
  oauthSettings: CredentialSettingsState;
  onOauthSettingsChange: (patch: Partial<CredentialSettingsState>) => void;
  proxies: ProxyView[];
  isPending: boolean;
  onBegin: () => void;
  onFinish: () => void;
}

export function ConnectOAuthDialog({
  provider,
  open,
  onOpenChange,
  oauthFlow,
  callbackUrl,
  onCallbackUrlChange,
  oauthSettings,
  onOauthSettingsChange,
  proxies,
  isPending,
  onBegin,
  onFinish,
}: ConnectOAuthDialogProps) {
  const { t } = useI18n();
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[calc(100svh-2rem)] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>
            {t("Connect {provider} account", { provider: provider.display_name })}
          </DialogTitle>
          <DialogDescription>
            {t("After authorizing in your browser, paste the full callback URL here.")}
          </DialogDescription>
        </DialogHeader>
        {oauthFlow ? (
          <FieldGroup>
            <Alert>
              <ExternalLink />
              <AlertTitle>{t("Authorization ready")}</AlertTitle>
              <AlertDescription>
                {t("This flow expires at {time}.", {
                  time: formatDateTime(oauthFlow.expiresAt),
                })}
              </AlertDescription>
            </Alert>
            <Field>
              <FieldLabel htmlFor="oauth-authorization-url">{t("Authorization URL")}</FieldLabel>
              <Textarea
                id="oauth-authorization-url"
                readOnly
                value={oauthFlow.authorizationUrl}
                rows={4}
              />
            </Field>
            <Button
              type="button"
              variant="outline"
              onClick={() =>
                window.open(oauthFlow.authorizationUrl, "_blank", "noopener,noreferrer")
              }
            >
              <ExternalLink data-icon="inline-start" />
              {t("Open authorization page")}
            </Button>
            <Field>
              <FieldLabel htmlFor="oauth-callback-url">{t("Callback URL")}</FieldLabel>
              <Textarea
                id="oauth-callback-url"
                value={callbackUrl}
                onChange={(event) => onCallbackUrlChange(event.target.value)}
                placeholder="https://…/callback?code=…&state=…"
                rows={4}
              />
            </Field>
          </FieldGroup>
        ) : (
          <SettingsFields
            quota={provider.capabilities.quota_read}
            state={oauthSettings}
            onChange={onOauthSettingsChange}
            proxies={proxies}
          />
        )}
        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)}>
            {t("Cancel")}
          </Button>
          <Button onClick={() => void (oauthFlow ? onFinish() : onBegin())} disabled={isPending}>
            {oauthFlow ? t("Complete connection") : t("Start authorization")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

export interface ImportTokensDialogProps {
  quota: boolean;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  importState: ImportState;
  onImportStateChange: (patch: Partial<ImportState>) => void;
  proxies: ProxyView[];
  isPending: boolean;
  onImport: () => void;
}

export function ImportTokensDialog({
  quota,
  open,
  onOpenChange,
  importState,
  onImportStateChange,
  proxies,
  isPending,
  onImport,
}: ImportTokensDialogProps) {
  const { t } = useI18n();
  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        onOpenChange(nextOpen);
        if (!nextOpen) onImportStateChange(EMPTY_IMPORT);
      }}
    >
      <DialogContent className="max-h-[calc(100svh-2rem)] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{t("Import OAuth tokens")}</DialogTitle>
          <DialogDescription>
            {t(
              "Import validates the tokens with the provider. Assign new credentials to a channel before use.",
            )}
          </DialogDescription>
        </DialogHeader>
        <SettingsFields
          quota={quota}
          state={importState}
          onChange={onImportStateChange}
          proxies={proxies}
        />
        <FieldGroup>
          <Field>
            <FieldLabel htmlFor="oauth-id-token">{t("ID token (optional)")}</FieldLabel>
            <Input
              id="oauth-id-token"
              type="password"
              autoComplete="off"
              value={importState.id_token}
              onChange={(event) => onImportStateChange({ id_token: event.target.value })}
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="oauth-access-token">{t("Access token")}</FieldLabel>
            <Input
              id="oauth-access-token"
              type="password"
              autoComplete="off"
              value={importState.access_token}
              onChange={(event) => onImportStateChange({ access_token: event.target.value })}
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="oauth-refresh-token">{t("Refresh token")}</FieldLabel>
            <Input
              id="oauth-refresh-token"
              type="password"
              autoComplete="off"
              value={importState.refresh_token}
              onChange={(event) => onImportStateChange({ refresh_token: event.target.value })}
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="oauth-account-id">
              {t("Account ID override (optional)")}
            </FieldLabel>
            <Input
              id="oauth-account-id"
              value={importState.account_id}
              onChange={(event) => onImportStateChange({ account_id: event.target.value })}
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="oauth-user-id">{t("User ID override (optional)")}</FieldLabel>
            <Input
              id="oauth-user-id"
              value={importState.user_id}
              onChange={(event) => onImportStateChange({ user_id: event.target.value })}
            />
          </Field>
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)}>
            {t("Cancel")}
          </Button>
          <Button onClick={() => void onImport()} disabled={isPending}>
            {t("Validate and import")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

export function EditCredentialDialog({
  canReset,
  provider,
  quota,
  credentialId,
  proxies,
  onClose,
}: {
  provider: string;
  quota: boolean;
  credentialId: string | null;
  canReset: boolean;
  proxies: ProxyView[];
  onClose: () => void;
}) {
  const { t } = useI18n();
  const detail = useOAuthCredential(credentialId ?? "");
  const update = useUpdateOAuthCredential(credentialId ?? "");
  const [state, setState] = useState<EditState>({
    ...EMPTY_SETTINGS,
    enabled: true,
    session_identity_mapping_enabled: false,
  });
  const [dirty, setDirty] = useState(false);
  const [prevCredentialId, setPrevCredentialId] = useState(credentialId);
  const [baseline, setBaseline] = useState<typeof detail.data>(undefined);

  let effectiveDirty = dirty;
  let effectiveBaseline = baseline;
  if (credentialId !== prevCredentialId) {
    setPrevCredentialId(credentialId);
    setBaseline(undefined);
    setDirty(false);
    effectiveBaseline = undefined;
    effectiveDirty = false;
    if (!credentialId) {
      setState({ ...EMPTY_SETTINGS, enabled: true, session_identity_mapping_enabled: false });
    }
  }

  if (detail.data && detail.data !== effectiveBaseline && !effectiveDirty) {
    setBaseline(detail.data);
    const credential = detail.data.data;
    setState({
      label: credential.label,
      enabled: credential.enabled,
      transport_kind: credential.transport_kind,
      proxy_id: credential.proxy_id ?? "",
      quota_threshold_percent: String(credential.quota_threshold_percent),
      session_identity_mapping_enabled: credential.session_identity_mapping_enabled,
    });
  }

  const save = async () => {
    const settings = parseSettings(state);
    if (!settings || !baseline?.etag) {
      toast.error(t("Enter valid credential settings."));
      return;
    }
    const input: OAuthCredentialUpdateInput = {
      ...settings,
      enabled: state.enabled,
      session_identity_mapping_enabled: state.session_identity_mapping_enabled,
    };
    try {
      await update.mutateAsync({ input, ifMatch: baseline.etag });
      setDirty(false);
      toast.success(t("Credential updated."));
      onClose();
    } catch (error) {
      if (error instanceof ApiError && error.isConflict) {
        toast.error(t("Credential changed elsewhere. Reloading."));
        setDirty(false);
        await detail.refetch();
        return;
      }
      toast.error(errorMessage(error, provider));
    }
  };

  return (
    <Dialog open={Boolean(credentialId)} onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="max-h-[calc(100svh-2rem)] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{t("Edit OAuth credential")}</DialogTitle>
          <DialogDescription>
            {t("Change routing settings without exposing stored OAuth tokens.")}
          </DialogDescription>
        </DialogHeader>
        <AsyncResource isLoading={detail.isLoading} error={detail.error}>
          {detail.data && (
            <div className="mb-5 flex flex-col gap-2 text-sm">
              <p>
                {t(authLabels[detail.data.data.auth_status])} ·{" "}
                {t("Token expires {time}", {
                  time: formatDateTime(detail.data.data.access_token_expires_at),
                })}
              </p>
              {quota && (
                <CredentialQuotaPanel
                  key={detail.data.data.id}
                  id={detail.data.data.id}
                  label={detail.data.data.label}
                  canReset={canReset}
                />
              )}
            </div>
          )}
          <FieldGroup>
            <Field orientation="horizontal">
              <FieldLabel htmlFor="oauth-enabled">{t("Enabled")}</FieldLabel>
              <Switch
                id="oauth-enabled"
                checked={state.enabled}
                onCheckedChange={(enabled) => {
                  setDirty(true);
                  setState((current) => ({ ...current, enabled }));
                }}
              />
            </Field>
            <Field>
              <div className="flex items-center justify-between gap-3">
                <FieldLabel htmlFor="oauth-session-identity-mapping">
                  {t("Enable session identity mapping")}
                </FieldLabel>
                <Switch
                  id="oauth-session-identity-mapping"
                  aria-describedby="oauth-session-identity-mapping-description"
                  checked={state.session_identity_mapping_enabled}
                  onCheckedChange={(session_identity_mapping_enabled) => {
                    setDirty(true);
                    setState((current) => ({ ...current, session_identity_mapping_enabled }));
                  }}
                />
              </div>
              <FieldDescription id="oauth-session-identity-mapping-description">
                {t(
                  "Assign persistent upstream session identities for client session IDs. Requests sharing this credential always reuse the same mapped identity.",
                )}
              </FieldDescription>
            </Field>

            <SettingsFields
              editing
              quota={quota}
              state={state}
              onChange={(patch) => {
                setDirty(true);
                setState((current) => ({ ...current, ...patch }));
              }}
              proxies={proxies}
            />
          </FieldGroup>
        </AsyncResource>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            {t("Cancel")}
          </Button>
          <Button onClick={() => void save()} disabled={detail.isLoading || update.isPending}>
            {t("Save changes")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

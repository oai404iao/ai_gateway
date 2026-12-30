import { useI18n } from "@/app/i18n";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import type { OAuthCredentialImportDraft } from "./import";

export const MAX_FILE_BYTES = 5 * 1024 * 1024;
export const MAX_FILES = 20;

export function CredentialEditorDialog({
  credential,
  onChange,
  onClose,
}: {
  credential: OAuthCredentialImportDraft | null;
  onChange: (patch: Partial<OAuthCredentialImportDraft>) => void;
  onClose: () => void;
}) {
  const { t } = useI18n();
  return (
    <Dialog open={Boolean(credential)} onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="max-h-[calc(100svh-2rem)] overflow-y-auto sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>{t("Edit credential secrets")}</DialogTitle>
          <DialogDescription>
            {t(
              "Review or replace imported tokens and identity fields. Values remain in memory until import.",
            )}
          </DialogDescription>
        </DialogHeader>
        {credential ? (
          <FieldGroup>
            <Field orientation="horizontal">
              <FieldLabel htmlFor="oauth-import-enabled">{t("Enable new credential")}</FieldLabel>
              <Switch
                id="oauth-import-enabled"
                checked={credential.enabled}
                onCheckedChange={(enabled) => onChange({ enabled: Boolean(enabled) })}
              />
            </Field>
            {credential.session_identity_mapping_enabled !== undefined && (
              <Field orientation="horizontal">
                <FieldLabel htmlFor="oauth-import-mapping">
                  {t("Enable session identity mapping")}
                </FieldLabel>
                <Switch
                  id="oauth-import-mapping"
                  checked={credential.session_identity_mapping_enabled}
                  onCheckedChange={(session_identity_mapping_enabled) =>
                    onChange({ session_identity_mapping_enabled })
                  }
                />
              </Field>
            )}
            <Field>
              <FieldLabel htmlFor="oauth-import-account-id">
                {t("Account ID override (optional)")}
              </FieldLabel>
              <Input
                id="oauth-import-account-id"
                value={credential.account_id}
                onChange={(event) => onChange({ account_id: event.target.value })}
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="oauth-import-user-id">
                {t("User ID override (optional)")}
              </FieldLabel>
              <Input
                id="oauth-import-user-id"
                value={credential.user_id}
                onChange={(event) => onChange({ user_id: event.target.value })}
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="oauth-import-id-token">{t("ID token (optional)")}</FieldLabel>
              <Textarea
                id="oauth-import-id-token"
                value={credential.id_token}
                onChange={(event) => onChange({ id_token: event.target.value })}
                rows={4}
                spellCheck={false}
                className="font-mono text-xs"
              />
              <FieldDescription>
                {t("When omitted, the gateway reads identity claims from the access token.")}
              </FieldDescription>
            </Field>
            <Field>
              <FieldLabel htmlFor="oauth-import-access-token">{t("Access token")}</FieldLabel>
              <Textarea
                id="oauth-import-access-token"
                value={credential.access_token}
                onChange={(event) => onChange({ access_token: event.target.value })}
                rows={5}
                spellCheck={false}
                className="font-mono text-xs"
                aria-invalid={!credential.access_token.trim()}
              />
              {!credential.access_token.trim() ? (
                <FieldError>{t("Access token is required.")}</FieldError>
              ) : null}
            </Field>
            <Field>
              <FieldLabel htmlFor="oauth-import-refresh-token">{t("Refresh token")}</FieldLabel>
              <Textarea
                id="oauth-import-refresh-token"
                value={credential.refresh_token}
                onChange={(event) => onChange({ refresh_token: event.target.value })}
                rows={5}
                spellCheck={false}
                className="font-mono text-xs"
                aria-invalid={!credential.refresh_token.trim()}
              />
              {!credential.refresh_token.trim() ? (
                <FieldError>{t("Refresh token is required.")}</FieldError>
              ) : null}
            </Field>
          </FieldGroup>
        ) : null}
        <DialogFooter>
          <Button onClick={onClose}>{t("Done")}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

export function SummaryCard({ label, value }: { label: string; value: number }) {
  return (
    <Card>
      <CardHeader>
        <CardDescription>{label}</CardDescription>
        <CardTitle className="text-2xl">{value}</CardTitle>
      </CardHeader>
    </Card>
  );
}

export function ImportStatusBadge({ credential }: { credential: OAuthCredentialImportDraft }) {
  const { t } = useI18n();
  if (credential.status === "imported") {
    return <Badge variant="success">{t("Imported")}</Badge>;
  }
  if (credential.status === "failed") {
    return <Badge variant="destructive">{t("Failed")}</Badge>;
  }
  if (credential.status === "importing") {
    return <Badge variant="info">{t("Importing")}</Badge>;
  }
  return <Badge variant="secondary">{t("Pending")}</Badge>;
}

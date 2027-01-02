import { useProviders } from "../api";
import type { ProviderView } from "@/api/types";
import { useParams } from "react-router";
import { useMemo, useState } from "react";
import { FileJson, RotateCcw, Trash2, WandSparkles } from "lucide-react";
import { useReturnPath } from "@/lib/page-navigation";
import { useConfigurationDraft } from "@/hooks/use-configuration-draft";
import { toast } from "sonner";
import type { OAuthCredentialImportInput } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { ErrorAlert } from "@/components/shared/async-resource";
import { PageHeader } from "@/components/shared/page-header";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Textarea } from "@/components/ui/textarea";
import { useProxies } from "@/features/admin/api";
import {
  type OAuthCredentialImportDraft,
  type OAuthImportDocument,
  type ImportedProxyDraft,
  parseOAuthImportDocuments,
  oauthImportError,
  credentialErrors,
  matchExistingProxy,
} from "./import";
import { OAuthImportProxyManager } from "./import-proxy-manager";
import { useImportOAuthCredential } from "./api";
import { OAuthImportReview } from "./import-review";
import { CredentialEditorDialog, MAX_FILE_BYTES, MAX_FILES } from "./import-dialog";

export default function ImportPage({
  embedded = false,
  provider,
}: { embedded?: boolean; provider?: ProviderView } = {}) {
  const registry = useProviders();
  const params = useParams();
  const { t } = useI18n();
  const selected = provider ?? registry.data?.find((item) => item.id === params.provider);
  if (registry.isLoading) return null;
  if (!selected?.capabilities.credential_import) return <p role="status">{t("Unavailable")}</p>;
  return (
    <ImportForm
      key={selected.id}
      provider={selected}
      embedded={embedded}
      providers={registry.data ?? []}
    />
  );
}

function ImportForm({
  embedded,
  provider,
  providers,
}: {
  embedded: boolean;
  provider: ProviderView;
  providers: ProviderView[];
}) {
  const { t } = useI18n();
  const returnTo = useReturnPath(`/admin/routing/upstream-credentials?provider=${provider.id}`);
  const proxiesQuery = useProxies();
  const importCredential = useImportOAuthCredential();
  const [jsonText, setJsonText] = useState("");
  const [uploadedDocuments, setUploadedDocuments] = useState<OAuthImportDocument[]>([]);
  const [credentials, setCredentials] = useState<OAuthCredentialImportDraft[]>([]);
  const [importedProxies, setImportedProxies] = useState<ImportedProxyDraft[]>([]);
  const [parseErrors, setParseErrors] = useState<string[]>([]);
  const [editingId, setEditingId] = useState<string | null>(null);
  const [importing, setImporting] = useState(false);
  const [sourceDirty, setSourceDirty] = useState(false);
  const { navigationGuard } = useConfigurationDraft(
    importing,
    sourceDirty || credentials.some((credential) => credential.status !== "imported"),
  );

  const proxies = proxiesQuery.data ?? [];
  const validProxyIds = useMemo(() => {
    const ids = new Set(importedProxies.map((proxy) => proxy.existing_proxy_id).filter(Boolean));
    for (const proxy of proxiesQuery.data ?? []) {
      if (proxy.enabled) ids.add(proxy.id);
      else ids.delete(proxy.id);
    }
    return ids;
  }, [importedProxies, proxiesQuery.data]);
  const editing = credentials.find((credential) => credential.id === editingId);

  const parseDocuments = () => {
    const documents = [...uploadedDocuments];
    if (jsonText.trim()) {
      documents.unshift({
        name: "pasted-oauth-credentials.json",
        content: jsonText,
      });
    }
    if (documents.length === 0) {
      toast.error(t("Paste JSON or choose at least one JSON file."));
      return;
    }
    const parsed = parseOAuthImportDocuments(documents, provider.id);
    for (const row of parsed.credentials) {
      if (
        !providers.some(
          (item) => item.id === row.provider_kind && item.capabilities.credential_import,
        )
      ) {
        row.errors.push("Provider does not support import.");
        row.selected = false;
      }
    }
    const matchedProxies = parsed.proxies.map((proxy) => ({
      ...proxy,
      existing_proxy_id: matchExistingProxy(proxy, proxies)?.id ?? "",
    }));
    const mappedBySource = new Map(
      matchedProxies.map((proxy) => [proxy.source_key, proxy.existing_proxy_id]),
    );
    setImportedProxies(matchedProxies);
    setCredentials(
      parsed.credentials.map((credential) => ({
        ...credential,
        proxy_id: mappedBySource.get(credential.source_proxy_key) ?? credential.proxy_id,
      })),
    );
    setParseErrors(parsed.errors);
    setSourceDirty(parsed.errors.length > 0);
    if (parsed.credentials.length === 0) {
      toast.error(t("No importable OAuth credentials were found."));
    } else {
      toast.success(
        t("Parsed {count} credential drafts.", {
          count: parsed.credentials.length,
        }),
      );
    }
  };

  const chooseFiles = async (files: FileList | null) => {
    if (!files) return;
    const selectedFiles = Array.from(files).slice(0, MAX_FILES);
    const oversized = selectedFiles.find((file) => file.size > MAX_FILE_BYTES);
    if (oversized) {
      toast.error(t("{name} exceeds the 5 MiB file limit.", { name: oversized.name }));
      return;
    }
    const documents = await Promise.all(
      selectedFiles.map(async (file) => ({
        name: file.name,
        content: await file.text(),
      })),
    );
    setUploadedDocuments(documents);
    setSourceDirty(true);
  };

  const patchCredential = (id: string, patch: Partial<OAuthCredentialImportDraft>) => {
    setCredentials((current) =>
      current.map((credential) =>
        credential.id === id
          ? {
              ...credential,
              ...patch,
              status:
                patch.status ?? (credential.status === "imported" ? credential.status : "pending"),
              result_message:
                patch.result_message ??
                (credential.status === "imported" ? credential.result_message : ""),
            }
          : credential,
      ),
    );
  };

  const assignImportedProxy = (sourceKey: string, proxyId: string) => {
    setImportedProxies((current) =>
      current.map((proxy) =>
        proxy.source_key === sourceKey ? { ...proxy, existing_proxy_id: proxyId } : proxy,
      ),
    );
    setCredentials((current) =>
      current.map((credential) =>
        credential.source_proxy_key === sourceKey
          ? { ...credential, proxy_id: proxyId }
          : credential,
      ),
    );
  };

  const runImport = async () => {
    const targets = credentials.filter(
      (credential) => credential.selected && credential.status !== "imported",
    );
    if (targets.length === 0) {
      toast.error(t("Select at least one pending credential."));
      return;
    }
    const invalid = targets.find(
      (credential) => credentialErrors(credential, validProxyIds).length > 0,
    );
    if (invalid) {
      toast.error(t("Fix validation errors before importing."));
      return;
    }

    setImporting(true);
    let success = 0;
    let failed = 0;
    for (const target of targets) {
      patchCredential(target.id, {
        status: "importing",
        result_message: "",
      });
      const input: OAuthCredentialImportInput = {
        provider_kind: target.provider_kind,
        provider_data: target.provider_data,
        label: target.label.trim(),
        enabled: target.enabled,
        session_identity_mapping_enabled: target.session_identity_mapping_enabled,
        transport_kind: target.transport_kind,
        proxy_id: target.proxy_id || null,
        quota_threshold_percent: Number(target.quota_threshold_percent),
        access_token: target.access_token.trim(),
        refresh_token: target.refresh_token.trim(),
        account_id: target.account_id.trim() || null,
        user_id: target.user_id.trim() || null,
      };
      if (target.id_token.trim()) input.id_token = target.id_token.trim();
      try {
        await importCredential.mutateAsync(input);
        success += 1;
        patchCredential(target.id, {
          status: "imported",
          result_message: t("Imported"),
        });
      } catch (error) {
        failed += 1;
        patchCredential(target.id, {
          status: "failed",
          result_message: oauthImportError(target.provider_kind, error, t),
        });
      }
    }
    setImporting(false);
    if (failed === 0) {
      toast.success(t("Imported {count} OAuth credentials.", { count: success }));
    } else {
      toast.warning(
        t("Import finished: {success} succeeded and {failed} failed.", {
          success,
          failed,
        }),
      );
    }
  };

  const clearSensitiveDrafts = () => {
    setSourceDirty(false);
    setJsonText("");
    setUploadedDocuments([]);
    setCredentials([]);
    setImportedProxies([]);
    setParseErrors([]);
    setEditingId(null);
  };

  const clearButton = (
    <Button
      variant="outline"
      size={embedded ? "sm" : "default"}
      onClick={clearSensitiveDrafts}
      disabled={importing && credentials.some((credential) => credential.status === "importing")}
    >
      <RotateCcw data-icon="inline-start" />
      {t("Clear drafts")}
    </Button>
  );
  return (
    <div className="flex flex-col gap-6">
      {navigationGuard}
      {embedded ? (
        <div className="flex justify-end">{clearButton}</div>
      ) : (
        <PageHeader backTo={returnTo} title={t("Advanced OAuth import")} actions={clearButton} />
      )}

      {proxiesQuery.error ? <ErrorAlert error={proxiesQuery.error} /> : null}

      <Alert>
        <FileJson />
        <AlertTitle>{t("Sensitive credential workspace")}</AlertTitle>
        <AlertDescription>
          {t(
            "Imported tokens remain only in this page's memory until submitted. Clear drafts when you finish, and protect exported JSON files as secrets.",
          )}
        </AlertDescription>
      </Alert>

      <Card>
        <CardHeader>
          <CardTitle>{t("1. Load JSON")}</CardTitle>
          <CardDescription>
            {t(
              "Use a credential or array (including CLIProxyAPI), an ai-gateway v3/v4 export, or a Sub2API export.",
            )}
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <Tabs defaultValue="paste">
            <TabsList>
              <TabsTrigger value="paste">{t("Paste JSON")}</TabsTrigger>
              <TabsTrigger value="files">{t("JSON files")}</TabsTrigger>
            </TabsList>
            <TabsContent value="paste">
              <FieldGroup>
                <Field>
                  <FieldLabel htmlFor="oauth-import-json">{t("Credential JSON")}</FieldLabel>
                  <Textarea
                    id="oauth-import-json"
                    value={jsonText}
                    onChange={(event) => {
                      setJsonText(event.target.value);
                      setSourceDirty(
                        Boolean(event.target.value.trim() || uploadedDocuments.length),
                      );
                    }}
                    rows={12}
                    spellCheck={false}
                    placeholder='{"access_token":"…","refresh_token":"…"}'
                    className="font-mono text-xs"
                  />
                </Field>
              </FieldGroup>
            </TabsContent>
            <TabsContent value="files">
              <FieldGroup>
                <Field>
                  <FieldLabel htmlFor="oauth-import-files">{t("JSON files")}</FieldLabel>
                  <Input
                    id="oauth-import-files"
                    type="file"
                    accept=".json,application/json"
                    multiple
                    onChange={(event) => void chooseFiles(event.target.files)}
                  />
                  <FieldDescription>{t("Up to 20 files, 5 MiB each.")}</FieldDescription>
                </Field>
                {uploadedDocuments.length > 0 ? (
                  <div className="flex flex-wrap gap-2">
                    {uploadedDocuments.map((document) => (
                      <Badge key={document.name} variant="secondary">
                        {document.name}
                      </Badge>
                    ))}
                  </div>
                ) : null}
              </FieldGroup>
            </TabsContent>
          </Tabs>
          <div className="flex flex-wrap gap-2">
            <Button onClick={parseDocuments}>
              <WandSparkles data-icon="inline-start" />
              {t("Parse into drafts")}
            </Button>
            <Button
              variant="outline"
              onClick={() => {
                setUploadedDocuments([]);
                setJsonText("");
                setSourceDirty(false);
              }}
            >
              <Trash2 data-icon="inline-start" />
              {t("Clear sources")}
            </Button>
          </div>
          {parseErrors.length > 0 ? (
            <Alert variant="destructive">
              <AlertTitle>{t("Some input could not be parsed")}</AlertTitle>
              <AlertDescription>
                <ul className="list-disc pl-4">
                  {parseErrors.map((error) => (
                    <li key={error}>{t(error)}</li>
                  ))}
                </ul>
              </AlertDescription>
            </Alert>
          ) : null}
        </CardContent>
      </Card>

      <OAuthImportProxyManager
        proxies={proxies}
        importedProxies={importedProxies}
        onAssignImportedProxy={assignImportedProxy}
        onProxyDeleted={(proxyId) => {
          setCredentials((current) =>
            current.map((credential) =>
              credential.proxy_id === proxyId ? { ...credential, proxy_id: "" } : credential,
            ),
          );
          setImportedProxies((current) =>
            current.map((proxy) =>
              proxy.existing_proxy_id === proxyId ? { ...proxy, existing_proxy_id: "" } : proxy,
            ),
          );
        }}
      />

      <OAuthImportReview
        credentials={credentials}
        setCredentials={setCredentials}
        patchCredential={patchCredential}
        proxies={proxies}
        importedProxies={importedProxies}
        validProxyIds={validProxyIds}
        importing={importing}
        onImport={() => void runImport()}
        onEdit={setEditingId}
      />

      <CredentialEditorDialog
        credential={editing ?? null}
        onChange={(patch) => {
          if (editing) patchCredential(editing.id, patch);
        }}
        onClose={() => setEditingId(null)}
      />
    </div>
  );
}

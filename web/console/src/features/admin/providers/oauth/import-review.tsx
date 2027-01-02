import { useId, useState, type Dispatch, type SetStateAction } from "react";
import { Pencil, Trash2, Upload } from "lucide-react";
import type { ProxyView } from "@/api/types";
import { toast } from "sonner";
import { useI18n } from "@/app/i18n";
import { ResourceTable, type Column } from "@/components/shared/resource-table";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Field, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Spinner } from "@/components/ui/spinner";
import { NO_PROXY } from "./credential-helpers";
import { ProxyImpact } from "./credential-fields";
import { TransportField } from "../transport-field";
import { OAuthAccountIdentity } from "./account-identity";
import { ImportStatusBadge, SummaryCard } from "./import-dialog";
import {
  credentialErrors,
  credentialWarnings,
  type OAuthCredentialImportDraft,
  type ImportedProxyDraft,
} from "./import";

export function OAuthImportReview({
  credentials,
  setCredentials,
  patchCredential,
  proxies,
  importedProxies,
  validProxyIds,
  importing,
  onImport,
  onEdit,
}: {
  credentials: OAuthCredentialImportDraft[];
  setCredentials: Dispatch<SetStateAction<OAuthCredentialImportDraft[]>>;
  patchCredential: (id: string, patch: Partial<OAuthCredentialImportDraft>) => void;
  proxies: ProxyView[];
  importedProxies: ImportedProxyDraft[];
  validProxyIds: Set<string>;
  importing: boolean;
  onImport: () => void;
  onEdit: (id: string) => void;
}) {
  const { t } = useI18n();
  const [bulkProxyId, setBulkProxyId] = useState(NO_PROXY);
  const bulkProxyFieldId = useId();
  const proxyImpactId = useId();
  if (credentials.length === 0) return null;
  const enabledProxies = proxies.filter((proxy) => proxy.enabled);
  const proxyOptions = (
    <SelectContent>
      <SelectGroup>
        <SelectItem value={NO_PROXY}>{t("No proxy selected")}</SelectItem>
        {enabledProxies.map((proxy) => (
          <SelectItem key={proxy.id} value={proxy.id}>
            {proxy.name}
          </SelectItem>
        ))}
      </SelectGroup>
    </SelectContent>
  );
  const selected = credentials.filter((credential) => credential.selected);
  const ready = selected.filter(
    (credential) => credentialErrors(credential, validProxyIds).length === 0,
  );
  const importedCount = credentials.filter((credential) => credential.status === "imported").length;
  const failedCount = credentials.filter((credential) => credential.status === "failed").length;
  const assignSelected = (proxyIds: string[]) => {
    if (!proxyIds.length) {
      toast.error(t("Create or enable at least one proxy first."));
      return;
    }
    setCredentials((current) => {
      let index = 0;
      return current.map((credential) =>
        credential.selected
          ? { ...credential, proxy_id: proxyIds[index++ % proxyIds.length] }
          : credential,
      );
    });
  };
  const columns: Column<OAuthCredentialImportDraft>[] = [
    {
      key: "select",
      header: (
        <Checkbox
          aria-label={t("Select all credentials")}
          checked={selected.length === credentials.length}
          onCheckedChange={(checked) =>
            setCredentials((current) =>
              current.map((credential) => ({
                ...credential,
                selected: Boolean(checked),
              })),
            )
          }
        />
      ),
      className: "align-top",
      render: (credential) => {
        const index = credentials.indexOf(credential);
        return (
          <Checkbox
            aria-label={t("Select credential {number}", {
              number: index + 1,
            })}
            checked={credential.selected}
            disabled={credential.status === "imported"}
            onCheckedChange={(checked) =>
              patchCredential(credential.id, {
                selected: Boolean(checked),
              })
            }
          />
        );
      },
    },
    {
      key: "credential",
      header: t("Credential"),
      className: "min-w-72 align-top",
      render: (credential) => {
        const index = credentials.indexOf(credential);
        const errors = credentialErrors(credential, validProxyIds);
        const warnings = credentialWarnings(credential, importedProxies);
        return (
          <>
            <Input
              aria-label={t("Label for credential {number}", {
                number: index + 1,
              })}
              value={credential.label}
              onChange={(event) =>
                patchCredential(credential.id, {
                  label: event.target.value,
                })
              }
            />
            <div className="mt-2 flex flex-wrap gap-1">
              <Badge variant="outline">{credential.provider_kind}</Badge>
              <Badge variant="outline">{credential.source}</Badge>
              {credential.email ? <Badge variant="secondary">{credential.email}</Badge> : null}
            </div>
            <OAuthAccountIdentity accountId={credential.account_id} userId={credential.user_id} />
            {errors.map((error) => (
              <FieldError className="mt-1 text-xs" key={error}>
                {t(error)}
              </FieldError>
            ))}
            {warnings.map((warning) => (
              <p className="mt-1 text-xs text-warning-foreground" key={warning}>
                {t(warning)}
              </p>
            ))}
          </>
        );
      },
    },
    {
      key: "transport",
      header: t("Transport"),
      className: "min-w-44 align-top",
      render: (credential) => (
        <TransportField
          inline
          allowDefault
          label={t("Transport for {label}", { label: credential.label })}
          value={credential.transport_kind ?? null}
          disabled={importing || credential.status === "imported"}
          onChange={(transport_kind) => patchCredential(credential.id, { transport_kind })}
        />
      ),
    },
    {
      key: "proxy",
      header: t("Outbound proxy"),
      className: "min-w-56 align-top",
      render: (credential) => (
        <Select
          value={credential.proxy_id || NO_PROXY}
          onValueChange={(value) =>
            patchCredential(credential.id, {
              proxy_id: value === NO_PROXY ? "" : value,
            })
          }
        >
          <SelectTrigger
            aria-describedby={proxyImpactId}
            aria-label={t("Proxy for {label}", {
              label: credential.label,
            })}
          >
            <SelectValue />
          </SelectTrigger>
          {proxyOptions}
        </Select>
      ),
    },
    {
      key: "threshold",
      header: t("Threshold"),
      className: "min-w-28 align-top",
      render: (credential) => (
        <Input
          aria-label={t("Threshold for {label}", {
            label: credential.label,
          })}
          type="number"
          min={1}
          max={100}
          value={credential.quota_threshold_percent}
          onChange={(event) =>
            patchCredential(credential.id, {
              quota_threshold_percent: event.target.value,
            })
          }
        />
      ),
    },
    {
      key: "status",
      header: t("Status"),
      className: "align-top",
      render: (credential) => (
        <>
          <ImportStatusBadge credential={credential} />
          {credential.result_message ? (
            <p className="mt-2 max-w-48 text-xs text-muted-foreground">
              {credential.result_message}
            </p>
          ) : null}
        </>
      ),
    },
    {
      key: "actions",
      header: t("Actions"),
      pinned: true,
      className: "align-top",
      render: (credential) => (
        <div className="flex justify-end gap-1">
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label={t("Edit tokens for {label}", {
              label: credential.label,
            })}
            onClick={() => onEdit(credential.id)}
          >
            <Pencil />
          </Button>
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label={t("Remove {label}", {
              label: credential.label,
            })}
            onClick={() =>
              setCredentials((current) => current.filter((item) => item.id !== credential.id))
            }
          >
            <Trash2 />
          </Button>
        </div>
      ),
    },
  ];
  return (
    <>
      <div className="grid gap-4 sm:grid-cols-4">
        <SummaryCard label={t("Drafts")} value={credentials.length} />
        <SummaryCard label={t("Selected")} value={selected.length} />
        <SummaryCard label={t("Imported")} value={importedCount} />
        <SummaryCard label={t("Failed")} value={failedCount} />
      </div>

      <Card>
        <CardHeader>
          <CardTitle>{t("2. Review credentials")}</CardTitle>
          <CardDescription>
            {t(
              "With System default, authorization and validation use the system setting. New credentials inherit it. Existing credentials keep their transport.",
            )}
          </CardDescription>
          <CardDescription id={proxyImpactId}>
            <ProxyImpact />
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <div className="flex flex-wrap items-end gap-3">
            <Field className="min-w-56">
              <FieldLabel htmlFor={bulkProxyFieldId}>{t("Bulk proxy assignment")}</FieldLabel>
              <Select value={bulkProxyId} onValueChange={setBulkProxyId}>
                <SelectTrigger id={bulkProxyFieldId} aria-describedby={proxyImpactId}>
                  <SelectValue />
                </SelectTrigger>
                {proxyOptions}
              </Select>
            </Field>
            <Button
              variant="outline"
              onClick={() => assignSelected([bulkProxyId === NO_PROXY ? "" : bulkProxyId])}
            >
              {t("Apply to selected")}
            </Button>
            <Button
              variant="outline"
              onClick={() => assignSelected(enabledProxies.map((proxy) => proxy.id))}
            >
              {t("Round-robin selected")}
            </Button>
          </div>

          <ResourceTable
            columns={columns}
            rows={credentials}
            rowKey={(credential) => credential.id}
            pagination={false}
          />

          <div className="flex flex-wrap items-center justify-between gap-3">
            <p className="text-sm text-muted-foreground">
              {t("{ready} of {selected} selected drafts are ready.", {
                ready: ready.length,
                selected: selected.length,
              })}
            </p>
            <Button onClick={onImport} disabled={importing || ready.length === 0}>
              {importing ? <Spinner data-icon="inline-start" /> : null}
              <Upload data-icon="inline-start" />
              {t("Validate and import selected")}
            </Button>
          </div>
        </CardContent>
      </Card>
    </>
  );
}

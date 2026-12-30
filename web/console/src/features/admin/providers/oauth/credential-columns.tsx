import { authLabels } from "./credential-helpers";
import { CredentialQuotaPanel } from "../quota/credential-quota";
import { TransportLabel } from "../transport-field";
import { Pencil, RefreshCw, Trash2 } from "lucide-react";
import type { ProviderView, OAuthCredentialView } from "@/api/types";
import type { Column } from "@/components/shared/resource-table";
import { StatusBadge } from "@/components/shared/status-badge";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { formatDateTime } from "@/lib/dates";
import { formatInteger } from "@/lib/formatters";
import { OAuthAccountIdentity } from "./account-identity";

interface BuildOAuthCredentialColumnsOptions {
  capabilities: ProviderView["capabilities"];
  t: (key: string, values?: Record<string, string | number>) => string;
  selected: Set<string>;
  allSelected: boolean;
  proxies: Array<{ id: string; name: string }>;
  refreshCredentialPending: boolean;
  deleteCredentialPending: boolean;
  onToggleAll: () => void;
  onToggleCredential: (credential: OAuthCredentialView) => void;
  onEdit: (id: string) => void;
  onRefresh: (credential: OAuthCredentialView) => void;
  onDelete: (credential: OAuthCredentialView) => void;
}

export function buildOAuthCredentialColumns({
  t,
  capabilities,
  selected,
  allSelected,
  proxies,
  refreshCredentialPending,
  deleteCredentialPending,
  onToggleAll,
  onToggleCredential,
  onEdit,
  onRefresh,
  onDelete,
}: BuildOAuthCredentialColumnsOptions): Column<OAuthCredentialView>[] {
  const columns: Column<OAuthCredentialView>[] = [
    {
      key: "select",
      header: (
        <Checkbox
          aria-label={t("Select all credentials")}
          checked={allSelected}
          onCheckedChange={onToggleAll}
        />
      ),
      className: "w-12 align-top",
      render: (credential) => (
        <Checkbox
          aria-label={t("Select {label}", {
            label: credential.label,
          })}
          checked={selected.has(credential.id)}
          onCheckedChange={() => onToggleCredential(credential)}
        />
      ),
    },
    {
      key: "credential",
      header: t("Credential"),
      className: "min-w-52 align-top",
      render: (credential) => (
        <>
          <div className="font-medium">{credential.label}</div>
          {credential.email && credential.email !== credential.label && (
            <div className="text-xs text-muted-foreground">{credential.email}</div>
          )}
          <OAuthAccountIdentity accountId={credential.account_id} userId={credential.user_id} />
          <div className="mt-2 flex flex-wrap gap-1">
            {credential.plan_type ? (
              <Badge variant="secondary">{credential.plan_type}</Badge>
            ) : null}
            {credential.is_fedramp ? <Badge variant="outline">FedRAMP</Badge> : null}
          </div>
          {capabilities.model_discovery && (
            <p className="mt-2 text-xs text-muted-foreground">
              {t("Available models: {count}", {
                count: formatInteger(credential.available_models.length),
              })}
            </p>
          )}
          {credential.last_error_code ? (
            <p className="mt-2 max-w-64 text-xs text-destructive">
              {credential.last_error_code}
              {credential.last_error_summary ? `: ${credential.last_error_summary}` : ""}
            </p>
          ) : null}
        </>
      ),
    },
    {
      key: "status",
      header: t("Status"),
      className: "align-top",
      render: (credential) => (
        <>
          <StatusBadge value={credential.enabled} />
          <p className="mt-2 text-xs">{t(authLabels[credential.auth_status])}</p>
        </>
      ),
    },
    {
      key: "quota",
      header: t("Quota"),
      className: "min-w-56 align-top",
      render: (credential) => (
        <CredentialQuotaPanel
          id={credential.id}
          label={credential.label}
          canReset={capabilities.quota_reset}
        />
      ),
    },
    {
      key: "token",
      header: t("Token"),
      className: "min-w-44 align-top text-sm",
      render: (credential) => (
        <>
          <p>{formatDateTime(credential.access_token_expires_at)}</p>
          <p className="mt-1 text-xs text-muted-foreground">
            {t("Refreshed {time}", {
              time: formatDateTime(credential.last_refreshed_at),
            })}
          </p>
        </>
      ),
    },
    {
      key: "transport",
      header: t("Transport"),
      className: "align-top text-sm",
      render: (credential) => <TransportLabel value={credential.transport_kind} />,
    },
    {
      key: "proxy",
      header: t("Outbound proxy"),
      className: "align-top text-sm",
      render: (credential) => (
        <p className="text-xs text-muted-foreground">
          {credential.proxy_id
            ? (proxies.find((proxy) => proxy.id === credential.proxy_id)?.name ??
              t("Proxy assigned"))
            : t("Direct")}
        </p>
      ),
    },
    {
      key: "actions",
      header: t("Actions"),
      pinned: true,
      className: "align-top",
      render: (credential) => (
        <div className="flex flex-col items-end gap-1">
          <div className="flex gap-1">
            <Tooltip disableHoverablePopup>
              <TooltipTrigger
                render={
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    aria-label={t("Edit {label}", {
                      label: credential.label,
                    })}
                    onClick={() => onEdit(credential.id)}
                  />
                }
              >
                <Pencil />
              </TooltipTrigger>
              <TooltipContent side="left">
                {t("Edit {label}", {
                  label: credential.label,
                })}
              </TooltipContent>
            </Tooltip>
          </div>
          <div className="flex gap-1">
            {capabilities.oauth && (
              <Tooltip disableHoverablePopup>
                <TooltipTrigger
                  render={
                    <Button
                      variant="ghost"
                      size="icon-sm"
                      aria-label={t("Refresh token for {label}", {
                        label: credential.label,
                      })}
                      disabled={refreshCredentialPending}
                      onClick={() => onRefresh(credential)}
                    />
                  }
                >
                  <RefreshCw />
                </TooltipTrigger>
                <TooltipContent side="left">
                  {t("Refresh token for {label}", {
                    label: credential.label,
                  })}
                </TooltipContent>
              </Tooltip>
            )}
            <Tooltip disableHoverablePopup>
              <TooltipTrigger
                render={
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    aria-label={t("Delete {label}", {
                      label: credential.label,
                    })}
                    disabled={deleteCredentialPending}
                    onClick={() => onDelete(credential)}
                  />
                }
              >
                <Trash2 />
              </TooltipTrigger>
              <TooltipContent side="left">
                {t("Delete {label}", {
                  label: credential.label,
                })}
              </TooltipContent>
            </Tooltip>
          </div>
        </div>
      ),
    },
  ];
  return columns.filter((column) => column.key !== "quota" || capabilities.quota_read);
}

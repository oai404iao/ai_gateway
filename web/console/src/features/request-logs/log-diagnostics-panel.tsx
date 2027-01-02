import { useId } from "react";
import { Check, Copy, Download } from "lucide-react";
import type { RequestLogDiagnostics } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { AsyncResource } from "@/components/shared/async-resource";
import { DetailField } from "@/components/shared/detail-field";
import { EmptyState } from "@/components/shared/empty-state";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { formatDateTime } from "@/lib/dates";
import { formatBytes, formatInteger } from "@/lib/formatters";
import { useRequestLogDiagnostics } from "./api";
import { downloadDiagnosticsJson } from "./request-log-exports";
import { RequestLifecycle } from "./request-lifecycle";
import { useLogCopy } from "./use-log-copy";

function DiagnosticHeaders({
  title,
  headers,
  emptyMessage,
}: {
  title: string;
  headers: RequestLogDiagnostics["upstream_headers"];
  emptyMessage: string;
}) {
  const { t } = useI18n();
  const titleId = useId();
  return (
    <section className="flex flex-col gap-1.5">
      <h3 id={titleId} className="text-xs font-medium text-muted-foreground">
        {title}
      </h3>
      {headers.length > 0 ? (
        <div className="max-h-48 overflow-auto rounded-md border">
          <table aria-labelledby={titleId} className="w-full border-collapse text-xs">
            <thead className="sticky top-0 bg-muted/80 text-left">
              <tr className="border-b">
                <th className="px-2.5 py-1.5 font-medium">{t("Name")}</th>
                <th className="px-2.5 py-1.5 font-medium">{t("Value")}</th>
              </tr>
            </thead>
            <tbody className="divide-y font-mono">
              {headers.map(([name, value], idx) => (
                <tr key={`${name}-${idx}`}>
                  <td className="px-2.5 py-1 align-top whitespace-nowrap text-muted-foreground">
                    {name}
                  </td>
                  <td className="px-2.5 py-1 align-top break-all whitespace-pre-wrap">{value}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        <p className="text-xs text-muted-foreground">{emptyMessage}</p>
      )}
    </section>
  );
}

export function RequestLogDiagnosticsPanel({
  requestId,
  enabled,
}: {
  requestId: string | null;
  enabled: boolean;
}) {
  const { t } = useI18n();
  const query = useRequestLogDiagnostics(requestId, enabled);
  const { copied, copy } = useLogCopy(requestId);
  const record = query.data;
  const body = record?.upstream_body;

  return (
    <AsyncResource
      isLoading={query.isLoading}
      error={query.error}
      fallback={
        <div className="flex flex-col gap-3">
          <Skeleton className="h-14 w-full" />
          <Skeleton className="h-32 w-full" />
        </div>
      }
    >
      {!record ? (
        <EmptyState
          title={t("No raw response or anomaly diagnostics were recorded for this request.")}
        />
      ) : (
        <div className="flex flex-col gap-4">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-2">
              {record.trigger_kind !== "lifecycle" ? (
                <Badge variant="outline" className="font-mono text-xs">
                  {record.trigger_kind}
                </Badge>
              ) : null}
              {record.upstream_body_truncated ? (
                <Badge variant="destructive">{t("Truncated")}</Badge>
              ) : null}
            </div>
            <div className="flex flex-wrap items-center gap-1.5">
              {body ? (
                <Button type="button" variant="outline" size="sm" onClick={() => void copy(body)}>
                  {copied ? (
                    <Check className="size-3.5 text-primary" data-icon="inline-start" />
                  ) : (
                    <Copy className="size-3.5" data-icon="inline-start" />
                  )}
                  {copied ? t("Copied") : t("Copy body")}
                </Button>
              ) : null}
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => downloadDiagnosticsJson(record)}
              >
                <Download className="size-3.5" data-icon="inline-start" />
                {t("Download JSON")}
              </Button>
            </div>
          </div>

          {record.lifecycle && <RequestLifecycle life={record.lifecycle} />}
          {record.trigger_kind !== "lifecycle" && (
            <>
              <dl className="grid grid-cols-2 gap-x-3 gap-y-3 rounded-lg border bg-muted/20 p-3">
                <DetailField label={t("Trigger kind")} value={record.trigger_kind} mono />
                <DetailField label={t("Captured at")} value={formatDateTime(record.captured_at)} />
                <DetailField
                  label={t("Upstream status")}
                  value={record.upstream_status ?? "—"}
                  mono
                />
                <DetailField
                  label={t("Response size")}
                  value={`${formatBytes(record.upstream_body_bytes)} (${formatInteger(record.upstream_body_bytes)} B)`}
                  mono
                />
              </dl>

              {record.request_headers && (
                <DiagnosticHeaders
                  title={t("Client request headers")}
                  headers={record.request_headers}
                  emptyMessage={t("No client request headers captured.")}
                />
              )}
              <DiagnosticHeaders
                title={t("Upstream response headers")}
                headers={record.upstream_headers}
                emptyMessage={t("No upstream headers captured.")}
              />

              <section className="flex flex-col gap-1.5">
                <div className="flex items-center justify-between gap-2">
                  <h3 className="text-xs font-medium text-muted-foreground">
                    {t("Upstream body")}
                  </h3>
                  {record.upstream_body_encoding === "base64" ? (
                    <Badge variant="secondary" className="font-mono text-[10px]">
                      base64
                    </Badge>
                  ) : null}
                </div>
                {body ? (
                  <pre className="max-h-72 overflow-auto rounded-md border bg-muted/30 p-3 font-mono text-xs break-all whitespace-pre-wrap">
                    {body}
                  </pre>
                ) : (
                  <p className="text-xs text-muted-foreground">{t("No upstream body captured.")}</p>
                )}
              </section>
            </>
          )}
          {record.terminal_frame ? (
            <section className="flex flex-col gap-1.5">
              <h3 className="text-xs font-medium text-muted-foreground">{t("Terminal frame")}</h3>
              <pre className="max-h-48 overflow-auto rounded-md border bg-muted/30 p-3 font-mono text-xs break-all whitespace-pre-wrap">
                {record.terminal_frame}
              </pre>
            </section>
          ) : null}

          {record.stream_tail ? (
            <section className="flex flex-col gap-1.5">
              <h3 className="text-xs font-medium text-muted-foreground">{t("Stream tail")}</h3>
              <pre className="max-h-48 overflow-auto rounded-md border bg-muted/30 p-3 font-mono text-xs break-all whitespace-pre-wrap">
                {record.stream_tail}
              </pre>
            </section>
          ) : null}

          {record.usage_diagnostic ? (
            <section className="flex flex-col gap-1.5">
              <h3 className="text-xs font-medium text-muted-foreground">{t("Usage diagnostic")}</h3>
              <pre className="max-h-48 overflow-auto rounded-md border bg-muted/30 p-3 font-mono text-xs break-all whitespace-pre-wrap">
                {JSON.stringify(record.usage_diagnostic, null, 2)}
              </pre>
            </section>
          ) : null}

          {record.request_body ? (
            <section className="flex flex-col gap-1.5">
              <div className="flex flex-wrap items-center gap-2">
                <h3 className="text-xs font-medium text-muted-foreground">{t("Request body")}</h3>
                {record.request_body_bytes != null ? (
                  <span className="text-xs text-muted-foreground">
                    {formatBytes(record.request_body_bytes)}
                  </span>
                ) : null}
                {record.request_body_truncated ? (
                  <Badge variant="destructive">{t("Request truncated")}</Badge>
                ) : null}
              </div>
              <p className="text-xs text-muted-foreground">
                {t(
                  "Client headers reflect the incoming request. Request multipliers use channel JSON after transforms and metadata filtering. The provider may still rewrite the request before sending it.",
                )}
              </p>
              <pre className="max-h-48 overflow-auto rounded-md border bg-muted/30 p-3 font-mono text-xs break-all whitespace-pre-wrap">
                {record.request_body}
              </pre>
            </section>
          ) : null}
        </div>
      )}
    </AsyncResource>
  );
}

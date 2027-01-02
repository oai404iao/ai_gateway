import type { RequestLogDiagnostics, RequestLogView } from "@/api/types";

function csvEscape(key: keyof RequestLogView, value: RequestLogView[keyof RequestLogView]): string {
  if (value === null || value === undefined) return "";
  const raw = String(value);
  const text =
    (key === "response_model" || key === "session_id") && /^\s*[=+@-]/.test(raw) ? `'${raw}` : raw;
  if (/[",\n\r]/.test(text)) return `"${text.replaceAll('"', '""')}"`;
  return text;
}

function triggerDownload(content: string, mimeType: string, filename: string) {
  const blob = new Blob([content], { type: mimeType });
  const url = URL.createObjectURL(blob);
  const anchor = document.createElement("a");
  anchor.href = url;
  anchor.download = filename;
  document.body.appendChild(anchor);
  anchor.click();
  anchor.remove();
  URL.revokeObjectURL(url);
}

function exportFilename(extension: "csv" | "jsonl") {
  const stamp = new Date().toISOString().replaceAll(":", "-").slice(0, 19);
  return `request-logs-${stamp}.${extension}`;
}

export function downloadDiagnosticsJson(record: RequestLogDiagnostics) {
  triggerDownload(
    JSON.stringify(record, null, 2),
    "application/json",
    `diagnostics-${record.request_id}.json`,
  );
}

export function exportRowsAsCsv(rows: RequestLogView[], isSystemView: boolean) {
  const headers: readonly (keyof RequestLogView)[] = [
    "id",
    "started_at",
    "completed_at",
    "client_model",
    "upstream_model",
    "response_model",
    "requested_service_tier",
    "service_tier",
    "api_format",
    "api_operation",
    "request_protocol",
    "dispatch",
    "bridge_reason",
    "bridge_finish_reason",
    "client_kind",
    "session_source",
    "session_id",
    ...(isSystemView ? (["channel_name", "user_name"] as const) : []),
    "outcome",
    "response_status_code",
    "ttft_ms",
    "total_duration_ms",
    "output_tokens_per_second",
    "input_tokens",
    "cached_input_tokens",
    "cache_write_tokens",
    "output_tokens",
    "reasoning_tokens",
    "billing_mode",
    "billable_units",
    "flat_unit_price",
    "cost_amount",
    "charged_amount",
    "error_code",
    "error_summary",
  ];

  const lines = [
    headers.join(","),
    ...rows.map((row) => headers.map((key) => csvEscape(key, row[key])).join(",")),
  ];
  triggerDownload(lines.join("\n"), "text/csv;charset=utf-8", exportFilename("csv"));
}

export function exportRowsAsJsonl(rows: RequestLogView[], isSystemView: boolean) {
  const content = rows
    .map((row) => {
      const record = { ...row };
      delete record.channel_group_id;
      delete record.channel_group_name;
      if (!isSystemView) {
        delete record.channel_id;
        delete record.channel_name;
      }
      return JSON.stringify(record);
    })
    .join("\n");
  triggerDownload(content, "application/x-ndjson;charset=utf-8", exportFilename("jsonl"));
}

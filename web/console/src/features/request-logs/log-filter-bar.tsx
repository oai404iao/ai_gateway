import { type RefObject, useMemo, useState } from "react";
import { Columns3, Download, ListFilter, Radio, Search, X } from "lucide-react";
import type { AdminRequestLogQuery, RequestLogView } from "@/api/types";
import { useI18n } from "@/app/i18n";
import {
  ApiKeyFilterCombobox,
  UserFilterCombobox,
} from "@/components/shared/entity-filter-comboboxes";
import type { Column } from "@/components/shared/resource-table";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import {
  Combobox,
  ComboboxContent,
  ComboboxEmpty,
  ComboboxInput,
  ComboboxItem,
  ComboboxList,
} from "@/components/ui/combobox";
import {
  DropdownMenu,
  DropdownMenuCheckboxItem,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "@/components/ui/input-group";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Spinner } from "@/components/ui/spinner";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { useAdminApiKey, useUser } from "@/features/admin/api";
import { useOwnApiKey } from "@/features/api-keys/api";
import { useModelOptions } from "@/features/request-logs/api";
import { formatDateTime, formatDateTimeLocalInput } from "@/lib/dates";
import {
  API_FORMATS,
  API_OPERATIONS,
  apiFormatLabel,
  apiOperationLabel,
  outcomeLabel,
} from "@/lib/permissions";
import { cn } from "@/lib/utils";
import {
  emptyFilters,
  filterDraft,
  LIMITS,
  OUTCOMES,
  toQuery,
  uuid,
  type ApiFormatFilter,
  type ApiOperationFilter,
  type OutcomeFilter,
  type RequestLogFilterDraft,
} from "./request-logs-filters";

const TIME_RANGE_PRESETS = [
  { key: "15m", label: "15m", ariaLabel: "Last 15m", ms: 15 * 60_000 },
  { key: "1h", label: "1h", ariaLabel: "Last 1h", ms: 60 * 60_000 },
  { key: "6h", label: "6h", ariaLabel: "Last 6h", ms: 6 * 60 * 60_000 },
  { key: "24h", label: "24h", ariaLabel: "Last 24h", ms: 24 * 60 * 60_000 },
  { key: "7d", label: "7d", ariaLabel: "Last 7d", ms: 7 * 24 * 60 * 60_000 },
] as const;

function csvEscape(key: keyof RequestLogView, value: RequestLogView[keyof RequestLogView]): string {
  if (value === null || value === undefined) return "";
  const raw = String(value);
  const text =
    (key === "response_model" || key === "session_id") && /^\s*[=+@-]/.test(raw) ? `'${raw}` : raw;
  if (/[",\n\r]/.test(text)) return `"${text.replaceAll('"', '""')}"`;
  return text;
}

function triggerDownload(content: string, mimeType: string, extension: "csv" | "jsonl") {
  const blob = new Blob([content], { type: mimeType });
  const url = URL.createObjectURL(blob);
  const stamp = new Date().toISOString().replaceAll(":", "-").slice(0, 19);
  const anchor = document.createElement("a");
  anchor.href = url;
  anchor.download = `request-logs-${stamp}.${extension}`;
  document.body.appendChild(anchor);
  anchor.click();
  anchor.remove();
  URL.revokeObjectURL(url);
}

function exportRowsAsCsv(rows: RequestLogView[], isSystemView: boolean) {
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
  triggerDownload(lines.join("\n"), "text/csv;charset=utf-8", "csv");
}

function exportRowsAsJsonl(rows: RequestLogView[], isSystemView: boolean) {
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
  triggerDownload(content, "application/x-ndjson;charset=utf-8", "jsonl");
}

interface AdvancedFilterFormProps {
  scope: "own" | "system";
  isSystemView: boolean;
  filters: AdminRequestLogQuery;
  filtersOpen: boolean;
  isFetching: boolean;
  onApply: (next: AdminRequestLogQuery) => void;
  onClear: () => void;
}

function AdvancedFilterForm({
  scope,
  isSystemView,
  filters,
  filtersOpen,
  isFetching,
  onApply,
  onClear,
}: AdvancedFilterFormProps) {
  const { t } = useI18n();
  const [draft, setDraft] = useState(() => filterDraft(filters));
  const modelOptions = useModelOptions(filtersOpen);
  const draftAdminKey = useAdminApiKey(isSystemView && draft.api_key_id ? draft.api_key_id : "")
    .data?.data;

  const updateDraft = (partial: Partial<RequestLogFilterDraft>) => {
    setDraft((previous) => ({ ...previous, ...partial }));
  };

  const applyFilters = () => {
    const next = toQuery(draft);
    for (const key of ["started_after", "started_before"] as const) {
      if (draft[key] === formatDateTimeLocalInput(filters[key], true)) next[key] = filters[key];
    }
    onApply(next);
  };

  return (
    <form
      className="flex flex-col gap-4"
      onSubmit={(event) => {
        event.preventDefault();
        applyFilters();
      }}
    >
      <FieldGroup className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-7">
        {isSystemView ? (
          <Field>
            <FieldLabel htmlFor="request-log-user">{t("User")}</FieldLabel>
            <UserFilterCombobox
              id="request-log-user"
              ariaLabel={t("User")}
              value={draft.user_id}
              onValueChange={(userId) => {
                updateDraft({
                  user_id: userId,
                  api_key_id:
                    draft.api_key_id && (!userId || draftAdminKey?.user_id === userId)
                      ? draft.api_key_id
                      : "",
                });
              }}
            />
          </Field>
        ) : null}
        <Field>
          <FieldLabel htmlFor="request-log-api-key">{t("API key")}</FieldLabel>
          <ApiKeyFilterCombobox
            id="request-log-api-key"
            ariaLabel={t("API key")}
            scope={scope}
            userId={isSystemView ? draft.user_id : undefined}
            value={draft.api_key_id}
            onValueChange={(apiKeyId) => updateDraft({ api_key_id: apiKeyId })}
          />
        </Field>
        <Field className={cn(!isSystemView && "xl:col-span-2")}>
          <FieldLabel htmlFor="request-log-model">{t("Requested model")}</FieldLabel>
          <Combobox
            items={modelOptions.data ?? []}
            inputValue={draft.model}
            value={draft.model || null}
            onInputValueChange={(model) => updateDraft({ model })}
          >
            <ComboboxInput
              id="request-log-model"
              aria-label={t("Requested model")}
              aria-describedby="request-log-model-help"
              placeholder={t("All models")}
              spellCheck={false}
            />
            <ComboboxContent>
              <ComboboxEmpty>
                {modelOptions.isLoading
                  ? t("Loading…")
                  : modelOptions.isError
                    ? t("Unavailable")
                    : t("No matching suggestions")}
              </ComboboxEmpty>
              <ComboboxList>
                {(model: string) => (
                  <ComboboxItem key={model} value={model}>
                    {model}
                  </ComboboxItem>
                )}
              </ComboboxList>
            </ComboboxContent>
          </Combobox>
          <FieldDescription id="request-log-model-help">
            {t("Choose a priced model or enter the exact model ID from the request.")}
          </FieldDescription>
        </Field>
        <Field>
          <FieldLabel htmlFor="request-log-format">{t("API format")}</FieldLabel>
          <Select
            value={draft.api_format || "__all__"}
            onValueChange={(value) =>
              updateDraft({
                api_format: value === "__all__" ? "" : (value as ApiFormatFilter),
              })
            }
          >
            <SelectTrigger id="request-log-format" className="w-full">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectGroup>
                <SelectItem value="__all__">{t("All formats")}</SelectItem>
                {API_FORMATS.map((format) => (
                  <SelectItem key={format} value={format}>
                    {apiFormatLabel(format)}
                  </SelectItem>
                ))}
              </SelectGroup>
            </SelectContent>
          </Select>
        </Field>
        <Field>
          <FieldLabel htmlFor="request-log-operation">{t("Operation")}</FieldLabel>
          <Select
            value={draft.api_operation || "__all__"}
            onValueChange={(value) =>
              updateDraft({
                api_operation: value === "__all__" ? "" : (value as ApiOperationFilter),
              })
            }
          >
            <SelectTrigger id="request-log-operation" className="w-full">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectGroup>
                <SelectItem value="__all__">{t("All operations")}</SelectItem>
                {API_OPERATIONS.map((operation) => (
                  <SelectItem key={operation} value={operation}>
                    {apiOperationLabel(operation)}
                  </SelectItem>
                ))}
              </SelectGroup>
            </SelectContent>
          </Select>
        </Field>
        <Field>
          <FieldLabel htmlFor="request-log-outcome">{t("Outcome")}</FieldLabel>
          <Select
            value={draft.outcome || "__all__"}
            onValueChange={(value) =>
              updateDraft({
                outcome: value === "__all__" ? "" : (value as OutcomeFilter),
              })
            }
          >
            <SelectTrigger id="request-log-outcome" className="w-full">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectGroup>
                <SelectItem value="__all__">{t("All outcomes")}</SelectItem>
                {OUTCOMES.map((outcome) => (
                  <SelectItem key={outcome} value={outcome}>
                    {outcomeLabel(outcome)}
                  </SelectItem>
                ))}
              </SelectGroup>
            </SelectContent>
          </Select>
        </Field>
        <Field>
          <FieldLabel htmlFor="request-log-billing">{t("Billing")}</FieldLabel>
          <Select
            value={draft.billed || "__all__"}
            onValueChange={(value) =>
              updateDraft({
                billed: value === "__all__" ? "" : (value as RequestLogFilterDraft["billed"]),
              })
            }
          >
            <SelectTrigger id="request-log-billing" className="w-full">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectGroup>
                <SelectItem value="__all__">{t("All billing")}</SelectItem>
                <SelectItem value="true">{t("Billed")}</SelectItem>
                <SelectItem value="false">{t("Unbilled")}</SelectItem>
              </SelectGroup>
            </SelectContent>
          </Select>
        </Field>
        <Field className="xl:col-span-2">
          <FieldLabel htmlFor="request-log-started-after">{t("From")}</FieldLabel>
          <Input
            id="request-log-started-after"
            type="datetime-local"
            step="1"
            value={draft.started_after}
            onChange={(event) => updateDraft({ started_after: event.target.value })}
          />
        </Field>
        <Field className="xl:col-span-2">
          <FieldLabel htmlFor="request-log-started-before">{t("To")}</FieldLabel>
          <Input
            id="request-log-started-before"
            type="datetime-local"
            step="1"
            value={draft.started_before}
            onChange={(event) => updateDraft({ started_before: event.target.value })}
          />
        </Field>
        <Field>
          <FieldLabel htmlFor="request-log-limit">{t("Rows per page")}</FieldLabel>
          <Select
            value={String(draft.limit)}
            onValueChange={(value) =>
              updateDraft({ limit: Number(value) as RequestLogFilterDraft["limit"] })
            }
          >
            <SelectTrigger id="request-log-limit" className="w-full">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectGroup>
                {LIMITS.map((value) => (
                  <SelectItem key={value} value={String(value)}>
                    {t("{count} per page", { count: value })}
                  </SelectItem>
                ))}
              </SelectGroup>
            </SelectContent>
          </Select>
        </Field>
        <Field className="justify-end">
          <FieldLabel className="sr-only">{t("Filter actions")}</FieldLabel>
          <div className="flex min-w-0 flex-wrap gap-2">
            <Button type="submit" className="flex-1" disabled={isFetching}>
              {isFetching ? (
                <Spinner data-icon="inline-start" />
              ) : (
                <Search data-icon="inline-start" />
              )}
              {t("Apply")}
            </Button>
            <Button
              type="button"
              variant="outline"
              className="flex-1"
              onClick={() => {
                setDraft(emptyFilters);
                onClear();
              }}
            >
              <X data-icon="inline-start" />
              {t("Clear")}
            </Button>
          </div>
        </Field>
      </FieldGroup>
    </form>
  );
}

export interface LogFilterBarProps {
  scope: "own" | "system";
  isSystemView: boolean;
  isMobile: boolean;
  searchKey: string;
  filters: AdminRequestLogQuery;
  idSearch: string;
  onIdSearchChange: (value: string) => void;
  onInspectId: (id: string) => void;
  onRunQuery: (next: AdminRequestLogQuery) => void;
  isFetching: boolean;
  columns: Column<RequestLogView>[];
  hiddenColumns: Set<string>;
  onToggleColumn: (key: string, visible: boolean) => void;
  liveRefresh: boolean;
  onLiveRefreshChange: (enabled: boolean) => void;
  visibleRows: RequestLogView[];
  filterToggleRef: RefObject<HTMLButtonElement | null>;
}

export function LogFilterBar({
  scope,
  isSystemView,
  isMobile,
  searchKey,
  filters,
  idSearch,
  onIdSearchChange,
  onInspectId,
  onRunQuery,
  isFetching,
  columns,
  hiddenColumns,
  onToggleColumn,
  liveRefresh,
  onLiveRefreshChange,
  visibleRows,
  filterToggleRef,
}: LogFilterBarProps) {
  const { t } = useI18n();
  const [filtersOpen, setFiltersOpen] = useState(false);

  const appliedUser = useUser(isSystemView && filters.user_id ? filters.user_id : "").data?.data;
  const appliedAdminKey = useAdminApiKey(
    isSystemView && filters.api_key_id ? filters.api_key_id : "",
  ).data?.data;
  const appliedOwnKey = useOwnApiKey(!isSystemView && filters.api_key_id ? filters.api_key_id : "")
    .data?.data;
  const appliedApiKey = isSystemView ? appliedAdminKey : appliedOwnKey;
  const appliedApiKeyLabel = appliedApiKey
    ? isSystemView && appliedUser
      ? `${appliedApiKey.name} · ${appliedUser.display_name}`
      : appliedApiKey.name
    : undefined;

  const filterLabels: [string, string | undefined][] = [
    [
      "User",
      isSystemView && filters.user_id ? (appliedUser?.display_name ?? t("Unavailable")) : undefined,
    ],
    ["API key", appliedApiKeyLabel ?? (filters.api_key_id ? t("Unavailable") : undefined)],
    ["Requested model", filters.model],
    ["API format", filters.api_format && apiFormatLabel(filters.api_format)],
    ["Operation", filters.api_operation && apiOperationLabel(filters.api_operation)],
    ["Outcome", filters.outcome && outcomeLabel(filters.outcome)],
    [
      "Billing",
      filters.billed === undefined ? undefined : t(filters.billed ? "Billed" : "Unbilled"),
    ],
    ["From", filters.started_after && formatDateTime(filters.started_after)],
    ["To", filters.started_before && formatDateTime(filters.started_before)],
    [
      "Rows per page",
      filters.limit !== undefined && filters.limit !== emptyFilters.limit
        ? t("{count} per page", { count: filters.limit })
        : undefined,
    ],
  ];
  const appliedConditions = filterLabels.flatMap(([label, value]) =>
    value ? [{ label, value }] : [],
  );

  const [mountedAt] = useState(() => Date.now());
  const activePreset = useMemo(() => {
    if (!filters.started_after || !filters.started_before) return null;
    const beforeMs = Date.parse(filters.started_before);
    const diff = beforeMs - Date.parse(filters.started_after);
    if (!Number.isFinite(diff) || beforeMs < mountedAt - 5 * 60_000) return null;
    return TIME_RANGE_PRESETS.find((preset) => Math.abs(diff - preset.ms) <= 1_000)?.key ?? null;
  }, [filters.started_after, filters.started_before, mountedAt]);

  const applyTimePreset = (ms: number) => {
    const now = new Date();
    const after = new Date(now.getTime() - ms);
    onRunQuery({
      ...filters,
      started_after: after.toISOString(),
      started_before: now.toISOString(),
    });
  };

  const closeFilters = () => {
    setFiltersOpen(false);
    filterToggleRef.current?.focus();
  };

  const clearFilters = () => {
    onIdSearchChange("");
    onRunQuery(toQuery(emptyFilters));
    closeFilters();
  };

  return (
    <Collapsible
      className="flex min-w-0 flex-col gap-3"
      open={filtersOpen}
      onOpenChange={setFiltersOpen}
    >
      <div className="flex min-w-0 flex-col gap-2">
        <div className="flex flex-wrap items-center gap-2 border-b pb-2.5">
          <form
            className="min-w-44 max-w-72 flex-1"
            onSubmit={(event) => {
              event.preventDefault();
              const id = idSearch.trim();
              if (uuid.test(id)) onInspectId(id);
            }}
          >
            <InputGroup>
              <InputGroupInput
                aria-label={t("Find request ID")}
                placeholder={t("Find request ID")}
                value={idSearch}
                type="search"
                autoComplete="off"
                spellCheck={false}
                onChange={(event) => onIdSearchChange(event.target.value)}
              />
              <InputGroupAddon>
                <Search aria-hidden />
              </InputGroupAddon>
              {uuid.test(idSearch.trim()) ? (
                <InputGroupAddon align="inline-end">
                  <InputGroupButton type="submit">{t("View details")}</InputGroupButton>
                </InputGroupAddon>
              ) : null}
            </InputGroup>
          </form>

          <ToggleGroup
            size="sm"
            variant="outline"
            spacing={0}
            className="max-w-full flex-wrap"
            aria-label={t("Outcome")}
            value={[filters.outcome ?? "all"]}
            onValueChange={([value]) => {
              if (value) {
                onRunQuery({ ...filters, outcome: OUTCOMES.find((outcome) => outcome === value) });
              }
            }}
          >
            <ToggleGroupItem value="all">{t("All")}</ToggleGroupItem>
            {OUTCOMES.map((outcome) => (
              <ToggleGroupItem key={outcome} value={outcome}>
                {outcomeLabel(outcome)}
              </ToggleGroupItem>
            ))}
          </ToggleGroup>

          <div
            role="group"
            aria-label={t("Time range")}
            className="inline-flex items-center rounded-md border bg-background p-0.5"
          >
            {TIME_RANGE_PRESETS.map((preset) => {
              const active = activePreset === preset.key;
              return (
                <Button
                  key={preset.key}
                  type="button"
                  size="sm"
                  variant={active ? "secondary" : "ghost"}
                  className="h-7 px-2 text-xs tabular-nums"
                  aria-label={t(preset.ariaLabel)}
                  title={t(preset.ariaLabel)}
                  aria-pressed={active}
                  onClick={() => applyTimePreset(preset.ms)}
                >
                  {preset.label}
                </Button>
              );
            })}
          </div>

          <div className="ml-auto flex flex-wrap items-center gap-2">
            <Button
              type="button"
              size="sm"
              variant={liveRefresh ? "secondary" : "outline"}
              aria-pressed={liveRefresh}
              aria-label={liveRefresh ? t("Pause live refresh") : t("Auto-refresh (5s)")}
              title={liveRefresh ? t("Pause live refresh") : t("Auto-refresh (5s)")}
              onClick={() => onLiveRefreshChange(!liveRefresh)}
            >
              {liveRefresh ? (
                <span
                  className="size-2 rounded-full bg-emerald-500 animate-pulse"
                  aria-hidden="true"
                />
              ) : (
                <Radio className="size-3.5" aria-hidden />
              )}
              {t("Live")}
            </Button>

            <DropdownMenu>
              <DropdownMenuTrigger
                render={<Button variant="outline" size="sm" disabled={visibleRows.length === 0} />}
              >
                <Download />
                {t("Export")}
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end" className="min-w-36">
                <DropdownMenuGroup>
                  <DropdownMenuItem onClick={() => exportRowsAsCsv(visibleRows, isSystemView)}>
                    {t("Export CSV")}
                  </DropdownMenuItem>
                  <DropdownMenuItem onClick={() => exportRowsAsJsonl(visibleRows, isSystemView)}>
                    {t("Export JSONL")}
                  </DropdownMenuItem>
                </DropdownMenuGroup>
              </DropdownMenuContent>
            </DropdownMenu>

            <CollapsibleTrigger
              ref={filterToggleRef}
              render={<Button variant="outline" size="sm" className="scroll-mt-20" />}
            >
              {t("Filters ({count})", { count: appliedConditions.length })}
              <ListFilter data-icon="inline-end" />
            </CollapsibleTrigger>

            {!isMobile ? (
              <DropdownMenu>
                <DropdownMenuTrigger render={<Button variant="outline" size="sm" />}>
                  <Columns3 />
                  {t("Display columns")}
                </DropdownMenuTrigger>
                <DropdownMenuContent align="end" className="min-w-44">
                  <DropdownMenuGroup>
                    {columns.map((col) => (
                      <DropdownMenuCheckboxItem
                        key={col.key}
                        checked={!hiddenColumns.has(col.key)}
                        disabled={col.key === "model"}
                        closeOnClick={false}
                        onCheckedChange={(checked) => onToggleColumn(col.key, Boolean(checked))}
                      >
                        {col.header}
                      </DropdownMenuCheckboxItem>
                    ))}
                  </DropdownMenuGroup>
                </DropdownMenuContent>
              </DropdownMenu>
            ) : null}
          </div>
        </div>

        {appliedConditions.length > 0 ? (
          <div className="flex flex-wrap items-start gap-2">
            <ul aria-label={t("Applied filters")} className="flex min-w-0 flex-wrap gap-2">
              {appliedConditions.map(({ label, value }) => (
                <li key={label} className="min-w-0 max-w-full">
                  <Badge
                    variant="secondary"
                    className="block h-auto whitespace-normal wrap-anywhere"
                  >
                    {t(label)}: {value}
                  </Badge>
                </li>
              ))}
            </ul>
            <Button type="button" variant="ghost" size="sm" onClick={clearFilters}>
              <X data-icon="inline-start" />
              {t("Clear filters")}
            </Button>
          </div>
        ) : null}
      </div>

      <CollapsibleContent keepMounted className="border-b pb-3">
        <AdvancedFilterForm
          key={searchKey}
          scope={scope}
          isSystemView={isSystemView}
          filters={filters}
          filtersOpen={filtersOpen}
          isFetching={isFetching}
          onApply={(next) => {
            onRunQuery(next);
            closeFilters();
          }}
          onClear={clearFilters}
        />
      </CollapsibleContent>
    </Collapsible>
  );
}

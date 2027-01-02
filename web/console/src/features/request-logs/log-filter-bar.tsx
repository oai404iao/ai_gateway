import { type RefObject, useMemo, useState } from "react";
import { Columns3, Download, ListFilter, Radio, Search, X } from "lucide-react";
import type { AdminRequestLogQuery, RequestLogView } from "@/api/types";
import { useI18n } from "@/app/i18n";
import type { Column } from "@/components/shared/resource-table";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import {
  DropdownMenu,
  DropdownMenuCheckboxItem,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "@/components/ui/input-group";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { useAdminApiKey, useUser } from "@/entities/users";
import { useOwnApiKey } from "@/features/api-keys/api";
import { formatDateTime } from "@/lib/dates";
import { apiFormatLabel, apiOperationLabel, outcomeLabel } from "@/lib/permissions";
import { LogFilterForm } from "./log-filter-form";
import { exportRowsAsCsv, exportRowsAsJsonl } from "./request-log-exports";
import { dispatchLabel, emptyFilters, OUTCOMES, toQuery, uuid } from "./request-logs-filters";

const TIME_RANGE_PRESETS = [
  { key: "15m", label: "15m", ariaLabel: "Last 15m", ms: 15 * 60_000 },
  { key: "1h", label: "1h", ariaLabel: "Last 1h", ms: 60 * 60_000 },
  { key: "6h", label: "6h", ariaLabel: "Last 6h", ms: 6 * 60 * 60_000 },
  { key: "24h", label: "24h", ariaLabel: "Last 24h", ms: 24 * 60 * 60_000 },
  { key: "7d", label: "7d", ariaLabel: "Last 7d", ms: 7 * 24 * 60 * 60_000 },
] as const;

interface LogFilterBarProps {
  scope: "own" | "system";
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
  const isSystemView = scope === "system";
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
    ["Dispatch", filters.dispatch && dispatchLabel(filters.dispatch)],
    ["Bridge decision", filters.bridge_reason],
    ["Retention failure", filters.bridge_finish_reason],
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
            className="inline-flex max-w-full flex-wrap items-center rounded-md border bg-background p-0.5"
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
        <LogFilterForm
          key={searchKey}
          scope={scope}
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

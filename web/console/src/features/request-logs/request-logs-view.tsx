import { useEffect, useMemo, useRef, useState } from "react";
import { useSearchParams } from "react-router";
import type { AdminRequestLogQuery } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { AsyncResource } from "@/components/shared/async-resource";
import { CursorPagination } from "@/components/shared/cursor-pagination";
import { PageHeader } from "@/components/shared/page-header";
import { ResourceTable } from "@/components/shared/resource-table";
import { useIsMobile } from "@/hooks/use-mobile";
import { useCursorPagination } from "@/lib/use-cursor-pagination";
import { LogFilterBar } from "./log-filter-bar";
import { LogInspectorDrawer } from "./log-inspector-drawer";
import { buildCompactRequestLogColumns, buildRequestLogColumns } from "./request-logs-columns";
import {
  LIMITS,
  readFilters,
  REQUEST_LOG_FILTER_KEYS,
  uuid,
  type RequestLogsViewProps,
} from "./request-logs-filters";

export function RequestLogsView({ title, basePath, useLogs, scope }: RequestLogsViewProps) {
  const { t } = useI18n();
  const isSystemView = scope === "system";
  const isMobile = useIsMobile();
  const filterToggleRef = useRef<HTMLButtonElement>(null);
  const returnFocus = useRef<HTMLElement | null>(null);

  const [params, setParams] = useSearchParams();
  const filterParams = new URLSearchParams(params);
  filterParams.delete("id");
  const search = filterParams.toString();
  const filters = useMemo(() => readFilters(search, isSystemView), [search, isSystemView]);

  const cursorPagination = useCursorPagination();
  const resetCursor = cursorPagination.reset;
  useEffect(() => {
    resetCursor();
  }, [search, resetCursor]);

  const [liveRefresh, setLiveRefresh] = useState(false);
  const query = useLogs({ ...filters, cursor: cursorPagination.cursor });
  const refetchRef = useRef(query.refetch);
  useEffect(() => {
    refetchRef.current = query.refetch;
  }, [query.refetch]);
  useEffect(() => {
    if (!liveRefresh) return;
    const timer = window.setInterval(() => {
      void refetchRef.current();
    }, 5_000);
    return () => window.clearInterval(timer);
  }, [liveRefresh]);

  const requestedId = params.get("id");
  const selectedId = requestedId && uuid.test(requestedId) ? requestedId : null;
  const [idSearch, setIdSearch] = useState("");
  const [hiddenColumns, setHiddenColumns] = useState<Set<string>>(() => new Set());

  const setSelectedId = (id: string | null) => {
    if (!selectedId && id) {
      returnFocus.current =
        document.activeElement instanceof HTMLElement ? document.activeElement : null;
    }
    const next = new URLSearchParams(params);
    if (id) next.set("id", id);
    else next.delete("id");
    setParams(next, { replace: true, preventScrollReset: true });
    if (!id) {
      requestAnimationFrame(() => {
        const opener = returnFocus.current;
        (opener?.isConnected && opener !== document.body
          ? opener
          : filterToggleRef.current
        )?.focus();
      });
    }
  };

  const runQuery = (next: AdminRequestLogQuery) => {
    if (REQUEST_LOG_FILTER_KEYS.every((key) => filters[key] === next[key])) void query.refetch();
    const nextParams = new URLSearchParams();
    for (const key of REQUEST_LOG_FILTER_KEYS) {
      const value = next[key];
      if (value !== undefined && value !== null && !(key === "limit" && value === 50)) {
        nextParams.set(key, String(value));
      }
    }
    setParams(nextParams, { replace: true, preventScrollReset: true });
  };

  const prefix = idSearch.trim().toLowerCase();
  const rows = query.data?.items ?? [];
  const matchingRows = rows.filter((row) => row.id.toLowerCase().startsWith(prefix));
  const selectedIndex = matchingRows.findIndex((row) => row.id === selectedId);

  const columns = useMemo(
    () => buildRequestLogColumns({ isSystemView, selectedId, t }),
    [isSystemView, selectedId, t],
  );
  const compactColumns = useMemo(() => buildCompactRequestLogColumns(t), [t]);

  const toggleColumn = (key: string, visible: boolean) => {
    setHiddenColumns((prev) => {
      const next = new Set(prev);
      if (visible) next.delete(key);
      else next.add(key);
      return next;
    });
  };

  return (
    <div className="@container flex min-w-0 flex-col gap-6">
      <PageHeader
        title={title}
        description="Use request logs to investigate issues. Storage failures may leave gaps in the logs. Settlement records determine actual charges."
      />
      <LogFilterBar
        scope={scope}
        isSystemView={isSystemView}
        isMobile={isMobile}
        searchKey={search}
        filters={filters}
        idSearch={idSearch}
        onIdSearchChange={setIdSearch}
        onInspectId={setSelectedId}
        onRunQuery={runQuery}
        isFetching={query.isFetching}
        columns={columns}
        hiddenColumns={hiddenColumns}
        onToggleColumn={toggleColumn}
        liveRefresh={liveRefresh}
        onLiveRefreshChange={setLiveRefresh}
        visibleRows={matchingRows}
        filterToggleRef={filterToggleRef}
      />
      <div className="flex min-w-0 flex-col gap-4">
        <section
          aria-label={t("Requests")}
          className="min-w-0 flex-1 [&_tr:has([aria-current=true])]:bg-accent/60"
        >
          <AsyncResource
            isLoading={query.isLoading}
            isPlaceholderData={query.isPlaceholderData}
            error={query.error}
            isEmpty={matchingRows.length === 0}
            emptyTitle={t("No requests match these filters")}
          >
            <ResourceTable
              columns={
                isMobile ? compactColumns : columns.filter((col) => !hiddenColumns.has(col.key))
              }
              rows={matchingRows}
              rowKey={(log) => log.id}
              selectedRowKey={selectedId}
              onRowClick={(log) => setSelectedId(log.id)}
              rowActionLabel={t("View details")}
              rowActionMode="view"
              pagination={false}
            />
            <CursorPagination
              page={cursorPagination.page}
              pageSize={filters.limit ?? 50}
              pageSizeOptions={LIMITS}
              onPageSizeChange={(limit) => runQuery({ ...filters, limit })}
              hasPrevious={cursorPagination.hasPrevious}
              hasNext={Boolean(query.data?.next_cursor)}
              onPrevious={cursorPagination.goPrevious}
              onNext={() => cursorPagination.goNext(query.data?.next_cursor)}
              itemCount={rows.length}
              isFetching={query.isFetching}
            />
          </AsyncResource>
          <p className="mt-3 text-xs text-muted-foreground">
            {t(
              "The gateway does not store request bodies or successful response bodies. Bounded upstream error details may be retained.",
            )}
          </p>
        </section>
        <LogInspectorDrawer
          basePath={basePath}
          selectedId={selectedId}
          isSystemView={isSystemView}
          index={selectedIndex}
          totalCount={matchingRows.length}
          onClose={() => setSelectedId(null)}
          onPrevious={() => {
            if (selectedIndex > 0) setSelectedId(matchingRows[selectedIndex - 1].id);
          }}
          onNext={() => {
            if (selectedIndex >= 0 && selectedIndex + 1 < matchingRows.length) {
              setSelectedId(matchingRows[selectedIndex + 1].id);
            }
          }}
        />
      </div>
    </div>
  );
}

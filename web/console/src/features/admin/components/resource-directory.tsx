import { useId, useMemo, useRef, useState, type ReactNode } from "react";
import { useSearchParams } from "react-router";
import { Eye, Pencil, Search } from "lucide-react";
import { useI18n } from "@/app/i18n";
import { Button } from "@/components/ui/button";
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group";
import { ContextDrawer, type ContextDrawerSize } from "@/components/shared/context-drawer";
import { CursorPagination } from "@/components/shared/cursor-pagination";
import { EmptyState } from "@/components/shared/empty-state";
import { ResourceTable, type Column } from "@/components/shared/resource-table";
import { useListPagination } from "@/lib/use-list-pagination";
import { resourceLabels } from "@/lib/resource-labels";

export interface ResourceDirectoryServerProps {
  search: string;
  onSearchChange: (value: string) => void;
  total?: number | null;
  page: number;
  pageSize: number;
  pageSizeOptions: readonly number[];
  onPageSizeChange: (size: number) => void;
  hasPrevious: boolean;
  hasNext: boolean;
  onPrevious: () => void;
  onNext: () => void;
  isFetching?: boolean;
}

interface Props<T> {
  rows: T[];
  columns: Column<T>[];
  rowKey: (row: T) => string;
  rowName: (row: T) => string;
  rowHref?: (row: T) => string;
  searchText?: (row: T) => string;
  linkColumnKey?: string;
  selectionColumnKey?: string;
  groupBy?: (row: T) => string;
  renderToolbar?: (pageRows: T[], matches: T[]) => ReactNode;
  renderProperties?: (row: T, controls: { close: () => void }) => ReactNode;
  drawerMode?: "view" | "edit";
  drawerSize?: ContextDrawerSize;
  server?: ResourceDirectoryServerProps;
}

export function ResourceDirectory<T>({
  rows,
  columns,
  rowKey,
  rowName,
  rowHref,
  searchText = rowName,
  linkColumnKey = columns[0]?.key,
  selectionColumnKey,
  groupBy,
  renderToolbar,
  renderProperties,
  drawerMode = "view",
  drawerSize = "lg",
  server,
}: Props<T>) {
  const { t } = useI18n();
  const [params, setParams] = useSearchParams();
  const search = server ? server.search : (params.get("q") ?? "");
  const pagination = useListPagination();
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const searchInput = useRef<HTMLInputElement>(null);
  const inspectorHeading = useId();
  const labels = useMemo(
    () => resourceLabels(rows.map((row) => ({ id: rowKey(row), name: rowName(row) }))),
    [rows, rowKey, rowName],
  );
  const needle = search.trim().toLocaleLowerCase();
  const matches = server
    ? rows
    : rows.filter(
        (row) =>
          !needle || `${searchText(row)} ${rowKey(row)}`.toLocaleLowerCase().includes(needle),
      );
  const position = matches.findIndex((row) => rowKey(row) === selectedId);
  const selected = matches[position];
  const inspect = (row: T) => {
    setSelectedId(rowKey(row));
  };
  const close = () => {
    const returnId = `${inspectorHeading}-${selectedId}`;
    setSelectedId(null);
    requestAnimationFrame(() =>
      (document.getElementById(returnId) ?? searchInput.current)?.focus(),
    );
  };
  const move = (step: number) => {
    const index = position + step;
    if (!matches[index]) return;
    if (!server) {
      const page = Math.floor(index / pagination.pageSize) + 1;
      if (page !== pagination.page) pagination.onPageChange(page);
    }
    setSelectedId(rowKey(matches[index]));
  };
  const changeSearch = (value: string) => {
    setSelectedId(null);
    if (server) {
      server.onSearchChange(value);
      return;
    }
    setParams(
      (current) => {
        const next = new URLSearchParams(current);
        if (value) next.set("q", value);
        else next.delete("q");
        next.delete("page");
        return next;
      },
      { replace: true },
    );
  };

  const selectedLabel = selected ? labels.get(rowKey(selected)) : "";
  const isEditMode = drawerMode === "edit";
  const ActionIcon = isEditMode ? Pencil : Eye;

  return (
    <section className="@container min-w-0">
      <div className="min-w-0">
        <ResourceTable
          rows={matches}
          rowKey={rowKey}
          selectedRowKey={selectedId}
          rowHref={isEditMode ? undefined : rowHref}
          linkColumnKey={linkColumnKey}
          groupBy={groupBy}
          pagination={server ? false : pagination}
          renderToolbar={(items) => (
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-2">
                <InputGroup className="w-56 max-w-full bg-card">
                  <InputGroupInput
                    ref={searchInput}
                    type="search"
                    value={search}
                    aria-label={t("Search records")}
                    placeholder={t("Search records")}
                    onChange={(event) => changeSearch(event.target.value)}
                  />
                  <InputGroupAddon>
                    <Search aria-hidden />
                  </InputGroupAddon>
                </InputGroup>
                {renderToolbar?.(items, matches)}
              </div>
              <span className="font-mono text-xs tabular-nums text-muted-foreground">
                {server
                  ? server.total != null
                    ? t("Page {page} · {total} total", { page: server.page, total: server.total })
                    : t("Page {page}", { page: server.page })
                  : t("{matches} of {total}", { matches: matches.length, total: rows.length })}
              </span>
            </div>
          )}
          columns={[
            ...columns,
            {
              key: "actions",
              header: t("Actions"),
              pinned: true,
              basis: 5.5,
              className: "w-24 text-right",
              render: (row) => {
                const key = rowKey(row);
                const isSelected = key === selectedId;
                const name = labels.get(key)!;
                return (
                  <Button
                    id={`${inspectorHeading}-${key}`}
                    variant={isSelected ? "default" : "outline"}
                    size="xs"
                    aria-label={isEditMode ? `${t("Edit")} ${name}` : t("Inspect {name}", { name })}
                    aria-pressed={isSelected}
                    onClick={() => inspect(row)}
                  >
                    <ActionIcon className="size-3" data-icon="inline-start" />
                    {isEditMode ? t("Edit") : t("View details")}
                  </Button>
                );
              },
            },
          ]}
          onRowClick={inspect}
          empty={
            <div className="rounded-2xl border bg-muted/40 p-1">
              <div className="flex flex-wrap items-center justify-between gap-2 px-2.5 py-2">
                <InputGroup className="w-56 max-w-full bg-card">
                  <InputGroupInput
                    ref={searchInput}
                    type="search"
                    value={search}
                    aria-label={t("Search records")}
                    placeholder={t("Search records")}
                    onChange={(event) => changeSearch(event.target.value)}
                  />
                  <InputGroupAddon>
                    <Search aria-hidden />
                  </InputGroupAddon>
                </InputGroup>
              </div>
              <div className="rounded-xl border bg-card">
                <EmptyState title={t("No matching records")} className="py-10" />
              </div>
            </div>
          }
        />
        {server ? (
          <CursorPagination
            page={server.page}
            pageSize={server.pageSize}
            pageSizeOptions={server.pageSizeOptions}
            onPageSizeChange={server.onPageSizeChange}
            hasPrevious={server.hasPrevious}
            hasNext={server.hasNext}
            onPrevious={server.onPrevious}
            onNext={server.onNext}
            itemCount={rows.length}
            total={server.total}
            isFetching={server.isFetching}
          />
        ) : null}
      </div>
      <ContextDrawer
        open={Boolean(selected)}
        onClose={close}
        title={selectedLabel}
        subtitle={isEditMode ? t("Edit") : t("Record properties")}
        size={drawerSize}
        onPrevious={() => move(-1)}
        onNext={() => move(1)}
        hasPrevious={position > 0}
        hasNext={position >= 0 && position + 1 < matches.length}
        positionLabel={selected ? `${position + 1} / ${matches.length}` : undefined}
      >
        {selected ? (
          renderProperties ? (
            renderProperties(selected, { close: () => setSelectedId(null) })
          ) : (
            <div className="rounded-2xl border bg-muted/40 p-1">
              <dl className="divide-y rounded-xl border bg-card text-sm">
                {columns
                  .filter((c) => c.key !== selectionColumnKey && c.key !== linkColumnKey)
                  .map((col) => (
                    <div
                      key={col.key}
                      className="flex items-center justify-between gap-4 px-3.5 py-2.5"
                    >
                      <dt className="shrink-0 text-xs text-muted-foreground">{col.header}</dt>
                      <dd className="min-w-0 text-right wrap-anywhere">{col.render(selected)}</dd>
                    </div>
                  ))}
              </dl>
            </div>
          )
        ) : null}
      </ContextDrawer>
    </section>
  );
}

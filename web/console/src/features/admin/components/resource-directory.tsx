import { useId, useMemo, useRef, useState, type ReactNode } from "react";
import { useSearchParams } from "react-router";
import { ArrowUpRight, PanelRightOpen, Search } from "lucide-react";
import { useI18n } from "@/app/i18n";
import { Button } from "@/components/ui/button";
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group";
import { ContextDrawer } from "@/components/shared/context-drawer";
import { CursorPagination } from "@/components/shared/cursor-pagination";
import { EmptyState } from "@/components/shared/empty-state";
import { NavigationLink } from "@/components/shared/navigation-link";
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
  renderProperties?: (row: T) => ReactNode;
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
  const selectedHref = selected && rowHref ? rowHref(selected) : undefined;

  return (
    <section className="@container min-w-0 border-y">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b py-1.5">
        <InputGroup className="w-52 max-w-full">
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
        <span className="text-xs text-muted-foreground">
          {server
            ? server.total != null
              ? t("Page {page} · {total} total", { page: server.page, total: server.total })
              : t("Page {page}", { page: server.page })
            : t("{matches} of {total}", { matches: matches.length, total: rows.length })}
        </span>
      </div>
      <div className="flex min-w-0 items-start">
        <div className="min-w-0 flex-1 py-2 [&_tr:has([aria-pressed=true])]:bg-accent">
          <ResourceTable
            rows={matches}
            rowKey={rowKey}
            rowHref={rowHref}
            linkColumnKey={linkColumnKey}
            groupBy={groupBy}
            pagination={server ? false : pagination}
            renderToolbar={renderToolbar ? (items) => renderToolbar(items, matches) : undefined}
            columns={[
              ...columns,
              {
                key: "inspect",
                header: "",
                pinned: true,
                basis: 2.75,
                className: "w-11",
                render: (row) => (
                  <Button
                    id={`${inspectorHeading}-${rowKey(row)}`}
                    variant="ghost"
                    size="icon-sm"
                    aria-label={t("Inspect {name}", { name: labels.get(rowKey(row))! })}
                    aria-pressed={rowKey(row) === selectedId}
                    onClick={() => inspect(row)}
                  >
                    <PanelRightOpen data-icon="inline-start" />
                  </Button>
                ),
              },
            ]}
            onRowClick={inspect}
            empty={<EmptyState title={t("No matching records")} className="py-8" />}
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
          subtitle={t("Record properties")}
          expandHref={selectedHref}
          onPrevious={() => move(-1)}
          onNext={() => move(1)}
          hasPrevious={position > 0}
          hasNext={position >= 0 && position + 1 < matches.length}
          positionLabel={selected ? `${position + 1} / ${matches.length}` : undefined}
          footer={
            selectedHref ? (
              <NavigationLink
                to={selectedHref}
                variant="outline"
                size="sm"
                className="w-full justify-between"
              >
                {t("Open full configuration")}
                <ArrowUpRight data-icon="inline-end" />
              </NavigationLink>
            ) : undefined
          }
        >
          {selected ? (
            renderProperties ? (
              renderProperties(selected)
            ) : (
              <dl className="grid gap-2 text-sm">
                {columns
                  .filter((c) => c.key !== selectionColumnKey && c.key !== linkColumnKey)
                  .map((col) => (
                    <div
                      key={col.key}
                      className="grid grid-cols-[minmax(0,.9fr)_minmax(0,1.1fr)] gap-2"
                    >
                      <dt className="text-xs text-muted-foreground">{col.header}</dt>
                      <dd className="wrap-anywhere">{col.render(selected)}</dd>
                    </div>
                  ))}
              </dl>
            )
          ) : null}
        </ContextDrawer>
      </div>
    </section>
  );
}

import { Fragment, type ReactNode, useEffect, useMemo, useState } from "react";
import { Eye, Pencil } from "lucide-react";
import { Badge } from "@/components/ui/badge";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { TablePagination } from "@/components/shared/table-pagination";
import { cn } from "@/lib/utils";
import { Link } from "react-router";
import { Button } from "@/components/ui/button";

export interface Column<T> {
  key: string;
  header: ReactNode;
  render: (row: T) => ReactNode;
  className?: string;
  pinned?: boolean;
  /** Minimum width in rem. Supply for all columns to share extra space proportionally. Pinned columns keep their basis. */
  basis?: number;
}

interface ResourceTableProps<T> {
  columns: Column<T>[];
  rows: T[];
  rowKey: (row: T) => string;
  selectedRowKey?: string | null;
  onRowClick?: (row: T) => void;
  rowHref?: (row: T) => string;
  linkColumnKey?: string;
  rowActionLabel?: string;
  rowActionMode?: "view" | "edit";
  empty?: ReactNode;
  groupBy?: (row: T) => string;
  renderToolbar?: (visibleRows: T[]) => ReactNode;
  pagination?:
    | false
    | {
        defaultPageSize?: number;
        pageSizeOptions?: readonly number[];
        page?: number;
        pageSize?: number;
        onPageChange?: (page: number) => void;
        onPageSizeChange?: (size: number) => void;
      };
}

const DEFAULT_PAGE_SIZE = 20;
const DEFAULT_PAGE_SIZE_OPTIONS = [10, 20, 50] as const;
const ROW_ACTION_EDIT_WIDTH = 5.25;
const ROW_ACTION_VIEW_WIDTH = 7.25;

/** A compact, clickable, grouped, and paginated data table wrapped in a layered Frame surface. */
export function ResourceTable<T>({
  columns,
  rows,
  rowKey,
  selectedRowKey,
  onRowClick,
  rowHref,
  linkColumnKey = columns[0]?.key,
  rowActionLabel,
  rowActionMode = "view",
  empty,
  groupBy,
  renderToolbar,
  pagination,
}: ResourceTableProps<T>) {
  const paginationEnabled = pagination !== false;
  const paginationOptions = pagination === false ? undefined : pagination;
  const pageSizeOptions = paginationOptions?.pageSizeOptions ?? DEFAULT_PAGE_SIZE_OPTIONS;
  const defaultPageSize = paginationOptions?.defaultPageSize ?? DEFAULT_PAGE_SIZE;
  const [localPage, setLocalPage] = useState(1);
  const [localPageSize, setLocalPageSize] = useState(defaultPageSize);
  const page = paginationOptions?.page ?? localPage;
  const pageSize = paginationOptions?.pageSize ?? localPageSize;
  const setPage = paginationOptions?.onPageChange ?? setLocalPage;
  const setPageSize = paginationOptions?.onPageSizeChange ?? setLocalPageSize;
  const pageCount = Math.max(1, Math.ceil(rows.length / pageSize));
  const showPagination = paginationEnabled && rows.length > Math.min(...pageSizeOptions);

  useEffect(() => {
    if (rows.length > 0 && page > pageCount) setPage(pageCount);
  }, [page, pageCount, rows.length, setPage]);

  const visibleRows = useMemo(() => {
    if (!paginationEnabled) return rows;
    const start = (page - 1) * pageSize;
    return rows.slice(start, start + pageSize);
  }, [page, pageSize, paginationEnabled, rows]);

  const groupedRows = useMemo(() => {
    if (!groupBy) return [{ key: "", label: null, rows: visibleRows }];
    const groups = new Map<string, T[]>();
    for (const row of visibleRows) {
      const group = groupBy(row);
      groups.set(group, [...(groups.get(group) ?? []), row]);
    }
    return [...groups.entries()].map(([key, grouped]) => ({
      key,
      label: key,
      rows: grouped,
    }));
  }, [groupBy, visibleRows]);

  if (rows.length === 0 && empty) {
    return <div>{empty}</div>;
  }
  const proportional = columns.length > 0 && columns.every((column) => column.basis !== undefined);
  const cellClass = (column: Column<T>) =>
    cn(proportional && !column.pinned && "whitespace-normal wrap-anywhere", column.className);
  const dataBasis = columns.reduce(
    (sum, column) => sum + (column.pinned ? 0 : (column.basis ?? 0)),
    0,
  );
  const actionWidth = rowActionLabel
    ? rowActionMode === "edit"
      ? ROW_ACTION_EDIT_WIDTH
      : ROW_ACTION_VIEW_WIDTH
    : 0;
  const minWidth = columns.reduce((sum, column) => sum + (column.basis ?? 0), actionWidth);
  const toolbarContent = renderToolbar?.(visibleRows);
  const ActionIcon = rowActionMode === "edit" ? Pencil : Eye;

  return (
    <div className="flex min-w-0 flex-col gap-4">
      <div className="min-w-0 rounded-2xl border bg-muted/40 p-1">
        {toolbarContent ? <div className="px-2.5 py-2">{toolbarContent}</div> : null}
        <div className="min-w-0 overflow-clip rounded-xl border bg-card shadow-xs">
          <Table
            className={cn(proportional && "table-fixed")}
            style={proportional ? { minWidth: `${minWidth}rem` } : undefined}
          >
            {proportional && (
              <colgroup>
                {columns.map((column) => (
                  <col
                    key={column.key}
                    style={{
                      width: column.pinned
                        ? `${column.basis}rem`
                        : `${(100 * column.basis!) / dataBasis}%`,
                    }}
                  />
                ))}
                {rowActionLabel && <col style={{ width: `${actionWidth}rem` }} />}
              </colgroup>
            )}
            <TableHeader className="bg-muted/35">
              <TableRow className="hover:bg-transparent">
                {columns.map((column) => (
                  <TableHead key={column.key} pinned={column.pinned} className={cellClass(column)}>
                    {column.header}
                  </TableHead>
                ))}
                {rowActionLabel ? (
                  <TableHead
                    pinned
                    className={cn("px-2 text-right", rowActionMode === "edit" ? "w-21" : "w-29")}
                  >
                    <span className="sr-only">{rowActionLabel}</span>
                  </TableHead>
                ) : null}
              </TableRow>
            </TableHeader>
            <TableBody>
              {groupedRows.map((group) => (
                <Fragment key={group.key}>
                  {group.label ? (
                    <TableRow>
                      <TableCell
                        colSpan={columns.length + (rowActionLabel ? 1 : 0)}
                        className="bg-muted/50"
                      >
                        <span className="flex items-center gap-2 font-medium">
                          {group.label}
                          <Badge variant="secondary">
                            {rows.filter((row) => groupBy?.(row) === group.key).length}
                          </Badge>
                        </span>
                      </TableCell>
                    </TableRow>
                  ) : null}
                  {group.rows.map((row) => {
                    const key = rowKey(row);
                    const isSelected = selectedRowKey != null && selectedRowKey === key;
                    return (
                      <TableRow
                        key={key}
                        data-state={isSelected ? "selected" : undefined}
                        className={cn(
                          onRowClick && "cursor-pointer",
                          isSelected &&
                            "bg-accent/70 [&>td:first-child]:shadow-[inset_3px_0_0_var(--primary)]",
                        )}
                        onClick={
                          onRowClick
                            ? (event) => {
                                const target =
                                  event.target instanceof Element ? event.target : null;
                                const interactiveTarget = target?.closest(
                                  "a, button, input, select, textarea, [role=button], [role=checkbox], [role=switch], [contenteditable=true], [data-row-click-ignore]",
                                );
                                if (
                                  interactiveTarget &&
                                  event.currentTarget.contains(interactiveTarget)
                                ) {
                                  return;
                                }
                                onRowClick(row);
                              }
                            : undefined
                        }
                      >
                        {columns.map((column) => (
                          <TableCell
                            key={column.key}
                            pinned={column.pinned}
                            className={cellClass(column)}
                          >
                            {rowHref && column.key === linkColumnKey ? (
                              <Link
                                to={rowHref(row)}
                                className="rounded-sm font-medium underline-offset-4 hover:underline focus-visible:outline-2 focus-visible:outline-ring"
                              >
                                {column.render(row)}
                              </Link>
                            ) : (
                              column.render(row)
                            )}
                          </TableCell>
                        ))}
                        {rowActionLabel ? (
                          <TableCell pinned className="px-2 text-right">
                            <Button
                              variant={isSelected ? "default" : "outline"}
                              size="xs"
                              aria-label={rowActionLabel}
                              title={rowActionLabel}
                              onClick={() => onRowClick?.(row)}
                            >
                              <ActionIcon className="size-3" data-icon="inline-start" />
                              {rowActionLabel}
                            </Button>
                          </TableCell>
                        ) : null}
                      </TableRow>
                    );
                  })}
                </Fragment>
              ))}
            </TableBody>
          </Table>
        </div>
      </div>
      {showPagination ? (
        <TablePagination
          page={page}
          pageCount={pageCount}
          pageSize={pageSize}
          totalItems={rows.length}
          pageSizeOptions={pageSizeOptions}
          onPageChange={setPage}
          onPageSizeChange={(nextPageSize) => {
            setPageSize(nextPageSize);
            if (!paginationOptions?.onPageSizeChange) setPage(1);
          }}
        />
      ) : null}
    </div>
  );
}

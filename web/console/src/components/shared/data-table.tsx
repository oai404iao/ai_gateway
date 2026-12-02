import { type KeyboardEvent, type ReactNode, useEffect, useMemo, useRef, useState } from "react";
import {
  type ColumnDef,
  type OnChangeFn,
  type Row,
  type RowSelectionState,
  type SortingState,
  type VisibilityState,
  flexRender,
  getCoreRowModel,
  getSortedRowModel,
  useReactTable,
} from "@tanstack/react-table";
import { useVirtualizer } from "@tanstack/react-virtual";
import { ArrowUpDown, ChevronDown, ChevronUp, Columns3 } from "lucide-react";
import { translate } from "@/app/i18n";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuCheckboxItem,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { cn } from "@/lib/utils";

export interface DataTableColumnMeta {
  /** Pins this column to the right edge of the table with an opaque sticky surface. */
  pinned?: boolean;
  /** Optional classes applied to both header and body cells for this column. */
  className?: string;
  /** Optional classes applied only to the header cell. */
  headerClassName?: string;
  /** Optional classes applied only to body cells. */
  cellClassName?: string;
  /** Human-readable label for the column visibility menu when `header` is not a string. */
  label?: string;
}

export interface DataTableProps<TData> {
  columns: ColumnDef<TData, unknown>[];
  data: TData[];
  /** Stable row identifier used for React keys, active highlight, and row selection. */
  getRowId?: (originalRow: TData, index: number) => string;
  /** Highlights the matching row with `data-state="selected"` and `aria-selected`. */
  activeRowId?: string | null;
  /** Called when a row is clicked or activated via Enter. Enables keyboard row navigation. */
  onRowSelect?: (row: TData) => void;
  /** Optional controlled sorting state. */
  sorting?: SortingState;
  onSortingChange?: OnChangeFn<SortingState>;
  initialSorting?: SortingState;
  /** Optional controlled row selection state. */
  rowSelection?: RowSelectionState;
  onRowSelectionChange?: OnChangeFn<RowSelectionState>;
  /** LocalStorage key used to persist column visibility state. */
  storageKey?: string;
  /** Initial column visibility when no persisted state exists. */
  initialColumnVisibility?: VisibilityState;
  /** Shows the column visibility toggle button. Defaults to true when `storageKey` is provided. */
  showColumnToggle?: boolean;
  /** Optional pinned action column rendered on the right side of every row. */
  renderRowActions?: (row: TData) => ReactNode;
  /** Accessible header label for the pinned action column. */
  rowActionsLabel?: string;
  /** Enables row virtualization via `@tanstack/react-virtual`. */
  virtualized?: boolean;
  /** Estimated row height in pixels when `virtualized` is true. Defaults to 44. */
  estimateRowHeight?: number;
  /** Max height of the scrollable viewport when `virtualized` is true. Defaults to `60vh`. */
  virtualMaxHeight?: string | number;
  /** Fallback rendered when `data` is empty. */
  empty?: ReactNode;
  /** Optional toolbar content rendered above the table on the left side. */
  toolbar?: ReactNode;
  className?: string;
  tableClassName?: string;
}

const INTERACTIVE_TARGET_SELECTOR =
  "a, button, input, select, textarea, [role=button], [role=checkbox], [role=switch], [contenteditable=true], [data-row-click-ignore]";

function readStoredVisibility(storageKey?: string): VisibilityState | undefined {
  if (!storageKey || typeof window === "undefined") return undefined;
  try {
    const raw = window.localStorage.getItem(storageKey);
    if (!raw) return undefined;
    const parsed: unknown = JSON.parse(raw);
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return undefined;
    const entries = Object.entries(parsed as Record<string, unknown>).filter(
      (entry): entry is [string, boolean] => typeof entry[1] === "boolean",
    );
    return Object.fromEntries(entries);
  } catch {
    return undefined;
  }
}

function writeStoredVisibility(storageKey: string, visibility: VisibilityState): void {
  if (typeof window === "undefined") return;
  try {
    window.localStorage.setItem(storageKey, JSON.stringify(visibility));
  } catch {
    // Ignore quota / private-mode storage failures.
  }
}

function getColumnMeta(meta: unknown): DataTableColumnMeta {
  if (!meta || typeof meta !== "object") return {};
  return meta as DataTableColumnMeta;
}

function resolveColumnLabel<TData>(column: {
  id: string;
  columnDef: ColumnDef<TData, unknown>;
}): string {
  const meta = getColumnMeta(column.columnDef.meta);
  if (meta.label) return meta.label;
  if (typeof column.columnDef.header === "string") return column.columnDef.header;
  return column.id;
}

/**
 * Reusable TanStack Table v8 data grid with sorting, persisted column visibility,
 * keyboard row navigation, pinned actions, and optional row virtualization.
 */
export function DataTable<TData>({
  columns,
  data,
  getRowId,
  activeRowId,
  onRowSelect,
  sorting: controlledSorting,
  onSortingChange: controlledOnSortingChange,
  initialSorting = [],
  rowSelection: controlledRowSelection,
  onRowSelectionChange: controlledOnRowSelectionChange,
  storageKey,
  initialColumnVisibility = {},
  showColumnToggle = Boolean(storageKey),
  renderRowActions,
  rowActionsLabel,
  virtualized = false,
  estimateRowHeight = 44,
  virtualMaxHeight = "60vh",
  empty,
  toolbar,
  className,
  tableClassName,
}: DataTableProps<TData>) {
  const [internalSorting, setInternalSorting] = useState<SortingState>(initialSorting);
  const [internalRowSelection, setInternalRowSelection] = useState<RowSelectionState>({});
  const [columnVisibility, setColumnVisibility] = useState<VisibilityState>(() => ({
    ...initialColumnVisibility,
    ...readStoredVisibility(storageKey),
  }));

  const sorting = controlledSorting ?? internalSorting;
  const onSortingChange = controlledOnSortingChange ?? setInternalSorting;
  const rowSelection = controlledRowSelection ?? internalRowSelection;
  const onRowSelectionChange = controlledOnRowSelectionChange ?? setInternalRowSelection;

  useEffect(() => {
    if (!storageKey) return;
    writeStoredVisibility(storageKey, columnVisibility);
  }, [columnVisibility, storageKey]);

  const tableColumns = useMemo<ColumnDef<TData, unknown>[]>(() => {
    if (!renderRowActions) return columns;
    const actionColumn: ColumnDef<TData, unknown> = {
      id: "__actions",
      enableSorting: false,
      enableHiding: false,
      header: () => <span className="sr-only">{rowActionsLabel ?? translate("Actions")}</span>,
      cell: ({ row }) => renderRowActions(row.original),
      meta: {
        pinned: true,
        headerClassName: "w-11",
      } satisfies DataTableColumnMeta,
    };
    return [...columns, actionColumn];
  }, [columns, renderRowActions, rowActionsLabel]);

  // oxlint-disable-next-line react/incompatible-library -- TanStack Table v8 hook is intentional here
  const table = useReactTable({
    data,
    columns: tableColumns,
    getRowId,
    state: {
      sorting,
      columnVisibility,
      rowSelection,
    },
    onSortingChange,
    onColumnVisibilityChange: setColumnVisibility,
    onRowSelectionChange,
    getCoreRowModel: getCoreRowModel(),
    getSortedRowModel: getSortedRowModel(),
  });

  const rows = table.getRowModel().rows;
  const scrollContainerRef = useRef<HTMLDivElement>(null);
  const rowRefs = useRef<Map<number, HTMLTableRowElement>>(new Map());

  const virtualizer = useVirtualizer({
    count: virtualized ? rows.length : 0,
    getScrollElement: () => scrollContainerRef.current,
    estimateSize: () => estimateRowHeight,
    overscan: 8,
    enabled: virtualized,
  });

  const hideableColumns = table
    .getAllLeafColumns()
    .filter((column) => column.getCanHide() && column.id !== "__actions");

  const focusRowAt = (nextIndex: number) => {
    if (nextIndex < 0 || nextIndex >= rows.length) return;
    if (virtualized) {
      virtualizer.scrollToIndex(nextIndex, { align: "auto" });
    }
    const element = rowRefs.current.get(nextIndex);
    if (element) {
      element.focus();
    } else if (virtualized) {
      requestAnimationFrame(() => {
        rowRefs.current.get(nextIndex)?.focus();
      });
    }
  };

  const handleRowKeyDown = (
    event: KeyboardEvent<HTMLTableRowElement>,
    row: Row<TData>,
    rowIndex: number,
  ) => {
    if (!onRowSelect) return;
    const target = event.target instanceof Element ? event.target : null;
    if (target && target !== event.currentTarget) {
      const interactiveTarget = target.closest(INTERACTIVE_TARGET_SELECTOR);
      if (interactiveTarget && event.currentTarget.contains(interactiveTarget)) {
        return;
      }
    }

    if (event.key === "ArrowDown") {
      event.preventDefault();
      focusRowAt(Math.min(rows.length - 1, rowIndex + 1));
    } else if (event.key === "ArrowUp") {
      event.preventDefault();
      focusRowAt(Math.max(0, rowIndex - 1));
    } else if (event.key === "Enter") {
      event.preventDefault();
      onRowSelect(row.original);
    }
  };

  if (data.length === 0 && empty) {
    return (
      <div className={cn("flex min-w-0 flex-col gap-3", className)}>
        {toolbar ? <div className="flex flex-wrap items-center gap-2">{toolbar}</div> : null}
        <div>{empty}</div>
      </div>
    );
  }

  const visibleColumnCount = table.getVisibleLeafColumns().length;
  const virtualItems = virtualized ? virtualizer.getVirtualItems() : [];
  const paddingTop = virtualized && virtualItems.length > 0 ? virtualItems[0].start : 0;
  const paddingBottom =
    virtualized && virtualItems.length > 0
      ? virtualizer.getTotalSize() - virtualItems[virtualItems.length - 1].end
      : 0;

  const renderRow = (row: Row<TData>, rowIndex: number) => {
    const isActive =
      (activeRowId !== undefined && activeRowId !== null && row.id === activeRowId) ||
      row.getIsSelected();
    return (
      <TableRow
        key={row.id}
        ref={(node) => {
          if (node) {
            rowRefs.current.set(rowIndex, node);
          } else {
            rowRefs.current.delete(rowIndex);
          }
        }}
        data-state={isActive ? "selected" : undefined}
        aria-selected={isActive || undefined}
        tabIndex={onRowSelect ? 0 : undefined}
        className={cn(
          onRowSelect &&
            "cursor-pointer focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring",
        )}
        onKeyDown={(event) => handleRowKeyDown(event, row, rowIndex)}
        onClick={
          onRowSelect
            ? (event) => {
                const target = event.target instanceof Element ? event.target : null;
                const interactiveTarget = target?.closest(INTERACTIVE_TARGET_SELECTOR);
                if (interactiveTarget && event.currentTarget.contains(interactiveTarget)) {
                  return;
                }
                onRowSelect(row.original);
              }
            : undefined
        }
      >
        {row.getVisibleCells().map((cell) => {
          const meta = getColumnMeta(cell.column.columnDef.meta);
          return (
            <TableCell
              key={cell.id}
              pinned={meta.pinned}
              className={cn(meta.className, meta.cellClassName)}
            >
              {flexRender(cell.column.columnDef.cell, cell.getContext())}
            </TableCell>
          );
        })}
      </TableRow>
    );
  };

  return (
    <div className={cn("flex min-w-0 flex-col gap-3", className)}>
      {toolbar || (showColumnToggle && hideableColumns.length > 0) ? (
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2">{toolbar}</div>
          {showColumnToggle && hideableColumns.length > 0 ? (
            <DropdownMenu>
              <DropdownMenuTrigger
                render={
                  <Button
                    variant="outline"
                    size="sm"
                    aria-label={translate("Toggle columns")}
                    className="shrink-0"
                  />
                }
              >
                <Columns3 className="size-3.5" />
                <span>{translate("Columns")}</span>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end" className="min-w-44">
                <DropdownMenuGroup>
                  <DropdownMenuLabel>{translate("Columns")}</DropdownMenuLabel>
                  <DropdownMenuSeparator />
                  {hideableColumns.map((column) => (
                    <DropdownMenuCheckboxItem
                      key={column.id}
                      checked={column.getIsVisible()}
                      onCheckedChange={(checked) => column.toggleVisibility(Boolean(checked))}
                    >
                      {resolveColumnLabel(column)}
                    </DropdownMenuCheckboxItem>
                  ))}
                </DropdownMenuGroup>
              </DropdownMenuContent>
            </DropdownMenu>
          ) : null}
        </div>
      ) : null}

      <div
        ref={scrollContainerRef}
        className={cn(
          "min-w-0 rounded-md border bg-card",
          virtualized ? "overflow-auto" : "overflow-clip",
        )}
        style={virtualized ? { maxHeight: virtualMaxHeight } : undefined}
      >
        <Table className={tableClassName}>
          <TableHeader className={cn(virtualized && "sticky top-0 z-10 bg-card")}>
            {table.getHeaderGroups().map((headerGroup) => (
              <TableRow key={headerGroup.id}>
                {headerGroup.headers.map((header) => {
                  const meta = getColumnMeta(header.column.columnDef.meta);
                  const canSort = !header.isPlaceholder && header.column.getCanSort();
                  const sortDirection = header.column.getIsSorted();
                  const ariaSort = canSort
                    ? sortDirection === "asc"
                      ? "ascending"
                      : sortDirection === "desc"
                        ? "descending"
                        : "none"
                    : undefined;

                  return (
                    <TableHead
                      key={header.id}
                      pinned={meta.pinned}
                      aria-sort={ariaSort}
                      className={cn(meta.className, meta.headerClassName)}
                    >
                      {header.isPlaceholder ? null : canSort ? (
                        <Button
                          type="button"
                          variant="ghost"
                          size="xs"
                          className="-ml-2 h-7 px-2 font-medium text-foreground hover:bg-muted/70"
                          onClick={header.column.getToggleSortingHandler()}
                        >
                          <span>
                            {flexRender(header.column.columnDef.header, header.getContext())}
                          </span>
                          {sortDirection === "asc" ? (
                            <ChevronUp className="size-3.5 text-foreground" aria-hidden="true" />
                          ) : sortDirection === "desc" ? (
                            <ChevronDown className="size-3.5 text-foreground" aria-hidden="true" />
                          ) : (
                            <ArrowUpDown
                              className="size-3.5 text-muted-foreground/70"
                              aria-hidden="true"
                            />
                          )}
                        </Button>
                      ) : (
                        flexRender(header.column.columnDef.header, header.getContext())
                      )}
                    </TableHead>
                  );
                })}
              </TableRow>
            ))}
          </TableHeader>
          <TableBody>
            {virtualized ? (
              <>
                {paddingTop > 0 ? (
                  <tr aria-hidden="true">
                    <td colSpan={visibleColumnCount} style={{ height: `${paddingTop}px` }} />
                  </tr>
                ) : null}
                {virtualItems.map((virtualRow) => {
                  const row = rows[virtualRow.index];
                  return row ? renderRow(row, virtualRow.index) : null;
                })}
                {paddingBottom > 0 ? (
                  <tr aria-hidden="true">
                    <td colSpan={visibleColumnCount} style={{ height: `${paddingBottom}px` }} />
                  </tr>
                ) : null}
              </>
            ) : (
              rows.map((row, rowIndex) => renderRow(row, rowIndex))
            )}
          </TableBody>
        </Table>
      </div>
    </div>
  );
}

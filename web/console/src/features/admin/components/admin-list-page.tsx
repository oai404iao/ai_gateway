import { useState, type ReactNode } from "react";
import { useNavigate } from "react-router";
import { Plus } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { PageHeader } from "@/components/shared/page-header";
import { AsyncResource } from "@/components/shared/async-resource";
import { ContextDrawer, type ContextDrawerSize } from "@/components/shared/context-drawer";
import { ResourceTable, type Column } from "@/components/shared/resource-table";
import { NavigationLink } from "@/components/shared/navigation-link";
import { usePageOrigin, withReturnTo } from "@/lib/page-navigation";
import { useListPagination } from "@/lib/use-list-pagination";
import { ResourceDirectory } from "./resource-directory";

interface ListResult<T> {
  data: T[] | undefined;
  isLoading: boolean;
  isPlaceholderData?: boolean;
  error: unknown;
}

interface AdminListPageProps<T> {
  title: string;
  query: ListResult<T>;
  columns: Column<T>[];
  rowKey: (row: T) => string;
  detailPath?: (row: T) => string;
  createLabel?: string;
  createPath?: string;
  headerActions?: ReactNode;
  backTo?: string;
  groupBy?: (row: T) => string;
  embedded?: boolean;
  linkColumnKey?: string;
  rowName?: (row: T) => string;
  searchText?: (row: T) => string;
  /** When supplied, clicking a row or the Actions "Edit" button opens the complete editor in a floating card drawer. */
  renderEditor?: (row: T, controls: { close: () => void }) => ReactNode;
  /** Optional override when editing is handled by an enclosing drawer drill-down. */
  onEditRow?: (row: T) => void;
  /** When supplied, clicking the primary Create button opens the creator in a floating card drawer. */
  renderCreator?: (controls: { close: () => void }) => ReactNode;
  drawerSize?: ContextDrawerSize;
  editParam?: string;
}

export function AdminListPage<T>({
  title,
  query,
  columns,
  rowKey,
  detailPath,
  createLabel,
  createPath,
  headerActions,
  backTo,
  groupBy,
  embedded,
  linkColumnKey,
  rowName,
  searchText,
  renderEditor,
  onEditRow,
  renderCreator,
  drawerSize = "lg",
  editParam,
}: AdminListPageProps<T>) {
  const navigate = useNavigate();
  const origin = usePageOrigin();
  const pagination = useListPagination();
  const [createOpen, setCreateOpen] = useState(false);
  const href = detailPath ? (row: T) => withReturnTo(detailPath(row), origin) : undefined;

  const createAction =
    createLabel && renderCreator ? (
      <Button onClick={() => setCreateOpen(true)}>
        <Plus data-icon="inline-start" /> {createLabel}
      </Button>
    ) : createPath && createLabel ? (
      <NavigationLink to={withReturnTo(createPath, origin)} variant="default" size="default">
        <Plus data-icon="inline-start" /> {createLabel}
      </NavigationLink>
    ) : null;

  return (
    <div className="flex min-w-0 flex-col gap-6">
      <PageHeader
        backTo={backTo}
        title={title}
        embedded={embedded}
        actions={
          headerActions || createAction ? (
            <>
              {headerActions}
              {createAction}
            </>
          ) : undefined
        }
      />
      <AsyncResource
        isLoading={query.isLoading}
        isPlaceholderData={query.isPlaceholderData}
        error={query.error}
        isEmpty={query.data?.length === 0}
        emptyTitle="No records"
        fallback={
          <div className="flex flex-col gap-2 rounded-2xl border bg-muted/40 p-2">
            <Skeleton className="h-9 w-full rounded-lg" />
            <Skeleton className="h-10 w-full rounded-lg" />
            <Skeleton className="h-10 w-full rounded-lg" />
            <Skeleton className="h-10 w-full rounded-lg" />
          </div>
        }
      >
        {rowName ? (
          <ResourceDirectory
            rows={query.data ?? []}
            columns={columns}
            rowKey={rowKey}
            rowName={rowName}
            searchText={searchText}
            rowHref={renderEditor || onEditRow ? undefined : href}
            linkColumnKey={linkColumnKey}
            groupBy={groupBy}
            drawerMode={renderEditor || onEditRow ? "edit" : "view"}
            drawerSize={drawerSize}
            editParam={renderEditor ? editParam : undefined}
            onInspectRow={onEditRow}
            renderProperties={renderEditor}
          />
        ) : (
          <ResourceTable
            columns={columns}
            rows={query.data ?? []}
            rowKey={rowKey}
            rowHref={href}
            linkColumnKey={linkColumnKey}
            onRowClick={href ? (row) => navigate(href(row)) : undefined}
            groupBy={groupBy}
            pagination={pagination}
          />
        )}
      </AsyncResource>
      {renderCreator && createLabel ? (
        <ContextDrawer
          open={createOpen}
          onClose={() => setCreateOpen(false)}
          title={createLabel}
          size={drawerSize}
        >
          {renderCreator({ close: () => setCreateOpen(false) })}
        </ContextDrawer>
      ) : null}
    </div>
  );
}

import { useEffect, useRef, useState } from "react";
import { useSearchParams } from "react-router";
import { ContextDrawer } from "@/components/shared/context-drawer";
import { ApiKeyDetailPage } from "@/features/api-keys/api-key-detail-page";
import { useCursorPagination } from "@/lib/use-cursor-pagination";
import { useDebouncedValue } from "@/hooks/use-debounced-value";
import { CreateApiKeySheet } from "./create-api-key-sheet";
import { toast } from "sonner";
import { Check, Copy, Eye, Pencil, Plus, Search } from "lucide-react";
import { Button } from "@/components/ui/button";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "@/components/ui/input-group";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { PageHeader } from "@/components/shared/page-header";
import { AsyncResource } from "@/components/shared/async-resource";
import { CursorPagination } from "@/components/shared/cursor-pagination";
import { ApiKeyValue } from "@/components/shared/api-key-value";
import { ResourceTable, type Column } from "@/components/shared/resource-table";
import { StatusBadge } from "@/components/shared/status-badge";
import {
  API_KEY_PAGE_SIZES,
  useApiHosts,
  useOwnApiKeyOptions,
  useOwnApiKeys,
} from "@/features/api-keys/api";
import type { ApiKeyView } from "@/api/types";
import { formatExpiry, formatRelative } from "@/lib/dates";
import { formatInteger, formatList } from "@/lib/formatters";
import { useI18n } from "@/app/i18n";
import { API_KEY_STATUSES } from "@/lib/permissions";
import { useIsMobile } from "@/hooks/use-mobile";

export function ApiKeysPage() {
  const isMobile = useIsMobile();
  const [params, setParams] = useSearchParams();
  const [selectedKeyId, setSelectedKeyId] = useState<string | null>(null);
  const [search, setSearch] = useState("");
  const debouncedSearch = useDebouncedValue(search, 300);
  const trimmedSearch = debouncedSearch.trim();
  const activeStatus = API_KEY_STATUSES.find((value) => value === params.get("status")) ?? "";
  const sizeParam = Number(params.get("pageSize") ?? 20);
  const pageSize = API_KEY_PAGE_SIZES.includes(sizeParam as (typeof API_KEY_PAGE_SIZES)[number])
    ? sizeParam
    : 20;
  const cursorPagination = useCursorPagination();
  const resetCursor = cursorPagination.reset;

  const {
    data: keyPage,
    isLoading,
    isFetching,
    isPlaceholderData,
    error,
  } = useOwnApiKeys({
    limit: pageSize,
    cursor: cursorPagination.cursor,
    q: trimmedSearch || undefined,
    status: activeStatus || undefined,
  });
  const keys = keyPage?.items ?? [];
  const apiHosts = useApiHosts();
  const { t } = useI18n();
  const createOpen = params.get("create") === "1";
  const setCreateOpen = (open: boolean) => {
    const next = new URLSearchParams(params);
    if (open) next.set("create", "1");
    else next.delete("create");
    setParams(next, { replace: true, preventScrollReset: true });
  };
  const selectStatus = (status: string) => {
    resetCursor();
    const next = new URLSearchParams(params);
    if (status) next.set("status", status);
    else next.delete("status");
    setParams(next, { replace: true, preventScrollReset: true });
  };
  const handlePageSizeChange = (nextSize: number) => {
    resetCursor();
    setParams(
      (current) => {
        const next = new URLSearchParams(current);
        if (nextSize === 20) next.delete("pageSize");
        else next.set("pageSize", String(nextSize));
        return next;
      },
      { replace: true },
    );
  };
  const [copiedHost, setCopiedHost] = useState<string | null>(null);
  const copiedHostTimeout = useRef<ReturnType<typeof setTimeout> | null>(null);

  useEffect(
    () => () => {
      if (copiedHostTimeout.current !== null) {
        clearTimeout(copiedHostTimeout.current);
      }
    },
    [],
  );
  const options = useOwnApiKeyOptions();

  const targetGroups = options.data?.groups ?? [];
  const targetChannels = options.data?.channels ?? [];
  const selectedIndex = keys.findIndex((key) => key.id === selectedKeyId);
  const hasNext = selectedIndex >= 0 && selectedIndex + 1 < keys.length;

  const copyApiHost = async (apiHost: string) => {
    try {
      await navigator.clipboard.writeText(apiHost);
      setCopiedHost(apiHost);
      toast.success(t("API host copied"));
      if (copiedHostTimeout.current !== null) {
        clearTimeout(copiedHostTimeout.current);
      }
      copiedHostTimeout.current = setTimeout(() => {
        copiedHostTimeout.current = null;
        setCopiedHost(null);
      }, 2000);
    } catch {
      toast.error(t("Copy failed"));
    }
  };

  const columns: Column<ApiKeyView>[] = [
    {
      key: "name",
      basis: 8,
      header: t("Name"),
      render: (key) => <span className="font-medium">{key.name}</span>,
    },
    {
      key: "status",
      basis: 4.5,
      header: t("Status"),
      render: (key) => <StatusBadge value={key.status} />,
    },
    {
      key: "secret",
      basis: 11.5,
      header: t("API key"),
      render: (key) => <ApiKeyValue value={key.secret} className="min-w-0" />,
    },
    {
      key: "groups",
      basis: 7,
      header: t("Channel groups"),
      render: (key) =>
        formatList(
          key.allowed_group_ids.map(
            (id) =>
              targetGroups.find((group) => group.id === id)?.name ?? t("Unavailable channel group"),
          ),
        ),
    },
    {
      key: "channels",
      basis: 8,
      header: t("Logical channels"),
      render: (key) =>
        formatList(
          key.allowed_channel_ids.map((id) => {
            const channel = targetChannels.find((channel) => channel.id === id);
            if (!channel) return t("Unknown channel");
            const groupName =
              channel.channel_group_name ??
              targetGroups.find((group) => group.id === channel.channel_group_id)?.name;
            return groupName ? `${channel.name} (${groupName})` : channel.name;
          }),
        ),
    },
    {
      key: "expiry",
      basis: 6.5,
      header: t("Expires"),
      render: (key) => formatExpiry(key.expires_at),
    },
    {
      key: "updated",
      basis: 5.5,
      header: t("Updated"),
      render: (key) => formatRelative(key.updated_at),
    },
    {
      key: "actions",
      header: t("Actions"),
      pinned: true,
      basis: 5.5,
      className: "text-right",
      render: (key) => {
        const isSelected = key.id === selectedKeyId;
        const isRevoked = key.status === "revoked";
        return (
          <Button
            variant={isSelected ? "default" : "outline"}
            size="xs"
            aria-label={t("Actions for {name}", { name: key.name })}
            onClick={() => setSelectedKeyId(key.id)}
          >
            {isRevoked ? (
              <Eye className="size-3" data-icon="inline-start" />
            ) : (
              <Pencil className="size-3" data-icon="inline-start" />
            )}
            {isRevoked ? t("View details") : t("Edit")}
          </Button>
        );
      },
    },
  ];

  return (
    <div className="flex min-w-0 flex-col gap-6">
      <PageHeader
        title={t("API Keys")}
        actions={
          <Button onClick={() => setCreateOpen(true)}>
            <Plus data-icon="inline-start" /> {t("New API key")}
          </Button>
        }
      />
      <div className="flex min-w-0 flex-col gap-3">
        <ToggleGroup
          size="sm"
          variant="outline"
          spacing={0}
          className="max-w-full flex-wrap"
          aria-label={t("Status")}
          value={[activeStatus || "all"]}
          onValueChange={([value]) => {
            if (value === undefined) return;
            const next = value === "all" ? "" : API_KEY_STATUSES.find((status) => status === value);
            if (next !== undefined) selectStatus(next);
          }}
        >
          {(["", ...API_KEY_STATUSES] as const).map((value) => (
            <ToggleGroupItem key={value || "all"} value={value || "all"}>
              {value
                ? t(value === "active" ? "Active" : value === "disabled" ? "Disabled" : "Revoked")
                : t("All")}
              {value === activeStatus && keyPage?.total != null && (
                <span className="font-mono text-xs text-muted-foreground tabular-nums">
                  {formatInteger(keyPage.total)}
                </span>
              )}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>
        <InputGroup className="max-w-72">
          <InputGroupInput
            type="search"
            value={search}
            aria-label={t("Filter key names")}
            placeholder={t("Filter key names")}
            onChange={(e) => {
              resetCursor();
              setSearch(e.target.value);
            }}
          />
          <InputGroupAddon>
            <Search aria-hidden />
          </InputGroupAddon>
        </InputGroup>
        <section aria-label={t("Keys")} className="min-w-0">
          <AsyncResource
            isLoading={isLoading}
            isPlaceholderData={isPlaceholderData}
            error={error}
            isEmpty={keys.length === 0}
            emptyTitle={t(activeStatus || trimmedSearch ? "No matching API keys" : "No API keys")}
            emptyDescription={t(
              activeStatus || trimmedSearch
                ? "Try another key name or status."
                : "Create an API key to send requests.",
            )}
          >
            <ResourceTable
              columns={
                isMobile
                  ? columns.filter((col) => ["name", "status", "actions"].includes(col.key))
                  : columns
              }
              rows={keys}
              rowKey={(key) => key.id}
              selectedRowKey={selectedKeyId}
              onRowClick={(key) => setSelectedKeyId(key.id)}
              pagination={false}
            />
            <CursorPagination
              page={cursorPagination.page}
              pageSize={pageSize}
              pageSizeOptions={API_KEY_PAGE_SIZES}
              onPageSizeChange={handlePageSizeChange}
              hasPrevious={cursorPagination.hasPrevious}
              hasNext={Boolean(keyPage?.next_cursor)}
              onPrevious={cursorPagination.goPrevious}
              onNext={() => cursorPagination.goNext(keyPage?.next_cursor)}
              itemCount={keys.length}
              total={keyPage?.total}
              isFetching={isFetching}
            />
          </AsyncResource>
        </section>
      </div>
      <section className="grid min-w-0 gap-3 border-t py-4 md:grid-cols-[minmax(12rem,1fr)_minmax(0,2fr)]">
        <h2 className="text-lg font-semibold tracking-tight">{t("API hosts")}</h2>
        <div>
          <AsyncResource
            isLoading={apiHosts.isLoading}
            error={apiHosts.error}
            isEmpty={apiHosts.data?.api_hosts.length === 0}
            emptyTitle={t("No API hosts configured")}
            emptyDescription={t(
              "Ask an administrator to configure an API host in System settings.",
            )}
          >
            <div className="flex flex-col gap-2">
              {(apiHosts.data?.api_hosts ?? []).map((apiHost) => (
                <InputGroup key={apiHost}>
                  <InputGroupInput
                    readOnly
                    value={apiHost}
                    aria-label={t("API host")}
                    className="font-mono text-xs"
                  />
                  <InputGroupAddon align="inline-end">
                    <InputGroupButton
                      aria-label={t("Copy API host")}
                      onClick={() => void copyApiHost(apiHost)}
                    >
                      {copiedHost === apiHost ? (
                        <Check data-icon="inline-start" />
                      ) : (
                        <Copy data-icon="inline-start" />
                      )}
                      {t(copiedHost === apiHost ? "Copied" : "Copy")}
                    </InputGroupButton>
                  </InputGroupAddon>
                </InputGroup>
              ))}
            </div>
          </AsyncResource>
        </div>
      </section>

      <ContextDrawer
        open={Boolean(selectedKeyId)}
        onClose={() => setSelectedKeyId(null)}
        size="lg"
        title={keys[selectedIndex]?.name ?? t("API key")}
        subtitle={t("Edit API key")}
        onPrevious={() => {
          if (selectedIndex > 0) setSelectedKeyId(keys[selectedIndex - 1].id);
        }}
        onNext={() => {
          if (hasNext) setSelectedKeyId(keys[selectedIndex + 1].id);
        }}
        hasPrevious={selectedIndex > 0}
        hasNext={hasNext}
        positionLabel={selectedIndex >= 0 ? `${selectedIndex + 1} / ${keys.length}` : undefined}
      >
        {selectedKeyId ? (
          <ApiKeyDetailPage
            key={selectedKeyId}
            id={selectedKeyId}
            embedded
            onDone={() => setSelectedKeyId(null)}
          />
        ) : null}
      </ContextDrawer>

      <CreateApiKeySheet open={createOpen} onOpenChange={setCreateOpen} options={options} />
    </div>
  );
}

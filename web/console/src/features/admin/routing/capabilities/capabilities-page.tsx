import { useMemo, useState } from "react";
import { Plus } from "lucide-react";
import { AdminListPage } from "@/features/admin/components/admin-list-page";
import { useChannelCapabilities, useLogicalChannels } from "@/features/admin/api";
import { StatusBadge } from "@/components/shared/status-badge";
import { useI18n } from "@/app/i18n";
import { apiOperationLabel } from "@/lib/permissions";
import { Checkbox } from "@/components/ui/checkbox";
import { Button } from "@/components/ui/button";
import { CapabilityBatchDialog } from "./capability-batch-dialog";
import { AppendModelDialog } from "./append-model-dialog";
import { CapabilityDetailPage } from "./capability-detail-page";
import type { ChannelCapabilityView } from "@/api/types";
import { useReturnPath } from "@/lib/page-navigation";
import { resourceLabels } from "@/lib/resource-labels";

export function CapabilitiesPage({
  channelId,
  capabilities: providedCapabilities,
  onEditCapability,
  onCreateCapability,
  embedded = false,
}: {
  channelId?: string;
  capabilities?: ChannelCapabilityView[];
  onEditCapability?: (id: string) => void;
  onCreateCapability?: () => void;
  embedded?: boolean;
} = {}) {
  const query = useChannelCapabilities();
  const parentPath = useReturnPath("/admin/routing/channels");
  const channels = useLogicalChannels();
  const { t } = useI18n();
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [editing, setEditing] = useState(false);
  const [appendTargets, setAppendTargets] = useState<ChannelCapabilityView[] | null>(null);
  const sourceList = providedCapabilities ?? query.data;
  const visibleCapabilities = sourceList?.filter(
    (capability) => !channelId || capability.channel_id === channelId,
  );
  const selectedCapabilities = (visibleCapabilities ?? []).filter((capability) =>
    selected.has(capability.id),
  );
  const count = selectedCapabilities.length;
  const invalidSelection = count === 0 || count > 100;
  const channelNames = useMemo(() => resourceLabels(channels.data ?? []), [channels.data]);
  const capabilityLabel = (capability: ChannelCapabilityView) =>
    `${channelNames.get(capability.channel_id) ?? t("Unknown channel")} · ${apiOperationLabel(capability.settings.operation)}`;
  const isEmbedded = embedded || Boolean(channelId);

  return (
    <>
      <AdminListPage
        embedded={isEmbedded}
        backTo={isEmbedded ? undefined : parentPath}
        linkColumnKey="operation"
        title={t("Channel capabilities")}
        query={{
          data: visibleCapabilities,
          isLoading: providedCapabilities ? false : query.isLoading || channels.isLoading,
          error: providedCapabilities ? null : (query.error ?? channels.error),
        }}
        rowKey={(capability) => capability.id}
        rowName={capabilityLabel}
        searchText={(capability) =>
          `${capabilityLabel(capability)} ${capability.settings.available_models.join(" ")}`
        }
        drawerSize="xl"
        createLabel={onCreateCapability ? undefined : t("New capability")}
        onEditRow={onEditCapability ? (capability) => onEditCapability(capability.id) : undefined}
        renderEditor={
          onEditCapability
            ? undefined
            : (capability, { close }) => (
                <CapabilityDetailPage
                  key={capability.id}
                  capabilityId={capability.id}
                  channelId={channelId}
                  inDrawer
                  onDone={close}
                />
              )
        }
        renderCreator={
          onCreateCapability
            ? undefined
            : ({ close }) => (
                <CapabilityDetailPage
                  key="new"
                  capabilityId="new"
                  channelId={channelId}
                  inDrawer
                  onDone={close}
                />
              )
        }
        headerActions={
          <>
            {onCreateCapability ? (
              <Button type="button" onClick={onCreateCapability}>
                <Plus data-icon="inline-start" />
                {t("New capability")}
              </Button>
            ) : null}
            <Button
              variant="outline"
              disabled={invalidSelection}
              onClick={() => setAppendTargets(selectedCapabilities)}
            >
              {t("Append upstream model")}
            </Button>
            <Button variant="outline" disabled={invalidSelection} onClick={() => setEditing(true)}>
              {count === 0 ? t("Batch edit") : t("Batch edit ({count} selected)", { count })}
            </Button>
            {count > 100 && <span role="alert">{t("Select up to 100 capabilities.")}</span>}
          </>
        }
        columns={[
          {
            key: "select",
            header: t("Select"),
            render: (capability) => (
              <Checkbox
                aria-label={t("Select {name}", {
                  name: `${channelNames.get(capability.channel_id) ?? t("Unknown channel")} / ${apiOperationLabel(capability.settings.operation)}`,
                })}
                checked={selected.has(capability.id)}
                onClick={(event) => event.stopPropagation()}
                onCheckedChange={(checked) =>
                  setSelected((previous) => {
                    const next = new Set(previous);
                    if (checked) next.add(capability.id);
                    else next.delete(capability.id);
                    return next;
                  })
                }
              />
            ),
          },
          {
            key: "channel",
            header: t("Channel"),
            render: (capability) => channelNames.get(capability.channel_id) ?? t("Unknown channel"),
          },
          {
            key: "operation",
            header: t("Operation"),
            render: (capability) => apiOperationLabel(capability.settings.operation),
          },
          {
            key: "models",
            header: t("Models"),
            render: (capability) => String(capability.settings.available_models.length),
          },
          {
            key: "enabled",
            header: t("Enabled"),
            render: (capability) => <StatusBadge value={capability.settings.enabled} />,
          },
          {
            key: "auto_disabled",
            header: t("Automatically disabled"),
            render: (capability) =>
              capability.auto_disabled ? (
                <StatusBadge value={true} label={t("Yes")} variant="warning" />
              ) : (
                <span className="text-muted-foreground">—</span>
              ),
          },
        ]}
      />
      {editing && (
        <CapabilityBatchDialog
          capabilities={selectedCapabilities}
          onClose={() => setEditing(false)}
          onApplied={() => setSelected(new Set())}
        />
      )}
      {appendTargets && (
        <AppendModelDialog
          capabilities={appendTargets}
          channels={channels.data ?? []}
          onClose={() => setAppendTargets(null)}
          onApplied={() => setSelected(new Set())}
          refresh={async () => {
            const { data } = await query.refetch({ throwOnError: true });
            const ids = new Set(appendTargets.map(({ id }) => id));
            const next = (data ?? []).filter(({ id }) => ids.has(id));
            if (next.length !== ids.size) return false;
            setAppendTargets(next);
            return true;
          }}
        />
      )}
    </>
  );
}

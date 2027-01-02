import { ChannelDecisions } from "./logical-channels/channel-decisions";
import { ChannelPolicySummary } from "./logical-channels/channel-policy";
import { useProviders } from "@/features/admin/providers/api";
import { TransportLabel } from "@/features/admin/providers/transport-field";
import { useMemo, useState } from "react";
import {
  ArrowRight,
  ArrowUpRight,
  Boxes,
  Cpu,
  GitFork,
  Layers,
  Network,
  Search,
  X,
} from "lucide-react";
import { Link } from "react-router";
import type {
  TopologyChannelSummary,
  TopologyGroupSummary,
  TopologyModelSummary,
} from "@/api/types";
import { type KnownI18nKey, useI18n } from "@/app/i18n";
import { AsyncResource } from "@/components/shared/async-resource";
import { ContextDrawer } from "@/components/shared/context-drawer";
import { EmptyState } from "@/components/shared/empty-state";
import { NavigationLink } from "@/components/shared/navigation-link";
import { PageHeader } from "@/components/shared/page-header";
import { StatusBadge } from "@/components/shared/status-badge";
import { ModelWorkspaceEditor } from "@/features/admin/models/model-workspace-drawer";
import { GroupDetailPage } from "./groups/group-detail-page";
import { LogicalChannelDetailPage } from "./logical-channels/logical-channel-detail-page";
import { Badge } from "@/components/ui/badge";
import {
  Frame,
  FrameDescription,
  FrameHeader,
  FramePanel,
  FrameTitle,
} from "@/components/ui/frame";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "@/components/ui/input-group";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { useTopologySummary } from "@/entities/routing";
import { formatInteger } from "@/lib/formatters";

function matchesQuery(values: Array<string | null | undefined>, needle: string): boolean {
  if (!needle) return true;
  return values.some((value) => value?.toLowerCase().includes(needle));
}

function filterModels(models: TopologyModelSummary[], needle: string): TopologyModelSummary[] {
  if (!needle) return models;
  return models.filter((model) =>
    matchesQuery([model.display_name, model.source_model_id], needle),
  );
}

function filterChannels(
  channels: TopologyChannelSummary[],
  needle: string,
): TopologyChannelSummary[] {
  if (!needle) return channels;
  return channels.filter((channel) =>
    matchesQuery(
      [
        channel.name,
        channel.group_name,
        channel.access_name,
        channel.provider_kind,
        channel.transport_kind,
        channel.credential_name,
      ],
      needle,
    ),
  );
}

function filterGroups(groups: TopologyGroupSummary[], needle: string): TopologyGroupSummary[] {
  if (!needle) return groups;
  return groups.filter((group) => matchesQuery([group.name], needle));
}

export function TopologyOverviewPage() {
  const { t, locale } = useI18n();
  const query = useTopologySummary();
  const providers = useProviders();
  const [search, setSearch] = useState("");
  const [drawerTarget, setDrawerTarget] = useState<{
    kind: "model" | "channel" | "group";
    id: string;
    label: string;
  } | null>(null);
  const needle = search.trim().toLowerCase();

  const data = query.data;

  const filteredModels = useMemo(
    () => (data ? filterModels(data.models, needle) : []),
    [data, needle],
  );
  const filteredChannels = useMemo(
    () => (data ? filterChannels(data.channels, needle) : []),
    [data, needle],
  );
  const filteredGroups = useMemo(
    () => (data ? filterGroups(data.groups, needle) : []),
    [data, needle],
  );

  const enabledGroupCount = useMemo(
    () => (data ? data.groups.filter((group) => group.enabled).length : 0),
    [data],
  );

  const countLabel = (count: number, singular: KnownI18nKey, plural: KnownI18nKey) =>
    t(count === 1 ? singular : plural, { count: formatInteger(count, locale) });

  const pipelineStages = data
    ? [
        {
          key: "models",
          label: t("Client models"),
          value: formatInteger(data.counts.models, locale),
          subtitle: [
            countLabel(data.counts.routing_profiles, "{count} profile", "{count} profiles"),
            countLabel(data.counts.operation_rules, "{count} rule", "{count} rules"),
          ].join(" · "),
          to: "/admin/models",
          icon: Cpu,
        },
        {
          key: "groups",
          label: t("Channel groups"),
          value: formatInteger(data.counts.routing_groups, locale),
          subtitle: t("{enabled} / {total} active", {
            enabled: formatInteger(enabledGroupCount, locale),
            total: formatInteger(data.counts.routing_groups, locale),
          }),
          to: "/admin/routing/channels?view=groups",
          icon: Boxes,
        },
        {
          key: "channels",
          label: t("Logical channels"),
          value: formatInteger(data.counts.logical_channels, locale),
          subtitle: countLabel(
            data.counts.channel_capabilities,
            "{count} capability",
            "{count} capabilities",
          ),
          to: "/admin/routing/channels",
          icon: Layers,
        },
        {
          key: "upstreams",
          label: t("Upstreams"),
          value: formatInteger(data.counts.upstream_accesses, locale),
          subtitle: countLabel(
            data.counts.upstream_credentials,
            "{count} credential",
            "{count} credentials",
          ),
          to: "/admin/routing/accesses",
          icon: Network,
        },
      ]
    : [];

  return (
    <div className="flex min-w-0 flex-col gap-6">
      <PageHeader
        title={t("Topology overview")}
        actions={
          <>
            <NavigationLink to="/admin/models/onboarding" variant="default">
              {t("Onboard model")}
            </NavigationLink>
            <NavigationLink to="/admin/routing/channels">
              {t("Channel configuration")}
            </NavigationLink>
          </>
        }
      />

      <AsyncResource
        isLoading={query.isLoading}
        error={query.error}
        onRetry={() => void query.refetch()}
        fallback={
          <div className="flex flex-col gap-4">
            <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
              {[0, 1, 2, 3].map((item) => (
                <Skeleton key={item} className="h-28 w-full rounded-xl" />
              ))}
            </div>
            <Skeleton className="h-9 w-full max-w-md" />
            <Skeleton className="h-48 w-full rounded-xl" />
          </div>
        }
      >
        {data && (
          <div className="flex min-w-0 flex-col gap-6">
            <Frame role="region" aria-label={t("Routing pipeline")} className="min-w-0">
              <div className="grid min-w-0 gap-1 sm:grid-cols-2 lg:grid-cols-4">
                {pipelineStages.map((stage) => {
                  const Icon = stage.icon;
                  return (
                    <Link
                      key={stage.key}
                      to={stage.to}
                      className="group block min-w-0 rounded-xl focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                    >
                      <FramePanel className="flex h-full flex-col justify-between gap-2 p-4 transition-colors group-hover:bg-muted/30">
                        <div className="flex items-center justify-between gap-2 text-xs font-medium text-muted-foreground">
                          <span className="inline-flex min-w-0 items-center gap-1.5 truncate">
                            <Icon aria-hidden="true" className="size-3.5 shrink-0" />
                            <span className="truncate">{stage.label}</span>
                          </span>
                          <ArrowUpRight
                            aria-hidden="true"
                            className="size-3.5 shrink-0 text-muted-foreground/70 transition-transform group-hover:translate-x-0.5 group-hover:-translate-y-0.5"
                          />
                        </div>
                        <div className="text-2xl font-semibold tracking-tight tabular-nums">
                          {stage.value}
                        </div>
                        <div className="text-xs text-muted-foreground tabular-nums">
                          {stage.subtitle}
                        </div>
                      </FramePanel>
                    </Link>
                  );
                })}
              </div>
            </Frame>

            <div className="flex flex-wrap items-center justify-between gap-3">
              <InputGroup className="max-w-md">
                <InputGroupAddon align="inline-start">
                  <Search aria-hidden="true" />
                </InputGroupAddon>
                <InputGroupInput
                  type="search"
                  value={search}
                  onChange={(event) => setSearch(event.target.value)}
                  placeholder={t("Filter topology…")}
                  aria-label={t("Filter topology…")}
                />
                {search ? (
                  <InputGroupAddon align="inline-end">
                    <InputGroupButton
                      size="icon-xs"
                      onClick={() => setSearch("")}
                      aria-label={t("Clear search")}
                    >
                      <X aria-hidden="true" />
                    </InputGroupButton>
                  </InputGroupAddon>
                ) : null}
              </InputGroup>
            </div>

            <Frame className="min-w-0">
              <FrameHeader className="flex flex-row items-center justify-between gap-2">
                <div className="flex min-w-0 flex-col gap-0.5">
                  <FrameTitle>{t("Models & routing coverage")}</FrameTitle>
                  <FrameDescription className="tabular-nums">
                    {formatInteger(filteredModels.length, locale)} /{" "}
                    {formatInteger(data.models.length, locale)}
                  </FrameDescription>
                </div>
                <NavigationLink to="/admin/models" variant="ghost" size="xs">
                  {t("Client models")}
                  <ArrowUpRight data-icon="inline-end" />
                </NavigationLink>
              </FrameHeader>
              <FramePanel className="min-w-0 p-0">
                {filteredModels.length === 0 ? (
                  <EmptyState
                    title={t(needle ? "No matching topology records" : "No models configured yet.")}
                    description={
                      needle
                        ? t("Try a different name, model ID, access, or credential.")
                        : undefined
                    }
                    className="py-8"
                  />
                ) : (
                  <Table className="tabular-nums">
                    <TableHeader>
                      <TableRow>
                        <TableHead>{t("Model")}</TableHead>
                        <TableHead>{t("Client model id")}</TableHead>
                        <TableHead>{t("Operation rules")}</TableHead>
                        <TableHead>{t("Status")}</TableHead>
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {filteredModels.map((model) => (
                        <TableRow key={model.id}>
                          <TableCell>
                            <button
                              type="button"
                              onClick={() =>
                                setDrawerTarget({
                                  kind: "model",
                                  id: model.id,
                                  label: model.display_name,
                                })
                              }
                              className="inline-flex items-center gap-1.5 font-medium underline-offset-4 hover:underline"
                            >
                              <span>{model.display_name}</span>
                            </button>
                          </TableCell>
                          <TableCell className="font-mono text-xs text-muted-foreground">
                            {model.source_model_id}
                          </TableCell>
                          <TableCell>
                            {t("{enabled} / {total} active", {
                              enabled: formatInteger(model.enabled_operation_rule_count, locale),
                              total: formatInteger(model.operation_rule_count, locale),
                            })}
                          </TableCell>
                          <TableCell>
                            {model.enabled && model.operation_rule_count === 0 ? (
                              <StatusBadge
                                value={model.enabled}
                                variant="warning"
                                label={t("Enabled, no routes configured")}
                              />
                            ) : (
                              <StatusBadge value={model.enabled} />
                            )}
                          </TableCell>
                        </TableRow>
                      ))}
                    </TableBody>
                  </Table>
                )}
              </FramePanel>
            </Frame>

            <Frame className="min-w-0">
              <FrameHeader className="flex flex-row items-center justify-between gap-2">
                <div className="flex min-w-0 flex-col gap-0.5">
                  <FrameTitle>{t("Logical channel chains")}</FrameTitle>
                  <FrameDescription className="tabular-nums">
                    {formatInteger(filteredChannels.length, locale)} /{" "}
                    {formatInteger(data.channels.length, locale)}
                  </FrameDescription>
                </div>
                <NavigationLink to="/admin/routing/channels" variant="ghost" size="xs">
                  {t("Logical channels")}
                  <ArrowUpRight data-icon="inline-end" />
                </NavigationLink>
              </FrameHeader>
              <FramePanel className="min-w-0 p-0">
                {filteredChannels.length === 0 ? (
                  <EmptyState
                    title={t(
                      needle
                        ? "No matching topology records"
                        : "No logical channels configured yet.",
                    )}
                    description={
                      needle
                        ? t("Try a different name, model ID, access, or credential.")
                        : undefined
                    }
                    className="py-8"
                  />
                ) : (
                  <Table className="tabular-nums">
                    <TableHeader>
                      <TableRow>
                        <TableHead>{t("Chain")}</TableHead>
                        <TableHead>{t("Transport")}</TableHead>
                        <TableHead>{t("Clients and sessions")}</TableHead>
                        <TableHead>{t("Capabilities")}</TableHead>
                        <TableHead>{t("Status")}</TableHead>
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {filteredChannels.map((channel) => (
                        <TableRow key={channel.id}>
                          <TableCell>
                            <div className="flex flex-wrap items-center gap-1.5">
                              <span className="text-muted-foreground">{channel.group_name}</span>
                              <ArrowRight
                                aria-hidden="true"
                                className="size-3 shrink-0 text-muted-foreground"
                              />
                              <button
                                type="button"
                                onClick={() =>
                                  setDrawerTarget({
                                    kind: "channel",
                                    id: channel.id,
                                    label: channel.name,
                                  })
                                }
                                className="inline-flex items-center gap-1 font-medium underline-offset-4 hover:underline"
                              >
                                <GitFork
                                  aria-hidden="true"
                                  className="size-3.5 text-muted-foreground"
                                />
                                <span>{channel.name}</span>
                              </button>
                              <ArrowRight
                                aria-hidden="true"
                                className="size-3 shrink-0 text-muted-foreground"
                              />
                              <span>{channel.access_name}</span>
                              {channel.provider_kind &&
                              providers.data &&
                              !providers.data.some((item) => item.id === channel.provider_kind) ? (
                                <Badge variant="outline">
                                  {channel.provider_kind} · {t("Unavailable")}
                                </Badge>
                              ) : null}
                              <ArrowRight
                                aria-hidden="true"
                                className="size-3 shrink-0 text-muted-foreground"
                              />
                              <span className="text-muted-foreground">
                                {channel.credential_name ?? t("No authentication")}
                              </span>
                            </div>
                          </TableCell>
                          <TableCell>
                            <TransportLabel value={channel.transport_kind} />
                          </TableCell>
                          <TableCell>
                            <ChannelPolicySummary
                              channel={channel}
                              codex={channel.provider_kind === "codex"}
                            />
                          </TableCell>
                          <TableCell>
                            {t("{enabled} / {total} active", {
                              enabled: formatInteger(channel.enabled_capability_count, locale),
                              total: formatInteger(channel.capability_count, locale),
                            })}
                          </TableCell>
                          <TableCell>
                            <ChannelDecisions channel={channel} />
                          </TableCell>
                        </TableRow>
                      ))}
                    </TableBody>
                  </Table>
                )}
              </FramePanel>
            </Frame>

            <Frame className="min-w-0">
              <FrameHeader className="flex flex-row items-center justify-between gap-2">
                <div className="flex min-w-0 flex-col gap-0.5">
                  <FrameTitle>{t("Channel groups")}</FrameTitle>
                  <FrameDescription className="tabular-nums">
                    {formatInteger(filteredGroups.length, locale)} /{" "}
                    {formatInteger(data.groups.length, locale)}
                  </FrameDescription>
                </div>
                <NavigationLink to="/admin/routing/channels?view=groups" variant="ghost" size="xs">
                  {t("Channel groups")}
                  <ArrowUpRight data-icon="inline-end" />
                </NavigationLink>
              </FrameHeader>
              <FramePanel className="min-w-0 p-0">
                {filteredGroups.length === 0 ? (
                  <EmptyState
                    title={t(
                      needle ? "No matching topology records" : "No channel groups configured yet.",
                    )}
                    description={
                      needle
                        ? t("Try a different name, model ID, access, or credential.")
                        : undefined
                    }
                    className="py-8"
                  />
                ) : (
                  <Table className="tabular-nums">
                    <TableHeader>
                      <TableRow>
                        <TableHead>{t("Group")}</TableHead>
                        <TableHead>{t("Channels")}</TableHead>
                        <TableHead>{t("Status")}</TableHead>
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {filteredGroups.map((group) => (
                        <TableRow key={group.id}>
                          <TableCell>
                            <button
                              type="button"
                              onClick={() =>
                                setDrawerTarget({
                                  kind: "group",
                                  id: group.id,
                                  label: group.name,
                                })
                              }
                              className="inline-flex items-center gap-1.5 font-medium underline-offset-4 hover:underline"
                            >
                              <span>{group.name}</span>
                            </button>
                          </TableCell>
                          <TableCell>
                            {t("{enabled} / {total} active", {
                              enabled: formatInteger(group.enabled_channel_count, locale),
                              total: formatInteger(group.channel_count, locale),
                            })}
                          </TableCell>
                          <TableCell>
                            <StatusBadge value={group.enabled} />
                          </TableCell>
                        </TableRow>
                      ))}
                    </TableBody>
                  </Table>
                )}
              </FramePanel>
            </Frame>
          </div>
        )}
      </AsyncResource>
      <ContextDrawer
        open={Boolean(drawerTarget)}
        onClose={() => setDrawerTarget(null)}
        title={drawerTarget?.label ?? ""}
        subtitle={
          drawerTarget?.kind === "model"
            ? t("Client model")
            : drawerTarget?.kind === "channel"
              ? t("Logical channel")
              : t("Routing group")
        }
        size={drawerTarget?.kind === "group" ? "lg" : "xl"}
      >
        {drawerTarget?.kind === "model" ? (
          <ModelWorkspaceEditor
            key={drawerTarget.id}
            modelId={drawerTarget.id}
            onDone={() => {
              setDrawerTarget(null);
              void query.refetch();
            }}
          />
        ) : drawerTarget?.kind === "channel" ? (
          <LogicalChannelDetailPage
            key={drawerTarget.id}
            id={drawerTarget.id}
            embedded
            onDone={() => {
              setDrawerTarget(null);
              void query.refetch();
            }}
          />
        ) : drawerTarget?.kind === "group" ? (
          <GroupDetailPage
            key={drawerTarget.id}
            id={drawerTarget.id}
            embedded
            onDone={() => {
              setDrawerTarget(null);
              void query.refetch();
            }}
          />
        ) : null}
      </ContextDrawer>
    </div>
  );
}

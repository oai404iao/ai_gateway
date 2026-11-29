import type { ComponentType } from "react";

export type RouteChunkLoader = () => Promise<{ default: ComponentType }>;

export const loadGatewayOverviewPage: RouteChunkLoader = () =>
  import("@/features/statistics/gateway-overview-page").then((m) => ({
    default: m.GatewayOverviewPage,
  }));

export const loadOwnRequestLogsPage: RouteChunkLoader = () =>
  import("@/features/request-logs/own-request-logs-page").then((m) => ({
    default: m.OwnRequestLogsPage,
  }));

export const loadApiKeysPage: RouteChunkLoader = () =>
  import("@/features/api-keys/api-keys-page").then((m) => ({
    default: m.ApiKeysPage,
  }));

export const loadStatisticsPage: RouteChunkLoader = () =>
  import("@/features/statistics/statistics-page").then((m) => ({
    default: m.StatisticsPage,
  }));

export const loadCodexQuotasPage: RouteChunkLoader = () =>
  import("@/features/codex-quotas/codex-quotas-page").then((m) => ({
    default: m.CodexQuotasPage,
  }));

export const loadChannelGroupStatusPage: RouteChunkLoader = () =>
  import("@/features/statistics/channel-group-status-page").then((m) => ({
    default: m.ChannelGroupStatusPage,
  }));

export const loadSpendLeaderboardPage: RouteChunkLoader = () =>
  import("@/features/spend-leaderboard/spend-leaderboard-page").then((m) => ({
    default: m.SpendLeaderboardPage,
  }));

export const loadProfilePage: RouteChunkLoader = () =>
  import("@/features/profile/profile-page").then((m) => ({
    default: m.ProfilePage,
  }));

export const loadPersonalSettingsPage: RouteChunkLoader = () =>
  import("@/features/personal-settings/personal-settings-page").then((m) => ({
    default: m.PersonalSettingsPage,
  }));

export const loadSessionsPage: RouteChunkLoader = () =>
  import("@/features/sessions/sessions-page").then((m) => ({
    default: m.SessionsPage,
  }));

export const loadModelsPage: RouteChunkLoader = () =>
  import("@/features/admin/models/models-page").then((m) => ({
    default: m.ModelsPage,
  }));

export const loadUsersPage: RouteChunkLoader = () =>
  import("@/features/admin/users/users-page").then((m) => ({
    default: m.UsersPage,
  }));

export const loadAdminRequestLogsPage: RouteChunkLoader = () =>
  import("@/features/request-logs/admin-request-logs-page").then((m) => ({
    default: m.AdminRequestLogsPage,
  }));

export const loadAuditLogsPage: RouteChunkLoader = () =>
  import("@/features/admin/audit-logs/audit-logs-page").then((m) => ({
    default: m.AuditLogsPage,
  }));

/** Maps normalized route pathnames to their module-level chunk loader. */
export const ROUTE_CHUNK_LOADERS: Record<string, RouteChunkLoader> = {
  "/": loadGatewayOverviewPage,
  "/usage/request-logs": loadOwnRequestLogsPage,
  "/api-keys": loadApiKeysPage,
  "/statistics": loadStatisticsPage,
  "/codex-quotas": loadCodexQuotasPage,
  "/channel-group-status": loadChannelGroupStatusPage,
  "/leaderboard": loadSpendLeaderboardPage,
  "/account": loadProfilePage,
  "/account/settings": loadPersonalSettingsPage,
  "/account/sessions": loadSessionsPage,
  "/admin/models": loadModelsPage,
  "/admin/users": loadUsersPage,
  "/admin/request-logs": loadAdminRequestLogsPage,
  "/admin/audit-logs": loadAuditLogsPage,
};

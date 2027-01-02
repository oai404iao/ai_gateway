const transportSections = [
  { id: "general", label: "API hosts" },
  { id: "upstream", label: "Transport and timeouts" },
  { id: "websocket", label: "Responses WebSocket" },
  { id: "request-limits", label: "Request size limits" },
] as const;

const healthSections = [
  { id: "reliability", label: "Retries and health" },
  { id: "testing", label: "Scheduled capability tests" },
  { id: "affinity", label: "Session affinity" },
  { id: "diagnostics", label: "Diagnostics" },
] as const;

const maintenanceSections = [
  { id: "models-sync", label: "Model sync" },
  { id: "maintenance", label: "Runtime maintenance" },
] as const;

export const SETTINGS_NAV_GROUPS = [
  { label: "Connections and protocols", items: transportSections },
  { label: "Routing and health", items: healthSections },
  { label: "Maintenance", items: maintenanceSections },
];

export const SETTINGS_SECTIONS = SETTINGS_NAV_GROUPS.map((group) => group.items).flat();
export type SettingsSection = (typeof SETTINGS_SECTIONS)[number]["id"];

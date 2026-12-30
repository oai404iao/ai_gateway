export const transportSections = [
  { id: "general", label: "API hosts" },
  { id: "upstream", label: "Transport and timeouts" },
  { id: "websocket", label: "Responses WebSocket" },
  { id: "request-limits", label: "Request size limits" },
] as const;

export const healthSections = [
  { id: "reliability", label: "Retries and health" },
  { id: "testing", label: "Scheduled capability tests" },
  { id: "affinity", label: "Session affinity" },
  { id: "diagnostics", label: "Diagnostics" },
] as const;

export const maintenance = { id: "maintenance", label: "Runtime maintenance" } as const;
export const maintenanceSections = [
  { id: "models-sync", label: "Model sync" },
  maintenance,
] as const;
export const SETTINGS_SECTIONS = [...transportSections, ...healthSections, ...maintenanceSections];
export type SettingsSection = (typeof SETTINGS_SECTIONS)[number]["id"];

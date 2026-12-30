import type { BillingMode, ModelSyncSource } from "@/api/types";

export const BILLING_MODES: readonly BillingMode[] = [
  "token",
  "per_image",
  "per_second",
  "per_request",
] as const;

export const MODEL_SYNC_SOURCES: readonly { id: ModelSyncSource; label: string }[] = [
  { id: "models.dev", label: "models.dev" },
  { id: "vercel", label: "Vercel AI Gateway" },
  { id: "litellm", label: "LiteLLM" },
] as const;

export function normalizeBillingMode(mode?: BillingMode | null): BillingMode {
  return mode ?? "token";
}

export function billingModeLabel(mode: BillingMode): string {
  switch (mode) {
    case "per_image":
      return "Per image";
    case "per_second":
      return "Per second";
    case "per_request":
      return "Per request";
    default:
      return "Per token";
  }
}

export function billingModeUnitLabel(mode: BillingMode): string {
  switch (mode) {
    case "per_image":
      return "USD / image";
    case "per_second":
      return "USD / second";
    case "per_request":
      return "USD / request";
    default:
      return "USD / million tokens";
  }
}

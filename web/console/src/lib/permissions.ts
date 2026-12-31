import type {
  ApiFormat,
  ApiOperation,
  RequestCompression,
  SelectionStrategy,
  UserRole,
} from "@/api/types";
import { translate } from "@/app/i18n";

export const API_FORMATS: readonly ApiFormat[] = [
  "open_ai_chat_completions",
  "open_ai_responses",
  "open_ai_images",
  "anthropic_messages",
  "gemini_generate_content",
];

export const SELECTION_STRATEGIES: readonly SelectionStrategy[] = [
  "weighted_random",
  "weighted_round_robin",
];

export const REQUEST_COMPRESSIONS: readonly RequestCompression[] = ["default", "zstd"];

export const API_OPERATIONS: readonly ApiOperation[] = [
  "chat_completion",
  "responses",
  "responses-ws",
  "web_search",
  "images_generation",
  "images_edit",
  "anthropic_messages",
  "gemini_generate_content",
];

export const GENERATION_OPERATIONS: readonly ApiOperation[] = [
  "chat_completion",
  "responses",
  "anthropic_messages",
  "gemini_generate_content",
];

export function supportsRoute(source: ApiOperation, target: ApiOperation) {
  return (
    source === target ||
    (GENERATION_OPERATIONS.includes(source) && GENERATION_OPERATIONS.includes(target))
  );
}

export function routeLabel(source: ApiOperation, target?: string | null) {
  const entry = apiOperationLabel(source);
  if (!target || target === source) return entry;
  return `${entry} → ${apiOperationLabel(target as ApiOperation) ?? target} · ${translate("Conversion")}`;
}

export const ROLES: readonly UserRole[] = ["user", "admin"];

export const USER_STATUSES = ["active", "invited", "suspended", "disabled"] as const;

export const API_KEY_STATUSES = ["active", "disabled", "revoked"] as const;

/** OpenAI API-format product terms intentionally remain in English. */
export function apiFormatLabel(value: ApiFormat): string {
  switch (value) {
    case "open_ai_chat_completions":
      return "Chat Completions";
    case "open_ai_responses":
      return "Responses";
    case "open_ai_images":
      return "Images";
    case "anthropic_messages":
      return "Anthropic Messages";
    case "gemini_generate_content":
      return "Gemini GenerateContent";
  }
}

export function operationApiFormat(value: ApiOperation): ApiFormat {
  switch (value) {
    case "chat_completion":
      return "open_ai_chat_completions";
    case "responses":
    case "responses-ws":
    case "web_search":
      return "open_ai_responses";
    case "images_generation":
    case "images_edit":
      return "open_ai_images";
    case "anthropic_messages":
      return "anthropic_messages";
    case "gemini_generate_content":
      return "gemini_generate_content";
  }
}

export function roleLabel(value: UserRole): string {
  return value === "admin" ? translate("Administrator") : translate("User");
}

export function userStatusLabel(value: (typeof USER_STATUSES)[number]): string {
  switch (value) {
    case "active":
      return translate("Active");
    case "invited":
      return translate("Invited");
    case "suspended":
      return translate("Suspended");
    case "disabled":
      return translate("Disabled");
  }
}

export function selectionStrategyLabel(value: SelectionStrategy): string {
  return value === "weighted_random"
    ? translate("Weighted random")
    : translate("Weighted round-robin");
}

/** OpenAI operation names intentionally remain in English product terms. */
export function apiOperationLabel(value: ApiOperation): string {
  switch (value) {
    case "chat_completion":
      return "Chat Completions";
    case "responses":
      return "Responses";
    case "responses-ws":
      return "Responses WebSocket";
    case "web_search":
      return "Standalone web search";
    case "images_generation":
      return "Images generation";
    case "images_edit":
      return "Images edit";
    case "anthropic_messages":
      return "Anthropic Messages";
    case "gemini_generate_content":
      return "Gemini GenerateContent";
  }
}

export function outcomeLabel(value: string): string {
  switch (value) {
    case "succeeded":
      return translate("Succeeded");
    case "failed":
      return translate("Failed");
    case "rejected":
      return translate("Rejected");
    case "cancelled":
      return translate("Cancelled");
    default:
      return value;
  }
}

export function outcomeVariant(value: string): "default" | "success" | "warning" | "destructive" {
  if (value === "succeeded") return "success";
  if (value === "failed") return "destructive";
  if (value === "rejected") return "warning";
  return "default";
}

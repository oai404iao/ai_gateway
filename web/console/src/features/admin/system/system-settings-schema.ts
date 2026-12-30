import { z } from "zod";
import type { SystemSettings } from "@/api/types";
import type { SettingsSection } from "./settings-sections";

function disableStatusCodesAreValid(value: string): boolean {
  const codes = parseStatusCodes(value);
  return (
    codes.every(
      (code) =>
        Number.isInteger(code) && code >= 300 && code <= 599 && code !== 401 && code !== 429,
    ) && new Set(codes).size === codes.length
  );
}

export function parseStatusCodes(value: string): number[] {
  return value
    .split(/[\s,]+/)
    .map((code) => code.trim())
    .filter(Boolean)
    .map(Number);
}

function retryStatusCodesAreValid(value: string): boolean {
  const codes = parseStatusCodes(value);
  return (
    codes.length <= 100 &&
    codes.every((code) => Number.isInteger(code) && code >= 400 && code <= 599) &&
    new Set(codes).size === codes.length
  );
}

const apiHostsSchema = z
  .array(
    z
      .string()
      .trim()
      .min(1, "API host cannot be blank.")
      .max(2048, "API host must be at most 2048 characters.")
      .refine((value) => {
        try {
          const url = new URL(value);
          return (
            (url.protocol === "http:" || url.protocol === "https:") &&
            Boolean(url.hostname) &&
            !url.username &&
            !url.password &&
            !url.search &&
            !url.hash
          );
        } catch {
          return false;
        }
      }, "Enter a valid HTTP(S) API host."),
  )
  .max(32, "Configure at most 32 API hosts.")
  .refine((hosts) => {
    const normalizedHosts = hosts.map((host) => {
      try {
        return new URL(host).toString();
      } catch {
        return host;
      }
    });
    return new Set(normalizedHosts).size === hosts.length;
  }, "API hosts must be unique.");

const timeoutSeconds = z.number().int().min(1, "Enter a positive number of seconds.");

const upstreamSchema = z.object({
  maintenance_transport: z.enum(["go", "rust"]),
  connect_timeout_seconds: timeoutSeconds,
  response_header_timeout_seconds: timeoutSeconds,
  images_response_header_timeout_seconds: timeoutSeconds,
  standalone_web_search_response_header_timeout_seconds: timeoutSeconds,
  stream_idle_timeout_seconds: timeoutSeconds,
});

const requestRetrySchema = z.object({
  enabled: z.boolean(),
  max_retries: z
    .number()
    .int()
    .min(1, "Maximum retries must be between 1 and 10.")
    .max(10, "Maximum retries must be between 1 and 10."),
  retryable_status_codes: z
    .string()
    .refine(
      retryStatusCodesAreValid,
      "Enter at most 100 unique HTTP status codes from 400 through 599, separated by commas.",
    ),
});

const passiveHealthSchema = z.object({
  connection_failure_threshold: z.number().int().min(1, "Enter a positive failure threshold."),
  cooldown_seconds: z.number().int().min(1, "Enter a positive number of seconds."),
});

const automaticDisableSchema = z.object({
  enabled: z.boolean(),
  error_status_codes: z
    .string()
    .refine(
      disableStatusCodesAreValid,
      "Enter unique HTTP status codes from 300 through 599, excluding 401 and 429.",
    ),
  error_message_keywords: z
    .array(z.string().trim().min(1, "Keyword cannot be blank.").max(200))
    .refine(
      (keywords) =>
        new Set(keywords.map((keyword) => keyword.toLocaleLowerCase())).size === keywords.length,
      "Error keywords must be unique.",
    ),
});

const scheduledTestingSchema = z.object({
  mode: z.enum(["off", "global", "failure_only"]),
  auto_recover: z.boolean(),
  interval_minutes: z.number().int().min(1, "Enter a positive number of minutes."),
  prompt: z
    .string()
    .max(4000)
    .refine((prompt) => prompt.trim().length > 0, "Test prompt is required."),
});

const sessionAffinitySchema = z.object({
  enabled: z.boolean(),
  max_entries: z
    .number()
    .int()
    .min(1, "Enter a positive cache capacity.")
    .max(1_000_000, "Cache capacity cannot exceed 1000000 entries."),
  default_ttl_seconds: z
    .number()
    .int()
    .min(1, "Enter a positive number of seconds.")
    .max(604_800, "Affinity TTL cannot exceed 604800 seconds."),
  rules: z
    .array(
      z.object({
        name: z.string().trim().min(1).max(64),
        enabled: z.boolean(),
        api_formats: z
          .array(
            z.enum([
              "open_ai_chat_completions",
              "open_ai_responses",
              "anthropic_messages",
              "gemini_generate_content",
            ]),
          )
          .min(1),
        model_regex: z.array(z.string().min(1).max(256)).max(8),
        key_sources: z
          .array(
            z.discriminatedUnion("type", [
              z.object({
                type: z.literal("request_header"),
                name: z.string().trim().min(1).max(256),
              }),
              z.object({
                type: z.literal("json_pointer"),
                pointer: z.string().trim().startsWith("/").max(256),
              }),
            ]),
          )
          .min(1)
          .max(8),
        value_regex: z.string().min(1).max(256).nullable(),
        ttl_seconds: z.number().int().min(1).max(604_800).nullable(),
      }),
    )
    .max(64)
    .refine(
      (rules) =>
        new Set(rules.map((rule) => rule.name.trim().toLocaleLowerCase())).size === rules.length,
      "Rule names must be unique.",
    ),
});

const websocketSchema = z.object({
  max_idle_connections: z
    .number()
    .int()
    .min(0, "Idle pool capacity must be between 0 and 4096.")
    .max(4096, "Idle pool capacity must be between 0 and 4096."),
  idle_timeout_seconds: z
    .number()
    .int()
    .min(1, "WebSocket idle timeout must be between 1 and 3600 seconds.")
    .max(3600, "WebSocket idle timeout must be between 1 and 3600 seconds."),
  max_connection_age_seconds: z
    .number()
    .int()
    .min(1, "Maximum WebSocket age must be between 1 and 3600 seconds.")
    .max(3600, "Maximum WebSocket age must be between 1 and 3600 seconds."),
});

const POSITIVE_INTEGER_MESSAGE = "Enter a positive integer.";

function requiredPositiveInteger() {
  return z.number(POSITIVE_INTEGER_MESSAGE).int(POSITIVE_INTEGER_MESSAGE);
}

const requestLimitsSchema = z.object({
  proxy_body_bytes: requiredPositiveInteger()
    .min(1, "Proxy request body limit must be between 1 and 1073741824 bytes.")
    .max(1_073_741_824, "Proxy request body limit must be between 1 and 1073741824 bytes."),
  websocket_message_bytes: requiredPositiveInteger()
    .min(1, "WebSocket message limit must be between 1 and 1073741824 bytes.")
    .max(1_073_741_824, "WebSocket message limit must be between 1 and 1073741824 bytes."),
  image_edit_body_bytes: requiredPositiveInteger()
    .min(1, "Image edit body limit must be between 1 and 1073741824 bytes.")
    .max(1_073_741_824, "Image edit body limit must be between 1 and 1073741824 bytes."),
  image_edit_file_bytes: requiredPositiveInteger()
    .min(1, "Image edit file limit must be between 1 and 1073741824 bytes.")
    .max(1_073_741_824, "Image edit file limit must be between 1 and 1073741824 bytes."),
});

const diagnosticsSchema = z.object({
  capture_anomalies: z.boolean(),
  capture_upstream_response: z.boolean(),
  skip_image_operations: z.boolean(),
  max_response_body_bytes: z
    .number()
    .int()
    .min(1, "Max response body size must be between 1 and 67108864 bytes.")
    .max(67_108_864, "Max response body size must be between 1 and 67108864 bytes."),
  stream_tail_bytes: z
    .number()
    .int()
    .min(1, "Stream tail buffer size must be between 1 and 4194304 bytes.")
    .max(4_194_304, "Stream tail buffer size must be between 1 and 4194304 bytes."),
  retention_days: requiredPositiveInteger()
    .min(1, "Retention days must be between 1 and 3650 days.")
    .max(3_650, "Retention days must be between 1 and 3650 days."),
});

function catalogApiUrlSchema(name: string) {
  return z
    .string()
    .refine(
      (value) => value === value.trim(),
      `${name} cannot have leading or trailing whitespace.`,
    )
    .min(1, `${name} is required.`)
    .max(2048, `${name} must be at most 2048 characters.`)
    .refine((value) => {
      try {
        const url = new URL(value);
        return (
          url.protocol === "https:" &&
          Boolean(url.hostname) &&
          !url.username &&
          !url.password &&
          !url.hash &&
          !value.includes("#")
        );
      } catch {
        return false;
      }
    }, `${name} must be a valid HTTPS URL without credentials or fragments.`);
}

const modelsSyncSchema = z.object({
  api_url: catalogApiUrlSchema("Catalog API URL"),
  vercel_api_url: catalogApiUrlSchema("Vercel AI Gateway API URL"),
  litellm_api_url: catalogApiUrlSchema("LiteLLM API URL"),
  request_timeout_seconds: requiredPositiveInteger()
    .min(1, "Request timeout must be between 1 and 300 seconds.")
    .max(300, "Request timeout must be between 1 and 300 seconds."),
  max_response_bytes: requiredPositiveInteger()
    .min(1, "Max response size must be between 1 and 134217728 bytes.")
    .max(134_217_728, "Max response size must be between 1 and 134217728 bytes."),
  max_model_metadata_bytes: requiredPositiveInteger()
    .min(1, "Max model metadata size must be between 1 and 16777216 bytes.")
    .max(16_777_216, "Max model metadata size must be between 1 and 16777216 bytes."),
  max_selections: requiredPositiveInteger()
    .min(1, "Max selections must be between 1 and 10000.")
    .max(10_000, "Max selections must be between 1 and 10000."),
});

const systemSettingsSchema = z.object({
  api_hosts: apiHostsSchema,
  upstream: upstreamSchema,
  request_retry: requestRetrySchema,
  passive_health: passiveHealthSchema,
  automatic_disable: automaticDisableSchema,
  scheduled_testing: scheduledTestingSchema,
  session_affinity: sessionAffinitySchema,
  websocket: websocketSchema,
  request_limits: requestLimitsSchema,
  diagnostics: diagnosticsSchema,
  models_sync: modelsSyncSchema,
});

const passthroughSystemShape = {
  api_hosts: z.any(),
  upstream: z.any(),
  request_retry: z.any(),
  passive_health: z.any(),
  automatic_disable: z.any(),
  scheduled_testing: z.any(),
  session_affinity: z.any(),
  websocket: z.any(),
  request_limits: z.any(),
  diagnostics: z.any(),
  models_sync: z.any(),
};

export function sectionSettingsSchema(section: SettingsSection) {
  switch (section) {
    case "general":
      return z.object({ ...passthroughSystemShape, api_hosts: apiHostsSchema });
    case "upstream":
      return z.object({ ...passthroughSystemShape, upstream: upstreamSchema });
    case "reliability":
      return z.object({
        ...passthroughSystemShape,
        request_retry: requestRetrySchema,
        passive_health: passiveHealthSchema,
        automatic_disable: automaticDisableSchema,
      });
    case "testing":
      return z.object({ ...passthroughSystemShape, scheduled_testing: scheduledTestingSchema });
    case "websocket":
      return z.object({ ...passthroughSystemShape, websocket: websocketSchema });
    case "request-limits":
      return z.object({ ...passthroughSystemShape, request_limits: requestLimitsSchema });
    case "affinity":
      return z.object({ ...passthroughSystemShape, session_affinity: sessionAffinitySchema });
    case "diagnostics":
      return z.object({ ...passthroughSystemShape, diagnostics: diagnosticsSchema });
    case "models-sync":
      return z.object({ ...passthroughSystemShape, models_sync: modelsSyncSchema });
    case "maintenance":
      return z.object(passthroughSystemShape);
  }
}

export type SystemSettingsValues = z.infer<typeof systemSettingsSchema>;

export type SystemSettingsVersion = { data: SystemSettings; etag: string };

export function settingsToFormValues(data: SystemSettings): SystemSettingsValues {
  return {
    api_hosts: data.api_hosts,
    upstream: data.upstream,
    request_retry: {
      ...data.request_retry,
      retryable_status_codes: data.request_retry.retryable_status_codes.join(", "),
    },
    passive_health: data.passive_health,
    automatic_disable: {
      ...data.automatic_disable,
      error_status_codes: data.automatic_disable.error_status_codes.join(", "),
    },
    scheduled_testing: data.scheduled_testing,
    session_affinity: data.session_affinity,
    websocket: data.websocket,
    request_limits: data.request_limits,
    diagnostics: data.diagnostics,
    models_sync: data.models_sync,
  };
}

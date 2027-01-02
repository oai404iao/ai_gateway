import { z } from "zod";
import { API_OPERATIONS, REQUEST_COMPRESSIONS } from "@/lib/permissions";
import type {
  CapabilitySettings,
  ChannelCapabilityInput,
  ChannelCapabilityView,
} from "@/api/types";

export const NONE = "__none__";
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export function isJson(value: string): boolean {
  try {
    JSON.parse(value);
    return true;
  } catch {
    return false;
  }
}

export const schema = z.object({
  channel_id: z.string().regex(UUID, "invalid"),
  operation: z.enum(API_OPERATIONS),
  enabled: z.boolean(),
  available_models: z.array(z.string()),
  responses_continuation: z.enum(["off", "observe", "auto"]),
  request_compression: z.enum(REQUEST_COMPRESSIONS),
  test_model: z.string(),
  test_pricing_model_id: z.string().refine((value) => value === "" || UUID.test(value), "invalid"),
  auto_disable_allowed: z.boolean(),
  status_statistics_enabled: z.boolean(),
  config_template_id: z.string().refine((value) => value === "" || UUID.test(value), "invalid"),
  override_document: z.string().refine(isJson, "invalid JSON"),
  billing_multiplier: z.string().regex(/^\d+(?:\.\d+)?$/),
});
export type FormValues = z.infer<typeof schema>;

export const defaults: FormValues = {
  channel_id: "",
  operation: "responses",
  enabled: true,
  available_models: [],
  request_compression: "default",
  responses_continuation: "off",
  test_model: "",
  test_pricing_model_id: "",
  auto_disable_allowed: false,
  status_statistics_enabled: false,
  config_template_id: "",
  override_document: "{}",
  billing_multiplier: "1",
};

export function capabilityValues(loaded: ChannelCapabilityView): FormValues {
  const settings = loaded.settings;
  return {
    channel_id: loaded.channel_id,
    operation: settings.operation,
    enabled: settings.enabled,
    available_models: settings.available_models,
    request_compression: settings.request_compression,
    responses_continuation: settings.responses_continuation ?? "off",
    test_model: settings.test_model ?? "",
    test_pricing_model_id: settings.test_pricing_model_id ?? "",
    auto_disable_allowed: settings.auto_disable_allowed,
    status_statistics_enabled: loaded.status_statistics_enabled,
    config_template_id: loaded.config_template_id ?? "",
    override_document: JSON.stringify(loaded.override_document ?? {}, null, 2),
    billing_multiplier: loaded.billing_multiplier,
  };
}

export function capabilityInput(
  values: FormValues,
  keepContinuation: boolean,
): ChannelCapabilityInput {
  const settings: CapabilitySettings = {
    operation: values.operation,
    enabled: values.enabled,
    available_models: values.available_models.map((model) => model.trim()).filter(Boolean),
    request_compression: values.request_compression,
    responses_continuation: keepContinuation ? values.responses_continuation : "off",
    test_model: values.test_model.trim() || null,
    test_pricing_model_id: values.test_pricing_model_id || null,
    auto_disable_allowed: values.auto_disable_allowed,
  };
  return {
    channel_id: values.channel_id,
    settings,
    status_statistics_enabled: values.status_statistics_enabled,
    config_template_id: values.config_template_id || null,
    override_document: JSON.parse(values.override_document) as unknown,
    billing_multiplier: values.billing_multiplier,
  };
}

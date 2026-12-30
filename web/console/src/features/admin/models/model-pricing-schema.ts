import { z } from "zod";
import type {
  AdvancedBilling,
  BillingMode,
  BillingWeekday,
  ControlPlaneModel,
  ModelClientCapabilities,
  ModelInput,
  ServiceTierConfig,
  TimeBillingMultiplier,
} from "@/api/types";
import { isNonNegativeDecimal, isNonNegativeRustDecimal } from "@/lib/decimal";
import { formatDecimal } from "@/lib/formatters";
import { BILLING_MODES, normalizeBillingMode } from "@/lib/billing-mode";

const UTC_TIME_PATTERN = /^(?:[01][0-9]|2[0-3]):[0-5][0-9]$/;
const SERVICE_TIER_ID_PATTERN = /^[a-z][a-z0-9_-]{0,31}$/;
export const AUTO_TIER_ERROR =
  "Remove auto from service_tiers. It uses default access and pricing.";
const POSITIVE_INT_PATTERN = /^[1-9][0-9]*$/;
const MINUTES_PER_DAY = 24 * 60;
const MINUTES_PER_WEEK = 7 * MINUTES_PER_DAY;

export const SERVICE_TIER_PRESETS = [
  { id: "default", multiplier: "1", label: "default 1×" },
  { id: "priority", multiplier: "2", label: "priority 2×" },
  { id: "flex", multiplier: "0.5", label: "flex 0.5×" },
  { id: "ultrafast", multiplier: "3", label: "ultrafast 3×" },
  { id: "ultrafast", multiplier: "6", label: "ultrafast 6×" },
] as const;

export const ALL_WEEKDAYS = [
  "monday",
  "tuesday",
  "wednesday",
  "thursday",
  "friday",
  "saturday",
  "sunday",
] as const satisfies readonly BillingWeekday[];
export const WORKDAYS = ALL_WEEKDAYS.slice(0, 5);
export const WEEKEND = ALL_WEEKDAYS.slice(5);
export const WEEKDAY_LABELS: Record<BillingWeekday, { short: string; long: string }> = {
  monday: { short: "Mon", long: "Monday" },
  tuesday: { short: "Tue", long: "Tuesday" },
  wednesday: { short: "Wed", long: "Wednesday" },
  thursday: { short: "Thu", long: "Thursday" },
  friday: { short: "Fri", long: "Friday" },
  saturday: { short: "Sat", long: "Saturday" },
  sunday: { short: "Sun", long: "Sunday" },
};

export const PRICE_FIELDS = [
  {
    key: "input_unit_price",
    referenceKey: "reference_input_unit_price",
    label: "Input unit price",
  },
  {
    key: "cached_input_unit_price",
    referenceKey: "reference_cached_input_unit_price",
    label: "Cached input unit price",
  },
  {
    key: "cache_write_unit_price",
    referenceKey: "reference_cache_write_unit_price",
    label: "Cache write unit price",
  },
  {
    key: "output_unit_price",
    referenceKey: "reference_output_unit_price",
    label: "Output unit price",
  },
] as const;

export function isStoredPrice(value: string): boolean {
  if (!isNonNegativeDecimal(value)) return false;
  const [whole, fraction = ""] = value.split(".");
  return whole.length <= 12 && fraction.length <= 12;
}

export function formatUnitPrice(value?: string): string {
  return value && isStoredPrice(value) ? formatDecimal(value, { maximumFractionDigits: 12 }) : "—";
}

function isPositiveRustDecimal(value: string): boolean {
  if (!isNonNegativeRustDecimal(value)) return false;
  return /[1-9]/.test(value);
}

export function minuteOfDay(value: string): number {
  const [hours, minutes] = value.split(":").map(Number);
  return hours * 60 + minutes;
}

export function windowDuration(start: number, end: number): number {
  return start < end ? end - start : MINUTES_PER_DAY - start + end;
}

export function normalizeWindow(
  window: TimeBillingMultiplier,
): TimeBillingMultiplier & { weekdays: BillingWeekday[] } {
  return {
    ...window,
    weekdays: window.weekdays ?? [...ALL_WEEKDAYS],
  };
}

export type TriStateBool = "auto" | "true" | "false";

function toTriState(value: boolean | undefined): TriStateBool {
  if (value === true) return "true";
  if (value === false) return "false";
  return "auto";
}

function fromTriState(value: TriStateBool): boolean | undefined {
  if (value === "true") return true;
  if (value === "false") return false;
  return undefined;
}

export function clientCapabilitiesFormForModel(
  caps?: ModelClientCapabilities,
): ClientCapabilitiesForm {
  return {
    description: caps?.description ?? "",
    default_service_tier: caps?.default_service_tier ?? "",
    prefer_websockets: toTriState(caps?.prefer_websockets),
    context_window: caps?.context_window !== undefined ? String(caps.context_window) : "",
    effective_context_window_percent:
      caps?.effective_context_window_percent !== undefined
        ? String(caps.effective_context_window_percent)
        : "",
    default_reasoning_level: caps?.default_reasoning_level ?? "",
    shell_type: caps?.shell_type ?? "",
    apply_patch_tool_type: caps?.apply_patch_tool_type ?? "",
    web_search_tool_type: caps?.web_search_tool_type ?? "",
    input_modalities: caps?.input_modalities ? caps.input_modalities.join(", ") : "",
    use_responses_lite: toTriState(caps?.use_responses_lite),
  };
}

export function hasClientCapabilityOverrides(caps?: ModelClientCapabilities): boolean {
  return Boolean(caps && Object.keys(caps).length > 0);
}

export function copyAdvancedBilling(policy: AdvancedBilling): AdvancedBilling {
  if (!policy.service_tiers) return policy;
  return { ...policy, service_tiers: policy.service_tiers.filter((tier) => tier.id !== "auto") };
}

export function serializeServiceTiers(tiers: PricingForm["service_tiers"]): ServiceTierConfig[] {
  return tiers.map((tier) => {
    const description = tier.description.trim();
    return {
      id: tier.id.trim(),
      enabled: tier.enabled,
      multiplier: tier.multiplier.trim(),
      ...(description ? { description } : {}),
    };
  });
}

export function serializeClientCapabilities(
  form: ClientCapabilitiesForm,
  existing?: ModelClientCapabilities,
): ModelClientCapabilities | undefined {
  const result: ModelClientCapabilities = {};
  if (existing) {
    if (existing.priority !== undefined) result.priority = existing.priority;
    if (existing.supported_reasoning_levels !== undefined) {
      result.supported_reasoning_levels = existing.supported_reasoning_levels;
    }
    if (existing.supports_reasoning_summary_parameter !== undefined) {
      result.supports_reasoning_summary_parameter = existing.supports_reasoning_summary_parameter;
    }
    if (existing.default_reasoning_summary !== undefined) {
      result.default_reasoning_summary = existing.default_reasoning_summary;
    }
    if (existing.supports_reasoning_effort_updates !== undefined) {
      result.supports_reasoning_effort_updates = existing.supports_reasoning_effort_updates;
    }
    if (existing.truncation_policy !== undefined) {
      result.truncation_policy = existing.truncation_policy;
    }
    if (existing.supports_search_tool !== undefined) {
      result.supports_search_tool = existing.supports_search_tool;
    }
    if (existing.supports_parallel_tool_calls !== undefined) {
      result.supports_parallel_tool_calls = existing.supports_parallel_tool_calls;
    }
    if (existing.supports_image_detail_original !== undefined) {
      result.supports_image_detail_original = existing.supports_image_detail_original;
    }
    if (existing.support_verbosity !== undefined) {
      result.support_verbosity = existing.support_verbosity;
    }
    if (existing.default_verbosity !== undefined) {
      result.default_verbosity = existing.default_verbosity;
    }
  }

  const description = form.description.trim();
  if (description) result.description = description;

  const defaultServiceTier = form.default_service_tier.trim();
  if (defaultServiceTier) result.default_service_tier = defaultServiceTier;

  const preferWebsockets = fromTriState(form.prefer_websockets);
  if (preferWebsockets !== undefined) result.prefer_websockets = preferWebsockets;

  const contextWindow = form.context_window.trim();
  if (contextWindow) result.context_window = Number(contextWindow);

  const effectivePercent = form.effective_context_window_percent.trim();
  if (effectivePercent) result.effective_context_window_percent = Number(effectivePercent);

  const defaultReasoningLevel = form.default_reasoning_level.trim();
  if (defaultReasoningLevel) result.default_reasoning_level = defaultReasoningLevel;

  const shellType = form.shell_type.trim();
  if (shellType) result.shell_type = shellType;

  const applyPatchToolType = form.apply_patch_tool_type.trim();
  if (applyPatchToolType) result.apply_patch_tool_type = applyPatchToolType;

  const webSearchToolType = form.web_search_tool_type.trim();
  if (webSearchToolType) result.web_search_tool_type = webSearchToolType;

  const modalities = form.input_modalities
    .split(",")
    .map((item) => item.trim())
    .filter(Boolean);
  if (modalities.length > 0) result.input_modalities = modalities;

  const useResponsesLite = fromTriState(form.use_responses_lite);
  if (useResponsesLite !== undefined) result.use_responses_lite = useResponsesLite;

  return Object.keys(result).length > 0 ? result : undefined;
}

export function basePricesForModel(
  model?: ControlPlaneModel,
  mode: BillingMode = normalizeBillingMode(model?.billing_mode),
) {
  const savedFlatPrice =
    mode === "token" || mode === model?.billing_mode ? model?.flat_unit_price : undefined;
  return {
    billing_mode: mode,
    flat_unit_price: savedFlatPrice ?? (mode === "token" ? "0" : ""),
    price_unit_tokens: model?.price_unit_tokens ?? 1_000_000,
    input_unit_price: model?.input_unit_price ?? "0",
    cached_input_unit_price: model?.cached_input_unit_price ?? "0",
    cache_write_unit_price: model?.cache_write_unit_price ?? "0",
    output_unit_price: model?.output_unit_price ?? "0",
  };
}

export type BaseRates = Pick<ModelInput, keyof ReturnType<typeof basePricesForModel>>;

export function pricingFormForModel(model: ControlPlaneModel): PricingForm {
  return {
    ...basePricesForModel(model),
    price_effective_at: toLocalInput(model.price_effective_at),
    time_multipliers: (model.advanced_billing.time_multipliers ?? []).map(normalizeWindow),
    service_tiers: (model.advanced_billing.service_tiers ?? []).map((tier) => ({
      id: tier.id,
      enabled: tier.enabled ?? true,
      multiplier: tier.multiplier,
      description: tier.description ?? "",
    })),
    client_capabilities: clientCapabilitiesFormForModel(model.advanced_billing.client_capabilities),
  };
}

export function calculatorFormForModel(model: ControlPlaneModel): CalculatorForm {
  return {
    reference_input_unit_price: model.input_unit_price,
    reference_cached_input_unit_price: model.cached_input_unit_price,
    reference_cache_write_unit_price: model.cache_write_unit_price,
    reference_output_unit_price: model.output_unit_price,
    calculator_multiplier: "1",
  };
}

export function sameWeekdays(
  value: readonly BillingWeekday[],
  expected: readonly BillingWeekday[],
): boolean {
  return value.length === expected.length && expected.every((weekday) => value.includes(weekday));
}

const decimalMessage = "Enter a non-negative decimal with at most 12 decimal places.";
const decimalSchema = z.string().refine(isStoredPrice, decimalMessage);
const multiplierSchema = z
  .string()
  .refine(
    isNonNegativeRustDecimal,
    "Enter a non-negative multiplier within the supported decimal range.",
  );
const positiveMultiplierSchema = z
  .string()
  .refine(isPositiveRustDecimal, "Enter a multiplier greater than 0.");

const serviceTierSchema = z.object({
  id: z
    .string()
    .regex(
      SERVICE_TIER_ID_PATTERN,
      "Use lowercase letters, digits, underscores, or hyphens starting with a letter.",
    )
    .refine((id) => id !== "auto", AUTO_TIER_ERROR),
  enabled: z.boolean(),
  multiplier: positiveMultiplierSchema,
  description: z.string().max(256, "Description must be at most 256 characters."),
});

const triStateSchema = z.enum(["auto", "true", "false"]);

const clientCapabilitiesSchema = z.object({
  description: z.string().max(1024, "Description must be at most 1024 characters."),
  default_service_tier: z
    .string()
    .refine(
      (value) => value.trim() === "" || SERVICE_TIER_ID_PATTERN.test(value.trim()),
      "Use lowercase letters, digits, underscores, or hyphens starting with a letter.",
    ),
  prefer_websockets: triStateSchema,
  context_window: z
    .string()
    .refine(
      (value) => value.trim() === "" || POSITIVE_INT_PATTERN.test(value.trim()),
      "Enter a positive integer.",
    ),
  effective_context_window_percent: z.string().refine((value) => {
    const trimmed = value.trim();
    if (trimmed === "") return true;
    if (!POSITIVE_INT_PATTERN.test(trimmed)) return false;
    const numeric = Number(trimmed);
    return numeric >= 1 && numeric <= 100;
  }, "Enter an integer from 1 to 100."),
  default_reasoning_level: z.string().max(64, "Value is too long."),
  shell_type: z.string().max(64, "Value is too long."),
  apply_patch_tool_type: z.string().max(64, "Value is too long."),
  web_search_tool_type: z.string().max(64, "Value is too long."),
  input_modalities: z.string().max(512, "Value is too long."),
  use_responses_lite: triStateSchema,
});

export type ClientCapabilitiesForm = z.infer<typeof clientCapabilitiesSchema>;

const timeWindowSchema = z.object({
  label: z
    .string()
    .min(1, "Window label is required.")
    .max(80, "Window label is too long.")
    .refine((value) => value.trim() === value, "Window label cannot start or end with spaces."),
  weekdays: z
    .array(z.enum(ALL_WEEKDAYS))
    .min(1, "Select at least one UTC weekday.")
    .max(7)
    .refine(
      (weekdays) => new Set(weekdays).size === weekdays.length,
      "UTC weekdays cannot repeat.",
    ),
  start_time: z.string().regex(UTC_TIME_PATTERN, "Enter a UTC time in HH:MM format."),
  end_time: z.string().regex(UTC_TIME_PATTERN, "Enter a UTC time in HH:MM format."),
  multiplier: multiplierSchema,
});

export const basePriceSchema = z.object({
  billing_mode: z.enum(BILLING_MODES),
  flat_unit_price: decimalSchema,
  price_unit_tokens: z
    .number({ error: "Price unit tokens must be a positive integer." })
    .int("Price unit tokens must be a positive integer.")
    .positive("Price unit tokens must be a positive integer."),
  input_unit_price: decimalSchema,
  cached_input_unit_price: decimalSchema,
  cache_write_unit_price: decimalSchema,
  output_unit_price: decimalSchema,
});

export const schema = basePriceSchema
  .extend({
    price_effective_at: z.string().min(1, "Price effective time is required."),
    time_multipliers: z
      .array(timeWindowSchema)
      .max(32, "A model can have at most 32 UTC price windows."),
    service_tiers: z.array(serviceTierSchema).max(32, "A model can have at most 32 service tiers."),
    client_capabilities: clientCapabilitiesSchema,
  })
  .superRefine((value, context) => {
    const tierIds = new Set<string>();
    value.service_tiers.forEach((tier, index) => {
      if (tierIds.has(tier.id)) {
        context.addIssue({
          code: "custom",
          path: ["service_tiers", index, "id"],
          message: "Service tier IDs must be unique.",
        });
      }
      tierIds.add(tier.id);
    });

    const labels = new Set<string>();
    const coveredBy = new Array<number | undefined>(MINUTES_PER_WEEK);
    value.time_multipliers.forEach((window, index) => {
      if (labels.has(window.label)) {
        context.addIssue({
          code: "custom",
          path: ["time_multipliers", index, "label"],
          message: "Window labels must be unique.",
        });
      }
      labels.add(window.label);
      if (
        !UTC_TIME_PATTERN.test(window.start_time) ||
        !UTC_TIME_PATTERN.test(window.end_time) ||
        window.weekdays.length === 0
      ) {
        return;
      }
      const start = minuteOfDay(window.start_time);
      const end = minuteOfDay(window.end_time);
      if (start === end) {
        context.addIssue({
          code: "custom",
          path: ["time_multipliers", index, "end_time"],
          message: "Start and end times must differ.",
        });
        return;
      }
      const duration = windowDuration(start, end);
      for (const weekday of new Set(window.weekdays)) {
        const startOfWindow = ALL_WEEKDAYS.indexOf(weekday) * MINUTES_PER_DAY + start;
        for (let offset = 0; offset < duration; offset += 1) {
          const weekMinute = (startOfWindow + offset) % MINUTES_PER_WEEK;
          if (coveredBy[weekMinute] !== undefined) {
            context.addIssue({
              code: "custom",
              path: ["time_multipliers", index, "start_time"],
              message: "UTC price windows cannot overlap on the selected weekdays.",
            });
            return;
          }
          coveredBy[weekMinute] = index;
        }
      }
    });
  });

export type PricingForm = z.infer<typeof schema>;

export const calculatorSchema = z.object({
  reference_input_unit_price: decimalSchema,
  reference_cached_input_unit_price: decimalSchema,
  reference_cache_write_unit_price: decimalSchema,
  reference_output_unit_price: decimalSchema,
  calculator_multiplier: multiplierSchema,
});

export type CalculatorForm = z.infer<typeof calculatorSchema>;

export const emptyClientCapabilities: ClientCapabilitiesForm = {
  description: "",
  default_service_tier: "",
  prefer_websockets: "auto",
  context_window: "",
  effective_context_window_percent: "",
  default_reasoning_level: "",
  shell_type: "",
  apply_patch_tool_type: "",
  web_search_tool_type: "",
  input_modalities: "",
  use_responses_lite: "auto",
};

export const empty: PricingForm = {
  ...basePricesForModel(),
  price_effective_at: "",
  time_multipliers: [],
  service_tiers: [],
  client_capabilities: emptyClientCapabilities,
};

export const emptyCalculator: CalculatorForm = {
  reference_input_unit_price: "0",
  reference_cached_input_unit_price: "0",
  reference_cache_write_unit_price: "0",
  reference_output_unit_price: "0",
  calculator_multiplier: "1",
};

export function toLocalInput(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  const pad = (value: number) => String(value).padStart(2, "0");
  const milliseconds = String(date.getMilliseconds()).padStart(3, "0");
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(
    date.getHours(),
  )}:${pad(date.getMinutes())}:${pad(date.getSeconds())}.${milliseconds}`;
}

export function fromLocalInput(value: string): string {
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? value : date.toISOString();
}

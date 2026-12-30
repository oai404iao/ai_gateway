/** Formatting helpers for Console display values. Decimals arrive as strings. */

import { currentLocale, translate, type ConsoleLocale } from "@/app/i18n";

export type DecimalInput = string | number | null | undefined;

/** Decimal text for exact quantities and inputs, without grouping or rounding. */
export function formatExactDecimal(value: string | null | undefined, missing = "—"): string {
  if (value == null) return missing;
  const text = /^-?\d+\.\d+$/.test(value) ? value.replace(/\.?0+$/, "") : value;
  return text === "-0" ? "0" : text;
}

function parseFiniteInput(
  value: DecimalInput,
): { raw: number | Intl.StringNumericLiteral; numeric: number; isString: boolean } | null {
  if (value == null) return null;
  if (typeof value === "string") {
    const trimmed = value.trim();
    if (!trimmed) return null;
    const numeric = Number(trimmed);
    if (!Number.isFinite(numeric)) return null;
    return {
      raw: trimmed as Intl.StringNumericLiteral,
      numeric,
      isString: true,
    };
  }
  if (!Number.isFinite(value)) return null;
  return { raw: value, numeric: value, isString: false };
}

/**
 * Formats a decimal string or number with locale grouping, stripping trailing
 * zeros and preserving ledger precision for non-scientific decimal strings.
 */
export function formatDecimal(
  value: DecimalInput,
  options: { maximumFractionDigits?: number; locale?: ConsoleLocale } = {},
): string {
  const parsed = parseFiniteInput(value);
  if (!parsed) return "—";
  if (parsed.numeric === 0) return "0";

  const maximumFractionDigits = options.maximumFractionDigits ?? 4;
  const locale = options.locale ?? currentLocale();
  const format = new Intl.NumberFormat(locale, { maximumFractionDigits });

  if (maximumFractionDigits > 0) {
    const threshold = 10 ** -maximumFractionDigits;
    // A ledger decimal just below the threshold may already round up to it as a JS number.
    const belowMinimum =
      parsed.isString && !/[eE]/.test(String(parsed.raw))
        ? new RegExp(`^[+-]?0*\\.0{${maximumFractionDigits}}`).test(String(parsed.raw))
        : Math.abs(parsed.numeric) < threshold;
    if (belowMinimum) {
      return `${parsed.numeric < 0 ? ">" : "<"}${format.format(
        parsed.numeric < 0 ? -threshold : threshold,
      )}`;
    }
  }

  return format.format(parsed.raw);
}

/** Use without a suffix when the heading already identifies the currency. */
export function formatUsdAmount(value: DecimalInput, locale?: ConsoleLocale): string {
  return formatDecimal(value, { maximumFractionDigits: 5, locale });
}

export function formatUsd(value: DecimalInput, locale?: ConsoleLocale): string {
  const amount = formatUsdAmount(value, locale);
  return amount === "—" ? amount : `${amount} USD`;
}

export function formatEstimatedQuotaTotal(
  spendAmount: string | null | undefined,
  usedPercent: number | null | undefined,
  locale?: ConsoleLocale,
): string {
  if (
    typeof spendAmount !== "string" ||
    spendAmount.trim() === "" ||
    typeof usedPercent !== "number" ||
    !Number.isFinite(usedPercent) ||
    usedPercent <= 0 ||
    usedPercent > 100
  ) {
    return "—";
  }
  const spend = Number(spendAmount);
  if (!Number.isFinite(spend) || spend < 0) return "—";
  const estimatedTotal = (spend * 100) / usedPercent;
  return Number.isFinite(estimatedTotal) && estimatedTotal >= 0
    ? formatUsd(String(estimatedTotal), locale)
    : "—";
}

export function formatMultiplier(value: DecimalInput, locale?: ConsoleLocale): string {
  return formatDecimal(value, { maximumFractionDigits: 4, locale });
}

export function formatInteger(
  value: number | null | undefined,
  locale: ConsoleLocale = currentLocale(),
): string {
  if (value == null || !Number.isFinite(value)) return "—";
  return new Intl.NumberFormat(locale, { maximumFractionDigits: 0 }).format(value);
}

export function formatNumber(
  value: DecimalInput,
  options: { maximumFractionDigits?: number; locale?: ConsoleLocale } = {},
): string {
  const parsed = parseFiniteInput(value);
  if (!parsed) return "—";
  if (parsed.numeric === 0) return "0";
  return new Intl.NumberFormat(options.locale ?? currentLocale(), {
    maximumFractionDigits: options.maximumFractionDigits ?? 2,
  }).format(parsed.raw);
}

export function formatCompactNumber(
  value: number | null | undefined,
  options: {
    maximumFractionDigits?: number;
    maximumSignificantDigits?: number;
    locale?: ConsoleLocale;
  } = {},
): string {
  if (value == null || !Number.isFinite(value)) return "—";
  return new Intl.NumberFormat(options.locale ?? currentLocale(), {
    notation: "compact",
    maximumFractionDigits: options.maximumFractionDigits ?? 2,
    ...(options.maximumSignificantDigits !== undefined
      ? { maximumSignificantDigits: options.maximumSignificantDigits }
      : {}),
  }).format(value);
}

export function formatPercentRatio(
  value: number | null | undefined,
  options: {
    maximumFractionDigits?: number;
    signDisplay?: "auto" | "exceptZero";
    locale?: ConsoleLocale;
  } = {},
): string {
  if (value == null || !Number.isFinite(value)) return "—";
  const maximumFractionDigits = options.maximumFractionDigits ?? 1;
  const locale = options.locale ?? currentLocale();
  const format = new Intl.NumberFormat(locale, {
    style: "percent",
    maximumFractionDigits,
    ...(options.signDisplay ? { signDisplay: options.signDisplay } : {}),
  });
  if (value === 0) return format.format(0);
  const threshold = 10 ** -(maximumFractionDigits + 2);
  if (Math.abs(value) < threshold) {
    const boundary = new Intl.NumberFormat(locale, {
      style: "percent",
      maximumFractionDigits,
    }).format(value < 0 ? -threshold : threshold);
    return `${value < 0 ? ">" : "<"}${boundary}`;
  }
  return format.format(value);
}

export function formatPercentValue(
  value: number | null | undefined,
  options: { maximumFractionDigits?: number; locale?: ConsoleLocale } = {},
): string {
  if (value == null || !Number.isFinite(value)) return "—";
  return formatPercentRatio(value / 100, options);
}

export function formatExactTokens(
  value: number | null | undefined,
  locale: ConsoleLocale = currentLocale(),
): string {
  return formatInteger(value, locale);
}

const tokenUnits = ["", "K", "M", "B"] as const;

export function formatTokens(
  value: number | null | undefined,
  locale: ConsoleLocale = currentLocale(),
): string {
  if (value == null || !Number.isFinite(value)) return "—";
  let scaled = value;
  let unit = 0;
  // Promote before formatting a value that would round to 1,000 in this unit.
  while (unit < tokenUnits.length - 1 && Math.abs(scaled) >= 999.995) {
    scaled /= 1_000;
    unit++;
  }
  return (
    new Intl.NumberFormat(locale, { maximumFractionDigits: 2 }).format(scaled) + tokenUnits[unit]
  );
}

export function formatTps(value: DecimalInput, locale: ConsoleLocale = currentLocale()): string {
  const parsed = parseFiniteInput(value);
  if (!parsed) return "—";
  return `${formatTokens(parsed.numeric, locale)} tok/s`;
}

export function formatBytes(
  value: number | null | undefined,
  locale: ConsoleLocale = currentLocale(),
): string {
  if (value == null || !Number.isFinite(value)) return "—";
  const units = ["B", "KiB", "MiB", "GiB", "TiB"] as const;
  let amount = Math.max(0, value);
  let unit = 0;
  while (amount >= 1_024 && unit < units.length - 1) {
    amount /= 1_024;
    unit += 1;
  }
  const formatted = new Intl.NumberFormat(locale, {
    maximumFractionDigits: amount >= 100 || unit === 0 ? 0 : 1,
  }).format(amount);
  return `${formatted} ${units[unit]}`;
}

export function formatDurationMs(
  value: number | null | undefined,
  locale: ConsoleLocale = currentLocale(),
): string {
  if (value == null || !Number.isFinite(value)) return "—";
  if (value < 1000) {
    return `${new Intl.NumberFormat(locale, { maximumFractionDigits: 2 }).format(value)} ms`;
  }
  return `${new Intl.NumberFormat(locale, { maximumFractionDigits: 2 }).format(value / 1000)} s`;
}

export function formatAgeSeconds(
  seconds: number | null | undefined,
  locale: ConsoleLocale = currentLocale(),
): string {
  if (seconds == null || !Number.isFinite(seconds)) return "—";
  const whole = Math.max(0, Math.floor(seconds));
  if (whole < 60) return `${formatInteger(whole, locale)}s`;
  if (whole < 3_600) {
    return `${formatInteger(Math.floor(whole / 60), locale)}m ${formatInteger(whole % 60, locale)}s`;
  }
  if (whole < 86_400) {
    return `${formatInteger(Math.floor(whole / 3_600), locale)}h ${formatInteger(
      Math.floor((whole % 3_600) / 60),
      locale,
    )}m`;
  }
  return `${formatInteger(Math.floor(whole / 86_400), locale)}d ${formatInteger(
    Math.floor((whole % 86_400) / 3_600),
    locale,
  )}h`;
}

export function formatBoolean(value: boolean | null | undefined): string {
  if (value === null || value === undefined) return "—";
  return value ? translate("Yes") : translate("No");
}

export function formatList(values: string[] | null | undefined, fallback = "—"): string {
  if (!values || values.length === 0) return fallback;
  return values.join(", ");
}

export function truncate(value: string, max = 48): string {
  if (value.length <= max) return value;
  return `${value.slice(0, max - 1)}…`;
}

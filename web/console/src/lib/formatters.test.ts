import { afterEach, describe, expect, it } from "vitest";
import { setCurrentLocale } from "@/app/i18n";
import {
  formatAgeSeconds,
  formatBoolean,
  formatBytes,
  formatCompactNumber,
  formatDecimal,
  formatDurationMs,
  formatExactDecimal,
  formatExactTokens,
  formatInteger,
  formatList,
  formatMultiplier,
  formatNumber,
  formatPercentRatio,
  formatPercentValue,
  formatTokens,
  formatTps,
  formatUsd,
  formatUsdAmount,
  truncate,
} from "@/lib/formatters";

afterEach(() => {
  setCurrentLocale("en-US");
});

describe("formatters", () => {
  it("removes only fractional padding from exact decimal text", () => {
    expect(formatExactDecimal("1000.000000")).toBe("1000");
    expect(formatExactDecimal("1000")).toBe("1000");
    expect(formatExactDecimal("-0.000")).toBe("0");
    expect(formatExactDecimal("-120.0300400")).toBe("-120.03004");
    expect(formatExactDecimal("9007199254740993.0000000100")).toBe("9007199254740993.00000001");
    expect(formatExactDecimal("0.0000000000000000000000000001")).toBe(
      "0.0000000000000000000000000001",
    );
    expect(formatExactDecimal("1e-10")).toBe("1e-10");
    expect(formatExactDecimal("1.")).toBe("1.");
    expect(formatExactDecimal("")).toBe("");
    expect(formatExactDecimal(undefined)).toBe("—");
    expect(formatExactDecimal(null, "Unknown")).toBe("Unknown");
  });

  it("formats USD amounts and balances without trailing zeros", () => {
    expect(formatUsd("24.50000")).toBe("24.5 USD");
    expect(formatUsd("1.50000")).toBe("1.5 USD");
    expect(formatUsd(" 100.00 ")).toBe("100 USD");
    expect(formatUsd("0")).toBe("0 USD");
    expect(formatUsd("-0.00000")).toBe("0 USD");
    expect(formatUsd("19.999995")).toBe("20 USD");
    expect(formatUsd("0.00001")).toBe("0.00001 USD");
    expect(formatUsd("0.000009")).toBe("<0.00001 USD");
    expect(formatUsd("0.0000099999999999999999999999")).toBe("<0.00001 USD");
    expect(formatUsd("-0.000001")).toBe(">-0.00001 USD");
    expect(formatUsd("-12.34000")).toBe("-12.34 USD");
    expect(formatUsd("9007199254740993.123455")).toBe("9,007,199,254,740,993.12346 USD");
    expect(formatUsdAmount("1234.50000")).toBe("1,234.5");
    expect(formatUsd(null)).toBe("—");
    expect(formatUsd(undefined)).toBe("—");
    expect(formatUsd("")).toBe("—");
    expect(formatUsd("   ")).toBe("—");
    expect(formatUsd("not-a-decimal")).toBe("—");
    expect(formatUsd(Number.NaN)).toBe("—");
    expect(formatUsd(Number.POSITIVE_INFINITY)).toBe("—");
  });

  it("formats decimals and multipliers without trailing zeros", () => {
    expect(formatDecimal("1.5000")).toBe("1.5");
    expect(formatDecimal("2.00")).toBe("2");
    expect(formatDecimal("0.000000")).toBe("0");
    expect(formatDecimal("-0")).toBe("0");
    expect(formatDecimal("-0.0000")).toBe("0");
    expect(formatDecimal("1e-6")).toBe("<0.0001");
    expect(formatDecimal("0.00005")).toBe("<0.0001");
    expect(formatDecimal("-0.00001")).toBe(">-0.0001");
    expect(formatMultiplier("1.2500")).toBe("1.25");
    expect(formatMultiplier("1")).toBe("1");
    expect(formatMultiplier("")).toBe("—");
    expect(formatMultiplier(null)).toBe("—");
  });

  it("formats durations and ages", () => {
    expect(formatDurationMs(0)).toBe("0 ms");
    expect(formatDurationMs(42)).toBe("42 ms");
    expect(formatDurationMs(1500)).toBe("1.5 s");
    expect(formatDurationMs(null)).toBe("—");
    expect(formatDurationMs(Number.NaN)).toBe("—");
    expect(formatAgeSeconds(45)).toBe("45s");
    expect(formatAgeSeconds(125)).toBe("2m 5s");
    expect(formatAgeSeconds(3_660)).toBe("1h 1m");
    expect(formatAgeSeconds(90_000)).toBe("1d 1h");
    expect(formatAgeSeconds(null)).toBe("—");
  });

  it("formats byte counts", () => {
    expect(formatBytes(0)).toBe("0 B");
    expect(formatBytes(2_097_152)).toBe("2 MiB");
    expect(formatBytes(null)).toBe("—");
    expect(formatBytes(Number.POSITIVE_INFINITY)).toBe("—");
  });

  it("formats tokens, counts, rates, and TPS", () => {
    expect(formatExactTokens(1234)).toBe("1,234");
    expect(formatTokens(null)).toBe("—");
    expect(formatTokens(0)).toBe("0");
    expect(formatTokens(999)).toBe("999");
    expect(formatTokens(1_000)).toBe("1K");
    expect(formatTokens(1_250)).toBe("1.25K");
    expect(formatTokens(999_994)).toBe("999.99K");
    expect(formatTokens(999_995)).toBe("1M");
    expect(formatTokens(12_500_000)).toBe("12.5M");
    expect(formatTokens(999_995_000)).toBe("1B");
    expect(formatTokens(2_000_000_000)).toBe("2B");
    expect(formatTps("4.4444")).toBe("4.44 tok/s");
    expect(formatTps("1500.00")).toBe("1.5K tok/s");
    expect(formatTps("0")).toBe("0 tok/s");
    expect(formatTps("")).toBe("—");
    expect(formatTps(null)).toBe("—");
    expect(formatInteger(12_345)).toBe("12,345");
    expect(formatInteger(null)).toBe("—");
    expect(formatNumber("1.500")).toBe("1.5");
    expect(formatNumber(0)).toBe("0");
    expect(formatNumber(Number.NaN)).toBe("—");
    expect(formatCompactNumber(12_500, { locale: "en-US" })).toBe("12.5K");
    expect(formatCompactNumber(12_500, { locale: "zh-CN" })).toBe("1.25万");
  });

  it("formats percentages and respects locale switches", () => {
    expect(formatPercentRatio(0.975)).toBe("97.5%");
    expect(formatPercentRatio(1)).toBe("100%");
    expect(formatPercentRatio(0)).toBe("0%");
    expect(formatPercentRatio(0.0004)).toBe("<0.1%");
    expect(formatPercentRatio(-0.0004)).toBe(">-0.1%");
    expect(formatPercentRatio(-0.125, { signDisplay: "exceptZero" })).toBe("-12.5%");
    expect(formatPercentRatio(0.125, { signDisplay: "exceptZero" })).toBe("+12.5%");
    expect(formatPercentRatio(null)).toBe("—");
    expect(formatPercentValue(42)).toBe("42%");
    expect(formatPercentValue(42.5)).toBe("42.5%");
    expect(formatPercentValue(0.04)).toBe("<0.1%");
    expect(formatPercentValue(null)).toBe("—");

    setCurrentLocale("zh-CN");
    expect(formatCompactNumber(12_500)).toBe("1.25万");
    expect(formatUsd("12.50000")).toBe("12.5 USD");
  });

  it("formats booleans, lists, and truncates", () => {
    expect(formatBoolean(true)).toBe("Yes");
    expect(formatBoolean(false)).toBe("No");
    expect(formatList(["a", "b"])).toBe("a, b");
    expect(formatList([], "none")).toBe("none");
    expect(truncate("abcdefghij", 5)).toBe("abcd…");
  });
});

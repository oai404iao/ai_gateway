import { describe, expect, it } from "vitest";
import {
  decimalPercentShare,
  isNonNegativeDecimal,
  isNonNegativeMultiplier,
  multiplyDecimal,
} from "@/lib/decimal";

describe("decimal helpers", () => {
  it("rounds decimal shares at exact tenths of a percent without rounding tiny or zero values together", () => {
    expect(decimalPercentShare("9.95", "100")?.roundedRatio).toBe(0.1);
    expect(decimalPercentShare("9.94999", "100")?.roundedRatio).toBe(0.099);
    expect(decimalPercentShare("0.099999", "100")?.belowTenth).toBe(true);
    expect(decimalPercentShare("0.1", "100")?.belowTenth).toBe(false);
    expect(decimalPercentShare("0", "100")?.belowTenth).toBe(false);
    expect(decimalPercentShare("0", "0.000")).toBeNull();
  });
  it("multiplies exact price strings without floating-point artifacts", () => {
    expect(multiplyDecimal("0.15", "0.5")).toBe("0.075");
    expect(multiplyDecimal("0.1", "0.2")).toBe("0.02");
    expect(multiplyDecimal("123456789.123456789", "2")).toBe("246913578.246913578");
    expect(multiplyDecimal("1.2300", "1")).toBe("1.23");
    expect(multiplyDecimal("0", "999")).toBe("0");
  });

  it("rounds half-up to twelve fractional digits by default", () => {
    expect(multiplyDecimal("0.0000000000005", "1")).toBe("0.000000000001");
    expect(multiplyDecimal("0.0000000000004", "1")).toBe("0");
    expect(multiplyDecimal("1.2345", "1", 3)).toBe("1.235");
  });

  it("rejects malformed or negative inputs", () => {
    expect(isNonNegativeDecimal("1.25")).toBe(true);
    expect(isNonNegativeDecimal("-1")).toBe(false);
    expect(isNonNegativeDecimal(".5")).toBe(false);
    expect(isNonNegativeDecimal("01")).toBe(false);
    expect(() => multiplyDecimal("NaN", "2")).toThrow();
  });

  it("recognizes the 96-bit coefficient and 28-place scale limits for multipliers", () => {
    expect(isNonNegativeMultiplier("79228162514264337593543950335")).toBe(true);
    expect(isNonNegativeMultiplier("79228162514264337593543950336")).toBe(false);
    expect(isNonNegativeMultiplier("0.1234567890123456789012345678")).toBe(true);
    expect(isNonNegativeMultiplier("0.12345678901234567890123456789")).toBe(false);
  });
});

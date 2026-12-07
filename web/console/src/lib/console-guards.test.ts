/// <reference types="node" />
import fs from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";

const CONSOLE_ROOT = path.resolve(import.meta.dirname, "../..");
const SRC_ROOT = path.join(CONSOLE_ROOT, "src");

function collectSourceFiles(root: string): string[] {
  return fs
    .readdirSync(root, { recursive: true, withFileTypes: true })
    .filter(
      (entry) =>
        entry.isFile() &&
        /\.(ts|tsx|css)$/.test(entry.name) &&
        !/\.test\.(ts|tsx)$/.test(entry.name) &&
        !entry.name.endsWith(".d.ts"),
    )
    .map((entry) => path.join(entry.parentPath, entry.name))
    .sort();
}

function rel(filePath: string): string {
  return path.relative(SRC_ROOT, filePath).split(path.sep).join("/");
}

describe("Console architecture guards", () => {
  it("routes numeric and locale formatting through lib/formatters.ts and lib/dates.ts", () => {
    const allowed = new Set(["lib/formatters.ts", "lib/dates.ts"]);
    const forbidden = /\.(?:toFixed|toLocaleString)\s*\(|new\s+Intl\.NumberFormat\s*\(/;
    const violations: string[] = [];

    for (const filePath of collectSourceFiles(SRC_ROOT)) {
      const relative = rel(filePath);
      if (allowed.has(relative) || !/\.(ts|tsx)$/.test(relative)) continue;
      const lines = fs.readFileSync(filePath, "utf8").split("\n");
      lines.forEach((line, idx) => {
        if (forbidden.test(line)) {
          violations.push(`${relative}:${idx + 1}: ${line.trim()}`);
        }
      });
    }

    expect(violations).toEqual([]);
  });

  it("uses Base UI render props instead of Radix asChild", () => {
    const violations: string[] = [];
    for (const filePath of collectSourceFiles(SRC_ROOT)) {
      const relative = rel(filePath);
      if (!relative.endsWith(".tsx")) continue;
      const lines = fs.readFileSync(filePath, "utf8").split("\n");
      lines.forEach((line, idx) => {
        if (/\basChild\b/.test(line)) {
          violations.push(`${relative}:${idx + 1}: ${line.trim()}`);
        }
      });
    }
    expect(violations).toEqual([]);
  });

  it("does not reintroduce tw-animate-css", () => {
    const pkg = fs.readFileSync(path.join(CONSOLE_ROOT, "package.json"), "utf8");
    expect(pkg).not.toContain("tw-animate-css");

    const violations: string[] = [];
    for (const filePath of collectSourceFiles(SRC_ROOT)) {
      if (fs.readFileSync(filePath, "utf8").includes("tw-animate-css")) {
        violations.push(rel(filePath));
      }
    }
    expect(violations).toEqual([]);
  });

  it("restricts browser storage to non-sensitive UI preference modules (no auth tokens)", () => {
    const allowed = new Set([
      "app/i18n.ts",
      "app/i18n-provider.tsx",
      "app/theme.tsx",
      "app/layouts/console-layout.tsx",
    ]);
    const storagePattern = /\b(?:localStorage|sessionStorage)\b/;
    const violations: string[] = [];

    for (const filePath of collectSourceFiles(SRC_ROOT)) {
      const relative = rel(filePath);
      if (allowed.has(relative) || !/\.(ts|tsx)$/.test(relative)) continue;
      const lines = fs.readFileSync(filePath, "utf8").split("\n");
      lines.forEach((line, idx) => {
        if (storagePattern.test(line)) {
          violations.push(`${relative}:${idx + 1}: ${line.trim()}`);
        }
      });
    }
    expect(violations).toEqual([]);
  });
});

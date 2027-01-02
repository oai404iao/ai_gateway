/// <reference types="node" />
import fs from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";

const SRC_ROOT = path.resolve(import.meta.dirname, "..");

function collectSourceFiles(root: string): string[] {
  return fs
    .readdirSync(root, { recursive: true, withFileTypes: true })
    .filter(
      (entry) =>
        entry.isFile() &&
        /\.(ts|tsx)$/.test(entry.name) &&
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
      if (allowed.has(relative)) continue;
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

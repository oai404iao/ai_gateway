import path from "node:path";
import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";

const logicTests = [
  "src/api/errors.test.ts",
  "src/app/i18n.test.ts",
  "src/features/admin/model-setup/model-setup-navigation.test.ts",
  "src/features/admin/providers/oauth/import.test.ts",
  "src/features/request-logs/request-logs-view.routing-labels.test.ts",
  "src/features/sessions/session-display.test.ts",
  "src/features/statistics/gateway-overview-page.usage-window.test.ts",
  "src/lib/{console-guards,dates,decimal,formatters,page-navigation,permissions}.test.ts",
  "src/lib/route-prefetch.test.tsx",
];

const componentTests = [
  "src/app/preference-stores.test.tsx",
  "src/components/shared/{context-drawer,routing-target-fields}.test.tsx",
  "src/components/ui/select.test.tsx",
  "src/features/admin/transforms/transform-document-editor.test.tsx",
  "src/hooks/{use-configuration-draft,use-mobile}.test.tsx",
  "src/lib/loading-delay.test.tsx",
];

export default defineConfig({
  plugins: [react()],
  resolve: {
    alias: {
      "@": path.resolve(__dirname, "./src"),
    },
  },
  test: {
    globals: true,
    css: false,
    projects: [
      { extends: true, test: { name: "logic", environment: "node", include: logicTests } },
      {
        extends: true,
        test: {
          name: "component",
          environment: "jsdom",
          setupFiles: ["./src/test/setup.ts"],
          include: componentTests,
        },
      },
      {
        extends: true,
        test: {
          name: "integration",
          environment: "jsdom",
          setupFiles: ["./src/test/setup.ts", "./src/test/msw.ts"],
          include: ["src/**/*.{test,spec}.{ts,tsx}"],
          exclude: ["e2e", "node_modules", "dist", ...logicTests, ...componentTests],
        },
      },
    ],
  },
});

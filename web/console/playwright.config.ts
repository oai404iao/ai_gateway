import { defineConfig, devices } from "@playwright/test";

const viteConfig = "--config vite.e2e.config.ts";

export default defineConfig({
  testDir: "./e2e",
  fullyParallel: true,
  forbidOnly: !!process.env.CI,
  retries: process.env.CI ? 1 : 0,
  workers: process.env.CI ? 4 : undefined,
  reporter: process.env.CI ? "line" : "list",
  use: {
    baseURL: "http://127.0.0.1:5174",
    trace: "on-first-retry",
    // The SPA is an English-first admin UI; pin a deterministic locale.
    locale: "en-US",
  },
  projects: [
    {
      name: "chromium",
      use: { ...devices["Desktop Chrome"] },
    },
  ],
  webServer: {
    command: process.env.CI
      ? `pnpm exec vite build ${viteConfig} --mode development && pnpm exec vite preview ${viteConfig}`
      : `pnpm exec vite ${viteConfig}`,
    env: { NODE_ENV: "development" },
    url: "http://127.0.0.1:5174",
    reuseExistingServer: !process.env.CI,
    timeout: 60_000,
  },
});

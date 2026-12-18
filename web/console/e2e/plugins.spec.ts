import { expect, test, type Page } from "@playwright/test";
import { mockConsoleApi } from "./mock-api";
import { BUILT_IN_PLUGIN, PLUGIN, PLUGIN_SETTINGS } from "../src/test/fixtures";
import type { PluginSettingsInput } from "../src/api/types";

const password = "correct-horse-battery-staple";

async function setup(page: Page) {
  await mockConsoleApi(page);
  const plugin = structuredClone(PLUGIN);
  const settings = structuredClone(PLUGIN_SETTINGS);
  const issuedTokens: string[] = [];
  let unusedToken: string | undefined;
  await page.route(
    (url) => /^\/console\/v1\/plugins(?:\/|$)/.test(url.pathname),
    async (route) => {
      const request = route.request();
      const path = new URL(request.url()).pathname;
      const target = `${request.method()} ${path.replace(/^\/console\/v1\/plugins/, "")}`;
      const etag = `"settings-${settings.revision}-${settings.schema_version}-${plugin.artifact_digest}"`;
      switch (target) {
        case "POST /reauth":
          if (request.postDataJSON()?.password !== password) {
            return route.fulfill({ status: 403, json: { error: "forbidden" } });
          }
          unusedToken = `settings-token-${issuedTokens.length + 1}`;
          issuedTokens.push(unusedToken);
          return route.fulfill({
            json: { token: unusedToken, expires_at: "2099-01-01T00:00:00Z" },
          });
        case "GET ":
          return route.fulfill({ json: [BUILT_IN_PLUGIN, plugin] });
        case "GET /general":
          return route.fulfill({ json: BUILT_IN_PLUGIN, headers: { ETag: '"plugin-0"' } });
        case "GET /general/workspace":
          return route.fulfill({
            json: {
              plugin: BUILT_IN_PLUGIN,
              plugin_etag: '"plugin-0"',
              settings: null,
              settings_etag: null,
            },
          });
        case "GET /codex/workspace":
          return route.fulfill({
            json: {
              plugin,
              plugin_etag: `"plugin-${plugin.revision}"`,
              settings,
              settings_etag: etag,
            },
          });
        case "PUT /codex/settings":
          break;
        default:
          throw new Error(`Unhandled plugin request: ${request.method()} ${path}`);
      }
      if (!unusedToken || request.headers()["x-plugin-authorization"] !== unusedToken) {
        return route.fulfill({ status: 403, json: { error: "forbidden" } });
      }
      unusedToken = undefined;
      if (request.headers()["if-match"] !== etag)
        return route.fulfill({ status: 409, json: { error: "conflict" } });
      const input = request.postDataJSON() as PluginSettingsInput;
      settings.values = input.values;
      settings.revision = ++plugin.revision;
      return route.fulfill({ json: { id: plugin.id, correlation_id: "settings-saved" } });
    },
  );
  await page.goto("/login");
  await page.getByLabel(/email/i).fill("admin@example.com");
  await page.getByLabel(/^password$/i).fill(password);
  await page.getByRole("button", { name: /sign in/i }).click();
  await expect(page).toHaveURL("/");
  await page
    .getByRole("navigation", { name: "Switch workspace" })
    .getByRole("link", { name: "Admin", exact: true })
    .click();
  const nav = page.getByRole("navigation", { name: "Management navigation" });
  await nav.getByRole("link", { name: "Plugins", exact: true }).click();
  return issuedTokens;
}

async function authorize(page: Page, operation: string) {
  const dialog = page.getByRole("dialog", { name: "Authorize plugin operation" });
  await dialog.getByLabel("Current password").fill(password);
  await dialog.getByRole("button", { name: operation, exact: true }).click();
  await expect(dialog).toBeHidden();
}

test("generic plugin settings preserve all scalar types and survive reload", async ({ page }) => {
  const issuedTokens = await setup(page);
  await page.getByRole("button", { name: "Edit codex" }).click();
  await expect(page.getByRole("heading", { name: "codex", exact: true })).toBeVisible();
  await page.getByLabel("Client label").fill("browser-configured");
  await page.getByLabel("Attempt limit").fill("4");
  await page.getByRole("switch", { name: "Compact payload" }).click();
  await page.getByRole("combobox", { name: "Protocol mode" }).click();
  await page.getByRole("option", { name: "Standard", exact: true }).click();
  await page.getByRole("button", { name: "Save plugin settings" }).click();
  const saved = page.waitForRequest(
    (request) => request.method() === "PUT" && request.url().endsWith("/plugins/codex/settings"),
  );
  await authorize(page, "Save plugin settings");
  expect((await saved).postDataJSON()).toEqual({
    schema_version: 1,
    values: { client_label: "browser-configured", attempts: 4, compact: true, mode: "standard" },
  });
  const hasStoredSecret = () =>
    page.evaluate(
      (secrets) =>
        [localStorage, sessionStorage].some((storage) =>
          Object.entries(storage).some(([key, value]) =>
            secrets.some((secret) => key.includes(secret) || value.includes(secret)),
          ),
        ),
      [...issuedTokens, password],
    );
  expect(issuedTokens).toHaveLength(1);
  expect(await hasStoredSecret()).toBe(false);
  await page.reload();
  await expect(page.getByLabel("Client label")).toHaveValue("browser-configured");
  await expect(page.getByLabel("Attempt limit")).toHaveValue("4");
  await expect(page.getByRole("switch", { name: "Compact payload" })).toBeChecked();
  await expect(page.getByRole("combobox", { name: "Protocol mode" })).toContainText("Standard");
  expect(await hasStoredSecret()).toBe(false);
});

test("plugin binaries and the built-in connector are read-only", async ({ page }) => {
  await setup(page);
  await page.getByRole("button", { name: "Edit general" }).click();
  await expect(
    page.getByText("Built-in connector. Lifecycle and plugin settings are not editable."),
  ).toBeVisible();
  await expect(page.getByRole("button", { name: "Disable plugin" })).toHaveCount(0);
  await page.getByRole("button", { name: "Close", exact: true }).click();
  await page.getByRole("button", { name: "Edit codex" }).click();
  await expect(page.getByRole("combobox", { name: "Installed version" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Disable plugin" })).toHaveCount(0);
  await page.getByText("Executable digest", { exact: true }).click();
  await expect(page.getByText(PLUGIN.artifact_digest!, { exact: true })).toBeVisible();
});

test("paired plugin status fits narrow screens without exposing installer controls", async ({
  page,
}) => {
  await setup(page);
  await page.setViewportSize({ width: 390, height: 844 });
  await expect(page.getByText("Configured plugins", { exact: true })).toBeVisible();
  await expect(page.getByLabel("Plugin package")).toHaveCount(0);
  await expect(page.getByRole("button", { name: /Install plugin|Discover plugins/ })).toHaveCount(
    0,
  );
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(
    true,
  );
});

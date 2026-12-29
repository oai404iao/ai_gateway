import { expect, test, type Page } from "@playwright/test";
import { mockConsoleApi } from "./mock-api";
import { PROVIDER_SETTINGS } from "../src/test/fixtures";
import type { ProviderSettingsInput } from "../src/api/types";

const password = "correct-horse-battery-staple";

async function setup(page: Page) {
  await mockConsoleApi(page);
  const settings = structuredClone(PROVIDER_SETTINGS);
  const issuedTokens: string[] = [];
  let unusedToken: string | undefined;
  await page.route(
    (url) => /^\/console\/v1\/providers(?:\/|$)/.test(url.pathname),
    async (route) => {
      const request = route.request();
      const path = new URL(request.url()).pathname;
      const target = `${request.method()} ${path.replace(/^\/console\/v1\/providers/, "")}`;
      const etag = `"settings-${settings.revision}-${settings.schema_version}"`;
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
        case "GET /codex/settings":
          return route.fulfill({ json: settings, headers: { ETag: etag } });
        case "PUT /codex/settings":
          break;
        default:
          throw new Error(`Unhandled provider request: ${request.method()} ${path}`);
      }
      if (!unusedToken || request.headers()["x-provider-authorization"] !== unusedToken) {
        return route.fulfill({ status: 403, json: { error: "forbidden" } });
      }
      unusedToken = undefined;
      if (request.headers()["if-match"] !== etag)
        return route.fulfill({ status: 409, json: { error: "conflict" } });
      const input = request.postDataJSON() as ProviderSettingsInput;
      settings.values = input.values;
      settings.revision++;
      return route.fulfill({ json: { id: settings.provider, correlation_id: "settings-saved" } });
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
  await nav.getByRole("link", { name: "Codex identity", exact: true }).click();
  return issuedTokens;
}

async function authorize(page: Page, operation: string) {
  const dialog = page.getByRole("dialog", { name: "Authorize provider settings" });
  await dialog.getByLabel("Current password").fill(password);
  await dialog.getByRole("button", { name: operation, exact: true }).click();
  await expect(dialog).toBeHidden();
}

test("generic provider settings preserve all scalar types and survive reload", async ({ page }) => {
  const issuedTokens = await setup(page);
  await page.getByLabel("Client label").fill("browser-configured");
  await page.getByLabel("Attempt limit").fill("4");
  await page.getByRole("switch", { name: "Compact payload" }).click();
  await page.getByRole("combobox", { name: "Protocol mode" }).click();
  await page.getByRole("option", { name: "Standard", exact: true }).click();
  await page.getByRole("button", { name: "Save provider settings" }).click();
  const saved = page.waitForRequest(
    (request) => request.method() === "PUT" && request.url().endsWith("/providers/codex/settings"),
  );
  await authorize(page, "Save provider settings");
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

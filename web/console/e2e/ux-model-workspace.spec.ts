import { expect, test, type Page } from "@playwright/test";
import type { ControlPlaneModel } from "../src/api/types";
import {
  CHANNEL_CAPABILITY,
  LOGICAL_CHANNEL,
  OPERATION_RULE,
  ROUTING_PROFILE,
  UPSTREAM_ACCESS,
  UPSTREAM_CREDENTIAL,
} from "../src/test/fixtures";
import { E2E_MODEL, mockConsoleApi } from "./mock-api";

const directory: ControlPlaneModel[] = Array.from({ length: 83 }, (_, index) => {
  const number = index + 1;
  const suffix = String(number).padStart(3, "0");
  const provider = ["Atlas", "Beryl", "Cedar", "Delta"][Math.floor(index / 21)];
  const family = number % 2 ? "Reasoning" : "Chat";
  const name = `${provider} ${family} ${suffix}`;
  return {
    ...E2E_MODEL,
    id: `10000000-0000-0000-0000-${suffix.padStart(12, "0")}`,
    provider_name: provider,
    display_name: number === 81 ? "Delta Chat 080" : name,
    source_model_id: `${provider.toLowerCase()}/mock-${family.toLowerCase()}-${suffix}${number === 80 ? `-${"long-id-".repeat(8)}end` : ""}`,
    enabled: number % 9 !== 0,
    price_unit_tokens: number === 80 ? 1_001 : number % 6 === 0 ? 1000 : 1000000,
    input_unit_price: number === 80 ? "0.123456789123456789" : E2E_MODEL.input_unit_price,
  };
}).concat(E2E_MODEL);
const model = directory[79];
const secondModel = directory[81];
const operations = [
  {
    ...OPERATION_RULE,
    routing_tiers: Array.from({ length: 5 }, (_, priority) => ({
      ...OPERATION_RULE.routing_tiers[0],
      priority,
      candidates: ["gpt-5", "gpt-backup"].map((upstream_model) => ({
        capability_id: CHANNEL_CAPABILITY.id,
        upstream_model,
        weight: 1,
      })),
    })),
  },
  {
    ...OPERATION_RULE,
    id: "00000000-0000-0000-0000-000000001803",
    operation: "chat_completion" as const,
    enabled: false,
    routing_tiers: [],
  },
];
const profile = {
  ...ROUTING_PROFILE,
  model_id: model.id,
  client_model: model.source_model_id,
  model_display_name: model.display_name,
};
const secondProfile = {
  ...ROUTING_PROFILE,
  id: "00000000-0000-0000-0000-000000001899",
  model_id: secondModel.id,
  client_model: secondModel.source_model_id,
  model_display_name: secondModel.display_name,
};
const deepLink = `/admin/models?model=${model.id}`;

async function prepare(page: Page) {
  const writes: string[] = [];
  await mockConsoleApi(page);
  await page.route("**/console/v1/**", (route) => {
    const method = route.request().method();
    if (method !== "GET" && !new URL(route.request().url()).pathname.includes("/auth/")) {
      writes.push(`${method} ${route.request().url()}`);
    }
    return route.fallback();
  });
  for (const [path, json] of Object.entries({
    models: directory,
    "routing/accesses": [UPSTREAM_ACCESS],
    "routing/upstream-credentials": [UPSTREAM_CREDENTIAL],
    "routing/logical-channels": [LOGICAL_CHANNEL],
    "routing/capabilities": [
      {
        ...CHANNEL_CAPABILITY,
        settings: {
          ...CHANNEL_CAPABILITY.settings,
          available_models: ["gpt-5", "gpt-backup"],
        },
      },
    ],
    "routing/profiles": [profile, secondProfile],
    "routing/operation-rules": operations,
    [`models/${model.id}`]: model,
    [`models/${model.id}/workspace`]: {
      model,
      model_etag: `"${model.updated_at}"`,
      profile,
      operation_rules: operations,
    },
    [`models/${secondModel.id}`]: secondModel,
    [`models/${secondModel.id}/workspace`]: {
      model: secondModel,
      model_etag: `"${secondModel.updated_at}"`,
      profile: secondProfile,
      operation_rules: [],
    },
  })) {
    await page.route(`**/console/v1/${path}`, async (route) => {
      expect(route.request().method()).toBe("GET");
      await route.fulfill({ json, headers: { ETag: `"${model.updated_at}"` } });
    });
  }
  for (const rule of operations) {
    await page.route(`**/console/v1/routing/operation-rules/${rule.id}`, async (route) => {
      expect(route.request().method()).toBe("GET");
      await route.fulfill({ json: rule, headers: { ETag: `"${rule.updated_at}"` } });
    });
  }
  await page.goto("/login");
  const emailInput = page.locator("input[type=email]");
  await expect(emailInput).toBeVisible();
  await emailInput.fill("admin@example.com");
  await page.locator("input[type=password]").fill("synthetic-password");
  await page.locator("button[type=submit]").click();
  await expect(page).toHaveURL("/");
  return writes;
}

const row = (page: Page, item = model) =>
  page.getByRole("row").filter({
    has: page.getByText(item.source_model_id, { exact: true }),
  });
const search = (page: Page) => page.getByRole("searchbox", { name: "Search records" });
const drawer = (page: Page, item = model) =>
  page.getByRole("complementary", { name: item.display_name });

for (const [width, height] of [
  [1440, 900],
  [1280, 720],
]) {
  test(`table directory and xl drawer keep model workspace usable at ${width}×${height}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height });
    const writes = await prepare(page);
    await page.goto("/admin/models");
    await expect(search(page)).toBeVisible();
    await search(page).fill(model.source_model_id);
    await expect(row(page)).toBeVisible();
    await expect(row(page).getByText("0.12346")).toBeVisible();
    await row(page)
      .getByRole("button", { name: `Edit ${model.display_name}` })
      .click();
    await expect(page).toHaveURL(new RegExp(`model=${model.id}`));
    const panel = drawer(page);
    await expect(panel).toBeVisible();
    await panel.getByRole("tab", { name: "Operation routing" }).click();
    await panel.getByRole("button", { name: /Responses/ }).click();
    await panel.getByRole("button", { name: "Inspect tier 5", exact: true }).click();
    const bottom = panel.getByRole("spinbutton", { name: "Weight for tier 5 row 2" });
    await bottom.scrollIntoViewIfNeeded();
    await expect(bottom).toBeInViewport({ ratio: 1 });
    await panel.getByRole("button", { name: "Close" }).click();
    await expect(panel).toBeHidden();
    expect(writes).toEqual([]);
  });
}

test("model search preserves list filter; drawer close and navigation confirm unsaved drafts", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  const writes = await prepare(page);
  await page.goto("/admin/models");
  await search(page).fill("DELTA CHAT 080");
  await expect(page.getByText("2 of 84")).toBeVisible();
  await search(page).fill("MoCk-ChAt-080");
  await expect(page.getByText("1 of 84")).toBeVisible();
  await search(page).fill("no-such-model");
  await expect(page.getByText("No matching records")).toBeVisible();
  await search(page).fill("");
  await expect(page.getByText("84 of 84")).toBeVisible();

  await page.goto(deepLink);
  const panel = drawer(page);
  await panel.getByRole("tab", { name: "Operation routing" }).click();
  const weight = panel.getByRole("spinbutton", { name: "Weight for tier 1 row 1" });
  await weight.fill("7");

  for (const trigger of [
    () => panel.getByRole("button", { name: "Close" }).click(),
    () => panel.getByRole("button", { name: "Next item" }).click(),
  ]) {
    await trigger();
    const confirm = page.getByRole("alertdialog", { name: "Discard unsaved changes?" });
    await confirm.getByRole("button", { name: "Cancel" }).click();
    await expect(page).toHaveURL(deepLink);
    await expect(weight).toHaveValue("7");
  }

  await panel.getByRole("button", { name: "Next item" }).click();
  await page.getByRole("button", { name: "Discard changes" }).click();
  await expect(page).not.toHaveURL(deepLink);
  expect(writes).toEqual([]);
});

test("narrow list returns to the original filtered row after closing the drawer", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await prepare(page);
  await page.goto("/admin/models");
  await search(page).fill(model.source_model_id);
  await expect(row(page)).toBeVisible();
  await row(page)
    .getByRole("button", { name: `Edit ${model.display_name}` })
    .click();
  const dialog = page.getByRole("dialog", { name: model.display_name });
  await expect(dialog).toBeVisible();
  await dialog.getByRole("tab", { name: "Configure pricing" }).click();
  await dialog.getByRole("button", { name: "Close" }).click();
  await expect(dialog).toBeHidden();
  await expect(search(page)).toHaveValue(model.source_model_id);
  await expect(row(page)).toBeVisible();
});

test("short and 320px views keep the model identity and candidate fields readable", async ({
  page,
}) => {
  await page.addInitScript(() => {
    localStorage.setItem("ai-gateway-console.locale", "zh-CN");
    localStorage.setItem("console-theme", "dark");
  });
  await prepare(page);
  await page.setViewportSize({ width: 320, height: 780 });
  await page.goto(deepLink);
  await expect(page.locator("html")).toHaveClass(/dark/);
  for (const [width, height] of [
    [320, 780],
    [844, 390],
  ]) {
    await page.setViewportSize({ width, height });
    const panel = page.getByRole(width < 768 ? "dialog" : "complementary", {
      name: model.display_name,
    });
    await expect(panel).toBeVisible();
    await panel.getByRole("tab", { name: "操作路由" }).click();
    const capability = panel.getByRole("combobox", { name: /第 1 行.*能力|能力.*第 1 行/ }).first();
    const firstCandidate = capability.locator("xpath=ancestor::li[1]");
    await capability.scrollIntoViewIfNeeded();
    expect(
      await firstCandidate.evaluate((listItem) => listItem.scrollWidth <= listItem.clientWidth),
    ).toBe(true);
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
      true,
    );
    await firstCandidate.getByRole("spinbutton").fill("6");
    await expect(firstCandidate.getByRole("spinbutton")).toHaveValue("6");
  }
});

test("loading, errors, empty data and a stale model ID are distinct", async ({ page }) => {
  await prepare(page);
  const responses = [null, [], directory];
  let unblock = () => {};
  const waiting = new Promise<void>((resolve) => {
    unblock = resolve;
  });
  await page.route("**/console/v1/models", async (route) => {
    const json = responses.shift();
    if (json === null) {
      await waiting;
      return route.fulfill({ status: 502, json: { error: "mock_load_failed" } });
    }
    return route.fulfill({ json });
  });
  await page.goto("/admin/models");
  await expect(page.locator('[data-slot="skeleton"]').first()).toBeVisible();
  await expect(page.getByText("No matching records")).toHaveCount(0);
  unblock();
  await expect(page.getByText("Request failed", { exact: true })).toBeVisible();
  await page.reload();
  await expect(page.getByText("No matching records")).toBeVisible();
  await expect(page.getByRole("button", { name: "New client model" })).toBeVisible();
  await page.goto("/admin/models?model=stale");
  await expect(page.getByText("This record is no longer available.")).toBeVisible();
  await page.getByRole("button", { name: "Back to list" }).click();
  await expect(page.getByText("84 of 84")).toBeVisible();
});

test("rule conflicts send the original ETag; a failed directory refresh keeps cached content", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.clock.setFixedTime(new Date("2026-09-01T12:00:00Z"));
  await prepare(page);
  let modelRefreshFails = false;
  await page.route("**/console/v1/models", (route) =>
    modelRefreshFails
      ? route.fulfill({ status: 502, json: { error: "mock_refresh_failed" } })
      : route.fallback(),
  );
  let conflict = false;
  await page.route(`**/console/v1/routing/operation-rules/${operations[0].id}`, (route) => {
    if (route.request().method() === "PUT") {
      expect(route.request().headers()["if-match"]).toBe(`"${operations[0].updated_at}"`);
      expect(route.request().postDataJSON().routing_tiers[0].candidates[0].weight).toBe(7);
      conflict = true;
      return route.fulfill({ status: 409, json: { error: "conflict" } });
    }
    if (!conflict) return route.fallback();
    const newer = structuredClone(operations[0]);
    newer.updated_at = "2026-08-31T12:00:00Z";
    newer.routing_tiers[0].candidates[0].weight = 4;
    return route.fulfill({ json: newer, headers: { ETag: `"${newer.updated_at}"` } });
  });
  await page.goto(deepLink);
  const panel = drawer(page);
  await panel.getByRole("tab", { name: "Operation routing" }).click();
  await panel.getByRole("button", { name: /Responses/ }).click();
  const weight = panel.getByRole("spinbutton", { name: "Weight for tier 1 row 1" });
  await weight.fill("7");
  await panel.getByRole("button", { name: "Close" }).click();
  await page.getByRole("alertdialog").getByRole("button", { name: "Cancel" }).click();
  await expect(page).toHaveURL(deepLink);
  await expect(weight).toHaveValue("7");
  await panel.getByRole("button", { name: "Save operation rule" }).click();
  await expect(page.getByText("This record was updated elsewhere")).toBeVisible();
  await expect(weight).toHaveValue("7");
  await panel.getByRole("button", { name: "Reload latest" }).click();
  await expect(weight).toHaveValue("4");
  await page.clock.setFixedTime(new Date("2026-09-01T12:01:00Z"));
  modelRefreshFails = true;
  await panel.getByRole("button", { name: "Close" }).click();
  const nav = page.getByRole("navigation", { name: "Management navigation" });
  await nav.getByRole("link", { name: "Users", exact: true }).click();
  await expect(page).toHaveURL(/\/admin\/users$/);
  await expect(page.getByRole("heading", { name: "Users", exact: true, level: 1 })).toBeVisible();
  await page.goBack();
  await expect(page.getByText("Console rejected the request (mock_refresh_failed).")).toBeVisible();
  await expect(page.getByRole("heading", { name: "Model configuration" })).toBeVisible();
});

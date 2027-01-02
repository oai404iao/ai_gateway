import { readFile } from "node:fs/promises";
import { expect, test, type Locator, type Page } from "@playwright/test";
import { E2E_SYSTEM_REQUEST_LOG, E2E_USER, mockConsoleApi } from "./mock-api";

function dock(page: Page) {
  return page.getByRole("navigation", { name: "Mobile navigation" });
}

async function expectFirstViewport(locator: Locator) {
  await expect(locator).toBeVisible();
  expect(
    await locator.evaluate((node) => {
      const bounds = node.getBoundingClientRect();
      const toolbar = document.querySelector("main > header")?.getBoundingClientRect();
      return (
        bounds.top >= (toolbar?.bottom ?? 0) &&
        bounds.bottom <= innerHeight &&
        bounds.left >= 0 &&
        bounds.right <= innerWidth
      );
    }),
  ).toBe(true);
}

test.describe("mobile navigation", () => {
  test.use({ viewport: { width: 390, height: 844 } });

  test("opens management and settings from the page finder; Escape returns to the opener", async ({
    page,
  }) => {
    await mockConsoleApi(page, "admin");
    await page.goto("/admin/models");
    await expect(
      page.getByRole("heading", { level: 1, name: "Model configuration" }),
    ).toBeVisible();
    const toggle = dock(page).getByRole("button", { name: "More pages" });
    const finder = page.getByRole("dialog", { name: "Command palette" });
    await toggle.click();
    await expect(finder).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(finder).toBeHidden();
    await expect(toggle).toBeFocused();
    await expect(page).toHaveURL(/\/admin\/models$/);

    await toggle.press("Enter");
    await finder.getByRole("combobox").fill("/admin/users");
    await finder.getByRole("option", { name: /Users/ }).click();
    await expect(page).toHaveURL(/\/admin\/users$/);
    await expect(finder).toBeHidden();
    const heading = page.getByRole("heading", { level: 1, name: "Users" });
    await expect(page.getByRole("main")).toBeFocused();
    await expectFirstViewport(heading);
    const user = page.getByText(E2E_USER.display_name, { exact: true });
    await user.click();
    await expect(page.getByRole("dialog", { name: E2E_USER.display_name })).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog", { name: E2E_USER.display_name })).toBeHidden();

    await toggle.click();
    await finder.getByRole("combobox").fill("/admin/system/upstream");
    await finder.getByRole("option", { name: /Transport and timeouts/ }).click();
    await expect(page).toHaveURL(/\/admin\/system\/upstream$/);
    await expect(finder).toBeHidden();
    await expect(
      page.getByRole("heading", { level: 1, name: /Transport and timeouts/ }),
    ).toBeVisible();
    await expect(page.getByRole("main")).toBeFocused();
  });

  test("canceling a dirty navigation keeps the draft; confirming a dock link moves to its content", async ({
    page,
  }) => {
    await mockConsoleApi(page, "admin");
    await page.goto("/admin/system/upstream");
    const timeout = page.getByLabel("Connect timeout (seconds)");
    await timeout.fill("23");
    const destination = dock(page).getByRole("link", { name: "Global logs" });
    await destination.click();
    const guard = page.getByRole("alertdialog", { name: "Discard unsaved changes?" });
    await guard.getByRole("button", { name: "Cancel", exact: true }).click();
    await expect(guard).toBeHidden();
    await expect(dock(page)).toBeVisible();
    await expect(destination).toBeFocused();
    await expect(page).toHaveURL(/\/admin\/system\/upstream$/);
    await expect(timeout).toHaveValue("23");

    await destination.press("Enter");
    await guard.getByRole("button", { name: "Discard changes" }).click();
    await expect(page).toHaveURL(/\/admin\/request-logs$/);
    await expect(page.getByRole("heading", { level: 1, name: /Request logs/i })).toBeVisible();
    await expect(page.getByRole("main")).toBeFocused();
  });
});

test.describe("mobile request logs", () => {
  test.use({ viewport: { width: 390, height: 844 } });

  for (const scope of ["personal", "system"] as const) {
    test(`${scope}: recent rows, applied filters, and keyboard details`, async ({ page }) => {
      const personal = scope === "personal";
      await mockConsoleApi(page, personal ? "user" : "admin");
      const path = personal ? "/usage/request-logs" : "/admin/request-logs";
      const api = personal ? "/console/v1/me/request-logs" : "/console/v1/request-logs";
      const first = {
        ...E2E_SYSTEM_REQUEST_LOG,
        charged_amount: null,
        billed_at: null,
        client_model: "Recent request",
        dispatch: "ws_delta",
        bridge_reason: "codex_replay",
        bridge_finish_reason: null,
      };
      const second = {
        ...E2E_SYSTEM_REQUEST_LOG,
        id: "00000000-0000-0000-0000-0000000000f9",
        client_model: "Earlier request",
        outcome: "succeeded",
        started_at: "2026-07-27T10:00:00.000Z",
      };
      const queries: URLSearchParams[] = [];
      await page.route(
        (url) => url.pathname === api,
        async (route) => {
          expect(route.request().method()).toBe("GET");
          expect(route.request().headers().authorization).toBe(
            personal ? "Bearer e2e-user-token" : "Bearer e2e-mock-access-token",
          );
          const params = new URL(route.request().url()).searchParams;
          queries.push(params);
          const rows = [first, second].filter(
            (row) =>
              (!params.has("outcome") || row.outcome === params.get("outcome")) &&
              (!params.has("billed") || String(row.billed_at !== null) === params.get("billed")),
          );
          await route.fulfill({ json: { items: rows, next_cursor: null } });
        },
      );
      await page.route(
        (url) => url.pathname === `${api}/${first.id}`,
        async (route) => {
          expect(route.request().method()).toBe("GET");
          await route.fulfill({ json: first });
        },
      );
      await page.goto(path);
      const row = page.getByRole("row", { name: /Recent request/ });
      const detailButton = row.getByRole("button", { name: "View details" });
      const earlier = page.getByRole("row", { name: /Earlier request/ });
      const filters = page.getByRole("button", { name: /^Filters \(/ });
      const outcome = page.getByRole("combobox", { name: "Outcome" });

      await expect(filters).toHaveText("Filters (0)");
      await expect(filters).toHaveAttribute("aria-expanded", "false");
      await expect(outcome).toBeHidden();
      await expectFirstViewport(row);
      await expectFirstViewport(detailButton);
      await expect(row.locator("time")).toHaveAttribute("datetime", first.started_at);
      await expect(row).toContainText("Failed");
      await expect(row).toContainText("SSE · WS delta");
      await expect(row).toContainText("Bridge decision: codex_replay");
      await expect(row).not.toContainText("Retention failure");
      await expect(row).toContainText(first.client_kind);
      await expect(row).toContainText(first.session_source);
      await expect(row).toContainText(first.session_id);
      await expect(row).not.toContainText(first.channel_group_name);
      await expect(row).not.toContainText("0.0001 USD");
      const initialCount = queries.length;
      expect(initialCount).toBeGreaterThanOrEqual(1);
      expect(queries.every((params) => params.toString() === "limit=50")).toBe(true);

      await filters.click();
      await expect(page.getByRole("combobox", { name: "User", exact: true })).toHaveCount(
        personal ? 0 : 1,
      );
      await outcome.click();
      await page.getByRole("option", { name: "Failed", exact: true }).click();
      await page.getByRole("combobox", { name: "Billing", exact: true }).click();
      await page.getByRole("option", { name: "Unbilled", exact: true }).click();
      await page.getByRole("combobox", { name: "Dispatch" }).click();
      await page.getByRole("option", { name: "WS delta" }).click();
      await page.getByLabel("Bridge decision").fill("codex_replay");
      await filters.click();
      await expect(filters).toHaveText("Filters (0)");
      await expectFirstViewport(earlier);
      expect(queries).toHaveLength(initialCount);

      await filters.click();
      await expect(outcome).toContainText("Failed");
      await page.getByRole("button", { name: "Apply", exact: true }).click();
      await expect(filters).toHaveAttribute("aria-expanded", "false");
      await expect(filters).toBeFocused();
      await expect(filters).toHaveText("Filters (4)");
      const summary = page.getByRole("list", { name: "Applied filters" });
      await expect(summary.getByRole("listitem")).toHaveText([
        "Dispatch: WS delta",
        "Bridge decision: codex_replay",
        "Outcome: Failed",
        "Billing: Unbilled",
      ]);
      await expect(row).toBeVisible();
      await expect(earlier).toHaveCount(0);
      expect(queries.slice(initialCount - 1).map((params) => Object.fromEntries(params))).toEqual([
        { limit: "50" },
        {
          limit: "50",
          dispatch: "ws_delta",
          bridge_reason: "codex_replay",
          outcome: "failed",
          billed: "false",
        },
      ]);

      await page.getByRole("button", { name: "Clear filters" }).click();
      await expect(filters).toBeFocused();
      await expect(filters).toHaveText("Filters (0)");
      await expect(summary).toHaveCount(0);
      await expect(earlier).toBeVisible();

      await detailButton.press("Enter");
      const detail = page.getByRole("dialog", { name: "Request log" });
      await expect(detail.getByLabel("Request ID", { exact: true })).toHaveText(first.id);
      await expect(detail.getByText(first.error_summary)).toBeVisible();
      await expect(detail.getByText("codex_replay", { exact: true })).toBeVisible();
      await expect(detail.getByText(first.channel_name, { exact: true })).toHaveCount(
        personal ? 0 : 1,
      );
      await expect(detail.getByText(first.user_name, { exact: true })).toHaveCount(
        personal ? 0 : 1,
      );
      await page.keyboard.press("Escape");
      await expect(detail).toBeHidden();
      await expect(detailButton).toBeFocused();
      await expectFirstViewport(detailButton);
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(390);
    });
  }
});

test("request log exports respect routing scope and escape CSV formulas without changing JSONL", async ({
  page,
}) => {
  await mockConsoleApi(page, "admin");
  const log = {
    ...E2E_SYSTEM_REQUEST_LOG,
    response_model: "=SUM(1,2)",
    session_id: "=1+2",
    dispatch: "ws_full",
    bridge_reason: "cold",
    bridge_finish_reason: "proof_budget",
  };
  await page.route(
    (url) => ["/console/v1/request-logs", "/console/v1/me/request-logs"].includes(url.pathname),
    (route) => route.fulfill({ json: { items: [log], next_cursor: null } }),
  );
  await page.goto("/admin/request-logs");
  await expect(page.getByText(log.response_model, { exact: true })).toBeVisible();
  async function exportLog(format: string) {
    await page.getByRole("button", { name: "Export", exact: true }).click();
    const download = page.waitForEvent("download");
    await page.getByRole("menuitem", { name: `Export ${format}` }).click();
    return readFile(await (await download).path(), "utf8");
  }
  const csv = await exportLog("CSV");
  expect(csv).toContain("client_model,upstream_model,response_model,");
  expect(csv).toContain(`gateway-e2e-model,upstream-e2e-model,"'=SUM(1,2)",`);
  expect(csv).toContain("client_kind,session_source,session_id");
  expect(csv).toContain("dispatch,bridge_reason,bridge_finish_reason");
  expect(csv).toContain("ws_full,cold,proof_budget");
  expect(csv).toContain("cached_input_tokens,cache_write_tokens,output_tokens");
  expect(csv).toContain("billing_mode,billable_units,flat_unit_price,cost_amount,charged_amount");
  expect(csv).toContain("codex,session-id,'=1+2");
  expect(csv).not.toContain("channel_group");
  const globalLog = JSON.parse(await exportLog("JSONL"));
  expect(globalLog).toMatchObject({
    response_model: log.response_model,
    session_id: log.session_id,
    channel_name: log.channel_name,
  });
  expect(globalLog).not.toHaveProperty("channel_group_id");
  expect(globalLog).not.toHaveProperty("channel_group_name");
  await page.goto("/usage/request-logs");
  await expect(page.getByText(log.session_id, { exact: true })).toBeVisible();
  expect(await exportLog("CSV")).not.toContain("channel_");
  const personal = JSON.parse(await exportLog("JSONL"));
  expect(personal.session_id).toBe(log.session_id);
  expect(Object.keys(personal).filter((key) => key.startsWith("channel_"))).toEqual([]);
});

test("desktop request logs retain the comparison table without growing for long identifiers", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.emulateMedia({ colorScheme: "dark" });
  await mockConsoleApi(page, "admin");
  const longModel = "synthetic-provider/" + "unbroken-model-identifier".repeat(16);
  await page.route(
    (url) => url.pathname === "/console/v1/request-logs",
    (route) =>
      route.fulfill({
        json: {
          items: [
            {
              ...E2E_SYSTEM_REQUEST_LOG,
              client_model: longModel,
              input_tokens: 8e18,
              cached_input_tokens: 4e18,
              output_tokens: 7e18,
              reasoning_tokens: 3e18,
            },
          ],
          next_cursor: null,
        },
      }),
  );
  await page.goto("/admin/request-logs");
  await expect(page.locator("html")).toHaveClass(/\bdark\b/);
  await page.getByRole("button", { name: "Filters (0)" }).click();
  await expect(page.getByRole("combobox", { name: "User", exact: true })).toBeVisible();
  const table = page.getByRole("table");
  await expect(table.getByRole("columnheader", { name: "Operation / protocol" })).toBeVisible();
  await expect(table.getByRole("columnheader", { name: "Channel", exact: true })).toBeVisible();
  await expect(table.getByRole("columnheader", { name: "User", exact: true })).toBeVisible();
  const cell = table.getByRole("cell").filter({ hasText: longModel });
  await expect(cell).toBeVisible();
  expect(await cell.evaluate((node) => node.getBoundingClientRect().width)).toBeLessThan(226);
  expect(await cell.evaluate((node) => node.getBoundingClientRect().height)).toBeLessThan(120);
  expect(
    await table
      .locator("td")
      .evaluateAll((cells) => cells.every((cell) => cell.scrollWidth <= cell.clientWidth + 1)),
  ).toBe(true);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(1440);
  await table.getByRole("button", { name: "View details" }).click();
  const inspector = page.getByRole("complementary", { name: "Request log" });
  await expect(inspector).toBeVisible();
  await expect(table).toBeVisible();
  await inspector.getByRole("button", { name: "Close", exact: true }).press("Escape");
  await expect(inspector).toBeHidden();
  await expect(table.getByRole("button", { name: "View details" })).toBeFocused();
});

function tableLayout(table: Locator) {
  return table.evaluate((node: HTMLTableElement) => {
    const scroller = node.parentElement!;
    const action = node.tBodies[0].rows[0].cells[node.rows[0].cells.length - 1];
    const button = action.querySelector("button")!.getBoundingClientRect();
    const viewport = scroller.getBoundingClientRect();
    return {
      available: scroller.clientWidth,
      width: node.offsetWidth,
      overflow: scroller.scrollWidth - scroller.clientWidth,
      action: action.offsetWidth,
      actionAtEdge:
        Math.abs(viewport.right - action.getBoundingClientRect().right) <= 1 &&
        button.left >= viewport.left &&
        button.right <= viewport.right,
    };
  });
}

test("system log columns share the table width and keep the action reachable in the split inspector", async ({
  page,
}) => {
  await mockConsoleApi(page, "admin");
  await page.goto("/admin/request-logs");
  const table = page.getByRole("table");
  const details = table.getByRole("button", { name: "View details" });
  const model = table.getByRole("columnheader", { name: "Model", exact: true });
  const modelWidth = () => model.evaluate((node) => node.getBoundingClientRect().width);
  const chooser = page.getByRole("button", { name: "Display columns" });
  await expect(details).toBeVisible();
  for (const width of [1372, 1440, 1552, 1618]) {
    await page.setViewportSize({ width, height: 900 });
    const layout = await tableLayout(table);
    expect(layout, `viewport ${width}`).toMatchObject({
      width: layout.available,
      overflow: 0,
      actionAtEdge: true,
    });
  }

  const full = await tableLayout(table);
  const before = await modelWidth();
  await chooser.click();
  await page.getByRole("menuitemcheckbox", { name: "Client / session", exact: true }).click();
  await page.keyboard.press("Escape");
  await expect(
    table.getByRole("columnheader", { name: "Client / session", exact: true }),
  ).toHaveCount(0);
  expect(await modelWidth()).toBeGreaterThan(before);
  expect(await tableLayout(table)).toEqual(full);

  await details.press("Enter");
  const inspector = page.getByRole("complementary", { name: "Request log" });
  const close = inspector.getByRole("button", { name: "Close", exact: true });
  await expect(close).toBeFocused();
  const floating = await tableLayout(table);
  expect(floating.available).toBe(full.available);
  expect(floating.overflow).toBe(0);
  expect(floating.actionAtEdge).toBe(true);
  await close.press("Escape");
  await expect(details).toBeFocused();

  await chooser.click();
  for (const name of ["Channel", "User", "Cost"]) {
    await page.getByRole("menuitemcheckbox", { name, exact: true }).click();
  }
  await page.keyboard.press("Escape");
  await expect(table.getByRole("columnheader")).toHaveCount(7);
  expect(await tableLayout(table)).toMatchObject({
    available: floating.available,
    width: floating.available,
    overflow: 0,
    actionAtEdge: true,
  });

  await page.setViewportSize({ width: 820, height: 900 });
  await details.press("Enter");
  await expect(inspector).toBeVisible();
  expect(await tableLayout(table)).toMatchObject({ actionAtEdge: true });
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(820);
  await close.press("Escape");
  await expect(details).toBeFocused();
});

test("ordinary Chinese system logs fit without horizontal scrolling", async ({
  page,
}, testInfo) => {
  await page.setViewportSize({ width: 1618, height: 900 });
  await page.emulateMedia({ colorScheme: "dark" });
  await mockConsoleApi(page, "admin");
  await page.addInitScript(() => localStorage.setItem("ai-gateway-console.locale", "zh-CN"));
  await page.route(
    (url) => url.pathname === "/console/v1/request-logs",
    (route) =>
      route.fulfill({
        json: {
          items: [
            {
              ...E2E_SYSTEM_REQUEST_LOG,
              client_model: "gpt-5.6-terra",
              dispatch: "ws_full",
              bridge_reason: "echo_missing",
              bridge_finish_reason: "output_changed",
              upstream_model: "gpt-5.6-terra",
              response_model: "gpt-5.6-terra-2026-05-10",
              channel_name: "JP_1",
              user_name: "系统管理员",
              channel_group_name: "测试 plus",
            },
          ],
          next_cursor: null,
        },
      }),
  );
  await page.goto("/admin/request-logs");
  await expect(
    page.getByText("请求日志用于查询和排查问题，可能因存储故障而缺失。实际消费以结算记录为准。"),
  ).toBeVisible();
  const table = page.getByRole("table");
  await expect(table.getByRole("button", { name: "查看详情" })).toBeVisible();
  await expect(table).toContainText("SSE · WS 全量");
  await expect(table).toContainText("续接决策: echo_missing");
  await expect(table).toContainText("续接状态保留失败: output_changed");
  expect(await tableLayout(table)).toMatchObject({ overflow: 0, actionAtEdge: true });
  const model = table.getByRole("cell", { name: /响应模型: gpt-5.6-terra-2026-05-10/ });
  await expect(model).toBeVisible();
  const requested = await model.getByTitle("请求模型: gpt-5.6-terra").boundingBox();
  await expect(model.getByTitle("上游模型: gpt-5.6-terra")).toHaveCount(0);
  const response = await model.getByTitle("响应模型: gpt-5.6-terra-2026-05-10").boundingBox();
  expect(response!.y).toBeGreaterThan(requested!.y);
  expect(response!.x).toBe(requested!.x);
  for (const label of await model.locator("[title]").all()) {
    expect(await label.evaluate((node) => node.scrollWidth <= node.clientWidth + 1)).toBe(true);
  }
  const path = testInfo.outputPath("system-logs.png");
  await table.screenshot({ path });
  await testInfo.attach("System log table", { path, contentType: "image/png" });
});

test("opening the stacked inspector from a later row brings its controls into view", async ({
  page,
}) => {
  await page.setViewportSize({ width: 820, height: 650 });
  await mockConsoleApi(page, "admin");
  const rows = Array.from({ length: 18 }, (_, i) => ({
    ...E2E_SYSTEM_REQUEST_LOG,
    id: `00000000-0000-0000-0000-${String(i + 1).padStart(12, "0")}`,
  }));
  await page.route(
    (url) => url.pathname === "/console/v1/request-logs",
    (route) => route.fulfill({ json: { items: rows, next_cursor: null } }),
  );
  await page.route(
    (url) => url.pathname === `/console/v1/request-logs/${rows.at(-1)!.id}`,
    (route) => route.fulfill({ json: rows.at(-1) }),
  );
  await page.goto("/admin/request-logs");
  const opener = page.getByRole("table").getByRole("button", { name: "View details" }).last();
  await opener.scrollIntoViewIfNeeded();
  await opener.press("Enter");
  const close = page.getByRole("button", { name: "Close", exact: true });
  await expect(close).toBeFocused();
  await expect(close).toBeInViewport({ ratio: 1 });
  await close.press("Escape");
  await expect(opener).toBeFocused();
  await expect(opener).toBeInViewport({ ratio: 1 });
});

test("request logs paginate past 100 rows with cursor pagination and remote-search filters", async ({
  page,
}) => {
  await mockConsoleApi(page, "admin");
  const allRows = Array.from({ length: 120 }, (_, i) => ({
    ...E2E_SYSTEM_REQUEST_LOG,
    id: `00000000-0000-4000-8000-${String(i + 1).padStart(12, "0")}`,
    client_model: `model-${String(i + 1).padStart(3, "0")}`,
  }));
  const logQueries: URLSearchParams[] = [];
  const userQueries: URLSearchParams[] = [];

  await page.route(
    (url) => url.pathname === "/console/v1/request-logs",
    (route) => {
      const params = new URL(route.request().url()).searchParams;
      logQueries.push(params);
      const limit = Math.max(1, Number(params.get("limit") ?? 50) || 50);
      const offset = Math.max(0, Number(params.get("cursor") ?? 0) || 0);
      const slice = allRows.slice(offset, offset + limit);
      const nextOffset = offset + slice.length;
      return route.fulfill({
        json: {
          items: slice,
          next_cursor: nextOffset < allRows.length ? String(nextOffset) : null,
        },
      });
    },
  );

  await page.route(
    (url) => url.pathname === "/console/v1/users",
    (route) => {
      const params = new URL(route.request().url()).searchParams;
      userQueries.push(params);
      return route.fulfill({
        json: {
          items: [
            {
              id: E2E_USER.id,
              email: E2E_USER.email,
              display_name: "Matched Remote User",
              role: E2E_USER.role,
              status: E2E_USER.status,
              user_group_id: E2E_USER.user_group_id,
              balance_amount: E2E_USER.balance_amount,
              updated_at: E2E_USER.updated_at,
            },
          ],
          next_cursor: null,
          total: 1,
        },
      });
    },
  );

  await page.goto("/admin/request-logs");
  expect(userQueries).toHaveLength(0);
  await expect(page.getByText("model-001")).toBeVisible();
  await expect(page.getByText("Page 1")).toBeVisible();

  await page.getByRole("button", { name: "Go to next page" }).click();
  await expect(page.getByText("model-051")).toBeVisible();
  await expect(page.getByText("Page 2")).toBeVisible();

  await page.getByRole("button", { name: "Go to next page" }).click();
  await expect(page.getByText("model-101")).toBeVisible();
  await expect(page.getByText("model-120")).toBeVisible();
  await expect(page.getByText("Page 3")).toBeVisible();
  await expect(page.getByRole("button", { name: "Go to next page" })).toBeDisabled();

  await page.getByRole("button", { name: "Filters (0)" }).click();
  const userCombo = page.getByRole("combobox", { name: "User" });
  await userCombo.click();
  await userCombo.fill("Matched");
  await expect
    .poll(() => userQueries.some((p) => p.get("limit") === "20" && p.get("q") === "Matched"))
    .toBe(true);
  await expect(page.getByRole("option", { name: /Matched Remote User/ })).toBeVisible();
});

test("admin sees lifecycle without raw capture after a retry and disconnect", async ({ page }) => {
  await mockConsoleApi(page, "admin");
  const log = {
    ...E2E_SYSTEM_REQUEST_LOG,
    outcome: "cancelled",
    upstream_outcome: "completed",
    delivery_outcome: "disconnected",
    upstream_status_code: 200,
    response_status_code: 200,
    error_code: "client_disconnected",
    error_summary: null,
    usage_state: "final",
    calculated_amount: "0.10000001",
    charged_amount: "0",
    cost_amount: "0",
    peak_pricing: false,
    output_tokens: 0,
    reasoning_tokens: 0,
    output_tokens_per_second: null,
    ttft_ms: null,
  };
  const attempt = {
    channel_id: log.channel_id,
    provider: "general",
    upstream_model: "wire-model",
    transport: "sse",
    started_at: log.started_at,
  };
  const path = `/console/v1/request-logs/${log.id}`;
  await page.route(`**${path}`, (route) => route.fulfill({ json: log }));
  await page.route(`**${path}/diagnostics`, (route) =>
    route.fulfill({
      json: {
        request_id: log.id,
        captured_at: log.completed_at,
        trigger_kind: "lifecycle",
        client_model: log.client_model,
        api_operation: log.api_operation,
        request_protocol: log.request_protocol,
        outcome: log.outcome,
        upstream_headers: [],
        upstream_body_encoding: "utf8",
        upstream_body_bytes: 0,
        upstream_body_truncated: false,
        lifecycle: {
          attempts_truncated: false,
          excluded: { same_path: 2, rate_limit: 1 },
          earliest_retry_at: "2026-12-03T02:00:12Z",
          ttfe_ms: 0,
          drain_ms: 42,
          drain_reason: "client_disconnected",
          usage_source: "terminal",
          attempts: [
            {
              ...attempt,
              channel_id: "first-channel",
              number: 1,
              duration_ms: 0,
              dispatch_state: "not_sent",
              error_code: "connect_failed",
              retry_reason: "safe_retry",
              priority: 0,
              pick: "weighted_round_robin",
              half_open: "path",
              failure_kind: "connection_failure",
              failure_scope: "path",
              cooldown_until: "2026-12-03T02:00:30Z",
              retry: "other_path",
            },
            {
              ...attempt,
              number: 2,
              duration_ms: 55,
              dispatch_state: "responded",
              retry: "stop",
              stop_reason: "draining",
              status_code: 200,
            },
          ],
        },
      },
    }),
  );
  await page.goto(`/admin/request-logs?id=${log.id}`);
  const value = (name: string) => page.getByText(name, { exact: true }).locator("..").locator("dd");
  await expect(value("Gateway estimate")).toHaveText("0.10000001 USD");
  await expect(value("Customer charge")).toHaveText("0 USD");
  await expect(value("Delivery outcome")).toHaveText("disconnected");
  await page.getByRole("tab", { name: "Raw response / Diagnostics" }).click();
  await expect(page.getByText("safe_retry")).toBeVisible();
  await expect(value("Priority")).toHaveText("0");
  await expect(value("Selection method")).toHaveText("Weighted round-robin");
  await expect(value("Failure type")).toHaveText("Connection failed");
  await expect(value("Failure scope")).toHaveText("Network path");
  await expect(value("Cooldown until")).toContainText(":30");
  await expect(page.getByText("Same failed network path").locator("..")).toHaveText(/2$/);
  await expect(page.getByText("Retry on another path")).toBeVisible();
  await expect(page.getByRole("heading", { name: "Attempt 2" })).toBeVisible();
  await expect(page.getByText("Response size")).toHaveCount(0);
  await expect(value("First event (TTFE)")).toHaveText("0 ms");
  await expect(value("First output (TTFT)")).toHaveText("—");
  await page.evaluate(() => localStorage.setItem("ai-gateway-console.locale", "zh-CN"));
  await page.setViewportSize({ width: 390, height: 844 });
  await page.reload();
  await expect(page.getByText("0 USD").first()).toBeVisible();
  await page.getByRole("tab", { name: "原始响应 / 诊断" }).click();
  await expect(page.getByRole("heading", { name: "第 2 次尝试" })).toBeVisible();
  await expect(value("断连后读取")).toHaveText("42 ms");
  await expect(value("半开试探")).toHaveText("网络路径");
  await expect(value("停止原因")).toHaveText("正在排空上游响应");
  await expect(page.getByText("换路径重试")).toBeVisible();
  await expect(value("排除项中最早可重试时间（不保证届时可用）")).toContainText(":12");
  expect(await page.getByRole("tabpanel").evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(
    true,
  );
});

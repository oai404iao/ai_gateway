import { expect, test, type Page } from "@playwright/test";
import { E2E_CAPABILITY_ETAG, E2E_CHANNEL_ETAG, E2E_MODEL, mockConsoleApi } from "./mock-api";

async function prepare(page: Page) {
  await mockConsoleApi(page);
  await page.setViewportSize({ width: 1440, height: 1000 });
  await page.goto("/login");
  const emailInput = page.getByLabel("Email", { exact: true });
  await expect(emailInput).toBeVisible();
  await emailInput.fill("admin@example.com");
  await page.getByLabel("Password", { exact: true }).fill("correct-horse-battery-staple");
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  await expect(page).toHaveURL("/");
}

test.describe("canonical routing topology", () => {
  test("only the topology shows new-session decisions and retry details", async ({ page }) => {
    await prepare(page);
    await page.evaluate(() => localStorage.setItem("ai-gateway-console.locale", "zh-CN"));
    await page.goto("/admin/routing/channels");
    const table = page.getByRole("table");
    await expect(table.getByRole("columnheader")).toHaveText([
      "名称",
      "渠道组",
      "上游接入",
      "凭证",
      "客户端与会话",
      "已启用",
      "操作",
    ]);
    await expect(table.getByRole("row", { name: /Upstream A/ })).toBeVisible();
    await expect(table).not.toContainText(/gpt-5|Chat Completions|可路由|暂停路由|Credits/);
    expect(await table.evaluate((el) => el.clientWidth <= el.parentElement!.clientWidth)).toBe(
      true,
    );
    await page.setViewportSize({ width: 390, height: 844 });
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
      true,
    );

    await page.setViewportSize({ width: 1440, height: 1000 });
    await page.goto("/admin/routing/topology");
    const ordinary = page.getByRole("row", { name: /Upstream A/ });
    await expect(ordinary.getByRole("cell", { name: "Go", exact: true })).toBeVisible();
    await expect(
      ordinary.getByRole("cell", { name: "可路由 gpt-5 · Chat Completions", exact: true }),
    ).toBeVisible();
    const codex = page.getByRole("row", { name: /Personal Plus/ });
    await expect(codex.getByRole("cell", { name: "Rust", exact: true })).toBeVisible();
    await expect(codex).toContainText("依据订阅额度路由");
    await expect(codex).toContainText("依据额外 Credits 路由");
    await expect(codex).toContainText("订阅额度已耗尽，暂停路由");
    await expect(codex).toContainText(
      /busy-model · Responses WebSocket · 请求限速 · 重试时间：2030年/,
    );
  });

  test("transport selection belongs to credentials, not accesses", async ({ page }) => {
    await prepare(page);
    await page.evaluate(() => localStorage.setItem("ai-gateway-console.locale", "zh-CN"));
    await page.goto("/admin/routing/accesses");
    await expect(page.getByRole("row", { name: /General access/ })).toBeVisible();
    await expect(page.getByRole("columnheader", { name: "传输方式" })).toHaveCount(0);
    await page.getByRole("button", { name: "新建接入" }).click();
    await expect(page.getByLabel("Base URL", { exact: true })).toBeVisible();
    await expect(page.getByRole("combobox", { name: "传输方式" })).toHaveCount(0);

    await page.goto("/admin/routing/upstream-credentials?provider=general");
    await page.getByRole("button", { name: "新建凭证" }).click();
    const transport = page.getByRole("combobox", { name: "传输方式" });
    await expect(transport).toContainText("系统默认");
    await transport.press("Enter");
    await expect(page.getByRole("option")).toContainText(["系统默认", "Go", "Rust"]);
    await page.keyboard.press("End");
    await page.keyboard.press("Enter");
    await expect(transport).toContainText("Rust");
  });

  test("the cross-channel catalog action stays usable on narrow and short screens", async ({
    page,
  }) => {
    await prepare(page);
    await page.goto("/admin/routing/channels");
    await page.getByRole("tab", { name: "All channel capabilities" }).click();
    await page.getByRole("checkbox", { name: /Select Upstream A/ }).check();
    const trigger = page.getByRole("button", { name: "Append upstream model" });
    await trigger.focus();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("dialog", { name: "Append upstream model" });
    await expect(dialog).toBeVisible();
    await dialog.getByLabel("Upstream model", { exact: true }).fill("gpt-5");
    await expect(dialog.getByText("Already listed")).toBeVisible();
    await expect(dialog.getByRole("button", { name: "Apply changes" })).toBeDisabled();
    await dialog.getByLabel("Upstream model", { exact: true }).fill("new-wire");
    for (const [width, height] of [
      [1440, 900],
      [390, 844],
      [320, 640],
      [640, 320],
    ]) {
      await page.setViewportSize({ width, height });
      const confirm = dialog.getByRole("button", { name: "Apply changes" });
      await dialog.getByRole("button", { name: "Cancel" }).focus();
      await page.keyboard.press("Tab");
      await expect(confirm).toBeFocused();
      await expect(confirm, `${width}×${height}`).toBeInViewport();
      await expect
        .poll(() => dialog.evaluate((el) => el.scrollWidth <= el.clientWidth + 1))
        .toBe(true);
      expect(
        await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1),
      ).toBe(true);
    }
    await dialog.getByRole("button", { name: "Cancel" }).click();
    await expect(dialog).toHaveCount(0);
    await page.getByRole("tab", { name: "Logical channels" }).click();
    await expect(page).toHaveURL(/\/admin\/routing\/channels\?view=channels$/);
  });

  test("the routing navigation exposes the canonical editors", async ({ page }) => {
    await prepare(page);

    await page
      .getByRole("navigation", { name: "Switch workspace" })
      .getByRole("link", { name: "Admin", exact: true })
      .click();
    await page
      .getByRole("navigation", { name: "Management navigation" })
      .getByRole("link", { name: "Channel configuration" })
      .click();
    await expect(page).toHaveURL(/\/admin\/routing\/channels$/);
    await page.getByRole("tab", { name: "Group configuration" }).click();
    await expect(page.getByRole("heading", { name: "Channel groups" })).toBeVisible();
    await expect(
      page
        .getByRole("tabpanel", { name: "Group configuration" })
        .getByRole("cell", { name: "Standard group", exact: true }),
    ).toBeVisible();

    await page.getByRole("tab", { name: "Logical channels" }).click();
    await expect(page.getByText("Upstream A", { exact: true })).toBeVisible();
    await page.getByRole("combobox", { name: "Channel group" }).click();
    await page.getByRole("option", { name: "Standard group" }).click();
    await expect(page).toHaveURL(/group=/);
    await expect(page.getByRole("heading", { name: "Channel capabilities" })).toHaveCount(0);

    await page.getByText("Upstream A", { exact: true }).click();
    await page.getByRole("button", { name: "Configure body and header transforms" }).click();
    await expect(page.getByRole("heading", { name: "Channel capabilities" })).toBeVisible();
    await expect(page.getByRole("columnheader", { name: "Transports" })).toHaveCount(0);
    await page.getByRole("cell", { name: "Chat Completions", exact: true }).click();
    await expect(page.getByRole("button", { name: "Save capability" })).toBeVisible();
    await expect(page.getByRole("button", { name: "Back to capabilities" })).toBeVisible();
    await expect(page.getByRole("combobox", { name: "Logical channel" })).toBeDisabled();
    await page.getByText("Body and header transforms", { exact: true }).click();
    await page.getByRole("button", { name: "Add request header rule" }).click();
    await page.getByLabel("Header name", { exact: true }).fill("x-test");
    await page.getByLabel("Header value", { exact: true }).fill("browser");
    const capabilityWrite = page.waitForRequest(
      (request) => request.method() === "PUT" && request.url().includes("/routing/capabilities/"),
    );
    await page.getByRole("button", { name: "Save capability" }).click();
    const write = await capabilityWrite;
    expect(write.headers()["if-match"]).toBe(E2E_CAPABILITY_ETAG);
    expect(write.postDataJSON().override_document).toMatchObject({
      api_format: "open_ai_chat_completions",
      request_headers: { set: { "x-test": "browser" } },
    });
    await expect(page.getByText("Capability saved", { exact: true })).toBeVisible();
    await page.setViewportSize({ width: 390, height: 844 });
    await expect(page.getByRole("dialog", { name: "Upstream A" })).toBeVisible();
    await expect
      .poll(() =>
        page.evaluate(
          () => document.documentElement.scrollWidth <= document.documentElement.clientWidth,
        ),
      )
      .toBe(true);
    await page.setViewportSize({ width: 1440, height: 1000 });
    await page.getByRole("button", { name: "Close", exact: true }).click();

    await page
      .getByRole("navigation", { name: "Management navigation" })
      .getByRole("link", { name: "Model configuration" })
      .click();
    await page.getByRole("button", { name: `Edit ${E2E_MODEL.display_name}` }).click();
    const drawer = page.getByRole("complementary", { name: E2E_MODEL.display_name });
    await expect(drawer).toBeVisible();
    await drawer.getByRole("tab", { name: "Operation routing" }).click();
    await drawer.getByRole("button", { name: /Chat Completions/ }).click();
    await expect(drawer.getByRole("button", { name: "Save operation rule" })).toBeVisible();
    await expect(page).toHaveURL(/\/admin\/models\?model=/);
    await page.setViewportSize({ width: 390, height: 844 });
    await expect(page.getByRole("dialog", { name: E2E_MODEL.display_name })).toBeVisible();
    await expect
      .poll(() =>
        page.evaluate(
          () => document.documentElement.scrollWidth <= document.documentElement.clientWidth,
        ),
      )
      .toBe(true);
    await page
      .getByRole("dialog", { name: E2E_MODEL.display_name })
      .getByRole("button", { name: "Close" })
      .click();
    await expect(
      page.getByRole("button", { name: `Edit ${E2E_MODEL.display_name}` }),
    ).toBeVisible();
    await page.getByRole("tab", { name: "Price sync" }).click();
    await expect(page).toHaveURL(/view=prices/);
  });

  test("an administrator edits a channel binding with its ETag", async ({ page }) => {
    await prepare(page);
    await page.goto("/admin/routing/channels");
    await page.getByText("Upstream A", { exact: true }).click();
    await expect(page.getByLabel("Name", { exact: true })).toHaveValue("Upstream A");
    await page.getByRole("button", { name: "Selected clients" }).click();
    await page.getByRole("checkbox", { name: "Pi", exact: true }).check();
    await page.getByRole("switch", { name: "Lock sessions to this channel on entry" }).click();
    await page.getByLabel("Upstream session header").fill("X-Session-Id");
    const filter = page.getByRole("switch", { name: "Filter client metadata" });
    await expect(filter).not.toBeChecked();
    await filter.press("Space");
    await expect(filter).toBeChecked();
    await filter.press("Tab");
    const ua = page.getByLabel("Upstream User-Agent");
    await expect(ua).toBeFocused();
    await ua.fill("  Partner/1.0 (Linux)  ");
    const requestPromise = page.waitForRequest(
      (request) =>
        request.method() === "PUT" && request.url().includes("/routing/logical-channels/"),
    );
    await page.getByRole("button", { name: "Save channel", exact: true }).click();
    const request = await requestPromise;
    expect(request.headers()["if-match"]).toBe(E2E_CHANNEL_ETAG);
    expect(request.postDataJSON()).toMatchObject({
      credential_id: null,
      allowed_clients: ["pi"],
      lock_session: true,
      upstream_session_header: "X-Session-Id",
      filter_client_metadata: true,
      upstream_user_agent: "Partner/1.0 (Linux)",
    });
    await expect(page.getByText("Channel saved", { exact: true })).toBeVisible();
  });

  test("Codex session guidance follows the selected access, not metadata filtering", async ({
    page,
  }) => {
    await prepare(page);
    await page.goto("/admin/routing/logical-channels/new");
    const access = page.getByRole("combobox", { name: "Upstream access" });
    const ua = page.getByLabel("Upstream User-Agent");
    await ua.fill("Partner/1.0");
    await access.click();
    await page.getByRole("option", { name: /Codex access/ }).click();
    await expect(ua).toHaveAccessibleDescription(
      /Codex always uses the User-Agent configured in Codex identity/,
    );
    await expect(ua).toBeDisabled();
    await expect(ua).toHaveValue("Partner/1.0");
    const identity = page.getByText(/keeping required Codex protocol fields/);
    await expect(identity).toBeVisible();
    await page.setViewportSize({ width: 390, height: 844 });
    const filter = page.getByRole("switch", { name: "Filter client metadata" });
    await filter.click();
    await expect(filter).toBeChecked();
    await expect(identity).toBeVisible();
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
      true,
    );
    await access.click();
    await page.getByRole("option", { name: /General access/ }).click();
    await expect(identity).toHaveCount(0);
    await expect(ua).toBeEnabled();
    await expect(ua).toHaveAccessibleDescription(/Optional User-Agent override sent upstream/);
    await expect(ua).toHaveValue("Partner/1.0");
    await expect(filter).toBeChecked();
  });

  test("unified credentials fit the desktop viewport", async ({ page }) => {
    await prepare(page);
    await page.setViewportSize({ width: 1280, height: 900 });
    await page
      .getByRole("navigation", { name: "Switch workspace" })
      .getByRole("link", { name: "Admin", exact: true })
      .click();
    await page
      .getByRole("navigation", { name: "Management navigation" })
      .getByRole("link", { name: "Upstream credentials" })
      .click();
    await page.getByRole("tab", { name: "Codex", exact: true }).click();
    await expect(page.getByText("Personal Plus", { exact: true })).toBeVisible();
    await expect(page.getByRole("button", { name: "Connect account" })).toBeEnabled();
    await expect(page.getByRole("button", { name: "Back to groups" })).toHaveCount(0);
    await expect
      .poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth))
      .toBe(true);
  });
});

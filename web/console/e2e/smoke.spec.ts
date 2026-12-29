import { PROVIDERS, SUBSCRIPTION } from "../src/test/fixtures";
import { expect, test, type Page } from "@playwright/test";
import {
  E2E_ADMIN_USER_GROUP_ID,
  E2E_API_KEY,
  E2E_API_KEY_SECRET,
  E2E_CHANNEL_ETAG,
  E2E_CODEX_CREDENTIAL,
  E2E_CODEX_CREDENTIAL_ID,
  E2E_CODEX_GROUP_ID,
  E2E_MODEL,
  E2E_STANDARD_CHANNEL_ID,
  E2E_ROUTING_GROUP_ID,
  E2E_SYSTEM_REQUEST_LOG,
  E2E_USER,
  mockConsoleApi,
} from "./mock-api";

function topNav(page: Page) {
  return page.getByRole("navigation", { name: "Console navigation" });
}

async function accountPage(page: Page, name: string) {
  await page.getByRole("button", { name: "Account menu" }).click();
  await page.getByRole("menuitem", { name, exact: true }).click();
}

async function managementPage(page: Page, destination: string) {
  await page
    .getByRole("navigation", { name: "Switch workspace" })
    .getByRole("link", { name: "Admin", exact: true })
    .click();
  const nav = page.getByRole("navigation", { name: "Management navigation" });
  await nav.getByRole("link", { name: destination, exact: true }).click();
}

test.describe("Console SPA smoke", () => {
  test("management opens the model workspace and its price sync tab", async ({ page }) => {
    await mockConsoleApi(page);
    await page.setViewportSize({ width: 1440, height: 1000 });
    await page.goto("/login");
    await page.getByLabel(/email/i).fill("admin@example.com");
    await page.getByLabel(/^password$/i).fill("correct-horse-battery-staple");
    await page.getByRole("button", { name: /sign in/i }).click();
    await page
      .getByRole("navigation", { name: "Switch workspace" })
      .getByRole("link", { name: "Admin", exact: true })
      .click();

    await expect(page).toHaveURL(/\/admin\/models$/);
    await expect(
      page.getByRole("heading", { name: "Model configuration", level: 1 }),
    ).toBeVisible();
    await expect(page.getByRole("heading", { level: 1 })).toHaveCount(1);
    await expect(page.getByRole("navigation", { name: "Model routing configuration" })).toHaveCount(
      0,
    );
    await page.getByRole("tab", { name: "Price sync" }).click();
    await expect(page.getByRole("heading", { level: 1 })).toHaveCount(1);
  });

  test("model pricing has prominent entry points and a weekday-aware two-column workspace", async ({
    page,
  }) => {
    await mockConsoleApi(page);
    await page.setViewportSize({ width: 1440, height: 1000 });
    await page.goto("/login");
    await page.getByLabel(/email/i).fill("admin@example.com");
    await page.getByLabel(/^password$/i).fill("correct-horse-battery-staple");
    await page.getByRole("button", { name: /sign in/i }).click();
    await page.goto("/admin/models");
    await page.getByRole("button", { name: `Edit ${E2E_MODEL.display_name}` }).click();

    const drawer = page.getByRole("complementary", { name: E2E_MODEL.display_name });
    await expect(drawer).toBeVisible();
    const pricingTab = drawer.getByRole("tab", {
      name: "Configure pricing",
    });
    await expect(pricingTab).toBeVisible();
    await pricingTab.click();
    await expect(drawer.getByRole("button", { name: /save model pricing/i })).toBeDisabled();
    await page.goto(`/admin/models/${E2E_MODEL.id}/pricing`);

    const basePrices = page.getByText("Base prices", { exact: true });
    const calculator = page.getByRole("heading", {
      name: "Multiplier calculator",
      exact: true,
      level: 2,
    });
    await expect(basePrices).toBeVisible();
    await expect(calculator).toBeVisible();
    const baseBox = await basePrices.boundingBox();
    const calculatorBox = await calculator.boundingBox();
    expect(baseBox).not.toBeNull();
    expect(calculatorBox).not.toBeNull();
    expect(baseBox!.x).toBeLessThan(calculatorBox!.x);

    await expect(page.getByRole("button", { name: "Monday" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    await expect(page.getByRole("button", { name: "Saturday" })).toHaveAttribute(
      "aria-pressed",
      "false",
    );
    await expect(page.getByRole("button", { name: /save model pricing/i })).toBeDisabled();
  });

  test("an administrator permanently deletes a pricing model", async ({ page }) => {
    await mockConsoleApi(page);
    await page.goto("/login");
    await page.getByLabel(/email/i).fill("admin@example.com");
    await page.getByLabel(/^password$/i).fill("correct-horse-battery-staple");
    await page.getByRole("button", { name: /sign in/i }).click();
    await page.goto(`/admin/models/${E2E_MODEL.id}`);

    await page.getByRole("button", { name: "Delete client model" }).click();
    const dialog = page.getByRole("alertdialog", {
      name: "Delete client model?",
    });
    await expect(dialog.getByText(/clears scheduled test pricing references/i)).toBeVisible();
    const deleteRequest = page.waitForRequest(
      (request) =>
        request.url().endsWith(`/console/v1/models/${E2E_MODEL.id}`) &&
        request.method() === "DELETE",
    );
    await dialog.getByRole("button", { name: "Delete client model" }).click();

    const request = await deleteRequest;
    expect(request.headers()["if-match"]).toBe(`"${E2E_MODEL.updated_at}"`);
    await expect(page).toHaveURL(/\/admin\/models$/);
    await expect(page.getByText("Client model deleted")).toBeVisible();
  });

  test("sign-in opens the overview with profile in the account menu", async ({ page }) => {
    await mockConsoleApi(page);
    await page.goto("/login");

    // The login form is visible.
    await expect(page.getByLabel(/email/i)).toBeVisible();
    await expect(page.getByLabel(/^password$/i)).toBeVisible();

    // Submit credentials; the SPA stores the access token and redirects.
    await page.getByLabel(/email/i).fill("admin@example.com");
    await page.getByLabel(/^password$/i).fill("correct-horse-battery-staple");
    await page.getByRole("button", { name: /sign in/i }).click();

    await expect(page).toHaveURL("/");
    await expect(topNav(page).getByRole("link", { name: "Profile" })).toHaveCount(0);
    await accountPage(page, "Profile");
    await expect(page).toHaveURL("/account");
    await expect(page.getByLabel("Display name", { exact: true })).toHaveValue("Initial Admin");
  });

  test("a temporary password is restricted until the user chooses a new password", async ({
    page,
  }) => {
    await mockConsoleApi(page);
    await page.goto("/login");

    await page.getByLabel(/email/i).fill("reset@example.com");
    await page.getByLabel(/^password$/i).fill("AGW-temporary-password");
    await page.getByRole("button", { name: /sign in/i }).click();

    await expect(page).toHaveURL(/\/change-password/);
    await expect(page.getByText("Set a new password")).toBeVisible();
    await page.getByLabel("New password", { exact: true }).fill("new-permanent-password");
    await page.getByLabel("Confirm new password", { exact: true }).fill("new-permanent-password");

    const requestPromise = page.waitForRequest(
      (request) =>
        request.url().endsWith("/console/v1/auth/complete-password-reset") &&
        request.method() === "POST",
    );
    await page.getByRole("button", { name: "Save new password" }).click();
    expect((await requestPromise).postDataJSON()).toEqual({
      new_password: "new-permanent-password",
    });

    await expect(page).toHaveURL("/");
    await expect(topNav(page).getByRole("link", { name: "Overview" })).toHaveAttribute(
      "aria-current",
      "page",
    );
  });

  test("a protected deep link redirects to login when refresh is unauthorized", async ({
    page,
  }) => {
    await mockConsoleApi(page);
    const refresh = page.waitForResponse(
      (response) =>
        response.url().endsWith("/console/v1/auth/refresh") &&
        response.request().method() === "POST",
    );
    await page.goto("/admin/users");
    expect((await refresh).status()).toBe(401);
    await expect(page).toHaveURL(/\/login/);
  });

  test("a user can self-register with a reusable invitation code", async ({ page }) => {
    await mockConsoleApi(page);
    await page.goto("/register");

    await page.getByLabel("Invitation code").fill("COMMUNITY-ACCESS-2026");
    await page.getByLabel("Email").fill("new-user@example.test");
    await page.getByLabel("Display name").fill("New User");
    await page.getByLabel(/^Password$/).fill("correct-horse-battery-staple");
    await page.getByLabel("Confirm password").fill("correct-horse-battery-staple");

    const requestPromise = page.waitForRequest(
      (request) =>
        request.url().endsWith("/console/v1/auth/register") && request.method() === "POST",
    );
    await page.getByRole("button", { name: "Create account" }).click();
    const request = await requestPromise;
    expect(request.postDataJSON()).toEqual({
      invitation_code: "COMMUNITY-ACCESS-2026",
      email: "new-user@example.test",
      display_name: "New User",
      password: "correct-horse-battery-staple",
    });
    await expect(page).toHaveURL("/");
    await accountPage(page, "Profile");
    await expect(page.getByLabel("Display name", { exact: true })).toHaveValue("New User");
    await expect(page.getByText("new-user@example.test", { exact: true })).toBeVisible();
    await expect(page.getByRole("link", { name: "Users", exact: true })).toHaveCount(0);
  });

  test("the login UI switches to Simplified Chinese and retains the preference", async ({
    page,
  }) => {
    await mockConsoleApi(page);
    await page.goto("/login");

    await expect(page.getByRole("button", { name: "Sign in" })).toBeVisible();
    await page.getByRole("button", { name: "Language" }).click();
    await page.getByRole("menuitemradio", { name: "简体中文" }).click();
    await expect(page.getByRole("button", { name: "登录" })).toBeVisible();
    await expect(page.getByLabel("邮箱")).toBeVisible();
    await expect
      .poll(() => page.evaluate(() => window.localStorage.getItem("ai-gateway-console.locale")))
      .toBe("zh-CN");

    await page.reload();
    await expect(page.getByRole("button", { name: "登录" })).toBeVisible();
  });

  test("API keys stay masked until explicitly revealed", async ({ page }) => {
    await mockConsoleApi(page);
    await page.goto("/login");
    await page.getByLabel(/email/i).fill("admin@example.com");
    await page.getByLabel(/^password$/i).fill("correct-horse-battery-staple");
    await page.getByRole("button", { name: /sign in/i }).click();
    await topNav(page).getByRole("link", { name: "API keys", exact: true }).click();

    await expect(page.getByRole("textbox", { name: "API host" })).toHaveValue(
      "https://api.e2e.example.test/v1",
    );
    const keyValue = page.getByLabel("API key value");
    await expect
      .poll(() =>
        keyValue.evaluate(
          (input: HTMLInputElement) => input.value === "sk-••••••••••••••••••••••••",
        ),
      )
      .toBe(true);
    await page.getByRole("button", { name: "Show full API key" }).click();
    await expect
      .poll(() =>
        keyValue.evaluate(
          (input: HTMLInputElement, secret) => input.value === secret,
          E2E_API_KEY_SECRET,
        ),
      )
      .toBe(true);
  });

  test("a user can permanently delete an API key", async ({ page }) => {
    await mockConsoleApi(page);
    await page.goto("/login");
    await page.getByLabel(/email/i).fill("admin@example.com");
    await page.getByLabel(/^password$/i).fill("correct-horse-battery-staple");
    await page.getByRole("button", { name: /sign in/i }).click();
    await topNav(page).getByRole("link", { name: "API keys", exact: true }).click();
    await page.getByText(E2E_API_KEY.name, { exact: true }).click();
    await expect(page.getByRole("button", { name: "Delete API key" })).toBeVisible();

    await page.getByRole("button", { name: "Delete API key" }).click();
    const deleteRequest = page.waitForRequest(
      (request) =>
        request.url().endsWith(`/console/v1/me/api-keys/${E2E_API_KEY.id}`) &&
        request.method() === "DELETE",
    );
    await page.getByRole("alertdialog").getByRole("button", { name: "Delete API key" }).click();
    const request = await deleteRequest;
    expect(request.headers()["if-match"]).toBe(`"${E2E_API_KEY.updated_at}"`);
    await expect(page).toHaveURL(/\/api-keys$/);
    await expect(page.getByText("API key deleted")).toBeVisible();
  });

  test("channel Credits permission is off by default on a narrow Chinese console", async ({
    page,
  }) => {
    await mockConsoleApi(page);
    await page.goto("/login");
    await page.getByLabel(/email/i).fill("admin@example.com");
    await page.getByLabel(/^password$/i).fill("correct-horse-battery-staple");
    await page.getByRole("button", { name: /sign in/i }).click();
    await expect(page).toHaveURL("/");
    await page.evaluate(() => localStorage.setItem("ai-gateway-console.locale", "zh-CN"));
    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto("/admin/routing/logical-channels/new");
    await expect(page.getByRole("button", { name: "不限", pressed: true })).toBeVisible();
    await page.getByRole("button", { name: "指定客户端" }).click();
    await page.getByRole("button", { name: "全选" }).click();
    await expect(page.getByRole("checkbox", { checked: true })).toHaveCount(9);
    await expect(page.getByRole("switch", { name: "进入后锁定渠道" })).toHaveAccessibleDescription(
      /不接收缺少会话 ID 的业务请求/,
    );
    await expect(page.getByLabel("上游会话 Header")).toHaveValue("");
    const control = page.getByRole("switch", { name: "允许使用额外 Credits" });
    await expect(control).not.toBeChecked();
    await expect(control).toHaveAccessibleDescription(
      "开启后，若有可用 Credits，新会话在达到本地阈值后仍可依据订阅额度路由。订阅额度耗尽或冷却时，可改用 Credits 作为路由依据。实际扣费由供应商决定。",
    );
    await page.locator("#channel-access").click();
    await page.getByRole("option", { name: /General access/ }).click();
    await expect(control).toHaveAccessibleDescription(
      "此开关无法提前判断 Credits 是否可用。实际扣费由供应商决定。",
    );
    await control.click();
    await expect(control).toBeChecked();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
      ),
    ).toBeLessThanOrEqual(1);
  });

  test("an administrator explicitly deletes a logical channel without cascading authority", async ({
    page,
  }) => {
    await mockConsoleApi(page);
    await page.goto("/login");
    await page.getByLabel(/email/i).fill("admin@example.com");
    await page.getByLabel(/^password$/i).fill("correct-horse-battery-staple");
    await page.getByRole("button", { name: /sign in/i }).click();
    await page.goto(`/admin/routing/logical-channels/${E2E_STANDARD_CHANNEL_ID}`);

    await expect(page.getByRole("button", { name: "Delete channel" })).toBeVisible();
    await page.getByRole("button", { name: "Delete channel" }).click();
    const dialog = page.getByRole("alertdialog", { name: "Delete this logical channel?" });
    await expect(dialog).toContainText("Shared accesses and credentials are kept.");

    const deleteRequest = page.waitForRequest(
      (request) =>
        request.url().endsWith(`/console/v1/routing/logical-channels/${E2E_STANDARD_CHANNEL_ID}`) &&
        request.method() === "DELETE",
    );
    await dialog.getByRole("button", { name: "Confirm" }).click();
    const request = await deleteRequest;
    expect(request.headers()["if-match"]).toBe(E2E_CHANNEL_ETAG);
    expect(request.postData()).toBeNull();
    await expect(page).toHaveURL(/\/admin\/routing\/channels$/);
    await expect(page.getByText("Channel deleted")).toBeVisible();
  });

  test("users can only read sanitized subscription quota windows", async ({ page }) => {
    await mockConsoleApi(page);
    await page.goto("/login");
    await page.getByLabel(/email/i).fill(E2E_USER.email);
    await page.getByLabel(/^password$/i).fill("correct-horse-battery-staple");
    await page.getByRole("button", { name: /sign in/i }).click();
    await topNav(page).getByRole("link", { name: "Subscription quotas", exact: true }).click();

    await expect(page).toHaveURL(/\/quotas/);
    await expect(page.getByRole("heading", { name: "Subscription quotas" })).toBeVisible();
    await expect(
      page.getByRole("cell", { name: "Subscription account", exact: true }),
    ).toBeVisible();
    await expect(page.getByRole("main")).not.toContainText(E2E_CODEX_CREDENTIAL_ID);
    await expect(page.getByText("96% used")).toBeVisible();
    await expect(page.getByText("12% used")).toBeVisible();
    await expect(page.getByText("Personal Plus")).toHaveCount(0);
    await expect(page.getByRole("button", { name: /refresh quota/i })).toHaveCount(0);
    await expect(page.getByRole("button", { name: /reset quota/i })).toHaveCount(0);

    const loadedHistory = page.waitForResponse(
      (response) =>
        new URL(response.url()).pathname ===
          `/console/v1/me/quotas/${E2E_CODEX_CREDENTIAL_ID}/history` &&
        response.request().method() === "GET",
    );
    await page
      .getByRole("button", {
        name: "View quota history for Subscription account",
      })
      .click();
    expect((await loadedHistory).ok()).toBe(true);
    await expect(
      page.getByRole("heading", {
        name: "Quota window history for Subscription account",
      }),
    ).toBeVisible();
    await expect(page.getByRole("dialog").getByText("rolling-limit")).toBeVisible();
    await expect(page.getByRole("button", { name: "View costs" })).toHaveCount(0);
  });

  test("administrators grant subscription quota visibility through user groups", async ({
    page,
  }) => {
    await mockConsoleApi(page);
    await page.goto("/login");
    await page.getByLabel(/email/i).fill("admin@example.com");
    await page.getByLabel(/^password$/i).fill("correct-horse-battery-staple");
    await page.getByRole("button", { name: /sign in/i }).click();
    await expect(page).toHaveURL("/");
    await page.evaluate((path) => {
      window.history.pushState({}, "", path);
      window.dispatchEvent(new PopStateEvent("popstate"));
    }, `/admin/user-groups/${E2E_ADMIN_USER_GROUP_ID}`);

    const visibility = page.getByRole("checkbox", {
      name: "Codex subscriptions",
    });
    await expect(visibility).toBeVisible();
    await visibility.click();
    const update = page.waitForRequest(
      (request) =>
        request.url().endsWith(`/console/v1/user-groups/${E2E_ADMIN_USER_GROUP_ID}`) &&
        request.method() === "PUT",
    );
    await page.getByRole("button", { name: "Save user group" }).click();
    expect((await update).postDataJSON()).toEqual({
      name: "Default Administrators",
      description: "Default group for newly invited administrators.",
      default_api_key_policy_id: "00000000-0000-0000-0000-000000000031",
      visible_codex_quota_group_ids: [E2E_CODEX_GROUP_ID],
    });
  });

  test("users can identify and revoke a specific login session", async ({ page }) => {
    await mockConsoleApi(page);
    await page.goto("/login");
    await page.getByLabel(/email/i).fill("admin@example.com");
    await page.getByLabel(/^password$/i).fill("correct-horse-battery-staple");
    await page.getByRole("button", { name: /sign in/i }).click();
    await accountPage(page, "Login sessions");

    await expect(page).toHaveURL(/\/account\/sessions/);
    await expect(page.getByText("Safari 18 · macOS")).toBeVisible();
    await expect(page.getByText("Current device")).toBeVisible();
    await expect(page.getByText("Firefox 128 · Windows")).toBeVisible();

    const requestPromise = page.waitForRequest(
      (request) =>
        request.url().endsWith("/console/v1/me/sessions/00000000-0000-0000-0000-0000000000e2") &&
        request.method() === "DELETE",
    );
    await page.getByRole("button", { name: "Sign out Firefox 128 · Windows" }).click();
    await page
      .getByRole("alertdialog")
      .getByRole("button", { name: "Sign out", exact: true })
      .click();
    await requestPromise;
    await expect(page.getByText("Device signed out")).toBeVisible();
    await expect(page.getByText("Firefox 128 · Windows")).not.toBeVisible();
    await expect(page.getByRole("button", { name: "Sign out this device" })).toBeVisible();

    await page.getByRole("button", { name: "Show history" }).click();
    const firefox = page.getByRole("article").filter({
      has: page.getByRole("heading", { name: /Firefox 128 · Windows/ }),
    });
    await expect(firefox.getByText("Revoked session", { exact: true })).toBeVisible();
  });

  test("administrators can test a proxy draft and inspect its egress IP", async ({ page }) => {
    await mockConsoleApi(page);
    await page.goto("/login");
    await page.getByLabel(/email/i).fill("admin@example.com");
    await page.getByLabel(/^password$/i).fill("correct-horse-battery-staple");
    await page.getByRole("button", { name: /sign in/i }).click();
    await expect(page).toHaveURL("/");
    await page.evaluate((path) => {
      window.history.pushState({}, "", path);
      window.dispatchEvent(new PopStateEvent("popstate"));
    }, "/admin/network/proxies/new");
    await expect(page).toHaveURL(/\/admin\/network\/proxies\/new$/);

    await page.getByLabel("Proxy URL").fill("http://127.0.0.1:8080");
    await page.getByLabel("Username").fill("proxy-user");
    await page.getByLabel("Password").fill("proxy-password");
    const requestPromise = page.waitForRequest(
      (request) =>
        request.url().endsWith("/console/v1/network/proxies/test") && request.method() === "POST",
    );
    await page.getByRole("button", { name: "Test proxy" }).click();
    const request = await requestPromise;

    expect(request.postDataJSON()).toEqual({
      proxy_url: "http://127.0.0.1:8080",
      username: "proxy-user",
      password: "proxy-password",
    });
    await expect(page.getByText("Proxy test result")).toBeVisible();
    await expect(page.getByText("203.0.113.10")).toBeVisible();
    await expect(page.getByText("E2E ISP")).toBeVisible();
  });

  test("system settings categories remain isolated and deep-linked on desktop and mobile", async ({
    page,
  }) => {
    await mockConsoleApi(page);
    await page.goto("/login");
    await page.getByLabel(/email/i).fill("admin@example.com");
    await page.getByLabel(/^password$/i).fill("correct-horse-battery-staple");
    await page.getByRole("button", { name: /sign in/i }).click();
    await expect(page).toHaveURL("/");
    await managementPage(page, "System settings");
    const settingsNav = page.getByRole("navigation", { name: "System settings navigation" });
    await settingsNav.getByRole("link", { name: "Upstream timeouts", exact: true }).click();
    await expect(page).toHaveURL(/\/admin\/system\/upstream$/);
    await expect(page.getByLabel("Connect timeout (seconds)")).toBeVisible();
    await expect(page.getByLabel("Codex originator")).toHaveCount(0);
    await expect(page.getByRole("link", { name: "MCP Servers" })).toHaveCount(0);

    await page.getByLabel("Connect timeout (seconds)").fill("12");
    const saved = page.waitForRequest(
      (request) =>
        request.url().endsWith("/console/v1/system/settings/upstream") &&
        request.method() === "PATCH",
    );
    await page.getByRole("button", { name: "Save system settings" }).click();
    const request = await saved;
    expect(request.postDataJSON().connect_timeout_seconds).toBe(12);
    expect(request.postDataJSON()).not.toHaveProperty("codex");
    expect(request.headers()["if-match"]).toBe('"2026-01-02T00:00:00.000Z"');
    expect(request.postDataJSON()).not.toHaveProperty("mcp");

    await settingsNav.getByRole("link", { name: "API hosts", exact: true }).click();
    await expect(page.getByRole("heading", { level: 1, name: "API hosts" })).toBeVisible();
    await expect(page.getByLabel("Connect timeout (seconds)")).toHaveCount(0);
    await page.reload();
    await expect(settingsNav.getByRole("link", { name: "API hosts", exact: true })).toHaveAttribute(
      "aria-current",
      "page",
    );

    await page.setViewportSize({ width: 390, height: 844 });
    const management = page.getByRole("navigation", { name: "Management navigation" });
    const mobileTree = management.getByRole("button", { name: "Browse management pages" });
    await expect(mobileTree).toHaveAttribute("aria-expanded", "false");
    await mobileTree.click();
    await expect(
      management.getByRole("link", { name: "System settings", exact: true }),
    ).toHaveAttribute("aria-current", "page");
    await mobileTree.click();
    await expect(mobileTree).toHaveAttribute("aria-expanded", "false");
    await settingsNav.getByRole("link", { name: "Runtime maintenance", exact: true }).click();
    await expect(page.getByRole("button", { name: "Reload now" })).toBeVisible();
    await expect(page.getByRole("button", { name: "Save system settings" })).toHaveCount(0);
    await expect(page.getByRole("dialog")).toBeHidden();
  });

  test("administrators browse logical identities and edit canonical groups", async ({ page }) => {
    await mockConsoleApi(page);
    await page.goto("/login");
    await page.getByLabel(/email/i).fill("admin@example.com");
    await page.getByLabel(/^password$/i).fill("correct-horse-battery-staple");
    await page.getByRole("button", { name: /sign in/i }).click();
    await expect(page).toHaveURL("/");
    await page.evaluate((path) => {
      window.history.pushState({}, "", path);
      window.dispatchEvent(new PopStateEvent("popstate"));
    }, "/admin/routing/channels");

    await expect(page).toHaveURL(/\/admin\/routing\/channels$/);
    await expect(page.getByRole("heading", { name: "Logical channels" })).toBeVisible();
    await expect(
      page.getByRole("row").filter({
        has: page.getByRole("cell", { name: "Personal Plus", exact: true }),
      }),
    ).toHaveCount(1);
    await page.goto(`/admin/routing/groups/${E2E_ROUTING_GROUP_ID}`);
    await expect(page.getByLabel("Name", { exact: true })).toHaveValue("Standard group");
    const disableRequest = page.waitForRequest(
      (request) =>
        request.url().endsWith(`/console/v1/routing/groups/${E2E_ROUTING_GROUP_ID}`) &&
        request.method() === "PUT",
    );
    await page.getByRole("switch", { name: "Enabled", exact: true }).click();
    await page.getByRole("button", { name: "Save group" }).click();
    const disable = await disableRequest;
    expect(disable.headers()["if-match"]).toBe('"2026-01-02T00:00:00Z"');
    expect(disable.postDataJSON()).toEqual({
      name: "Standard group",
      enabled: false,
    });
    await page.setViewportSize({ width: 390, height: 844 });
    await expect(page.getByRole("button", { name: "Save group" })).toBeVisible();
    await expect
      .poll(() =>
        page.evaluate(
          () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
        ),
      )
      .toBeLessThanOrEqual(1);
  });

  test("administrators can inspect and batch-update a Codex OAuth credential", async ({ page }) => {
    await mockConsoleApi(page);
    await page.goto("/login");
    await page.getByLabel(/email/i).fill("admin@example.com");
    await page.getByLabel(/^password$/i).fill("correct-horse-battery-staple");
    await page.getByRole("button", { name: /sign in/i }).click();
    await expect(page).toHaveURL("/");
    await page.evaluate((path) => {
      window.history.pushState({}, "", path);
      window.dispatchEvent(new PopStateEvent("popstate"));
    }, "/admin/routing/upstream-credentials");
    await page.getByRole("tab", { name: "Codex", exact: true }).click();
    await expect(page).toHaveURL(/\/admin\/routing\/upstream-credentials\?provider=codex$/);

    await expect(page.getByRole("heading", { name: "Upstream credentials" })).toBeVisible();
    await expect(page.getByRole("button", { name: "Connect account" })).toBeVisible();
    await expect(page.getByText("Personal Plus")).toBeVisible();
    await expect(page.getByText("96% used")).toBeVisible();
    await expect(page.getByText("4.7500 points")).toBeVisible();
    await expect(page.getByText(/priority_pass · 7/)).toBeVisible();
    await expect(page.getByText(/model-alpha · responses/)).toBeVisible();
    await expect(page.getByText("Authentication valid", { exact: true })).toBeVisible();

    const editButton = page.getByRole("button", {
      name: "Edit Personal Plus",
    });
    const historyButton = page.getByRole("button", {
      name: "View quota history for Personal Plus",
    });
    const resetButton = page.getByRole("button", {
      name: "Reset quota with a credit for Personal Plus · reset",
    });
    const quotaButton = page.getByRole("button", {
      name: "Refresh quota for Personal Plus",
    });
    const tokenButton = page.getByRole("button", {
      name: "Refresh token for Personal Plus",
    });
    const deleteButton = page.getByRole("button", {
      name: "Delete Personal Plus",
    });
    for (const [button, label] of [
      [historyButton, "View quota history for Personal Plus"],
      [editButton, "Edit Personal Plus"],
      [resetButton, "Reset quota with a credit for Personal Plus · reset"],
      [quotaButton, "Refresh quota for Personal Plus"],
      [tokenButton, "Refresh token for Personal Plus"],
      [deleteButton, "Delete Personal Plus"],
    ] as const) {
      await button.hover();
      await expect(page.getByText(label, { exact: true })).toBeVisible();
    }

    const [editBox, quotaBox, tokenBox, deleteBox] = await Promise.all([
      editButton.boundingBox(),
      quotaButton.boundingBox(),
      tokenButton.boundingBox(),
      deleteButton.boundingBox(),
    ]);
    expect(editBox).not.toBeNull();
    expect(quotaBox).not.toBeNull();
    expect(tokenBox).not.toBeNull();
    expect(deleteBox).not.toBeNull();
    expect(editBox!.y).toBeLessThan(tokenBox!.y);
    expect(Math.abs(tokenBox!.y - deleteBox!.y)).toBeLessThan(2);

    const refresh = page.waitForRequest(
      (request) =>
        request
          .url()
          .endsWith(
            `/console/v1/routing/upstream-credentials/${E2E_CODEX_CREDENTIAL_ID}/quota/refresh`,
          ) && request.method() === "POST",
    );
    await quotaButton.click();
    await refresh;
    await expect(page.getByText("Quota refreshed.")).toBeVisible();

    const reset = page.waitForRequest(
      (request) =>
        request
          .url()
          .endsWith(
            `/console/v1/routing/upstream-credentials/${E2E_CODEX_CREDENTIAL_ID}/quota/reset`,
          ) && request.method() === "POST",
    );
    await resetButton.click();
    await page.getByRole("alertdialog").getByRole("button", { name: "Cancel" }).click();
    await expect(page.getByRole("alertdialog")).toHaveCount(0);
    await resetButton.click();
    await page.getByRole("button", { name: "Consume reset credit" }).click();
    expect((await reset).postDataJSON()).toEqual({ confirm: true, benefit_id: "reset" });
    await expect(page.getByText("Reset credit consumed. 2 windows reset.")).toBeVisible();
    await expect(page.getByText(/Quota reset · 1/)).toBeVisible();

    await page.getByRole("checkbox", { name: "Select Personal Plus" }).click();
    const batch = page.waitForRequest(
      (request) =>
        request.url().endsWith("/console/v1/routing/upstream-credentials/oauth/batch") &&
        request.method() === "POST",
    );
    await page.getByRole("button", { name: "Disable" }).click();
    expect((await batch).postDataJSON()).toEqual({
      items: [
        {
          id: E2E_CODEX_CREDENTIAL_ID,
          updated_at: "2026-07-29T12:02:00.000Z",
        },
      ],
      operation: "disable",
    });

    await historyButton.click();
    await expect(
      page.getByRole("heading", {
        name: "Quota window history for Personal Plus",
      }),
    ).toBeVisible();
    await expect(page.getByRole("dialog").getByRole("cell", { name: "96% used" })).toBeVisible();
    await expect(page.getByRole("button", { name: "View costs" })).toHaveCount(0);
  });

  test("all users can open the Channel group status page", async ({ page }) => {
    await mockConsoleApi(page);
    await page.goto("/login");
    await page.getByLabel(/email/i).fill("admin@example.com");
    await page.getByLabel(/^password$/i).fill("correct-horse-battery-staple");
    await page.getByRole("button", { name: /sign in/i }).click();
    await topNav(page).getByRole("link", { name: "Channel group status", exact: true }).click();

    await expect(page).toHaveURL(/\/channel-group-status/);
    await expect(page.getByRole("heading", { name: "Channel group status" })).toBeVisible();
    await expect(page.getByText("Model overview")).toBeVisible();
  });

  test("personal analytics stay owner-scoped and system analytics use system pages", async ({
    page,
  }) => {
    await mockConsoleApi(page);
    await page.goto("/login");
    await page.getByLabel(/email/i).fill("admin@example.com");
    await page.getByLabel(/^password$/i).fill("correct-horse-battery-staple");
    await page.getByRole("button", { name: /sign in/i }).click();

    await topNav(page).getByRole("link", { name: "Usage", exact: true }).click();
    await expect(page).toHaveURL(/\/statistics/);
    await page.getByRole("tab", { name: "Personal usage" }).click();
    await expect(page.getByText("Request activity", { exact: true })).toBeVisible();
    await expect(page.getByLabel("6 requests on Jul 27, 2026")).toBeVisible();

    await page.getByRole("tab", { name: "Cost statistics" }).click();
    await expect(
      page
        .getByRole("group", { name: "Chart metric" })
        .getByRole("button", { name: /^Total cost/ }),
    ).toBeVisible();
    await expect(page.getByRole("combobox", { name: "Channel" })).toHaveCount(0);
    await expect(page.getByText("Channel details", { exact: true })).toHaveCount(0);

    await managementPage(page, "Cost statistics");
    await expect(page).toHaveURL(/\/admin\/cost-statistics/);
    await expect(page.getByRole("heading", { name: "Cost statistics" })).toBeVisible();
    await expect(page.getByRole("combobox", { name: "Channel" })).toBeVisible();
    await expect(page.getByText("Channel details", { exact: true })).toBeVisible();
    await expect(page.getByRole("combobox", { name: "OAuth credential" })).toHaveCount(0);
    await page.getByRole("combobox", { name: "Channel" }).click();
    await page.getByRole("option", { name: "Standard group · Upstream A", exact: true }).click();
    const filteredCost = page.waitForRequest((req) => {
      const url = new URL(req.url());
      return (
        url.pathname === "/console/v1/system/statistics/costs" &&
        url.searchParams.get("channel_id") === E2E_STANDARD_CHANNEL_ID
      );
    });
    await page.getByRole("button", { name: "Apply" }).click();
    await filteredCost;

    await page.getByRole("link", { name: "System load" }).click();
    await expect(page).toHaveURL(/\/admin\/system-load/);
    await expect(page.getByRole("heading", { name: "System load" })).toBeVisible();
    await expect(page.getByText("Upstream HTTP pools")).toBeVisible();
    await expect(page.getByText("Accounting Available")).toBeVisible();
    await expect(
      page.getByText("Includes unresolved requests from previous runs and failed settlements."),
    ).toBeVisible();
    await expect(page.getByText("Dropped Total")).toBeVisible();
    await expect(page.getByText("Images edit body spool")).toBeVisible();
    await expect(page.getByText("Host CPU", { exact: true })).toBeVisible();
  });

  test("personal log filters and details work; system logs show clipped upstream names", async ({
    page,
  }) => {
    await mockConsoleApi(page);
    await page.goto("/login");
    await page.getByLabel(/email/i).fill("admin@example.com");
    await page.getByLabel(/^password$/i).fill("correct-horse-battery-staple");
    await page.getByRole("button", { name: /sign in/i }).click();

    await topNav(page).getByRole("link", { name: "Request logs" }).click();
    await expect(page).toHaveURL(/\/usage\/request-logs/);
    const notice = page.getByText(
      "Use request logs to investigate issues. Storage failures may leave gaps in the logs. Settlement records determine actual charges.",
    );
    await expect(notice).toBeVisible();
    await expect(page.getByRole("columnheader", { name: "Started" })).toBeVisible();
    await expect(page.getByRole("columnheader", { name: "Channel group" })).toHaveCount(0);
    await expect(page.getByRole("columnheader", { name: "Client / session" })).toBeVisible();
    await expect(page.getByRole("columnheader", { name: "Channel", exact: true })).toHaveCount(0);
    await expect(page.getByRole("columnheader", { name: "User", exact: true })).toHaveCount(0);
    await expect(page.getByText("Responses", { exact: true })).toBeVisible();
    await expect(page.getByLabel("Reasoning effort: High")).toBeVisible();
    await expect(page.getByLabel("Service tier: priority")).toBeVisible();
    await expect(page.getByLabel("Peak pricing")).toBeVisible();
    await expect(page.getByLabel("TTFT: 120 ms")).toBeVisible();
    await expect(page.getByLabel("Total duration: 1 s")).toBeVisible();
    await expect(page.getByLabel("TPS: 4.55 tok/s")).toBeVisible();

    const waitForPersonalLogQuery = () =>
      page.waitForRequest((request) => {
        const url = new URL(request.url());
        return url.pathname === "/console/v1/me/request-logs" && request.method() === "GET";
      });
    const applyFilters = page.getByRole("button", { name: "Apply" });
    const filterToggle = page.getByRole("button", { name: /^Filters \(/ });
    await filterToggle.click();
    let repeatedQuery = waitForPersonalLogQuery();
    await applyFilters.click();
    await repeatedQuery;
    await filterToggle.click();
    repeatedQuery = waitForPersonalLogQuery();
    await applyFilters.click();
    await repeatedQuery;

    await filterToggle.click();
    await page.getByRole("combobox", { name: "Operation" }).click();
    await page.getByRole("option", { name: "Responses", exact: true }).click();
    const operationQuery = waitForPersonalLogQuery();
    await applyFilters.click();
    expect(new URL((await operationQuery).url()).searchParams.get("api_operation")).toBe(
      "responses",
    );

    await page.getByRole("cell", { name: "gateway-e2e-model" }).click();
    const personalDetail = page.getByRole("complementary", { name: "Request log" });
    await expect(personalDetail).toBeVisible();
    await expect(personalDetail.locator("dt").filter({ hasText: "Completed" })).toBeVisible();
    await expect(personalDetail.getByText("Channel group", { exact: true })).toHaveCount(0);
    await expect(
      personalDetail.getByRole("tab", { name: "Raw response / Diagnostics" }),
    ).toHaveCount(0);
    await expect(
      personalDetail.getByText(E2E_SYSTEM_REQUEST_LOG.session_id, { exact: true }),
    ).toBeVisible();
    await expect(personalDetail.getByText("Channel", { exact: true })).toHaveCount(0);
    await expect(personalDetail.getByText("User", { exact: true })).toHaveCount(0);
    await expect(personalDetail.getByText("Responses", { exact: true })).toBeVisible();
    await personalDetail.getByRole("button", { name: "Close", exact: true }).click();
    await expect(personalDetail).toBeHidden();

    await managementPage(page, "Global request logs");
    await expect(page).toHaveURL(/\/admin\/request-logs/);
    await expect(page.getByRole("columnheader", { name: "User", exact: true })).toBeVisible();
    await expect(page.getByRole("columnheader", { name: "Channel", exact: true })).toBeVisible();
    await expect(notice).toBeVisible();
    const channelName = E2E_SYSTEM_REQUEST_LOG.channel_name;
    const channel = page
      .getByRole("cell", { name: channelName })
      .getByText(channelName, { exact: true });
    await expect(channel).toBeVisible();
    await expect
      .poll(() =>
        channel.evaluate((element) => {
          const style = getComputedStyle(element);
          return (
            element.scrollWidth > element.clientWidth &&
            style.overflowX === "hidden" &&
            style.textOverflow === "ellipsis"
          );
        }),
      )
      .toBe(true);
    await channel.focus();
    await page.keyboard.press("Shift+Tab");
    await page.keyboard.press("Tab");
    await expect(channel).toBeFocused();
    await expect(
      page.getByText(channelName, { exact: true }).filter({ visible: true }),
    ).toHaveCount(2);
    await channel.blur();
    await expect(page.getByRole("cell", { name: "Batch User" })).toBeVisible();
    await page.getByRole("cell", { name: "gateway-e2e-model" }).click();
    const systemDetail = page.getByRole("complementary", { name: "Request log" });
    await expect(systemDetail).toBeVisible();
    await expect(systemDetail.locator("dt").filter({ hasText: "Completed" })).toBeVisible();
    await expect(systemDetail.getByText(channelName, { exact: true })).toBeVisible();
    await expect(systemDetail.getByText("Batch User", { exact: true })).toBeVisible();
    await expect(
      page.getByText("00000000-0000-0000-0000-000000000022", {
        exact: true,
      }),
    ).toHaveCount(0);
    await expect(
      page.getByText("00000000-0000-0000-0000-000000000090", {
        exact: true,
      }),
    ).toHaveCount(0);
  });

  test("regular users can read the spend leaderboard in rank order", async ({ page }) => {
    await mockConsoleApi(page);
    await page.goto("/login");
    await page.getByLabel(/email/i).fill("batch-user@example.test");
    await page.getByLabel(/^password$/i).fill("correct-horse-battery-staple");
    await page.getByRole("button", { name: /sign in/i }).click();
    await topNav(page).getByRole("link", { name: "Spend leaderboard", exact: true }).click();

    await expect(page).toHaveURL(/\/leaderboard/);
    const rankings = page.getByRole("table", { name: "User rankings" });
    await expect(rankings.locator("tbody tr")).toHaveText([
      /Ada Lovelace.*721\.95 USD/,
      /Diego Rivera.*602\.12 USD/,
      /Lin Qiao.*385\.12 USD/,
    ]);
    await expect(rankings.getByText("37.8%", { exact: true })).toBeInViewport();
    await expect(page.getByText("1,912.06 USD")).toBeInViewport();
  });

  test("users choose API key targets and per-key limits", async ({ page }) => {
    await mockConsoleApi(page);
    await page.goto("/login");
    await page.getByLabel(/email/i).fill("admin@example.com");
    await page.getByLabel(/^password$/i).fill("correct-horse-battery-staple");
    await page.getByRole("button", { name: /sign in/i }).click();
    await topNav(page).getByRole("link", { name: "API keys", exact: true }).click();
    await page.getByRole("button", { name: "New API key" }).click();

    await page.getByLabel(/^name$/i).fill("browser key");
    await expect(page.getByText("API Key Policy targets", { exact: true })).toBeVisible();
    await expect(page.getByRole("checkbox", { name: "upstream-a (chat-primary)" })).toHaveCount(0);
    await expect(page.getByRole("checkbox", { name: "images-disabled" })).toHaveCount(0);
    const showDisabled = page.getByRole("checkbox", {
      name: /Show disabled targets/,
    });
    await expect(showDisabled).toBeEnabled();
    await showDisabled.click();
    await expect(page.getByRole("checkbox", { name: "images-disabled" })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
    await page.getByRole("button", { name: "Show individual channels (2)" }).click();
    await expect(page.getByRole("checkbox", { name: "upstream-a (chat-primary)" })).toBeVisible();
    await expect(
      page.getByRole("checkbox", {
        name: "images-disabled-upstream (images-disabled)",
      }),
    ).toHaveAttribute("aria-disabled", "true");
    await page.getByRole("checkbox", { name: "chat-primary", exact: true }).check();
    await page.getByRole("checkbox", { name: "upstream-a (chat-primary)" }).check();
    await page.getByLabel("Requests / minute").fill("45");
    await page.getByLabel("Max concurrent requests").fill("3");
    await page.getByLabel("Quota limit amount").fill("12.50");

    const requestPromise = page.waitForRequest(
      (request) => request.url().endsWith("/console/v1/me/api-keys") && request.method() === "POST",
    );
    await page.getByRole("button", { name: "Create key" }).click();
    const request = await requestPromise;
    expect(request.postDataJSON()).toEqual({
      name: "browser key",
      expires_at: null,
      allowed_group_ids: ["00000000-0000-0000-0000-000000000021"],
      allowed_channel_ids: ["00000000-0000-0000-0000-000000000022"],
      requests_per_minute: 45,
      max_concurrent_requests: 3,
      quota_limit_amount: "12.50",
    });
    await expect(page.getByText("API key created")).toBeVisible();
  });

  test("administrators batch-adjust selected user balances", async ({ page }) => {
    await mockConsoleApi(page);
    await page.goto("/login");
    await page.getByLabel(/email/i).fill("admin@example.com");
    await page.getByLabel(/^password$/i).fill("correct-horse-battery-staple");
    await page.getByRole("button", { name: /sign in/i }).click();
    await managementPage(page, "Users");

    await page.getByRole("checkbox", { name: "Select Batch User" }).check();
    await page.getByRole("button", { name: "Batch edit (1)" }).click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("combobox").nth(3).click();
    await page.getByRole("option", { name: "Increase balance" }).click();
    await dialog.getByLabel("Balance amount").fill("5");

    const requestPromise = page.waitForRequest(
      (request) => request.url().endsWith("/console/v1/users/batch") && request.method() === "POST",
    );
    await dialog.getByRole("button", { name: "Update users" }).click();
    const request = await requestPromise;
    expect(request.postDataJSON()).toEqual({
      items: [
        {
          id: "00000000-0000-0000-0000-000000000090",
          updated_at: "2026-01-02T00:00:00.000Z",
        },
      ],
      changes: {
        balance: {
          operation: "increase",
          amount: "5",
        },
      },
    });
    await expect(page.getByText("Updated 1 users.")).toBeVisible();
  });

  test("administrators manage a user's personal WebSocket setting", async ({ page }) => {
    await mockConsoleApi(page);
    await page.goto("/login");
    await page.getByLabel(/email/i).fill("admin@example.com");
    await page.getByLabel(/^password$/i).fill("correct-horse-battery-staple");
    await page.getByRole("button", { name: /sign in/i }).click();
    await managementPage(page, "Users");
    await page.getByRole("button", { name: `Edit ${E2E_USER.display_name}`, exact: true }).click();
    const properties = page.getByRole("complementary", { name: E2E_USER.display_name });
    await expect(properties.getByLabel("Display name")).toHaveValue(E2E_USER.display_name);
    for (const id of [E2E_USER.id, E2E_USER.user_group_id, E2E_USER.effective_api_key_policy_id]) {
      await expect(properties).not.toContainText(id);
    }
    await expect(properties.getByRole("button", { name: "Save account" })).toBeVisible();
  });

  test("administrators create reusable registration invitation codes", async ({ page }) => {
    await mockConsoleApi(page);
    await page.goto("/login");
    await page.getByLabel(/email/i).fill("admin@example.com");
    await page.getByLabel(/^password$/i).fill("correct-horse-battery-staple");
    await page.getByRole("button", { name: /sign in/i }).click();
    await managementPage(page, "Registration Codes");
    await page.getByRole("button", { name: "New registration code" }).click();

    await page.getByLabel("Name").fill("Community launch");
    await page.getByLabel("Invitation code").fill("COMMUNITY-ACCESS-2026");
    await page.getByLabel("Maximum uses").fill("100");
    await page.getByLabel(/Initial balance/i).fill("25");

    const requestPromise = page.waitForRequest(
      (request) =>
        request.url().endsWith("/console/v1/registration-invitation-codes") &&
        request.method() === "POST",
    );
    await page.getByRole("button", { name: "Create registration code" }).click();
    const request = await requestPromise;
    expect(request.postDataJSON()).toEqual({
      name: "Community launch",
      invitation_code: "COMMUNITY-ACCESS-2026",
      max_uses: 100,
      expires_at: null,
      enabled: true,
      user_group_id: "00000000-0000-0000-0000-000000000101",
      initial_balance_amount: "25",
    });
    await expect(
      page.getByRole("dialog").getByRole("textbox", { name: "Registration invitation code" }),
    ).toHaveValue("COMMUNITY-ACCESS-2026");
  });
});

test("subscription credentials honor the registry on desktop and mobile", async ({ page }) => {
  await mockConsoleApi(page);
  await page.route("**/console/v1/system/providers", (route) =>
    route.fulfill({ json: [...PROVIDERS, SUBSCRIPTION] }),
  );
  await page.route("**/console/v1/routing/upstream-credentials/oauth", (route) =>
    route.fulfill({
      json: [
        { ...E2E_CODEX_CREDENTIAL, provider_kind: SUBSCRIPTION.id, label: "Team subscription" },
      ],
    }),
  );
  await page.goto("/login");
  await page.getByLabel(/email/i).fill("admin@example.com");
  await page.getByLabel(/^password$/i).fill("correct-horse-battery-staple");
  await page.getByRole("button", { name: /sign in/i }).click();
  await expect(page).toHaveURL("/");
  await managementPage(page, "Upstream credentials");
  await page.getByRole("tab", { name: SUBSCRIPTION.display_name }).click();
  await expect(
    page.getByRole("button", { name: "Refresh quota for Team subscription" }),
  ).toBeVisible();
  await expect(page.getByRole("button", { name: /reset quota|import/i })).toHaveCount(0);
  await page.setViewportSize({ width: 390, height: 844 });
  await page.getByRole("button", { name: "Connect account" }).click();
  await expect(
    page.getByRole("dialog", { name: "Connect Test Subscription account" }),
  ).toBeVisible();
  await expect(page.getByLabel("Label", { exact: true })).toBeEditable();
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
    ),
  ).toBeLessThanOrEqual(1);
});

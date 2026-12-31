import { expect, test } from "@playwright/test";
import {
  CHANNEL_CAPABILITY as cap,
  LOGICAL_CHANNEL,
  UPSTREAM_ACCESS,
  UPSTREAM_CREDENTIAL,
} from "../src/test/fixtures";
import { mockConsoleApi } from "./mock-api";
import { signIn } from "./sign-in";

const scriptId = "00000000-0000-0000-0000-000000004321";
const config_schema = {
  type: "object",
  properties: { effort: { type: "string", enum: ["high", "medium"], default: "high" } },
};

test.beforeEach(async ({ page }) => {
  await mockConsoleApi(page);
  for (const [name, json] of Object.entries({
    capabilities: [cap],
    "logical-channels": [LOGICAL_CHANNEL],
    accesses: [{ ...UPSTREAM_ACCESS, provider_kind: "codex" }],
    "upstream-credentials": [{ ...UPSTREAM_CREDENTIAL, kind: "oauth", provider_kind: "codex" }],
  })) {
    await page.route(`**/console/v1/routing/${name}`, (route) => route.fulfill({ json }));
  }
  await signIn(page);
  await expect(page).toHaveURL("/");
});

test("continuation mode survives refresh and can be turned off", async ({ page }) => {
  let settings = cap.settings;
  const path = `/routing/capabilities/${cap.id}`;
  await page.route(`**/console/v1${path}`, (route) => {
    if (route.request().method() === "GET")
      return route.fulfill({ headers: { ETag: '"cap"' }, json: { ...cap, settings } });
    settings = route.request().postDataJSON().settings;
    return route.fulfill({ json: { id: cap.id, correlation_id: scriptId } });
  });
  await page.goto(`/admin${path}`);
  const mode = page.getByRole("combobox", { name: "Upstream continuation" });
  const set = async (label: string) => {
    await mode.click();
    await page.getByRole("option", { name: label, exact: true }).click();
    const put = page.waitForRequest((r) => r.method() === "PUT" && r.url().endsWith(path));
    await page.getByRole("button", { name: "Save capability" }).click();
    expect((await put).headers()["if-match"]).toBe('"cap"');
    await expect(page.getByText("Capability saved")).toBeVisible();
    await page.reload();
    await expect(mode).toContainText(label);
  };
  await set("Observe only");
  expect(settings.responses_continuation).toBe("observe");
  await set("Off");
  expect(settings).toEqual(cap.settings);
});

test("a draft can be previewed, published, bound, disabled and reactivated without mixing revisions", async ({
  page,
}) => {
  let active: number | null = null;
  let revisions = 0;
  let draft = { name: "", source: "", sdk_version: 1 };
  let bindings: { enabled: boolean; script_id: string; config: object }[] = [];
  const writes: string[] = [];
  const checks: string[] = [];
  const etag = () => `"script-${revisions}"`;
  await page.route("**/console/v1/transforms/scripts**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.split("/scripts")[1];
    const script = {
      ...draft,
      id: scriptId,
      active_version: active,
      reference_count: bindings.length,
      has_draft_changes: revisions === 1,
      bindings: bindings.map((b, position) => ({ ...b, position, capability_id: cap.id })),
      updated_at: cap.updated_at,
    };
    const version = {
      script_id: scriptId,
      version: 1,
      source: draft.source,
      sdk_version: 1,
      hooks: ["request"],
      config_schema,
      digest: "sha",
      published_by: scriptId,
      published_at: cap.updated_at,
    };
    if (req.method() === "GET") {
      if (path.endsWith("/versions/1")) return route.fulfill({ json: version });
      if (path.endsWith(scriptId))
        return route.fulfill({ headers: { ETag: etag() }, json: script });
      return route.fulfill({
        json: {
          items: path.endsWith("/versions") ? [version] : draft.name ? [script] : [],
          next_cursor: null,
        },
      });
    }
    if (path) expect(req.headers()["if-match"]).toBe(etag());
    if (new URL(req.url()).searchParams.get("dry_run") === "true") {
      expect(req.postDataJSON()).toEqual({});
      checks.push(path);
      return route.fulfill({ headers: { ETag: etag() }, json: { valid: true } });
    }
    revisions++;
    writes.push(path);
    if (!path) draft = req.postDataJSON();
    else active = path.endsWith("/versions") ? 1 : req.postDataJSON().version;
    return route.fulfill({
      status: req.method() === "POST" ? 201 : 200,
      headers: { ETag: etag() },
      json: { id: scriptId, correlation_id: scriptId, version: active },
    });
  });
  await page.route(`**/console/v1/routing/capabilities/${cap.id}/scripts`, (route) => {
    const req = route.request();
    if (req.method() === "GET")
      return route.fulfill({ headers: { ETag: '"binding"' }, json: { bindings } });
    expect(req.headers()["if-match"]).toBe('"binding"');
    bindings = req.postDataJSON().bindings;
    revisions++;
    return route.fulfill({
      headers: { ETag: '"binding-2"' },
      json: { id: cap.id, correlation_id: scriptId },
    });
  });
  await page.route("**/console/v1/transforms/script-previews", (route) => {
    const input = route.request().postDataJSON();
    expect(route.request().postData()).toContain('"seed":9007199254740993');
    expect(route.request().postData()).toContain(
      '"temperature":0.50,"top_p":0.1234567890123456789',
    );
    expect(input.source).toContain('req.set("reasoning.effort"');
    expect(input.client).toBe("pi");
    expect(input.events).toEqual([{ type: "response.completed" }]);
    return route.fulfill({
      json: {
        operation: "responses",
        target_operation: "responses",
        provider: "codex",
        upstream_model: "gpt-5",
        config_schema,
        bindings: [
          { draft: true, position: 0, enabled: true, effective_enabled: true, hooks: ["request"] },
        ],
        effective: { reasoning: { effort: "high" } },
        changes: [{ stage: "request", path: "/reasoning/effort", after: "high" }],
        pricing_matches: [],
        losses: [],
        logs: [],
        delivery: { events: [], text: "done" },
        continuation: { matched: false, reason: "cold", skipped: 0 },
      },
    });
  });
  await page.goto("/admin/transforms/templates");
  await page.getByRole("link", { name: "JS scripts" }).click();
  await page.getByRole("link", { name: "New script" }).click();
  await page.getByLabel("Script name").fill("Default effort");
  const sample =
    '{"model":"code","input":"hi","seed":9007199254740993,"temperature":0.50,"top_p":0.1234567890123456789}';
  await page.getByLabel("Sample request").fill(sample);
  await page.getByLabel(/ctx.client/).fill("pi");
  await page.getByText("Response and second turn").click();
  await page
    .getByLabel("Upstream response (JSON or SSE)")
    .fill('event: response.completed\ndata: {"type":"response.completed"}\n\ndata: [DONE]\n\n');
  await page.keyboard.press("Control+Enter");
  await expect(page.getByText("/reasoning/effort")).toBeVisible();
  expect(writes).toEqual([]);
  await page.keyboard.press("Control+s");
  await expect(page.getByRole("heading", { name: "Default effort" })).toBeVisible();
  expect(writes).toEqual([""]);
  await expect(page.getByLabel(/ctx.client/)).toHaveValue("pi");
  await expect(page.getByLabel("Sample request")).toHaveValue(sample);
  const editor = page.getByRole("textbox", { name: "QuickJS" });
  const code = await editor.innerText();
  await editor.locator(".cm-line").filter({ hasText: "ctx.provider" }).click();
  const run = page.waitForResponse("**/console/v1/transforms/script-previews");
  await page.keyboard.press("Control+Enter");
  await run;
  expect(await editor.innerText()).toBe(code);
  await expect(page.getByRole("button", { name: "Save draft" })).toBeDisabled();
  await expect(page.getByRole("button", { name: "Publish draft" })).toBeEnabled();
  const confirm = async (label: string) => {
    await page.getByRole("button", { name: label }).click();
    await page.getByRole("alertdialog").getByRole("button", { name: label }).click();
  };
  await confirm("Publish draft");
  expect(checks).toEqual([`/${scriptId}/versions`]);
  await expect(page.getByText("Active version v1")).toBeVisible();
  await page.getByRole("link", { name: "Manage bindings" }).click();
  await page.getByRole("button", { name: "Append script" }).click();
  await page.getByRole("combobox", { name: "effort", exact: true }).click();
  await page.getByRole("option", { name: "medium" }).click();
  await page.getByRole("button", { name: "Apply bindings" }).click();
  await expect(page.getByRole("heading", { name: "Default effort" })).toBeVisible();
  expect(bindings).toEqual([{ script_id: scriptId, enabled: true, config: { effort: "medium" } }]);
  await confirm("Disable globally");
  await expect(page.getByText("Inactive", { exact: true })).toBeVisible();
  await page.getByRole("tab", { name: "Versions" }).click();
  await page.locator("summary").filter({ hasText: /^v1 ·/ }).click();
  await confirm("Activate v1");
  await expect(page.getByText("Active version v1")).toBeVisible();
  await page.setViewportSize({ width: 390, height: 844 });
  await page.getByRole("tab", { name: "Offline preview" }).click();
  await expect(page.getByRole("button", { name: "Run sample" })).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
});

test("a conflicting save keeps the editor and its reviewed ETag", async ({ page }) => {
  const attempts: string[] = [];
  await page.route(`**/console/v1/transforms/scripts/${scriptId}`, (route) => {
    if (route.request().method() === "GET")
      return route.fulfill({
        headers: { ETag: attempts.length ? '"new"' : '"reviewed"' },
        json: {
          id: scriptId,
          name: "Saved",
          source: "transform({});",
          sdk_version: 1,
          bindings: [],
          active_version: null,
          has_draft_changes: true,
          reference_count: 0,
        },
      });
    attempts.push(route.request().headers()["if-match"]);
    return route.fulfill({ status: 409, json: { error: "configuration changed" } });
  });
  await page.route("**/console/v1/transforms/scripts?*", (route) =>
    route.fulfill({ json: { items: [], next_cursor: null } }),
  );
  await page.route(`**/console/v1/routing/capabilities/${cap.id}/scripts`, (route) =>
    route.fulfill({ headers: { ETag: '"binding"' }, json: { bindings: [] } }),
  );
  await page.goto(`/admin/transforms/scripts/${scriptId}`);
  await page.getByLabel("Script name").fill("Local changes");
  await page.keyboard.press("Control+s");
  await expect(page.getByText(/Copy your edits/)).toBeVisible();
  await expect(page.getByLabel("Script name")).toHaveValue("Local changes");
  await expect(page.getByRole("button", { name: "Publish draft" })).toBeDisabled();
  expect(attempts).toEqual(['"reviewed"']);
});

test("Gemini SSE comes from the URL, not the body, and preview errors link to code", async ({
  page,
}) => {
  await page.route("**/console/v1/transforms/scripts?*", (route) =>
    route.fulfill({ json: { items: [], next_cursor: null } }),
  );
  await page.route(`**/console/v1/routing/capabilities/${cap.id}/scripts`, (route) =>
    route.fulfill({ headers: { ETag: '"binding"' }, json: { bindings: [] } }),
  );
  await page.route("**/console/v1/transforms/script-previews", (route) =>
    route.fulfill({
      status: 422,
      json: { error: "invalid hook", stage: "request", line: 2, column: 3 },
    }),
  );
  await page.goto("/admin/transforms/scripts/new");
  await page.getByRole("combobox", { name: "Source operation" }).click();
  await page.getByRole("option", { name: "Gemini GenerateContent" }).click();
  await page.getByRole("combobox", { name: "Gemini URL method" }).click();
  await page.getByRole("option", { name: "streamGenerateContent?alt=sse" }).click();
  const req = page.waitForRequest("**/console/v1/transforms/script-previews");
  await page.getByRole("button", { name: "Run sample" }).click();
  const input = (await req).postDataJSON();
  expect(input.operation).toBe("gemini_generate_content");
  expect(input.stream).toBe(true);
  expect(input.request).not.toHaveProperty("stream");
  expect(input).not.toHaveProperty("client");
  await page.getByRole("button", { name: "Line 2, column 3" }).click();
  await expect(page.getByRole("textbox", { name: "QuickJS" })).toBeFocused();
});

test("binding incompatibility is reported before publish confirmation", async ({ page }) => {
  const path = `**/console/v1/transforms/scripts/${scriptId}`;
  await page.route("**/console/v1/transforms/scripts?*", (route) =>
    route.fulfill({ json: { items: [], next_cursor: null } }),
  );
  await page.route(`**/console/v1/routing/capabilities/${cap.id}/scripts`, (route) =>
    route.fulfill({
      headers: { ETag: '"binding"' },
      json: { bindings: [{ script_id: scriptId, enabled: true, config: { effort: "medium" } }] },
    }),
  );
  await page.route(path, (route) =>
    route.fulfill({
      headers: { ETag: '"checked"' },
      json: {
        id: scriptId,
        name: "Effort",
        source: "transform({});",
        active_version: 1,
        has_draft_changes: true,
        reference_count: 1,
        bindings: [
          { capability_id: cap.id, enabled: true, position: 0, config: { effort: "medium" } },
        ],
      },
    }),
  );
  await page.route(`${path}/versions/1`, (route) =>
    route.fulfill({ json: { source: "transform({request(){}});", config_schema } }),
  );
  const requests: string[] = [];
  await page.route(`${path}/versions*`, (route) => {
    const request = route.request();
    requests.push(new URL(request.url()).search);
    expect(request.headers()["if-match"]).toBe('"checked"');
    return route.fulfill({
      status: 422,
      json: {
        error: `capability ${cap.id} position 0: invalid parameter effort`,
        stage: "config",
        path: "effort",
      },
    });
  });
  await page.goto(`/admin/transforms/scripts/${scriptId}`);
  await page.getByRole("button", { name: "Publish draft" }).click();
  const confirmation = page.getByRole("alertdialog");
  await expect(confirmation.getByRole("alert")).toContainText(
    `config · effort · capability ${cap.id} position 0`,
  );
  await expect(confirmation.getByRole("button", { name: "Publish draft" })).toBeDisabled();
  expect(requests).toEqual(["?dry_run=true"]);
});

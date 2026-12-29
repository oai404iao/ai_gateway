import { cleanup, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import type { ConfigTemplateInput, ProxyTestInput } from "@/api/types";
import { STORAGE_KEY, setCurrentLocale } from "@/app/i18n";
import { CONFIG_TEMPLATE, CONFIG_TEMPLATE_DETAIL, PROXY, PROXY_TEST_RESULT } from "@/test/fixtures";
import { seedAuthenticatedSession, server } from "@/test/msw";
import { renderConsoleApp } from "@/test/render";

beforeEach(seedAuthenticatedSession);

afterEach(() => {
  cleanup();
  window.localStorage.removeItem(STORAGE_KEY);
  setCurrentLocale("en-US");
});

describe("Proxy detail page", () => {
  it("identifies an existing proxy so hidden saved credentials can be reused", async () => {
    let submitted: ProxyTestInput | undefined;
    server.use(
      http.post("/console/v1/network/proxies/test", async ({ request }) => {
        submitted = (await request.json()) as ProxyTestInput;
        return HttpResponse.json(PROXY_TEST_RESULT);
      }),
    );
    const user = userEvent.setup();
    renderConsoleApp(`/admin/network/proxies/${PROXY.id}`);

    expect(await screen.findByDisplayValue(PROXY.proxy_url)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: /test proxy/i }));

    await screen.findByText(PROXY_TEST_RESULT.ip);
    expect(submitted).toEqual({
      proxy_id: PROXY.id,
      proxy_url: PROXY.proxy_url,
    });
  });

  it("preserves unsaved form edits when window focus triggers a detail refetch", async () => {
    let getCount = 0;
    server.use(
      http.get(`/console/v1/network/proxies/${PROXY.id}`, () => {
        getCount += 1;
        return HttpResponse.json(
          { ...PROXY, name: getCount === 1 ? PROXY.name : "Server updated name" },
          { headers: { etag: `"proxy-etag-${getCount}"` } },
        );
      }),
    );
    const user = userEvent.setup();
    renderConsoleApp(`/admin/network/proxies/${PROXY.id}`);

    const nameInput = await screen.findByDisplayValue(PROXY.name);
    await user.clear(nameInput);
    await user.type(nameInput, "Unsaved local proxy");
    expect(nameInput).toHaveValue("Unsaved local proxy");

    window.dispatchEvent(new Event("visibilitychange"));
    window.dispatchEvent(new Event("focus"));

    await waitFor(() => expect(getCount).toBeGreaterThanOrEqual(2));
    expect(nameInput).toHaveValue("Unsaved local proxy");
  });
});

describe("ConfigTemplateDetailPage", () => {
  it("loads and resubmits the stored template document", async () => {
    let submitted: ConfigTemplateInput | undefined;
    server.use(
      http.put("/console/v1/transforms/templates/:id", async ({ request }) => {
        submitted = (await request.json()) as ConfigTemplateInput;
        return HttpResponse.json({
          id: CONFIG_TEMPLATE.id,
          correlation_id: "66666666-0000-0000-0000-000000000000",
        });
      }),
    );
    const user = userEvent.setup();
    renderConsoleApp(`/admin/transforms/templates/${CONFIG_TEMPLATE.id}`);

    expect(await screen.findByDisplayValue(CONFIG_TEMPLATE.name)).toBeInTheDocument();
    await user.click(screen.getByRole("tab", { name: /json configuration/i }));
    expect(screen.getByLabelText(/transform document json/i)).toHaveValue(
      JSON.stringify(CONFIG_TEMPLATE_DETAIL.document, null, 2),
    );
    await user.click(screen.getByRole("button", { name: /save template/i }));

    await waitFor(() => {
      expect(submitted).toBeDefined();
    });
    expect(submitted?.document).toEqual(CONFIG_TEMPLATE_DETAIL.document);
  });
});

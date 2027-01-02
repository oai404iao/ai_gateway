import { resolveObjectURL } from "node:buffer";
import { describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import type { RequestLogDiagnostics } from "@/api/types";
import { STORAGE_KEY } from "@/app/i18n";
import { I18nProvider } from "@/app/i18n-provider";
import { renderConsoleApp } from "@/test/render";
import { RequestLifecycle } from "./request-lifecycle";
import {
  ADMIN_API_KEY,
  CHANNEL,
  CHANNEL_GROUP,
  CONTROL_PLANE_USER,
  OWN_API_KEY,
  REQUEST_LOG,
} from "@/test/fixtures";
import { server, seedAuthenticatedSession, seedUserSession } from "@/test/msw";

async function renderAppAt(path: string) {
  renderConsoleApp(path);
  await act(() => vi.dynamicImportSettled());
}

const tokenLabels = [
  "Input tokens",
  "Uncached input",
  "Cached input",
  "Cache write tokens",
  "Output tokens",
  "Reasoning tokens",
  "Total tokens",
];

describe("RequestLogsView", () => {
  it("compacts usage in the table but keeps the exact token breakdown available", async () => {
    seedUserSession();
    const log = {
      ...REQUEST_LOG,
      input_tokens: 1_234_572,
      cached_input_tokens: 2,
      cache_write_tokens: 3,
      charged_amount: "0.0000008",
    };
    server.use(
      http.get("/console/v1/me/request-logs", () =>
        HttpResponse.json({ items: [log], next_cursor: null }),
      ),
      http.get(`/console/v1/me/request-logs/${log.id}`, () => HttpResponse.json(log)),
    );
    await renderAppAt("/usage/request-logs");
    expect(await screen.findByLabelText("Uncached input: 1,234,567")).toHaveTextContent("1.23M");
    expect(screen.getByLabelText("Cache write tokens: 3")).toHaveTextContent("W 3");
    expect(screen.getByText("<0.00001 USD")).toBeVisible();
    await userEvent.click(screen.getByRole("button", { name: "View details" }));
    const detail = within(
      await screen.findByRole("complementary", { name: `Request log · ${log.client_model}` }),
    );
    expect(
      tokenLabels.map(
        (label) => detail.getByText(label, { selector: "dt" }).nextElementSibling?.textContent,
      ),
    ).toEqual(["1,234,572", "1,234,567", "2", "3", "4", "1", "1,234,576"]);
    expect(detail.queryByText("Error code")).not.toBeInTheDocument();
    expect(detail.queryByText("Error detail")).not.toBeInTheDocument();
  });

  it("labels token subsets in Chinese and keeps a recorded error without an error code", async ({
    onTestFinished,
  }) => {
    seedUserSession();
    localStorage.setItem(STORAGE_KEY, "zh-CN");
    onTestFinished(() => localStorage.removeItem(STORAGE_KEY));
    const log = {
      ...REQUEST_LOG,
      outcome: "failed",
      error_summary: "Stream interrupted",
      cache_write_tokens: 3,
    };
    server.use(
      http.get("/console/v1/me/request-logs", () =>
        HttpResponse.json({ items: [log], next_cursor: null }),
      ),
      http.get(`/console/v1/me/request-logs/${log.id}`, () => HttpResponse.json(log)),
    );
    await renderAppAt("/usage/request-logs");
    expect(await screen.findByText("缓 2")).toBeVisible();
    expect(screen.getByText("写 3")).toBeVisible();
    expect(screen.getByText("思 1")).toBeVisible();
    await userEvent.click(screen.getByRole("button", { name: "查看详情" }));
    const detail = within(
      await screen.findByRole("complementary", { name: `请求日志 · ${log.client_model}` }),
    );
    expect(detail.getByText("错误详情").parentElement).toHaveTextContent(log.error_summary);
    expect(detail.queryByText("错误代码")).not.toBeInTheDocument();
  });

  it("keeps the personal request-log table owner-scoped even for administrators", async () => {
    seedAuthenticatedSession();
    const queries: URLSearchParams[] = [];
    const catalogOnlyModel = "priced/not-in-history";
    const log = {
      ...REQUEST_LOG,
      upstream_model: "upstream-only",
      response_model: "response-only",
    };
    const adminCatalogRequests: string[] = [];
    server.use(
      http.get(
        /\/console\/v1\/(?:models|routing\/profiles|routing\/operation-rules)$/,
        ({ request }) => {
          adminCatalogRequests.push(request.url);
          return HttpResponse.json([]);
        },
      ),
      http.get("/console/v1/model-options", () => HttpResponse.json([catalogOnlyModel])),
      http.get("/console/v1/me/request-logs", ({ request }) => {
        queries.push(new URL(request.url).searchParams);
        return HttpResponse.json({ items: [log], next_cursor: null });
      }),
    );

    const user = userEvent.setup();
    await renderAppAt("/usage/request-logs");

    await screen.findByRole("columnheader", { name: "Started" });
    expect(screen.getAllByRole("columnheader").map((header) => header.textContent)).toEqual([
      "Started",
      "Model",
      "Operation / protocol",
      "Client / session",
      "Outcome",
      "Tokens",
      "Cost",
      "Duration",
      "Actions",
    ]);
    expect(screen.getByText("Chat Completions")).toBeInTheDocument();
    const modelCell = screen.getByRole("cell", { name: /Requested model:/ });
    expect(modelCell).toHaveTextContent(`Requested model: ${log.client_model}`);
    expect(modelCell).toHaveTextContent("Upstream model: upstream-only");
    expect(modelCell).toHaveTextContent("Response model: response-only");
    expect(screen.getByText("SSE")).toBeInTheDocument();
    const session = screen.getByRole("cell", { name: /Client kind:.*other/ });
    expect(session).toHaveTextContent("Session source: none");
    expect(session).toHaveTextContent("Session ID: —");
    expect(within(session).queryByRole("button")).not.toBeInTheDocument();
    expect(screen.queryByText(CHANNEL.name)).not.toBeInTheDocument();
    expect(screen.queryByText(CHANNEL.id)).not.toBeInTheDocument();
    expect(screen.getByLabelText("Uncached input: 10")).toHaveTextContent("10");
    expect(screen.getByLabelText("Cached input: 2")).toHaveTextContent("C 2");
    expect(screen.getByLabelText("Output tokens: 4")).toHaveTextContent("4");
    expect(screen.getByLabelText("Reasoning tokens: 1")).toHaveTextContent("R 1");
    expect(screen.getByLabelText("Reasoning effort: High")).toHaveTextContent("High");
    expect(screen.getByLabelText("Service tier: priority")).toHaveTextContent("priority");
    expect(screen.queryByLabelText("Peak pricing")).not.toBeInTheDocument();
    expect(screen.getByLabelText("TTFT: 100 ms")).toBeVisible();
    expect(screen.getByLabelText("Total duration: 1 s")).toBeVisible();
    expect(screen.getByLabelText("TPS: 4.44 tok/s")).toBeVisible();

    await user.click(screen.getByRole("button", { name: "Filters (0)" }));
    const apiKey = await screen.findByRole("combobox", { name: "API key" });
    await user.click(apiKey);
    await user.click(
      await screen.findByRole("option", {
        name: OWN_API_KEY.name,
      }),
    );

    const model = screen.getByRole("combobox", { name: "Requested model" });
    expect(model).toHaveAccessibleDescription(
      "Choose a priced model or enter the exact model ID from the request.",
    );
    await user.click(model);
    const catalogOption = await screen.findByRole("option", { name: catalogOnlyModel });
    expect(screen.queryByRole("option", { name: log.client_model })).not.toBeInTheDocument();
    expect(screen.queryByRole("option", { name: log.upstream_model })).not.toBeInTheDocument();
    await user.click(catalogOption);

    const operation = screen.getByRole("combobox", { name: "Operation" });
    await user.click(operation);
    await user.click(await screen.findByRole("option", { name: "Chat Completions" }));
    await user.click(screen.getByRole("button", { name: "Apply" }));

    await waitFor(() => {
      expect(
        queries.some(
          (query) =>
            query.get("api_key_id") === OWN_API_KEY.id &&
            query.get("model") === catalogOnlyModel &&
            query.get("api_operation") === REQUEST_LOG.api_operation,
        ),
      ).toBe(true);
    });
    expect(adminCatalogRequests).toEqual([]);
  });

  it("hides request-mode badges when the client did not enable them", async () => {
    seedAuthenticatedSession();
    server.use(
      http.get("/console/v1/me/request-logs", () =>
        HttpResponse.json({
          items: [
            {
              ...REQUEST_LOG,
              reasoning_effort: null,
              upstream_model: REQUEST_LOG.client_model,
              requested_service_tier: "default",
              service_tier: "default",
            },
          ],
          next_cursor: null,
        }),
      ),
    );

    await renderAppAt("/usage/request-logs");

    const modelCell = await screen.findByRole("cell", { name: /Requested model:/ });
    expect(modelCell).toHaveTextContent(`Requested model: ${REQUEST_LOG.client_model}`);
    expect(modelCell).not.toHaveTextContent("Upstream model:");
    expect(modelCell).not.toHaveTextContent("Response model:");
    expect(screen.queryByLabelText(/Reasoning effort:/)).not.toBeInTheDocument();
    expect(screen.queryByLabelText(/Service tier:/)).not.toBeInTheDocument();
  });

  it("surfaces upstream service tier downgrades in the table badge and detail drawer", async () => {
    seedUserSession();
    const downgradedLog = {
      ...REQUEST_LOG,
      id: "11111111-2222-4333-8444-777777777777",
      requested_service_tier: "priority",
      service_tier: "default",
    };
    server.use(
      http.get("/console/v1/me/request-logs", () =>
        HttpResponse.json({ items: [downgradedLog], next_cursor: null }),
      ),
      http.get(`/console/v1/me/request-logs/${downgradedLog.id}`, () =>
        HttpResponse.json(downgradedLog),
      ),
    );

    const user = userEvent.setup();
    await renderAppAt("/usage/request-logs");

    const badge = await screen.findByLabelText("Service tier: priority → default");
    expect(badge).toHaveTextContent("default");
    expect(badge).toHaveAttribute("title", "Service tier: priority → default");

    await user.click(screen.getByText(downgradedLog.client_model));
    const detail = within(await screen.findByRole("complementary", { name: /^Request log · / }));
    const serviceTierField = (await detail.findByText("Service tier", { selector: "dt" }))
      .parentElement;
    expect(serviceTierField).toHaveTextContent("default");
    const requestedServiceTierField = (
      await detail.findByText("Requested service tier", { selector: "dt" })
    ).parentElement;
    expect(requestedServiceTierField).toHaveTextContent("priority");
  });

  it("adds user and channel names only to the system request-log table", async () => {
    seedAuthenticatedSession();
    const queries: URLSearchParams[] = [];
    const historicalModel = "retired/requested-model";
    server.use(
      http.get("/console/v1/model-options", () => HttpResponse.json(["priced/catalog-option"])),
      http.get("/console/v1/request-logs", ({ request }) => {
        queries.push(new URL(request.url).searchParams);
        return HttpResponse.json({ items: [REQUEST_LOG], next_cursor: null });
      }),
    );

    const user = userEvent.setup();
    await renderAppAt("/admin/request-logs");

    await screen.findByRole("columnheader", { name: "Started" });
    expect(screen.getAllByRole("columnheader").map((header) => header.textContent)).toEqual([
      "Started",
      "Model",
      "Operation / protocol",
      "Client / session",
      "Channel",
      "User",
      "Outcome",
      "Tokens",
      "Cost",
      "Duration",
      "Actions",
    ]);
    expect(screen.queryByText(CHANNEL_GROUP.name)).not.toBeInTheDocument();
    expect(screen.getByRole("cell", { name: CHANNEL.name })).toBeInTheDocument();
    expect(screen.getByRole("cell", { name: CONTROL_PLANE_USER.display_name })).toBeInTheDocument();
    expect(screen.queryByText(CHANNEL.id)).not.toBeInTheDocument();
    expect(screen.queryByText(CONTROL_PLANE_USER.id)).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Filters (0)" }));
    const userSelect = await screen.findByRole("combobox", { name: "User" });
    await user.click(userSelect);
    await user.click(
      await screen.findByRole("option", {
        name: `${CONTROL_PLANE_USER.display_name} · ${CONTROL_PLANE_USER.email}`,
      }),
    );

    const apiKeySelect = screen.getByRole("combobox", { name: "API key" });
    await user.click(apiKeySelect);
    await user.click(
      await screen.findByRole("option", {
        name: ADMIN_API_KEY.name,
      }),
    );

    const modelSelect = screen.getByRole("combobox", { name: "Requested model" });
    await user.type(modelSelect, historicalModel);
    await user.tab();
    expect(modelSelect).toHaveValue(historicalModel);
    await user.click(screen.getByRole("button", { name: "Apply" }));

    await waitFor(() => {
      expect(
        queries.some(
          (query) =>
            query.get("user_id") === CONTROL_PLANE_USER.id &&
            query.get("api_key_id") === ADMIN_API_KEY.id &&
            query.get("model") === historicalModel,
        ),
      ).toBe(true);
    });
  });

  it("shows the full long routing name in a tooltip on keyboard focus", async () => {
    seedAuthenticatedSession();
    const longGroupName = "channel-group-name-that-is-long-enough-to-overflow-the-column";
    const longChannelName = "channel-name-that-is-long-enough-to-overflow-the-column";
    const longUserName = "user-name-that-is-long-enough-to-overflow-the-column";
    server.use(
      http.get("/console/v1/request-logs", () =>
        HttpResponse.json({
          items: [
            {
              ...REQUEST_LOG,
              channel_group_name: longGroupName,
              channel_name: longChannelName,
              user_name: longUserName,
            },
          ],
          next_cursor: null,
        }),
      ),
    );

    await renderAppAt("/admin/request-logs");

    const channelName = await screen.findByText(longChannelName);
    expect(screen.queryByText(longGroupName)).not.toBeInTheDocument();
    expect(screen.getByRole("cell", { name: longChannelName })).toBeVisible();
    expect(screen.getByRole("cell", { name: longUserName })).toBeVisible();

    const user = userEvent.setup();
    act(() => channelName.focus());
    await user.tab({ shift: true });
    await user.tab();
    expect(channelName).toHaveFocus();
    await waitFor(() => {
      const fullValue = screen
        .getAllByText(longChannelName)
        .find((element) => element !== channelName);
      expect(fullValue).toBeVisible();
    });
  });

  it("loads administrator request-log details from the admin detail endpoint", async () => {
    seedAuthenticatedSession();
    const log = {
      ...REQUEST_LOG,
      client_kind: "conflict",
      session_source: "ws_resume",
      user_name: "System Request Owner",
      api_format: "open_ai_responses",
      api_operation: "responses",
      request_protocol: "websocket",
      client_model: "detail-model",
      upstream_model: "upstream-detail-model",
      expected_funding_source: "extra_credits",
      actual_funding_source: null,
      credits_cost: "0.000000012300",
      credits_unit: "points",
      allow_extra_credits: true,
      response_model: "reported-detail-model",
      model_rule_id: null,
      channel_group_id: CHANNEL_GROUP.id,
      channel_group_name: CHANNEL_GROUP.name,
      channel_id: CHANNEL.id,
      channel_name: CHANNEL.name,
      outcome: "failed",
      response_status_code: 200,
      ttft_ms: 100,
      total_duration_ms: 1_000,
      input_tokens: 12,
      cached_input_tokens: 2,
      cache_write_tokens: 0,
      output_tokens: 4,
      reasoning_tokens: 1,
      cost_amount: "0.0001",
      calculated_amount: "0.00010000",
      error_code: "provider_error",
      error_summary: "Upstream quota exhausted.\nTry another channel.",
      billed_at: "2026-07-21T06:00:02Z",
    } as const;
    let detailRequests = 0;
    server.use(
      http.get("/console/v1/request-logs", () =>
        HttpResponse.json({ items: [log], next_cursor: null }),
      ),
      http.get("/console/v1/request-logs/:id", ({ params }) => {
        expect(params.id).toBe(log.id);
        detailRequests += 1;
        return HttpResponse.json(log);
      }),
    );

    const user = userEvent.setup();
    await renderAppAt("/admin/request-logs");

    const model = await screen.findByText("detail-model");
    expect(screen.queryByText(log.id.slice(0, 8))).not.toBeInTheDocument();
    const session = screen.getByRole("cell", { name: /conflict/ });
    expect(session).toHaveTextContent("ws_resume");
    expect(within(session).queryByRole("button")).not.toBeInTheDocument();
    await user.click(model);
    expect(await screen.findByLabelText("Request ID")).toHaveTextContent(log.id);
    await screen.findByText("Completed", { selector: "dt" });
    const detailModel = within(
      screen.getByRole("complementary", { name: /^Request log · / }),
    ).getByText("Model", { selector: "dt" }).parentElement;
    expect(detailModel).toHaveTextContent(`Requested model: ${log.client_model}`);
    expect(detailModel).toHaveTextContent(`Upstream model: ${log.upstream_model}`);
    expect(detailModel).toHaveTextContent("Response model: reported-detail-model");
    const sessionField = screen.getByText("Client / session", { selector: "dt" }).parentElement;
    expect(sessionField).toHaveTextContent("Session source: ws_resume");
    expect(sessionField).toHaveTextContent("Session ID: —");
    expect(screen.getByText("Routing basis").parentElement).toHaveTextContent("extra credits");
    expect(screen.getByText("Provider-reported source").parentElement).toHaveTextContent("—");
    expect(screen.getByText("0.0000000123 points")).toBeVisible();
    expect([...document.querySelectorAll("dt")].map((label) => label.textContent)).toEqual([
      "Started",
      "Model",
      "Operation",
      "Protocol",
      "Service tier",
      "Client / session",
      "Channel",
      "Credential",
      "Provider",
      "Allow extra Credits",
      "Routing basis",
      "Provider-reported source",
      "Provider-reported Credits cost",
      "User",
      "Outcome",
      "Tokens",
      ...tokenLabels,
      "Upstream outcome",
      "Delivery outcome",
      "Upstream status",
      "Usage state",
      "Customer charge",
      "Duration",
      "Client status",
      "Error code",
      "Error detail",
      "Completed",
    ]);
    expect(await screen.findByText("provider_error", { selector: "dd" })).toBeInTheDocument();
    expect(await screen.findByText("Responses", { selector: "dd" })).toBeInTheDocument();
    expect(await screen.findByText("WebSocket", { selector: "dd" })).toBeInTheDocument();
    const channelLabel = await screen.findByText("Channel", { selector: "dt" });
    expect(channelLabel.parentElement).toHaveTextContent(CHANNEL.name);
    const userLabel = await screen.findByText("User", { selector: "dt" });
    expect(userLabel.parentElement).toHaveTextContent("System Request Owner");
    const errorMessageLabel = await screen.findByText("Error detail", { selector: "dt" });
    expect(errorMessageLabel.parentElement).toHaveTextContent(
      "Upstream quota exhausted. Try another channel.",
    );
    expect(screen.queryByText(CHANNEL.id)).not.toBeInTheDocument();
    expect(screen.queryByText(log.user_id)).not.toBeInTheDocument();
    expect(detailRequests).toBe(1);
  });

  it("labels standalone web-search request details", async () => {
    seedAuthenticatedSession();
    const log = {
      ...REQUEST_LOG,
      id: "11111111-2222-4333-8444-666666666666",
      api_format: "open_ai_responses",
      api_operation: "web_search",
      request_protocol: "non_stream",
      client_model: "search-model",
    } as const;
    server.use(
      http.get("/console/v1/request-logs", () =>
        HttpResponse.json({ items: [log], next_cursor: null }),
      ),
      http.get("/console/v1/request-logs/:id", () => HttpResponse.json(log)),
    );

    const user = userEvent.setup();
    await renderAppAt("/admin/request-logs");

    await user.click(await screen.findByText("search-model"));
    expect(
      await screen.findByText("Standalone web search", { selector: "dd" }),
    ).toBeInTheDocument();
    expect(await screen.findByText("Non-stream", { selector: "dd" })).toBeInTheDocument();
  });

  it("limits personal details to the standardized owner-visible fields", async () => {
    seedUserSession();
    const ownLog = {
      ...REQUEST_LOG,
      client_kind: "codex",
      session_source: "client_metadata.session_id",
      session_id: "a".repeat(512),
      user_name: "unexpected-request-owner",
      channel_name: "unexpected-upstream-channel",
      billing_mode: "per_image",
      billable_units: "2.000000",
      flat_unit_price: "0.040000000000",
    };
    server.use(
      http.get("/console/v1/me/request-logs", () =>
        HttpResponse.json({ items: [ownLog], next_cursor: null }),
      ),
      http.get("/console/v1/me/request-logs/:id", () => HttpResponse.json(ownLog)),
    );

    const user = userEvent.setup();
    await renderAppAt("/usage/request-logs");

    await screen.findByRole("columnheader", { name: "Started" });
    expect(screen.getAllByRole("columnheader").map((header) => header.textContent)).toEqual([
      "Started",
      "Model",
      "Operation / protocol",
      "Client / session",
      "Outcome",
      "Tokens",
      "Cost",
      "Duration",
      "Actions",
    ]);
    expect(screen.queryByText(CHANNEL_GROUP.name)).not.toBeInTheDocument();
    const session = within(screen.getByRole("cell", { name: /codex/ }));
    expect(session.getByText(ownLog.session_source)).toBeVisible();
    expect(session.getByText(ownLog.session_id)).toBeVisible();
    await user.click(session.getByRole("button", { name: "Copy session ID" }));
    expect(await navigator.clipboard.readText()).toBe(ownLog.session_id);
    expect(screen.queryByLabelText("Request ID")).not.toBeInTheDocument();
    expect(screen.queryByText(ownLog.channel_name)).not.toBeInTheDocument();
    expect(screen.queryByText(ownLog.user_name)).not.toBeInTheDocument();

    await user.click(screen.getByText(REQUEST_LOG.client_model));
    await screen.findByText("Completed", { selector: "dt" });
    expect([...document.querySelectorAll("dt")].map((label) => label.textContent)).toEqual([
      "Started",
      "Model",
      "Operation",
      "Protocol",
      "Service tier",
      "Client / session",
      "Outcome",
      "Tokens",
      ...tokenLabels,
      "Per image",
      "Cost",
      "Duration",
      "HTTP",
      "Completed",
    ]);
    expect(screen.queryByText(CHANNEL_GROUP.name)).not.toBeInTheDocument();
    expect(screen.queryByText("Channel", { selector: "dt" })).not.toBeInTheDocument();
    expect(screen.queryByText("User", { selector: "dt" })).not.toBeInTheDocument();
    const detail = within(screen.getByRole("complementary", { name: /^Request log · / }));
    expect(detail.getByText(ownLog.session_id)).toBeVisible();
    expect(detail.getByText("2 × 0.04 USD")).toBeVisible();
    expect(detail.getByRole("button", { name: "Copy session ID" })).toBeVisible();
    expect(detail.queryByText(ownLog.channel_name)).not.toBeInTheDocument();
    expect(detail.queryByText(ownLog.user_name)).not.toBeInTheDocument();
  });

  it("shows upstream and response models or placeholders in compact rows and mobile details", async () => {
    vi.stubGlobal("innerWidth", 390);
    try {
      seedUserSession();
      const log = {
        ...REQUEST_LOG,
        upstream_model: "mobile-wire",
        response_model: "mobile-response",
      };
      const unknown = {
        ...log,
        id: "f1111111-2222-4333-8444-555555555555",
        started_at: "2026-07-21T06:00:37Z",
        completed_at: "2026-07-21T06:00:38Z",
        request_source: "scheduled_test",
        client_kind: null,
        session_source: null,
        session_id: null,
        upstream_model: null,
        response_model: null,
      };
      server.use(
        http.get("/console/v1/me/request-logs", () =>
          HttpResponse.json({ items: [log, unknown], next_cursor: null }),
        ),
        http.get(`/console/v1/me/request-logs/${unknown.id}`, () => HttpResponse.json(unknown)),
      );
      await renderAppAt("/usage/request-logs");
      const row = await screen.findByRole("row", { name: /mobile-wire/ });
      expect(row).toHaveTextContent(`Requested model: ${log.client_model}`);
      expect(row).toHaveTextContent("Upstream model: mobile-wire");
      expect(row).toHaveTextContent("Response model: mobile-response");
      const rows = screen.getAllByRole("row");
      const missing = rows[rows.length - 1]!;
      expect(missing).not.toHaveTextContent("none");
      expect(
        within(missing).queryByRole("button", { name: "Copy session ID" }),
      ).not.toBeInTheDocument();
      expect(missing).not.toHaveTextContent("Upstream model:");
      expect(missing).not.toHaveTextContent("Response model:");
      await userEvent.click(within(missing).getByRole("button", { name: "View details" }));
      const dialog = await screen.findByRole("dialog", {
        name: `Request log · ${unknown.client_model}`,
      });
      const detail = within(dialog);
      expect(dialog).toHaveAccessibleDescription(/Succeeded .*:37$/);
      expect(detail.getByText("Started", { selector: "dt" }).parentElement).toHaveTextContent(
        /:37$/,
      );
      expect(detail.getByText("Completed", { selector: "dt" }).parentElement).toHaveTextContent(
        /:38$/,
      );
      expect(detail.getByRole("button", { name: "Previous item" })).toBeEnabled();
      expect(detail.getByRole("button", { name: "Close" })).toBeEnabled();
      const model = (await detail.findByText("Model", { selector: "dt" })).parentElement;
      expect(model).toHaveTextContent(`Requested model: ${unknown.client_model}`);
      expect(model).toHaveTextContent("Upstream model: —");
      expect(model).toHaveTextContent("Response model: —");
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("opens an owner-scoped deep link outside the fetched slice and preserves its exact report bounds", async () => {
    seedAuthenticatedSession();
    const end = "2026-07-21T12:59:59.999999Z";
    let listQuery: URLSearchParams | undefined;
    server.use(
      http.get("/console/v1/me/request-logs", ({ request }) => {
        listQuery = new URL(request.url).searchParams;
        return HttpResponse.json({ items: [], next_cursor: null });
      }),
      http.get(`/console/v1/me/request-logs/${REQUEST_LOG.id}`, () =>
        HttpResponse.json(REQUEST_LOG),
      ),
    );
    await renderAppAt(
      `/usage/request-logs?${new URLSearchParams({ id: REQUEST_LOG.id, model: "report-model", started_before: end, api_format: "open_ai_responses", user_id: CONTROL_PLANE_USER.id })}`,
    );
    const detail = within(await screen.findByRole("complementary", { name: /^Request log · / }));
    expect(await detail.findByText(REQUEST_LOG.client_model)).toBeVisible();
    expect(Object.fromEntries(listQuery!)).toEqual({
      limit: "50",
      model: "report-model",
      started_before: end,
      api_format: "open_ai_responses",
    });
    await userEvent.click(detail.getByRole("button", { name: "Close" }));
    expect(new URLSearchParams(window.location.search).get("id")).toBeNull();
  });

  it("forwards AbortSignal to request log queries on unmount", async () => {
    seedAuthenticatedSession();
    let capturedSignal: AbortSignal | undefined;
    server.use(
      http.get("/console/v1/request-logs", ({ request }) => {
        capturedSignal = request.signal;
        return new Promise(() => {});
      }),
    );
    const view = renderConsoleApp("/admin/request-logs");
    await waitFor(() => expect(capturedSignal).toBeDefined());
    expect(capturedSignal?.aborted).toBe(false);
    view.unmount();
    expect(capturedSignal?.aborted).toBe(true);
  });

  it("keeps previous rows while switching outcome and loads user/key filters on demand", async () => {
    seedAuthenticatedSession();
    let usersRequests = 0;
    let apiKeysRequests = 0;
    let resolveFailed!: (value: Response) => void;
    const failedPending = new Promise<Response>((resolve) => {
      resolveFailed = resolve;
    });
    server.use(
      http.get("/console/v1/users", () => {
        usersRequests += 1;
        return HttpResponse.json({ items: [CONTROL_PLANE_USER], next_cursor: null, total: 1 });
      }),
      http.get("/console/v1/api-keys", () => {
        apiKeysRequests += 1;
        return HttpResponse.json({ items: [ADMIN_API_KEY], next_cursor: null, total: 1 });
      }),
      http.get("/console/v1/request-logs", () =>
        HttpResponse.json({ items: [REQUEST_LOG], next_cursor: null }),
      ),
    );

    const user = userEvent.setup();
    await renderAppAt("/admin/request-logs");
    expect(await screen.findByText(REQUEST_LOG.client_model)).toBeVisible();
    expect(usersRequests).toBe(0);
    expect(apiKeysRequests).toBe(0);

    server.use(http.get("/console/v1/request-logs", () => failedPending));
    await user.click(screen.getByRole("button", { name: "Failed" }));
    expect(screen.getByText(REQUEST_LOG.client_model)).toBeVisible();

    resolveFailed(
      HttpResponse.json({
        items: [
          {
            ...REQUEST_LOG,
            id: "e1111111-2222-4333-8444-555555555555",
            client_model: "failed-model",
            outcome: "failed",
          },
        ],
        next_cursor: null,
      }),
    );
    expect(await screen.findByText("failed-model")).toBeVisible();

    await user.click(screen.getByRole("button", { name: "Filters (1)" }));
    expect(usersRequests).toBe(0);
    expect(apiKeysRequests).toBe(0);

    await user.click(await screen.findByRole("combobox", { name: "User" }));
    await waitFor(() => expect(usersRequests).toBe(1));
    await user.keyboard("{Escape}");
    await user.click(await screen.findByRole("combobox", { name: "API key" }));
    await waitFor(() => expect(apiKeysRequests).toBe(1));
  });

  it("paginates with cursor stack and resets cursor when filters change", async () => {
    seedAuthenticatedSession();
    const cursors: (string | null)[] = [];
    const page2Log = {
      ...REQUEST_LOG,
      id: "d1111111-2222-4333-8444-555555555555",
      client_model: "page-two-model",
    };
    server.use(
      http.get("/console/v1/request-logs", ({ request }) => {
        const cursor = new URL(request.url).searchParams.get("cursor");
        cursors.push(cursor);
        if (cursor === "cursor-p2") {
          return HttpResponse.json({ items: [page2Log], next_cursor: null });
        }
        return HttpResponse.json({ items: [REQUEST_LOG], next_cursor: "cursor-p2" });
      }),
    );

    const user = userEvent.setup();
    await renderAppAt("/admin/request-logs");
    expect(await screen.findByText(REQUEST_LOG.client_model)).toBeVisible();

    await user.click(screen.getByRole("button", { name: "Go to next page" }));
    expect(await screen.findByText("page-two-model")).toBeVisible();
    expect(cursors.at(-1)).toBe("cursor-p2");

    await user.click(screen.getByRole("button", { name: "Failed" }));
    await waitFor(() => expect(cursors.at(-1)).toBeNull());
  });

  it("resolves URL user_id and api_key_id via single-record endpoints without listing", async () => {
    seedAuthenticatedSession();
    let userListCalls = 0;
    let keyListCalls = 0;
    server.use(
      http.get("/console/v1/users", () => {
        userListCalls += 1;
        return HttpResponse.json({ items: [], next_cursor: null, total: 0 });
      }),
      http.get("/console/v1/api-keys", () => {
        keyListCalls += 1;
        return HttpResponse.json({ items: [], next_cursor: null, total: 0 });
      }),
      http.get(`/console/v1/users/${CONTROL_PLANE_USER.id}`, () =>
        HttpResponse.json(
          { ...CONTROL_PLANE_USER, display_name: "Resolved User" },
          { headers: { ETag: '"user-etag"' } },
        ),
      ),
      http.get(`/console/v1/api-keys/${ADMIN_API_KEY.id}`, () =>
        HttpResponse.json(
          { ...ADMIN_API_KEY, name: "Resolved Key" },
          { headers: { ETag: '"key-etag"' } },
        ),
      ),
      http.get("/console/v1/request-logs", () =>
        HttpResponse.json({ items: [REQUEST_LOG], next_cursor: null }),
      ),
    );

    await renderAppAt(
      `/admin/request-logs?user_id=${CONTROL_PLANE_USER.id}&api_key_id=${ADMIN_API_KEY.id}`,
    );

    expect(await screen.findByText("User: Resolved User")).toBeVisible();
    expect(await screen.findByText("API key: Resolved Key · Resolved User")).toBeVisible();
    expect(userListCalls).toBe(0);
    expect(keyListCalls).toBe(0);
  });

  it("keeps bridge decisions separate from retention failures when filtering personal logs", async () => {
    seedUserSession();
    const log = {
      ...REQUEST_LOG,
      dispatch: "ws_full",
      bridge_reason: "echo_missing",
      bridge_finish_reason: "sequence_gap",
    };
    const queries: URLSearchParams[] = [];
    server.use(
      http.get("/console/v1/me/request-logs", ({ request }) => {
        queries.push(new URL(request.url).searchParams);
        return HttpResponse.json({ items: [log], next_cursor: null });
      }),
      http.get(`/console/v1/me/request-logs/${log.id}`, () => HttpResponse.json(log)),
    );
    const user = userEvent.setup();
    await renderAppAt("/usage/request-logs?bridge_reason=echo_missing");
    const cell = await screen.findByRole("cell", { name: /SSE · Full WS/ });
    expect(cell).toHaveTextContent("Bridge decision: echo_missing");
    expect(cell).toHaveTextContent("Retention failure: sequence_gap");
    await user.click(screen.getByRole("button", { name: "Filters (1)" }));
    expect(screen.getByLabelText("Bridge decision")).toHaveValue("echo_missing");
    await user.click(screen.getByRole("combobox", { name: "Dispatch" }));
    await user.click(await screen.findByRole("option", { name: "Full WS" }));
    await user.type(screen.getByLabelText("Retention failure"), "sequence_gap");
    await user.click(screen.getByRole("button", { name: "Apply" }));
    const expected = {
      dispatch: "ws_full",
      bridge_reason: "echo_missing",
      bridge_finish_reason: "sequence_gap",
    };
    await waitFor(() => expect(Object.fromEntries(queries.at(-1)!)).toMatchObject(expected));
    expect(Object.fromEntries(new URLSearchParams(window.location.search))).toEqual(expected);
    await user.click(screen.getByRole("button", { name: "Clear filters" }));
    await waitFor(() => expect(queries.at(-1)?.toString()).toEqual("limit=50"));
    await user.click(screen.getByText(log.client_model));
    for (const [label, value] of [
      ["Dispatch", "Full WS"],
      ["Bridge decision", "echo_missing"],
      ["Retention failure", "sequence_gap"],
    ]) {
      const field = await screen.findByText(label, { selector: "dt" });
      expect(field.parentElement).toHaveTextContent(value);
    }
  });

  it("submits local seconds, preserves untouched subsecond bounds and clears both inputs", async () => {
    seedUserSession();
    const end = "2026-07-21T12:59:59.999999Z";
    const queries: URLSearchParams[] = [];
    server.use(
      http.get("/console/v1/me/request-logs", ({ request }) => {
        queries.push(new URL(request.url).searchParams);
        return HttpResponse.json({ items: [], next_cursor: null });
      }),
    );
    const user = userEvent.setup();
    await renderAppAt(`/usage/request-logs?started_before=${end}`);
    await user.click(await screen.findByRole("button", { name: "Filters (1)" }));
    fireEvent.change(screen.getByLabelText("From"), { target: { value: "2026-07-20" } });
    const time = screen.getByLabelText("From (HH:mm:ss)");
    await user.clear(time);
    await user.type(time, "16:42:13");
    await user.click(screen.getByRole("button", { name: "Apply" }));
    await waitFor(() =>
      expect(queries.at(-1)?.get("started_after")).toBe(
        new Date(2026, 6, 20, 16, 42, 13).toISOString(),
      ),
    );
    expect(queries.at(-1)?.get("started_before")).toBe(end);
    await user.click(screen.getByRole("button", { name: "Filters (2)" }));
    fireEvent.change(screen.getByLabelText("From"), { target: { value: "" } });
    expect(screen.getByLabelText("From (HH:mm:ss)")).toHaveValue("");
    await user.click(screen.getByRole("button", { name: "Apply" }));
    await screen.findByRole("button", { name: "Filters (1)" });
    expect(Object.fromEntries(new URLSearchParams(window.location.search))).toEqual({
      started_before: end,
    });
  });

  it("applies quick time-range presets as UTC bounds", async () => {
    seedAuthenticatedSession();
    const queries: URLSearchParams[] = [];
    server.use(
      http.get("/console/v1/request-logs", ({ request }) => {
        queries.push(new URL(request.url).searchParams);
        return HttpResponse.json({ items: [REQUEST_LOG], next_cursor: null });
      }),
    );

    const user = userEvent.setup();
    await renderAppAt("/admin/request-logs");
    expect(await screen.findByText(REQUEST_LOG.client_model)).toBeVisible();

    const preset1h = screen.getByRole("button", { name: "Last 1h" });
    await user.click(preset1h);

    await waitFor(() => {
      const latest = queries.at(-1);
      const after = latest?.get("started_after");
      const before = latest?.get("started_before");
      expect(after).toMatch(/Z$/);
      expect(before).toMatch(/Z$/);
      const diffMs = Date.parse(before!) - Date.parse(after!);
      expect(diffMs).toBeGreaterThanOrEqual(59 * 60_000);
      expect(diffMs).toBeLessThanOrEqual(61 * 60_000);
    });
    expect(preset1h).toHaveAttribute("aria-pressed", "true");
  });

  it("toggles live refresh on and off and schedules 5s auto-refetch while active", async () => {
    seedAuthenticatedSession();
    let requestCount = 0;
    server.use(
      http.get("/console/v1/request-logs", () => {
        requestCount += 1;
        return HttpResponse.json({ items: [REQUEST_LOG], next_cursor: null });
      }),
    );

    const intervalSpy = vi.spyOn(window, "setInterval");
    const clearSpy = vi.spyOn(window, "clearInterval");
    try {
      const user = userEvent.setup();
      await renderAppAt("/admin/request-logs");
      expect(await screen.findByText(REQUEST_LOG.client_model)).toBeVisible();
      const initialCount = requestCount;

      const toggle = screen.getByRole("button", { name: "Auto-refresh (5s)" });
      expect(toggle).toHaveAttribute("aria-pressed", "false");

      await user.click(toggle);
      const pauseToggle = screen.getByRole("button", { name: "Pause live refresh" });
      expect(pauseToggle).toHaveAttribute("aria-pressed", "true");

      const liveCall = intervalSpy.mock.calls.find(([, delay]) => delay === 5_000);
      expect(liveCall).toBeDefined();
      const tick = liveCall![0] as () => void;
      act(() => {
        tick();
      });
      await waitFor(() => expect(requestCount).toBeGreaterThan(initialCount));

      await user.click(pauseToggle);
      expect(screen.getByRole("button", { name: "Auto-refresh (5s)" })).toHaveAttribute(
        "aria-pressed",
        "false",
      );
      expect(clearSpy).toHaveBeenCalled();
    } finally {
      intervalSpy.mockRestore();
      clearSpy.mockRestore();
    }
  });

  it("explains blocked routing without an attempt or unrecognized exclusion text", () => {
    render(
      <I18nProvider>
        <RequestLifecycle
          life={{
            attempts: [],
            attempts_truncated: false,
            routing_stop: "no_candidate",
            excluded: {
              unauthorized: 2,
              client_not_allowed: 1,
              session_required: 1,
              session_locked: 1,
              execution_half_open: 1,
              constructor: 1,
              untrusted_detail: 1,
            },
          }}
        />
      </I18nProvider>,
    );
    expect(screen.getByText("No eligible candidate")).toBeVisible();
    expect(screen.getByText("Not authorized").closest("li")).toHaveTextContent("2");
    expect(screen.getByText("Client not allowed")).toBeVisible();
    expect(screen.getByText("Session ID required")).toBeVisible();
    expect(screen.getByText("This request requires another channel")).toBeVisible();
    expect(screen.getByText("Model execution trial in progress")).toBeVisible();
    expect(screen.getAllByText("Unknown")).toHaveLength(2);
    expect(screen.queryByText("untrusted_detail")).not.toBeInTheDocument();
    expect(screen.queryByText("Attempt 1")).not.toBeInTheDocument();
  });

  it("hides the diagnostics tab from regular users", async () => {
    seedUserSession();
    let diagnosticsRequested = false;
    server.use(
      http.get("/console/v1/me/request-logs", () =>
        HttpResponse.json({ items: [REQUEST_LOG], next_cursor: null }),
      ),
      http.get("/console/v1/me/request-logs/:id", () => HttpResponse.json(REQUEST_LOG)),
      http.get("/console/v1/request-logs/:id/diagnostics", () => {
        diagnosticsRequested = true;
        return HttpResponse.json({ error: "forbidden" }, { status: 403 });
      }),
    );

    const user = userEvent.setup();
    await renderAppAt("/usage/request-logs");
    await user.click(await screen.findByText(REQUEST_LOG.client_model));
    await screen.findByLabelText("Request ID");

    expect(
      screen.queryByRole("tab", { name: "Raw response / Diagnostics" }),
    ).not.toBeInTheDocument();
    expect(diagnosticsRequested).toBe(false);
  });

  it("shows legacy admin diagnostics without client request headers", async () => {
    seedAuthenticatedSession();
    let diagnosticsCalls = 0;
    server.use(
      http.get("/console/v1/request-logs", () =>
        HttpResponse.json({ items: [REQUEST_LOG], next_cursor: null }),
      ),
      http.get("/console/v1/request-logs/:id", () => HttpResponse.json(REQUEST_LOG)),
      http.get("/console/v1/request-logs/:id/diagnostics", () => {
        diagnosticsCalls += 1;
        return HttpResponse.json({
          request_id: REQUEST_LOG.id,
          captured_at: "2026-12-03T02:00:00Z",
          trigger_kind: "usage_clamped",
          client_model: REQUEST_LOG.client_model,
          upstream_model: REQUEST_LOG.upstream_model,
          api_operation: "chat_completion",
          request_protocol: "http_sse",
          outcome: "succeeded",
          upstream_status: 200,
          upstream_headers: [["x-upstream-trace", "trace-999"]],
          upstream_body: '{"id":"cmpl-raw"}',
          upstream_body_encoding: "utf8",
          upstream_body_bytes: 2048,
          upstream_body_truncated: true,
          terminal_frame: "data: [DONE]",
          stream_tail: "tail-chunk",
          usage_diagnostic: { was_clamped: true },
          request_body_bytes: 4096,
          request_body_truncated: true,
          request_body: '{"model":"gpt-5"}',
        });
      }),
    );

    const user = userEvent.setup();
    await renderAppAt("/admin/request-logs");
    await user.click(await screen.findByText(REQUEST_LOG.client_model));
    await screen.findByLabelText("Request ID");

    // Lazy fetch: not requested until tab is clicked.
    expect(diagnosticsCalls).toBe(0);
    await user.click(screen.getByRole("tab", { name: "Raw response / Diagnostics" }));

    expect(await screen.findByText("x-upstream-trace")).toBeVisible();
    expect(screen.queryByText("Client request headers")).not.toBeInTheDocument();
    expect(screen.getByText("trace-999")).toBeVisible();
    expect(screen.getByText('{"id":"cmpl-raw"}')).toBeVisible();
    expect(screen.getByText("Truncated")).toBeVisible();
    expect(screen.getByText("data: [DONE]")).toBeVisible();
    expect(screen.getByText("tail-chunk")).toBeVisible();
    expect(screen.getByText("Request truncated")).toBeVisible();
    expect(screen.getByText('{"model":"gpt-5"}')).toBeVisible();
    expect(screen.getByRole("button", { name: "Copy body" })).toBeVisible();
    expect(screen.getByRole("button", { name: "Download JSON" })).toBeVisible();
  });

  it("shows and downloads repeated client headers separately from the upstream response", async ({
    onTestFinished,
  }) => {
    seedAuthenticatedSession();
    const requestHeaders = [
      ["x-trace", "client-1"],
      ["x-trace", "client-2"],
      ["cookie", "theme=dark; locale=zh"],
    ];
    const diagnostics = {
      request_id: REQUEST_LOG.id,
      captured_at: REQUEST_LOG.started_at,
      trigger_kind: "completed_upstream_capture",
      client_model: REQUEST_LOG.client_model,
      api_operation: REQUEST_LOG.api_operation,
      request_protocol: "http_sse",
      outcome: "succeeded",
      request_headers: requestHeaders,
      upstream_headers: [["x-trace", "upstream"]],
      upstream_body_encoding: "utf8",
      upstream_body_bytes: 0,
      upstream_body_truncated: false,
    } satisfies RequestLogDiagnostics;
    server.use(
      http.get("/console/v1/request-logs/:id", () => HttpResponse.json(REQUEST_LOG)),
      http.get("/console/v1/request-logs/:id/diagnostics", () => HttpResponse.json(diagnostics)),
    );
    const user = userEvent.setup();
    await renderAppAt(`/admin/request-logs?id=${REQUEST_LOG.id}`);
    await user.click(await screen.findByRole("tab", { name: "Raw response / Diagnostics" }));
    const request = await screen.findByRole("table", { name: "Client request headers" });
    expect(
      within(request)
        .getAllByRole("cell")
        .map((cell) => cell.textContent),
    ).toEqual(requestHeaders.flat());
    const response = screen.getByRole("table", { name: "Upstream response headers" });
    expect(within(response).getByText("upstream")).toBeVisible();

    let download: Promise<unknown> | undefined;
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (
      this: HTMLAnchorElement,
    ) {
      download = resolveObjectURL(this.href)?.text().then(JSON.parse);
    });
    onTestFinished(() => click.mockRestore());
    await user.click(screen.getByRole("button", { name: "Download JSON" }));
    await expect(download).resolves.toEqual(diagnostics);
  });

  it("shows a friendly empty state when diagnostics returns 404", async () => {
    seedAuthenticatedSession();
    const secondId = "00000000-0000-0000-0000-000000000099";
    server.use(
      http.get("/console/v1/request-logs", () =>
        HttpResponse.json({
          items: [{ ...REQUEST_LOG, id: secondId }],
          next_cursor: null,
        }),
      ),
      http.get("/console/v1/request-logs/:id", () =>
        HttpResponse.json({ ...REQUEST_LOG, id: secondId }),
      ),
      http.get("/console/v1/request-logs/:id/diagnostics", () =>
        HttpResponse.json({ error: "not_found" }, { status: 404 }),
      ),
    );

    const user = userEvent.setup();
    await renderAppAt(`/admin/request-logs?id=${secondId}`);
    await user.click(await screen.findByRole("tab", { name: "Raw response / Diagnostics" }));
    expect(
      await screen.findByText(
        "No raw response or anomaly diagnostics were recorded for this request.",
      ),
    ).toBeVisible();
  });
});

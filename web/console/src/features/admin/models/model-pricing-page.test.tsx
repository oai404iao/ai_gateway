import { beforeEach, describe, expect, it } from "vitest";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { renderConsoleApp, renderConsolePage } from "@/test/render";
import type { ModelInput } from "@/api/types";
import { MODEL } from "@/test/fixtures";
import { server, seedAuthenticatedSession } from "@/test/msw";
import { ModelPricingPage } from "./model-pricing-page";

function renderPricing() {
  renderConsolePage(`/admin/models/${MODEL.id}/pricing`, <ModelPricingPage id={MODEL.id} />);
}

describe("ModelPricingPage", () => {
  beforeEach(seedAuthenticatedSession);

  it("hides decimal padding without rounding prices or rewriting the draft while typing", async () => {
    const user = userEvent.setup();
    const model = {
      ...MODEL,
      input_unit_price: "0.150000000000",
      output_unit_price: "900719925474.099312345600",
      advanced_billing: {
        ...MODEL.advanced_billing,
        service_tiers: [{ id: "priority", enabled: true, multiplier: "1.250000" }],
      },
    };
    let submitted: ModelInput | undefined;
    server.use(
      http.get("/console/v1/models/:id", () =>
        HttpResponse.json(model, { headers: { ETag: `"${MODEL.updated_at}"` } }),
      ),
      http.put("/console/v1/models/:id", async ({ request }) => {
        submitted = (await request.json()) as ModelInput;
        return HttpResponse.json({ id: MODEL.id, correlation_id: MODEL.id });
      }),
    );
    renderPricing();
    const input = await screen.findByLabelText(/^Input unit price/);
    expect(input).toHaveValue("0.15");
    expect(screen.getByLabelText(/^Reference input unit price/)).toHaveValue("0.15");
    expect(screen.getByLabelText(/^Output unit price/)).toHaveValue("900719925474.0993123456");
    expect(screen.getByLabelText(/^Tier multiplier/)).toHaveValue("1.25");
    expect(screen.getByText("priority 1.25×")).toBeInTheDocument();
    const save = screen.getByRole("button", { name: "Save model pricing" });
    await user.click(input);
    expect(input).toHaveValue("0.15");
    expect(save).toBeDisabled();
    await user.clear(input);
    await user.type(input, "0.0000100");
    expect(input).toHaveValue("0.0000100");
    await user.tab();
    expect(input).toHaveValue("0.00001");
    await user.click(save);
    await waitFor(() => expect(submitted?.input_unit_price).toBe("0.0000100"));
    expect(submitted?.output_unit_price).toBe(model.output_unit_price);
  });

  it.each([
    ["per_image", "Sample images", "3", "0.12", "0.75", "1.5"],
    ["per_second", "Sample seconds", "1.25", "0.05", "0.3125", "1.1234567"],
    ["per_request", "Sample requests", "2", "0.08", "0.5", "1.5"],
  ])(
    "compares saved and draft %s rates without using token prices",
    async (mode, sample, count, saved, draft, invalid) => {
      const user = userEvent.setup();
      const model = { ...MODEL, billing_mode: mode, flat_unit_price: "0.04" };
      server.use(
        http.get("/console/v1/models/:id", () =>
          HttpResponse.json(model, { headers: { ETag: `"${MODEL.updated_at}"` } }),
        ),
      );
      renderPricing();
      const quantity = await screen.findByLabelText(sample);
      expect(screen.queryByLabelText("Uncached input tokens")).not.toBeInTheDocument();
      expect(screen.queryByText("Price unit tokens")).not.toBeInTheDocument();
      expect(screen.queryByText("Multiplier calculator")).not.toBeInTheDocument();
      expect(screen.queryByLabelText(/^Input unit price/)).not.toBeInTheDocument();
      fireEvent.change(quantity, { target: { value: count } });
      expect(screen.getByLabelText("Draft estimate")).toHaveTextContent(`${saved} USD`);
      expect(screen.getByRole("button", { name: "Save model pricing" })).toBeDisabled();
      const rate = screen.getByLabelText(/^Flat unit price/);
      await user.clear(rate);
      expect(screen.getByLabelText("Draft estimate")).toHaveTextContent("—");
      await user.type(rate, "0.25");
      expect(screen.getByLabelText("Draft estimate")).toHaveTextContent(`${draft} USD`);
      expect(screen.getByLabelText("Comparison estimate")).toHaveTextContent(`${saved} USD`);
      fireEvent.change(quantity, { target: { value: invalid } });
      expect(quantity).toHaveAttribute("aria-invalid", "true");
      expect(screen.getByLabelText("Draft estimate")).toHaveTextContent("—");
      expect(screen.getByLabelText("Comparison estimate")).toHaveTextContent("—");
    },
  );

  it("switches the comparison to compatible models and never saves hidden token edits", async () => {
    const user = userEvent.setup();
    const image = {
      ...MODEL,
      id: "image",
      source_model_id: "image-1",
      billing_mode: "per_image",
      flat_unit_price: "0.04",
    };
    let submitted: ModelInput | undefined;
    server.use(
      http.get("/console/v1/models", () => HttpResponse.json([MODEL, image])),
      http.put("/console/v1/models/:id", async ({ request }) => {
        submitted = (await request.json()) as ModelInput;
        return HttpResponse.json({ id: MODEL.id, correlation_id: MODEL.id });
      }),
    );
    renderPricing();
    await user.clear(await screen.findByLabelText("Price unit tokens"));
    await user.clear(screen.getByLabelText(/^Input unit price/));
    await user.click(screen.getByRole("button", { name: "Per second" }));
    expect(await screen.findByText("No saved model uses this billing mode.")).toBeInTheDocument();
    expect(screen.getByLabelText("Comparison estimate")).toHaveTextContent("—");
    await user.click(screen.getByRole("button", { name: "Per image" }));
    await user.type(screen.getByLabelText(/^Flat unit price \(USD \/ image\)/), "0.25");
    expect(screen.getByLabelText("Draft estimate")).toHaveTextContent("0.25 USD");
    expect(screen.getByLabelText("Comparison estimate")).toHaveTextContent("0.04 USD");
    await user.click(screen.getByRole("combobox", { name: "Comparison model" }));
    expect(await screen.findByRole("option", { name: /image-1/ })).toBeVisible();
    expect(screen.queryByRole("option", { name: /gpt-4o-mini/ })).not.toBeInTheDocument();
    await user.keyboard("{Escape}");
    await user.click(screen.getByRole("button", { name: "Save model pricing" }));
    await waitFor(() =>
      expect(submitted).toMatchObject({
        billing_mode: "per_image",
        flat_unit_price: "0.25",
        price_unit_tokens: MODEL.price_unit_tokens,
        input_unit_price: MODEL.input_unit_price,
      }),
    );
  });

  it("counts cache-write tokens at the full standalone rate", async () => {
    renderPricing();
    const write = await screen.findByLabelText(/^Cache write unit price/);
    expect(screen.getByText(/Count each input token once/)).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Uncached input tokens"), { target: { value: "0" } });
    fireEvent.change(screen.getByLabelText("Output tokens"), { target: { value: "0" } });
    fireEvent.change(screen.getByLabelText("Cache write tokens"), { target: { value: "10000" } });
    fireEvent.change(screen.getByLabelText(/^Input unit price/), { target: { value: "3" } });
    fireEvent.change(write, { target: { value: "3.75" } });
    expect(screen.getByLabelText("Draft estimate")).toHaveTextContent("0.0375 USD");
  });

  it("compares draft and saved base rates using their separate token units without saving", async () => {
    const user = userEvent.setup();
    const other = {
      ...MODEL,
      id: "00000000-0000-0000-0000-000000000090",
      source_model_id: "compare-small",
      price_unit_tokens: 1000,
    };
    server.use(http.get("/console/v1/models", () => HttpResponse.json([MODEL, other])));
    renderPricing();
    await user.click(await screen.findByRole("combobox", { name: "Comparison model" }));
    await user.click(
      await screen.findByRole("option", {
        name: `${other.display_name} (${other.source_model_id})`,
      }),
    );
    expect(screen.getByLabelText("Comparison estimate")).toHaveTextContent("2.7 USD");
    expect(screen.getByLabelText("Draft estimate")).toHaveTextContent("0.0027 USD");
    fireEvent.change(screen.getByLabelText("Uncached input tokens"), { target: { value: 20000 } });
    expect(screen.getByLabelText("Draft estimate")).toHaveTextContent("0.0042 USD");
    expect(screen.getByRole("button", { name: "Save model pricing" })).toBeDisabled();
    fireEvent.change(screen.getByLabelText(/^Input unit price/i), { target: { value: "0.25" } });
    expect(screen.getByLabelText("Draft estimate")).toHaveTextContent("0.0062 USD");
    expect(screen.getByLabelText("Comparison estimate")).toHaveTextContent("4.2 USD");
  });

  it("abbreviates the displayed token unit without changing the editable value", async () => {
    renderPricing();
    expect(await screen.findByLabelText("Price unit tokens")).toHaveValue(1_000_000);
    expect(screen.getByText("1M", { selector: "dd" })).toBeInTheDocument();
  });

  it("returns to the originating model workspace tab", async () => {
    const user = userEvent.setup();
    renderConsoleApp(
      `/admin/models/${MODEL.id}/pricing?returnTo=${encodeURIComponent(
        `/admin/models?view=models&model=${MODEL.id}&rule=selected-rule`,
      )}`,
    );

    await user.click(await screen.findByRole("link", { name: "Back to client models" }));
    await waitFor(() => {
      expect(window.location.pathname).toBe("/admin/models");
      expect(new URLSearchParams(window.location.search).get("view")).toBe("models");
      expect(new URLSearchParams(window.location.search).get("model")).toBe(MODEL.id);
      expect(new URLSearchParams(window.location.search).get("rule")).toBe("selected-rule");
    });
  });

  it("calculates exact prices, fills the DeepSeek preset, and preserves model policy", async () => {
    let submitted: ModelInput | undefined;
    let ifMatch: string | null = null;
    const longContextTiers = [
      {
        input_tokens_threshold: 128_000,
        input_unit_price: "0.3",
        cached_input_unit_price: "0.15",
        cache_write_unit_price: "0.6",
        output_unit_price: "0.9",
      },
    ];
    const requestMultipliers = [
      {
        json_pointer: "/reasoning/effort",
        value: "high",
        multiplier: "2",
      },
    ];
    server.use(
      http.get("/console/v1/models/:id", () =>
        HttpResponse.json(
          {
            ...MODEL,
            advanced_billing: {
              long_context_tiers: longContextTiers,
              request_multipliers: requestMultipliers,
            },
          },
          { headers: { ETag: `"${MODEL.updated_at}"` } },
        ),
      ),
      http.put("/console/v1/models/:id", async ({ request }) => {
        submitted = (await request.json()) as ModelInput;
        ifMatch = request.headers.get("if-match");
        return HttpResponse.json({
          id: MODEL.id,
          correlation_id: "33333333-0000-0000-0000-000000000001",
        });
      }),
    );

    const user = userEvent.setup();
    renderPricing();

    const multiplier = await screen.findByLabelText(/calculator multiplier/i);
    await user.clear(multiplier);
    await user.type(multiplier, "1.2");
    await user.click(screen.getByRole("button", { name: /calculate and fill base prices/i }));

    expect(screen.getByLabelText(/^input unit price/i)).toHaveValue("0.18");
    expect(screen.getByLabelText(/^cached input unit price/i)).toHaveValue("0.09");
    expect(screen.getByLabelText(/^cache write unit price/i)).toHaveValue("0.36");
    expect(screen.getByLabelText(/^output unit price/i)).toHaveValue("0.72");

    await user.click(screen.getByRole("button", { name: /use deepseek preset/i }));
    await user.click(screen.getByRole("button", { name: /save model pricing/i }));

    await waitFor(() => expect(submitted).toBeDefined());
    expect(ifMatch).toBe(`"${MODEL.updated_at}"`);
    expect(submitted).toMatchObject({
      source_model_id: MODEL.source_model_id,
      display_name: MODEL.display_name,
      input_unit_price: "0.18",
      cached_input_unit_price: "0.09",
      cache_write_unit_price: "0.36",
      output_unit_price: "0.72",
      advanced_billing: {
        long_context_tiers: longContextTiers,
        request_multipliers: requestMultipliers,
        time_multipliers: [
          {
            start_time: "01:00",
            end_time: "04:00",
            multiplier: "2",
            weekdays: [
              "monday",
              "tuesday",
              "wednesday",
              "thursday",
              "friday",
              "saturday",
              "sunday",
            ],
          },
          {
            start_time: "06:00",
            end_time: "10:00",
            multiplier: "2",
            weekdays: [
              "monday",
              "tuesday",
              "wednesday",
              "thursday",
              "friday",
              "saturday",
              "sunday",
            ],
          },
        ],
      },
    });
    expect(submitted).not.toHaveProperty("source_payload");
  });

  it("rejects overlapping UTC windows before sending an update", async () => {
    let updateCount = 0;
    server.use(
      http.put("/console/v1/models/:id", () => {
        updateCount += 1;
        return HttpResponse.json({
          id: MODEL.id,
          correlation_id: "33333333-0000-0000-0000-000000000002",
        });
      }),
    );

    const user = userEvent.setup();
    renderPricing();

    await screen.findByText(/^base prices$/i, {
      selector: '[data-slot="card-title"]',
    });
    await user.click(screen.getByRole("button", { name: /add window/i }));
    await user.click(screen.getByRole("button", { name: /add window/i }));
    await user.click(screen.getByRole("button", { name: /save model pricing/i }));

    expect(
      await screen.findByText(/utc price windows cannot overlap on the selected weekdays/i),
    ).toBeInTheDocument();
    expect(updateCount).toBe(0);
  });

  it("preserves the exact effective timestamp when only pricing rules change", async () => {
    const preciseTimestamp = "2026-01-01T03:12:49.958123Z";
    let submitted: ModelInput | undefined;
    server.use(
      http.get("/console/v1/models/:id", () =>
        HttpResponse.json(
          { ...MODEL, price_effective_at: preciseTimestamp },
          { headers: { ETag: `"${MODEL.updated_at}"` } },
        ),
      ),
      http.put("/console/v1/models/:id", async ({ request }) => {
        submitted = (await request.json()) as ModelInput;
        return HttpResponse.json({
          id: MODEL.id,
          correlation_id: "33333333-0000-0000-0000-000000000003",
        });
      }),
    );

    const user = userEvent.setup();
    renderPricing();

    await screen.findByText(/^base prices$/i, {
      selector: '[data-slot="card-title"]',
    });
    await user.click(screen.getByRole("button", { name: /use deepseek preset/i }));
    await user.click(screen.getByRole("button", { name: /save model pricing/i }));

    await waitFor(() => expect(submitted).toBeDefined());
    expect(submitted?.price_effective_at).toBe(preciseTimestamp);
  });

  it("refetches a conflicted model and uses the refreshed ETag", async () => {
    let getCount = 0;
    const ifMatches: Array<string | null> = [];
    server.use(
      http.get("/console/v1/models/:id", () => {
        getCount += 1;
        const refreshed = getCount > 1;
        return HttpResponse.json(
          {
            ...MODEL,
            input_unit_price: refreshed ? "9" : MODEL.input_unit_price,
          },
          { headers: { ETag: refreshed ? `"v2"` : `"v1"` } },
        );
      }),
      http.put("/console/v1/models/:id", ({ request }) => {
        ifMatches.push(request.headers.get("if-match"));
        if (ifMatches.length === 1) {
          return HttpResponse.json({ error: "Console operation rejected" }, { status: 409 });
        }
        return HttpResponse.json({
          id: MODEL.id,
          correlation_id: "33333333-0000-0000-0000-000000000004",
        });
      }),
    );

    const user = userEvent.setup();
    renderPricing();

    expect(await screen.findByLabelText(/^input unit price/i)).toHaveValue(MODEL.input_unit_price);
    await user.clear(screen.getByLabelText(/^input unit price/i));
    await user.type(screen.getByLabelText(/^input unit price/i), "2");
    await user.click(screen.getByRole("button", { name: /save model pricing/i }));
    await waitFor(() => expect(screen.getByLabelText(/^input unit price/i)).toHaveValue("9"));

    await user.clear(screen.getByLabelText(/^input unit price/i));
    await user.type(screen.getByLabelText(/^input unit price/i), "8");
    await user.click(screen.getByRole("button", { name: /save model pricing/i }));
    await waitFor(() => expect(ifMatches).toEqual(['"v1"', '"v2"']));
  });

  it("keeps a saved draft visible and disables saving when the latest ETag cannot reload", async () => {
    let failReload = false;
    server.use(
      http.get("/console/v1/models/:id", () => {
        if (failReload) {
          return HttpResponse.json({ error: "Temporary reload failure" }, { status: 503 });
        }
        return HttpResponse.json(
          { ...MODEL, input_unit_price: "2" },
          { headers: { ETag: `"v2"` } },
        );
      }),
      http.put("/console/v1/models/:id", () => {
        failReload = true;
        return HttpResponse.json({
          id: MODEL.id,
          correlation_id: "33333333-0000-0000-0000-000000000005",
        });
      }),
    );

    const user = userEvent.setup();
    renderPricing();

    const inputPrice = await screen.findByLabelText(/^input unit price/i);
    await user.clear(inputPrice);
    await user.type(inputPrice, "3");
    await user.click(screen.getByRole("button", { name: /save model pricing/i }));

    const reload = await screen.findByRole("button", {
      name: /reload latest model/i,
    });
    expect(inputPrice).toHaveValue("3");
    expect(screen.getByRole("button", { name: /save model pricing/i })).toBeDisabled();

    failReload = false;
    await user.click(reload);
    await waitFor(() => expect(inputPrice).toHaveValue("2"));
    expect(screen.queryByRole("button", { name: /reload latest model/i })).not.toBeInTheDocument();
  });

  it("allows equal clock windows on different weekdays and submits weekday selections", async () => {
    let submitted: ModelInput | undefined;
    server.use(
      http.put("/console/v1/models/:id", async ({ request }) => {
        submitted = (await request.json()) as ModelInput;
        return HttpResponse.json({
          id: MODEL.id,
          correlation_id: "33333333-0000-0000-0000-000000000006",
        });
      }),
    );

    const user = userEvent.setup();
    renderPricing();

    await screen.findByText(/^base prices$/i, {
      selector: '[data-slot="card-title"]',
    });
    await user.click(screen.getByRole("button", { name: /add window/i }));
    await user.click(screen.getByRole("button", { name: /weekdays/i }));
    await user.click(screen.getByRole("button", { name: /add window/i }));
    await user.click(screen.getAllByRole("button", { name: /weekend/i }).at(-1)!);
    await user.click(screen.getByRole("button", { name: /save model pricing/i }));

    await waitFor(() => expect(submitted).toBeDefined());
    expect(submitted?.advanced_billing?.time_multipliers).toMatchObject([
      {
        weekdays: ["monday", "tuesday", "wednesday", "thursday", "friday"],
        start_time: "00:00",
        end_time: "01:00",
      },
      {
        weekdays: ["saturday", "sunday"],
        start_time: "00:00",
        end_time: "01:00",
      },
    ]);
  });

  it("defaults legacy windows to every day and requires at least one weekday", async () => {
    let updateCount = 0;
    server.use(
      http.get("/console/v1/models/:id", () =>
        HttpResponse.json(
          {
            ...MODEL,
            advanced_billing: {
              long_context_tiers: [],
              request_multipliers: [],
              time_multipliers: [
                {
                  label: "Legacy peak",
                  start_time: "01:00",
                  end_time: "04:00",
                  multiplier: "2",
                },
              ],
            },
          },
          { headers: { ETag: `"${MODEL.updated_at}"` } },
        ),
      ),
      http.put("/console/v1/models/:id", () => {
        updateCount += 1;
        return HttpResponse.json({
          id: MODEL.id,
          correlation_id: "33333333-0000-0000-0000-000000000007",
        });
      }),
    );

    const user = userEvent.setup();
    renderPricing();

    for (const weekday of [
      "Monday",
      "Tuesday",
      "Wednesday",
      "Thursday",
      "Friday",
      "Saturday",
      "Sunday",
    ]) {
      const toggle = await screen.findByRole("button", { name: weekday });
      expect(toggle).toHaveAttribute("aria-pressed", "true");
      await user.click(toggle);
    }
    await user.click(screen.getByRole("button", { name: /save model pricing/i }));

    expect(await screen.findByText(/select at least one utc weekday/i)).toBeInTheDocument();
    expect(updateCount).toBe(0);
  });

  it("rejects auto as a separately priced service tier", async () => {
    const user = userEvent.setup();
    renderPricing();
    await user.click(await screen.findByRole("button", { name: "Add custom tier" }));
    await user.type(screen.getByLabelText("Service tier ID"), "auto");
    await user.click(screen.getByRole("button", { name: /save model pricing/i }));
    expect(await screen.findByText(/remove auto from service_tiers/i)).toBeInTheDocument();
  });

  it("adds service tier presets, edits fields, and serializes service_tiers on save", async () => {
    let submitted: ModelInput | undefined;
    server.use(
      http.put("/console/v1/models/:id", async ({ request }) => {
        submitted = (await request.json()) as ModelInput;
        return HttpResponse.json({
          id: MODEL.id,
          correlation_id: "33333333-0000-0000-0000-000000000008",
        });
      }),
    );

    const user = userEvent.setup();
    renderPricing();

    await screen.findByText(/^service tiers$/i, { selector: '[data-slot="card-title"]' });
    await user.click(screen.getByRole("button", { name: "priority 2×" }));
    await user.click(screen.getByRole("button", { name: "ultrafast 6×" }));
    await user.click(screen.getByRole("button", { name: "flex 0.5×" }));

    const descriptionInputs = screen.getAllByLabelText("Description (optional)");
    await user.type(descriptionInputs[1], "Ultra-fast execution");

    await user.click(screen.getByRole("button", { name: /save model pricing/i }));

    await waitFor(() => expect(submitted).toBeDefined());
    expect(submitted?.advanced_billing?.service_tiers).toEqual([
      { id: "priority", enabled: true, multiplier: "2" },
      {
        id: "ultrafast",
        enabled: true,
        multiplier: "6",
        description: "Ultra-fast execution",
      },
      { id: "flex", enabled: true, multiplier: "0.5" },
    ]);
    expect(submitted?.advanced_billing?.client_capabilities).toBeUndefined();
  });

  it("serializes only explicitly set Codex client_capabilities overrides and omits unset fields", async () => {
    let submitted: ModelInput | undefined;
    server.use(
      http.put("/console/v1/models/:id", async ({ request }) => {
        submitted = (await request.json()) as ModelInput;
        return HttpResponse.json({
          id: MODEL.id,
          correlation_id: "33333333-0000-0000-0000-000000000009",
        });
      }),
    );

    const user = userEvent.setup();
    renderPricing();

    await user.click(await screen.findByRole("button", { name: /^expand$/i }));
    await user.type(screen.getByLabelText("Context window"), "400000");
    await user.type(screen.getByLabelText("Effective context window (%)"), "90");
    await user.type(screen.getByLabelText("Input modalities"), "text, image");

    const wsGroup = screen.getByRole("group", { name: "Prefer WebSockets" });
    await user.click(within(wsGroup).getByRole("button", { name: "Enabled" }));

    await user.click(screen.getByRole("button", { name: /save model pricing/i }));

    await waitFor(() => expect(submitted).toBeDefined());
    expect(submitted?.advanced_billing?.client_capabilities).toEqual({
      context_window: 400000,
      effective_context_window_percent: 90,
      prefer_websockets: true,
      input_modalities: ["text", "image"],
    });
  });
});

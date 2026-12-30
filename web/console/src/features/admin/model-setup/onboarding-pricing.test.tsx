import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it, vi } from "vitest";
import { AppProviders } from "@/app/providers";
import { MODEL } from "@/test/fixtures";
import { server } from "@/test/msw";
import { OnboardingPricing } from "./onboarding-pricing";

describe("onboarding pricing", () => {
  it("reviews a manual per-second quote without requiring or sending token drafts", async () => {
    const user = userEvent.setup();
    const onReview = vi.fn();
    render(
      <AppProviders>
        <OnboardingPricing models={[]} onReview={onReview} onEdit={() => {}} catalogRevision={0} />
      </AppProviders>,
    );
    await user.type(await screen.findByLabelText("Client model id"), "new-video");
    await user.type(screen.getByLabelText(/^Input unit price/), "8");
    await user.click(screen.getByRole("button", { name: "Per second" }));
    expect(screen.queryByLabelText("Price unit tokens")).not.toBeInTheDocument();
    expect(screen.queryByLabelText(/^Input unit price/)).not.toBeInTheDocument();
    const review = screen.getByRole("button", { name: "Review routing candidates" });
    const rate = screen.getByLabelText(/^Flat unit price \(USD \/ second\)/);
    await user.type(rate, "-1");
    await user.click(review);
    expect(onReview).not.toHaveBeenCalled();
    expect(rate).toHaveAttribute("aria-invalid", "true");
    await user.clear(rate);
    await user.type(rate, "0.045");
    await user.click(review);
    const selection = onReview.mock.lastCall?.[0];
    expect(selection.model.create).toMatchObject({
      billing_mode: "per_second",
      flat_unit_price: "0.045",
      input_unit_price: "0",
      price_unit_tokens: 1_000_000,
    });
    expect(selection.quote).toEqual(selection.model.create);
  });

  it.each(["token", "per_image"] as const)(
    "copies precise %s prices, units and advanced billing into a new identity",
    async (mode) => {
      const user = userEvent.setup();
      const onReview = vi.fn();
      const model = {
        ...MODEL,
        billing_mode: mode,
        flat_unit_price: mode === "token" ? "0" : "0.123456789012",
        price_unit_tokens: 1001,
        output_unit_price: "1.000000000001",
        advanced_billing: {
          ...MODEL.advanced_billing,
          service_tiers: [
            { id: "auto", enabled: true, multiplier: "7" },
            { id: "default", enabled: false, multiplier: "2" },
          ],
          request_multipliers: [{ json_pointer: "/effort", value: "high", multiplier: "1.5" }],
        },
      };
      render(
        <AppProviders>
          <OnboardingPricing
            models={[model]}
            onReview={onReview}
            onEdit={() => {}}
            catalogRevision={0}
          />
        </AppProviders>,
      );
      await user.type(await screen.findByLabelText("Client model id"), "next-model");
      screen.getByRole("combobox", { name: "Price source" }).focus();
      await user.keyboard("{ArrowDown}");
      await user.click(await screen.findByRole("option", { name: "Copy local pricing" }));
      screen.getByRole("combobox", { name: "Copy pricing from model" }).focus();
      await user.keyboard("{ArrowDown}");
      await user.click(
        await screen.findByRole("option", {
          name: `${MODEL.display_name} (${MODEL.source_model_id})`,
        }),
      );
      if (mode === "token") {
        expect(screen.getByText("Base prices · USD / 1K (1,001) tokens")).toBeInTheDocument();
        expect(screen.getByText(model.output_unit_price)).toBeInTheDocument();
      } else {
        expect(screen.getByText("Base prices · USD / image")).toBeInTheDocument();
        expect(screen.getByText(model.flat_unit_price)).toBeInTheDocument();
        expect(screen.queryByText("Output unit price")).not.toBeInTheDocument();
      }
      await user.click(screen.getByRole("button", { name: "Review routing candidates" }));
      expect(onReview.mock.lastCall?.[0].model).toEqual({
        create: expect.objectContaining({
          source_model_id: "next-model",
          billing_mode: model.billing_mode,
          flat_unit_price: model.flat_unit_price,
          price_unit_tokens: 1001,
          output_unit_price: model.output_unit_price,
          advanced_billing: {
            ...model.advanced_billing,
            service_tiers: [{ id: "default", enabled: false, multiplier: "2" }],
          },
        }),
      });
    },
  );

  it("uses only the selected exact provider quote and invalidates its token on reload", async () => {
    const user = userEvent.setup();
    const onReview = vi.fn();
    const base = { ...MODEL, model_id: "next-model", action: "import", source: "vercel" };
    const requests: unknown[] = [];
    server.use(
      http.post("/console/v1/catalog/models/sync/preview", async ({ request }) => {
        requests.push(await request.json());
        return HttpResponse.json({
          models: [
            {
              ...base,
              model_id: "next-model-v2",
              provider_id: "other",
              provider_name: "Not exact",
              preview_token: "1".repeat(64),
            },
            {
              ...base,
              provider_id: "north",
              provider_name: "North",
              preview_token: "2".repeat(64),
            },
            {
              ...base,
              provider_id: "south",
              provider_name: "South",
              billing_mode: "per_request",
              flat_unit_price: "0.15",
              preview_token: "3".repeat(64),
            },
          ],
        });
      }),
    );
    const props = { models: [], onReview, onEdit: () => {} };
    const rendered = render(
      <AppProviders>
        <OnboardingPricing {...props} catalogRevision={0} />
      </AppProviders>,
    );
    await user.type(await screen.findByLabelText("Client model id"), "next-model");
    screen.getByRole("combobox", { name: "Price source" }).focus();
    await user.keyboard("{ArrowDown}");
    await user.click(await screen.findByRole("option", { name: "Import catalog pricing" }));
    await user.click(screen.getByRole("button", { name: "Vercel AI Gateway" }));
    await user.click(screen.getByRole("button", { name: "Find exact catalog model" }));
    (await screen.findByRole("combobox", { name: "Catalog entry" })).focus();
    await user.keyboard("{ArrowDown}");
    const south = await screen.findByRole("option", { name: /South/ });
    expect(screen.queryByRole("option", { name: /Not exact/ })).not.toBeInTheDocument();
    await user.click(south);
    expect(requests).toEqual([{ source: "vercel", provider_ids: [] }]);
    expect(screen.getByText("Base prices · USD / request")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Review routing candidates" }));
    expect(onReview.mock.lastCall?.[0].model).toEqual({
      catalog: {
        model_id: "next-model",
        provider_id: "south",
        preview_token: "3".repeat(64),
        source: "vercel",
      },
    });
    rendered.rerender(
      <AppProviders>
        <OnboardingPricing {...props} catalogRevision={1} />
      </AppProviders>,
    );
    await user.click(screen.getByRole("button", { name: "Review routing candidates" }));
    expect(onReview).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("alert")).toHaveTextContent("confirm its pricing");
  });
});

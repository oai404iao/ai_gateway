import { describe, expect, it } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { AppProviders } from "@/app/providers";
import { AppRouterProvider } from "@/app/router";
import { MODEL, OPERATION_RULE, ROUTING_PROFILE } from "@/test/fixtures";
import { seedAuthenticatedSession, server } from "@/test/msw";
import type { OperationRuleInput } from "@/api/types";

function renderAppAt(path: string) {
  window.history.replaceState({}, "", path);
  render(
    <AppProviders>
      <AppRouterProvider />
    </AppProviders>,
  );
}

describe("ModelsPage", () => {
  it.each([
    [999, "999"],
    [1000, "1K"],
    [1001, "1K (1,001)"],
    [1000000, "1M"],
    [1000000000, "1B"],
  ])("shows base prices per %i tokens as %s in the list and details", async (tokens, unit) => {
    seedAuthenticatedSession();
    server.use(
      http.get("/console/v1/models", () =>
        HttpResponse.json([
          {
            ...MODEL,
            price_unit_tokens: tokens,
            input_unit_price: "0.123",
            cached_input_unit_price: "0.000005",
            cache_write_unit_price: "0.375",
            output_unit_price: "0.456",
          },
        ]),
      ),
    );
    const user = userEvent.setup();
    renderAppAt("/admin/models");
    const row = await screen.findByRole("row", { name: /GPT-4o mini/ });
    const prices = screen.getByRole("columnheader", { name: /Base prices/ });
    expect(prices).toHaveTextContent(`USD / ${unit} tokens`);
    expect(row).not.toHaveTextContent("USD /");
    expect(within(row).getByText(/0\.123/)).toBeInTheDocument();
    expect(prices).toHaveTextContent("cache read / cache write");
    expect(within(row).getByText(/0\.375 \/ 0\.456/)).toBeInTheDocument();
    await user.click(within(row).getByRole("button", { name: `Edit ${MODEL.display_name}` }));
    const drawer = await screen.findByRole("complementary", { name: MODEL.display_name });
    expect(within(drawer).getByRole("tab", { name: "Edit model", selected: true })).toBeVisible();
  });

  it("shares the token price order but not different token denominators", async () => {
    seedAuthenticatedSession();
    server.use(
      http.get("/console/v1/models", () =>
        HttpResponse.json([
          { ...MODEL, price_unit_tokens: 1000 },
          { ...MODEL, id: "second", display_name: "Assistant", price_unit_tokens: 1000000 },
        ]),
      ),
    );
    renderAppAt("/admin/models");
    const header = await screen.findByRole("columnheader", { name: /Base prices/ });
    expect(header).toHaveTextContent("cache read / cache write");
    expect(header).not.toHaveTextContent("USD /");
    expect(screen.getByRole("row", { name: /GPT-4o mini/ })).toHaveTextContent("USD / 1K tokens");
    expect(screen.getByRole("row", { name: /Assistant/ })).toHaveTextContent("USD / 1M tokens");
  });

  it("keeps mixed price units on their rows and only normalizes known provider names", async () => {
    seedAuthenticatedSession();
    server.use(
      http.get("/console/v1/models", () =>
        HttpResponse.json([
          { ...MODEL, provider_name: "openai", price_unit_tokens: 1001 },
          {
            ...MODEL,
            id: "b",
            display_name: "Assistant",
            provider_name: "deepseek",
            price_unit_tokens: 1000000,
          },
          {
            ...MODEL,
            id: "c",
            display_name: "Artist",
            provider_name: "myAPI",
            billing_mode: "per_image",
            flat_unit_price: "0.28",
          },
        ]),
      ),
    );
    renderAppAt("/admin/models");
    expect(await screen.findByRole("columnheader", { name: "Base prices" })).toBeVisible();
    expect(screen.getByRole("row", { name: /OpenAI/ })).toHaveTextContent(
      "USD / 1K (1,001) tokens",
    );
    expect(screen.getByRole("row", { name: /DeepSeek/ })).toHaveTextContent("USD / 1M tokens");
    expect(screen.getByRole("row", { name: /myAPI/ })).toHaveTextContent(/USD \/ image.*0\.28/);
  });

  it("edits an operation inside the model workspace drawer with If-Match", async () => {
    seedAuthenticatedSession();
    let input: OperationRuleInput | undefined;
    let ifMatch: string | null = null;
    server.use(
      http.put("/console/v1/routing/operation-rules/:id", async ({ request }) => {
        input = (await request.json()) as OperationRuleInput;
        ifMatch = request.headers.get("If-Match");
        return HttpResponse.json({ id: OPERATION_RULE.id });
      }),
    );
    const user = userEvent.setup();
    renderAppAt(`/admin/models?model=${MODEL.id}`);
    const drawer = await screen.findByRole("complementary", { name: MODEL.display_name });
    await user.click(within(drawer).getByRole("tab", { name: "Operation routing" }));
    await user.click(await within(drawer).findByRole("button", { name: "Save operation rule" }));
    await waitFor(() => expect(input?.model_routing_profile_id).toBe(ROUTING_PROFILE.id));
    expect(input?.operation).toBe(OPERATION_RULE.operation);
    expect(ifMatch).toBe(`"${OPERATION_RULE.updated_at}"`);
    expect(window.location.pathname).toBe("/admin/models");
  });

  it("creates the selected model's profile automatically before adding its first operation", async () => {
    seedAuthenticatedSession();
    let profileCreated = false;
    let created: OperationRuleInput | undefined;
    server.use(
      http.get("/console/v1/routing/profiles", () =>
        HttpResponse.json(profileCreated ? [ROUTING_PROFILE] : []),
      ),
      http.get("/console/v1/routing/operation-rules", () =>
        HttpResponse.json(created ? [{ ...OPERATION_RULE, ...created }] : []),
      ),
      http.get("/console/v1/models/:id/workspace", () =>
        HttpResponse.json({
          model: MODEL,
          model_etag: `"${MODEL.updated_at}"`,
          profile: profileCreated ? ROUTING_PROFILE : null,
          operation_rules: created ? [{ ...OPERATION_RULE, ...created }] : [],
        }),
      ),
      http.post("/console/v1/routing/profiles", async ({ request }) => {
        expect(await request.json()).toEqual({ model_id: MODEL.id });
        profileCreated = true;
        return HttpResponse.json({ id: ROUTING_PROFILE.id }, { status: 201 });
      }),
      http.post("/console/v1/routing/operation-rules", async ({ request }) => {
        expect(profileCreated).toBe(true);
        created = (await request.json()) as OperationRuleInput;
        return HttpResponse.json({ id: OPERATION_RULE.id }, { status: 201 });
      }),
    );
    const user = userEvent.setup();
    renderAppAt(`/admin/models?model=${MODEL.id}`);
    const drawer = await screen.findByRole("complementary", { name: MODEL.display_name });
    await user.click(within(drawer).getByRole("tab", { name: "Operation routing" }));
    await user.click(await within(drawer).findByRole("button", { name: "Add operation" }));
    await user.click(await within(drawer).findByRole("button", { name: "Create operation rule" }));
    await waitFor(() =>
      expect(created).toMatchObject({
        model_routing_profile_id: ROUTING_PROFILE.id,
        operation: "responses",
        enabled: false,
        routing_tiers: [],
      }),
    );
  });

  it("offers only operations not already configured for the selected model", async () => {
    seedAuthenticatedSession();
    const user = userEvent.setup();
    renderAppAt(`/admin/models?model=${MODEL.id}`);
    const drawer = await screen.findByRole("complementary", { name: MODEL.display_name });
    await user.click(within(drawer).getByRole("tab", { name: "Operation routing" }));
    await user.click(await within(drawer).findByRole("button", { name: "Add operation" }));
    await user.click(await within(drawer).findByRole("combobox", { name: "Operation" }));
    expect(await screen.findAllByRole("option")).toHaveLength(7);
    expect(screen.queryByRole("option", { name: "Responses" })).not.toBeInTheDocument();
  });

  it("keeps a dirty operation selected when a concurrent creation conflicts", async () => {
    seedAuthenticatedSession();
    let saves = 0;
    server.use(
      http.get("/console/v1/routing/operation-rules", () =>
        HttpResponse.json(saves ? [OPERATION_RULE] : []),
      ),
      http.get("/console/v1/models/:id/workspace", () =>
        HttpResponse.json({
          model: MODEL,
          model_etag: `"${MODEL.updated_at}"`,
          profile: ROUTING_PROFILE,
          operation_rules: saves ? [OPERATION_RULE] : [],
        }),
      ),
      http.post("/console/v1/routing/operation-rules", () => {
        saves += 1;
        return HttpResponse.json({ error: "conflict" }, { status: 409 });
      }),
    );
    const user = userEvent.setup();
    renderAppAt(`/admin/models?model=${MODEL.id}`);
    const drawer = await screen.findByRole("complementary", { name: MODEL.display_name });
    await user.click(within(drawer).getByRole("tab", { name: "Operation routing" }));
    await user.click(await within(drawer).findByRole("button", { name: "Add operation" }));
    const enabled = await within(drawer).findByRole("switch", { name: "Enabled" });
    await user.click(enabled);
    await user.click(enabled);
    await user.click(within(drawer).getByRole("button", { name: "Create operation rule" }));
    expect(
      await screen.findByText("This rule was changed elsewhere. Reloading."),
    ).toBeInTheDocument();
    await waitFor(() =>
      expect(within(drawer).getByRole("button", { name: "Create operation rule" })).toBeEnabled(),
    );
    expect(within(drawer).getByRole("combobox", { name: "Operation" })).toHaveTextContent(
      "Responses",
    );
    await user.click(within(drawer).getByRole("button", { name: "Create operation rule" }));
    expect(
      await screen.findByText("This operation is already configured. Choose another operation."),
    ).toBeInTheDocument();
    expect(saves).toBe(1);
  });
});

import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { BrowserRouter } from "react-router";
import { describe, expect, it } from "vitest";
import type { TopologySummaryResponse } from "@/api/types";
import { AppProviders } from "@/app/providers";
import { AppRouter } from "@/app/router";
import { seedAuthenticatedSession, server } from "@/test/msw";

const TOPOLOGY_FIXTURE: TopologySummaryResponse = {
  counts: {
    models: 3,
    routing_profiles: 2,
    operation_rules: 4,
    routing_groups: 2,
    logical_channels: 2,
    channel_capabilities: 5,
    upstream_accesses: 2,
    upstream_credentials: 2,
  },
  groups: [
    {
      id: "00000000-0000-4000-8000-000000000101",
      name: "Primary Pool",
      enabled: true,
      channel_count: 2,
      enabled_channel_count: 1,
    },
    {
      id: "00000000-0000-4000-8000-000000000102",
      name: "Fallback Pool",
      enabled: false,
      channel_count: 1,
      enabled_channel_count: 0,
    },
  ],
  channels: [
    {
      id: "00000000-0000-4000-8000-000000000201",
      name: "OpenAI Prod East",
      enabled: true,
      group_id: "00000000-0000-4000-8000-000000000101",
      group_name: "Primary Pool",
      access_id: "00000000-0000-4000-8000-000000000301",
      access_name: "OpenAI Main Access",
      connector_kind: "openai_compatible",
      credential_id: "00000000-0000-4000-8000-000000000401",
      credential_name: "Prod Key Alpha",
      capability_count: 3,
      enabled_capability_count: 3,
    },
    {
      id: "00000000-0000-4000-8000-000000000202",
      name: "Anthropic Backup",
      enabled: false,
      group_id: "00000000-0000-4000-8000-000000000102",
      group_name: "Fallback Pool",
      access_id: "00000000-0000-4000-8000-000000000302",
      access_name: "Anthropic Direct",
      connector_kind: "anthropic",
      credential_id: null,
      credential_name: null,
      capability_count: 2,
      enabled_capability_count: 0,
    },
  ],
  models: [
    {
      id: "00000000-0000-4000-8000-000000000501",
      display_name: "GPT-4o",
      source_model_id: "gpt-4o-2024-11-20",
      enabled: true,
      has_routing_profile: true,
      operation_rule_count: 2,
      enabled_operation_rule_count: 2,
    },
    {
      id: "00000000-0000-4000-8000-000000000502",
      display_name: "Claude 3.7 Sonnet",
      source_model_id: "claude-3-7-sonnet",
      enabled: true,
      has_routing_profile: false,
      operation_rule_count: 0,
      enabled_operation_rule_count: 0,
    },
    {
      id: "00000000-0000-4000-8000-000000000503",
      display_name: "Legacy Model",
      source_model_id: "legacy-v1",
      enabled: false,
      has_routing_profile: false,
      operation_rule_count: 0,
      enabled_operation_rule_count: 0,
    },
  ],
};

function renderTopologyPage() {
  seedAuthenticatedSession();
  window.history.replaceState({}, "", "/admin/routing/topology");
  render(
    <AppProviders>
      <BrowserRouter>
        <AppRouter />
      </BrowserRouter>
    </AppProviders>,
  );
}

describe("TopologyOverviewPage", () => {
  it("renders 4-stage pipeline KPIs, model/channel/group chains, and drill-down links", async () => {
    server.use(
      http.get("/console/v1/routing/topology-summary", () => HttpResponse.json(TOPOLOGY_FIXTURE)),
    );

    renderTopologyPage();

    expect(
      await screen.findByRole("heading", { level: 1, name: "Topology overview" }),
    ).toBeInTheDocument();

    const main = screen.getByRole("main");

    // Header quick actions
    expect(within(main).getByRole("link", { name: "Onboard model" })).toHaveAttribute(
      "href",
      "/admin/models/onboarding",
    );
    expect(within(main).getByRole("link", { name: "Channel configuration" })).toHaveAttribute(
      "href",
      "/admin/routing/channels",
    );

    // 4-stage pipeline KPI strip
    const pipeline = await screen.findByRole("region", { name: "Routing pipeline" });
    const kpiLinks = within(pipeline).getAllByRole("link");
    expect(kpiLinks).toHaveLength(4);
    expect(kpiLinks[0]).toHaveAttribute("href", "/admin/models");
    expect(kpiLinks[0]).toHaveTextContent("Client models");
    expect(kpiLinks[0]).toHaveTextContent("3");
    expect(kpiLinks[0]).toHaveTextContent("2 profiles · 4 rules");

    expect(kpiLinks[1]).toHaveAttribute("href", "/admin/routing/channels?view=groups");
    expect(kpiLinks[1]).toHaveTextContent("Channel groups");
    expect(kpiLinks[1]).toHaveTextContent("2");
    expect(kpiLinks[1]).toHaveTextContent("1 / 2 active");

    expect(kpiLinks[2]).toHaveAttribute("href", "/admin/routing/channels");
    expect(kpiLinks[2]).toHaveTextContent("Logical channels");
    expect(kpiLinks[2]).toHaveTextContent("2");
    expect(kpiLinks[2]).toHaveTextContent("5 capabilities");

    expect(kpiLinks[3]).toHaveAttribute("href", "/admin/routing/accesses");
    expect(kpiLinks[3]).toHaveTextContent("Upstreams");
    expect(kpiLinks[3]).toHaveTextContent("2");
    expect(kpiLinks[3]).toHaveTextContent("2 credentials");

    // Models & routing coverage
    const gptRow = screen.getByRole("row", { name: /GPT-4o/ });
    expect(within(gptRow).getByRole("link", { name: "GPT-4o" })).toHaveAttribute(
      "href",
      `/admin/models?model=${TOPOLOGY_FIXTURE.models[0].id}`,
    );
    expect(gptRow).toHaveTextContent("gpt-4o-2024-11-20");
    expect(gptRow).toHaveTextContent("2 / 2 active");
    expect(within(gptRow).queryByText("No routes configured")).not.toBeInTheDocument();

    const unroutedRow = screen.getByRole("row", { name: /Claude 3\.7 Sonnet/ });
    expect(within(unroutedRow).getByRole("link", { name: "Claude 3.7 Sonnet" })).toHaveAttribute(
      "href",
      `/admin/models?model=${TOPOLOGY_FIXTURE.models[1].id}`,
    );
    expect(within(unroutedRow).getByText("No routes configured")).toBeInTheDocument();

    const disabledModelRow = screen.getByRole("row", { name: /Legacy Model/ });
    expect(within(disabledModelRow).queryByText("No routes configured")).not.toBeInTheDocument();

    // Logical channel chains
    const prodChannelRow = screen.getByRole("row", { name: /OpenAI Prod East/ });
    expect(within(prodChannelRow).getByRole("link", { name: "OpenAI Prod East" })).toHaveAttribute(
      "href",
      `/admin/routing/logical-channels/${TOPOLOGY_FIXTURE.channels[0].id}`,
    );
    expect(prodChannelRow).toHaveTextContent("Primary Pool");
    expect(prodChannelRow).toHaveTextContent("OpenAI Main Access");
    expect(prodChannelRow).toHaveTextContent("openai_compatible");
    expect(prodChannelRow).toHaveTextContent("Prod Key Alpha");
    expect(prodChannelRow).toHaveTextContent("3 / 3 active");

    const backupChannelRow = screen.getByRole("row", { name: /Anthropic Backup/ });
    expect(
      within(backupChannelRow).getByRole("link", { name: "Anthropic Backup" }),
    ).toHaveAttribute("href", `/admin/routing/logical-channels/${TOPOLOGY_FIXTURE.channels[1].id}`);
    expect(backupChannelRow).toHaveTextContent("No authentication");
    expect(backupChannelRow).toHaveTextContent("0 / 2 active");

    // Channel groups
    const primaryGroupRow = screen.getByRole("row", { name: /Primary Pool.*1 \/ 2 active/ });
    expect(within(primaryGroupRow).getByRole("link", { name: "Primary Pool" })).toHaveAttribute(
      "href",
      `/admin/routing/groups/${TOPOLOGY_FIXTURE.groups[0].id}`,
    );
  });

  it("filters models, channels, and groups client-side by name, model ID, access, and credential", async () => {
    server.use(
      http.get("/console/v1/routing/topology-summary", () => HttpResponse.json(TOPOLOGY_FIXTURE)),
    );

    const user = userEvent.setup();
    renderTopologyPage();

    const searchInput = await screen.findByRole("searchbox", { name: "Filter topology…" });

    // Filter by credential name
    await user.type(searchInput, "Prod Key Alpha");
    expect(screen.getByRole("link", { name: "OpenAI Prod East" })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Anthropic Backup" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "GPT-4o" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Primary Pool" })).not.toBeInTheDocument();

    // Clear search and filter by model ID
    await user.click(screen.getByRole("button", { name: "Clear search" }));
    await user.type(searchInput, "claude-3-7-sonnet");
    expect(screen.getByRole("link", { name: "Claude 3.7 Sonnet" })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "GPT-4o" })).not.toBeInTheDocument();

    // Filter by group name
    await user.clear(searchInput);
    await user.type(searchInput, "Fallback Pool");
    expect(screen.getByRole("link", { name: "Fallback Pool" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Anthropic Backup" })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Primary Pool" })).not.toBeInTheDocument();
  });

  it("retries loading topology summary when the request fails", async () => {
    let attempts = 0;
    server.use(
      http.get("/console/v1/routing/topology-summary", () => {
        attempts += 1;
        if (attempts === 1) {
          return HttpResponse.json({ error: "temporary_failure" }, { status: 500 });
        }
        return HttpResponse.json(TOPOLOGY_FIXTURE);
      }),
    );

    const user = userEvent.setup();
    renderTopologyPage();

    const retryButton = await screen.findByRole("button", { name: "Retry" });
    await user.click(retryButton);

    expect(await screen.findByRole("region", { name: "Routing pipeline" })).toBeInTheDocument();
    expect(attempts).toBe(2);
  });
});

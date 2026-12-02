import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router";
import { http, HttpResponse } from "msw";
import { ConsoleLayout } from "@/app/layouts/console-layout";
import { AppProviders } from "@/app/providers";
import { AppRouterProvider } from "@/app/router";
import { LOGICAL_CHANNEL, ROUTING_GROUP } from "@/test/fixtures";
import { seedAuthenticatedSession, server } from "@/test/msw";

function renderAt(path: string) {
  seedAuthenticatedSession();
  window.history.replaceState({}, "", path);
  render(
    <AppProviders>
      <AppRouterProvider />
    </AppProviders>,
  );
}

describe("Console navigation contracts", () => {
  it.each([
    ["/admin/models?view=prices", "Price sync", "Model configuration"],
    ["/admin/routing/channels?view=groups", "Group configuration", "Channel configuration"],
  ])("opens the selected workspace tab at %s", async (path, tab, title) => {
    renderAt(path);
    expect(await screen.findByRole("heading", { level: 1, name: title })).toBeInTheDocument();
    expect(await screen.findByRole("tab", { name: tab, selected: true })).toBeInTheDocument();
    expect(screen.getAllByRole("heading", { level: 1 })).toHaveLength(1);
    expect(
      screen.queryByRole("navigation", { name: "Model routing configuration" }),
    ).not.toBeInTheDocument();
  });

  it("returns to the filtered list and page through an accessible identity link", async () => {
    const rows = Array.from({ length: 20 }, (_, i) => ({
      ...LOGICAL_CHANNEL,
      id: `channel-${i}`,
      name: `Channel ${i}`,
    }));
    server.use(
      http.get("/console/v1/routing/logical-channels", () =>
        HttpResponse.json([...rows, LOGICAL_CHANNEL]),
      ),
    );
    const origin = `/admin/routing/channels?group=${ROUTING_GROUP.id}&page=2`;
    renderAt(origin);
    const user = userEvent.setup();
    const link = await screen.findByRole("link", { name: LOGICAL_CHANNEL.name });
    link.focus();
    await user.keyboard("{Enter}");
    const back = await screen.findByRole("link", { name: "Back to channels" });
    expect(back).toHaveAttribute("href", origin);
    expect(screen.getAllByRole("link", { name: /^Back to/ })).toHaveLength(1);
    await user.click(back);
    expect(await screen.findByRole("link", { name: LOGICAL_CHANNEL.name })).toBeInTheDocument();
    expect(window.location.search).toBe(`?group=${ROUTING_GROUP.id}&page=2`);
    expect(screen.queryByRole("link", { name: "Channel 0" })).not.toBeInTheDocument();
  });

  it("uses a safe parent after direct entry with a malicious return target", async () => {
    renderAt("/admin/routing/capabilities/new?returnTo=https%3A%2F%2Fevil.test");
    const back = await screen.findByRole("link", { name: "Back to capabilities" });
    expect(back).toHaveAttribute("href", "/admin/routing/capabilities");
  });

  it("shows flat 5-domain admin navigation and switches between Personal and Admin scopes", async () => {
    window.localStorage.removeItem("ai-gateway-console.sidebar-collapsed");
    renderAt("/admin/models");
    const user = userEvent.setup();

    const adminNav = await screen.findByRole("navigation", { name: "Management navigation" });
    expect(adminNav).toHaveTextContent("Routing & Models");
    expect(adminNav).toHaveTextContent("Upstreams & Infra");
    expect(adminNav).toHaveTextContent("Identity & Access");
    expect(adminNav).toHaveTextContent("Observability");
    expect(adminNav).toHaveTextContent("System & Plugins");

    const usersLink = screen.getByRole("link", { name: "Users" });
    await user.click(usersLink);
    expect(await screen.findByRole("heading", { level: 1, name: "Users" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Users" })).toHaveAttribute("aria-current", "page");

    const scopeNav = screen.getByRole("navigation", { name: "Switch workspace" });
    expect(scopeNav).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Admin" })).toHaveAttribute("aria-current", "location");

    await user.click(screen.getByRole("link", { name: "Personal" }));
    const personalNav = await screen.findByRole("navigation", { name: "Console navigation" });
    expect(personalNav).toHaveTextContent("Main gateway");
    expect(personalNav).toHaveTextContent("Status & quotas");
    expect(screen.getByRole("link", { name: "Personal" })).toHaveAttribute(
      "aria-current",
      "location",
    );
    expect(screen.getByRole("link", { name: "Channel group status" })).toBeInTheDocument();
  });

  it("toggles collapsible desktop sidebar via button and [ shortcut and persists preference", async () => {
    window.localStorage.removeItem("ai-gateway-console.sidebar-collapsed");
    renderAt("/admin/models");
    const user = userEvent.setup();

    const collapseBtn = await screen.findByRole("button", { name: "Collapse sidebar" });
    expect(collapseBtn).toHaveAttribute("aria-expanded", "true");

    await user.click(collapseBtn);
    const expandBtn = await screen.findByRole("button", { name: "Expand sidebar" });
    expect(expandBtn).toHaveAttribute("aria-expanded", "false");
    expect(window.localStorage.getItem("ai-gateway-console.sidebar-collapsed")).toBe("true");

    await user.keyboard("[[");
    expect(await screen.findByRole("button", { name: "Collapse sidebar" })).toHaveAttribute(
      "aria-expanded",
      "true",
    );
    expect(window.localStorage.getItem("ai-gateway-console.sidebar-collapsed")).toBe("false");
  });

  it("recovers the main ErrorBoundary on route change while keeping shell navigation intact", async () => {
    seedAuthenticatedSession();
    const consoleError = vi.spyOn(console, "error").mockImplementation(() => {});
    function BrokenPage(): never {
      throw new Error("boom");
    }
    try {
      const user = userEvent.setup();
      render(
        <AppProviders>
          <MemoryRouter initialEntries={["/broken"]}>
            <Routes>
              <Route element={<ConsoleLayout />}>
                <Route path="/broken" element={<BrokenPage />} />
                <Route path="/" element={<h1>Recovered overview</h1>} />
              </Route>
            </Routes>
          </MemoryRouter>
        </AppProviders>,
      );

      expect(await screen.findByText("boom")).toBeVisible();
      const homeLink = screen.getByRole("link", { name: "Gateway home" });
      expect(homeLink).toBeVisible();

      await user.click(homeLink);
      expect(
        await screen.findByRole("heading", { level: 1, name: "Recovered overview" }),
      ).toBeVisible();
      expect(screen.queryByText("boom")).not.toBeInTheDocument();
    } finally {
      consoleError.mockRestore();
    }
  });
});

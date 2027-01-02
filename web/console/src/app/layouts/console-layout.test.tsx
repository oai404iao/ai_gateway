import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { seedAuthenticatedSession, seedUserSession } from "@/test/msw";
import { renderConsoleApp } from "@/test/render";

beforeEach(() => {
  vi.stubGlobal("innerWidth", 390);
});

afterEach(() => {
  vi.unstubAllGlobals();
});

it("switches the mobile shortcuts with the workspace, not the account role", async () => {
  seedAuthenticatedSession();
  const user = userEvent.setup();
  renderConsoleApp("/admin/system/general");
  const dock = within(await screen.findByRole("navigation", { name: "Mobile navigation" }));
  expect(dock.getByRole("link", { name: "Global logs" })).toHaveAttribute(
    "href",
    "/admin/request-logs",
  );
  expect(dock.queryByRole("link", { name: "API keys" })).not.toBeInTheDocument();
  await user.click(dock.getByRole("link", { name: "Personal" }));
  expect(await dock.findByRole("link", { name: "Overview" })).toHaveAttribute(
    "aria-current",
    "page",
  );
  expect(dock.getByRole("link", { name: "Request logs" })).toHaveAttribute(
    "href",
    "/usage/request-logs",
  );
  await user.click(screen.getByRole("button", { name: "Account menu" }));
  await user.click(await screen.findByRole("menuitem", { name: "Switch to Admin" }));
  expect(await dock.findByRole("link", { name: "Models" })).toHaveAttribute("aria-current", "page");
});

it("does not offer a management switch to regular users on mobile", async () => {
  seedUserSession();
  const user = userEvent.setup();
  renderConsoleApp("/account");
  await user.click(await screen.findByRole("button", { name: "Account menu" }));
  await screen.findByRole("menuitem", { name: "Sign out" });
  expect(screen.queryByRole("menuitem", { name: "Switch to Admin" })).not.toBeInTheDocument();
});

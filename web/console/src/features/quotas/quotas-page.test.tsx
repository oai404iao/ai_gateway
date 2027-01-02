import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { BrowserRouter } from "react-router";
import { describe, expect, it } from "vitest";
import { AppProviders } from "@/app/providers";
import { AppRouter } from "@/app/router";
import { seedAuthenticatedSession, server } from "@/test/msw";
import { OWN_QUOTA, OWN_QUOTA_HISTORY } from "@/test/fixtures";

function renderAppAt(path: string) {
  window.history.replaceState({}, "", path);
  render(
    <AppProviders>
      <BrowserRouter>
        <AppRouter />
      </BrowserRouter>
    </AppProviders>,
  );
}

describe("QuotasPage", () => {
  it("distinguishes anonymous accounts with the same plan and opens the corresponding history", async () => {
    seedAuthenticatedSession();
    const id = "00000000-0000-0000-0000-00000a00c010";
    const historyIds: string[] = [];
    server.use(
      http.get("/console/v1/me/quotas", () =>
        HttpResponse.json([OWN_QUOTA, { ...OWN_QUOTA, id, name: id }]),
      ),
      http.get("/console/v1/me/quotas/:id/history", ({ params }) => {
        historyIds.push(String(params.id));
        return HttpResponse.json({ ...OWN_QUOTA_HISTORY, credential_id: id, name: id });
      }),
    );
    renderAppAt("/quotas");
    const name = `Subscription account · plus · ${id.slice(-7)}`;
    const historyButton = await screen.findByRole("button", {
      name: `View quota history for ${name}`,
    });
    expect(
      screen.getByText(`Subscription account · plus · ${OWN_QUOTA.id.slice(-7)}`),
    ).toBeVisible();
    expect(document.body).not.toHaveTextContent(id);
    expect(historyIds).toEqual([]);
    await userEvent.click(historyButton);
    expect(
      await screen.findByRole("dialog", { name: `Quota window history for ${name}` }),
    ).toBeVisible();
    await screen.findByText("rolling-limit");
    expect(historyIds).toEqual([id]);
  });

  it("labels a duration once and keeps distinct quota states and scopes visible", async () => {
    seedAuthenticatedSession();
    const limits = [
      {
        ...OWN_QUOTA.limits[0],
        id: "5h-window",
        period: { kind: "rolling", duration_seconds: 18000 },
      },
      { ...OWN_QUOTA.limits[1], id: "weekly-window", state: "exhausted", used_ratio: "1" },
    ];
    server.use(
      http.get("/console/v1/me/quotas", () => HttpResponse.json([{ ...OWN_QUOTA, limits }])),
    );
    renderAppAt("/quotas");

    expect(await screen.findByRole("progressbar", { name: "5h rolling window" })).toHaveAttribute(
      "aria-valuenow",
      "96",
    );
    expect(screen.getByRole("progressbar", { name: "7d rolling window" })).toHaveAttribute(
      "aria-valuenow",
      "100",
    );
    expect(screen.getByText("5h rolling window · draining")).toBeVisible();
    expect(screen.getByText("7d rolling window · exhausted")).toBeVisible();
    expect(screen.getByText("alpha")).toBeVisible();
    expect(document.body).not.toHaveTextContent("5h-window");
  });

  it("explains when the user group has no quota visibility", async () => {
    seedAuthenticatedSession();
    server.use(http.get("/console/v1/me/quotas", () => HttpResponse.json([])));
    renderAppAt("/quotas");

    expect(await screen.findByText("No subscription quota access")).toBeInTheDocument();
    expect(
      screen.getByText(
        "Ask an administrator to give your user group access to a subscription quota group.",
      ),
    ).toBeInTheDocument();
  });
});

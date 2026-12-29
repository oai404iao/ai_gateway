import { screen, within, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it } from "vitest";
import { http, HttpResponse } from "msw";
import type { RoutingGroupInput } from "@/api/types";
import { CHANNEL_CAPABILITY, LOGICAL_CHANNEL, ROUTING_GROUP } from "@/test/fixtures";
import { seedAuthenticatedSession, server } from "@/test/msw";
import { renderConsoleApp } from "@/test/render";

beforeEach(seedAuthenticatedSession);

describe("Channel configuration", () => {
  it("filters the resource directory and follows the inspected record without losing the search", async () => {
    const next = {
      ...LOGICAL_CHANNEL,
      name: "Archived east",
      id: "00000000-0000-4000-8000-000000000090",
    };
    server.use(
      http.get("/console/v1/routing/logical-channels", () =>
        HttpResponse.json([LOGICAL_CHANNEL, next]),
      ),
    );
    const user = userEvent.setup();
    renderConsoleApp("/admin/routing/channels");
    await user.type(await screen.findByRole("searchbox", { name: "Search records" }), "Archived");
    expect(screen.queryByText(LOGICAL_CHANNEL.name)).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Edit Archived east" }));
    const panel = screen.getByRole("complementary", { name: "Archived east" });
    expect(await within(panel).findByRole("button", { name: "Save channel" })).toBeVisible();
    expect(within(panel).queryByText(next.id)).not.toBeInTheDocument();
    expect(within(panel).getByRole("button", { name: "Next item" })).toBeDisabled();
    await user.click(within(panel).getByRole("button", { name: "Close" }));
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Edit Archived east" })).toHaveFocus(),
    );
  });

  it("filters a flat channel list by group and edits capabilities inside the channel", async () => {
    const secondGroup = {
      ...ROUTING_GROUP,
      id: "00000000-0000-4000-8000-000000000097",
      name: "Second group",
    };
    const secondChannel = {
      ...LOGICAL_CHANNEL,
      id: "00000000-0000-4000-8000-000000000099",
      name: "Second channel",
      group_id: secondGroup.id,
    };
    server.use(
      http.get("/console/v1/routing/groups", () => HttpResponse.json([ROUTING_GROUP, secondGroup])),
      http.get("/console/v1/routing/logical-channels", () =>
        HttpResponse.json([LOGICAL_CHANNEL, secondChannel]),
      ),
      http.get("/console/v1/routing/capabilities", () =>
        HttpResponse.json([
          CHANNEL_CAPABILITY,
          {
            ...CHANNEL_CAPABILITY,
            id: "00000000-0000-4000-8000-000000000098",
            channel_id: secondChannel.id,
            settings: { ...CHANNEL_CAPABILITY.settings, operation: "images_edit" },
          },
        ]),
      ),
    );
    const user = userEvent.setup();
    renderConsoleApp("/admin/routing/channels");
    expect(
      await screen.findByRole("heading", { name: "Channel configuration" }),
    ).toBeInTheDocument();
    const row = await screen.findByRole("row", { name: new RegExp(LOGICAL_CHANNEL.name) });
    expect(screen.getAllByRole("row")).toHaveLength(3);
    expect(screen.queryByRole("heading", { name: "Channel capabilities" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("combobox", { name: "Channel group" }));
    await user.click(await screen.findByRole("option", { name: ROUTING_GROUP.name }));
    expect(screen.queryByRole("row", { name: /Second channel/ })).not.toBeInTheDocument();
    expect(new URLSearchParams(window.location.search).get("group")).toBe(ROUTING_GROUP.id);
    await user.click(within(row).getByText(LOGICAL_CHANNEL.name));
    expect(await screen.findByRole("button", { name: "Save channel" })).toBeInTheDocument();
    expect(screen.getByRole("tab", { name: "Channel capabilities" })).toBeEnabled();
    await user.click(screen.getByRole("button", { name: "Configure body and header transforms" }));
    expect(
      await screen.findByRole("heading", { name: "Channel capabilities" }),
    ).toBeInTheDocument();
    expect(screen.queryByText("Images edit")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "New capability" }));
    expect(await screen.findByRole("button", { name: "Back to capabilities" })).toBeInTheDocument();
    expect(await screen.findByRole("combobox", { name: "Logical channel" })).toHaveTextContent(
      LOGICAL_CHANNEL.name,
    );
    expect(screen.getByRole("combobox", { name: "Logical channel" })).toBeDisabled();
  });

  it("opens the capabilities tab directly at the channel detail URL", async () => {
    renderConsoleApp(`/admin/routing/logical-channels/${LOGICAL_CHANNEL.id}?view=capabilities`);
    expect(
      await screen.findByRole("heading", { name: "Channel capabilities" }),
    ).toBeInTheDocument();
    expect(window.location.pathname).toBe(`/admin/routing/logical-channels/${LOGICAL_CHANNEL.id}`);
  });
});

describe("routing groups", () => {
  it("creates an enabled group", async () => {
    let created: RoutingGroupInput | undefined;
    server.use(
      http.post("/console/v1/routing/groups", async ({ request }) => {
        created = (await request.json()) as RoutingGroupInput;
        return HttpResponse.json({ id: ROUTING_GROUP.id }, { status: 201 });
      }),
    );
    const user = userEvent.setup();
    renderConsoleApp("/admin/routing/groups/new");
    await user.type(await screen.findByLabelText("Name"), "Fresh group");
    await user.click(screen.getByRole("button", { name: "Save group" }));
    await waitFor(() => expect(created).toEqual({ name: "Fresh group", enabled: true }));
  });
});

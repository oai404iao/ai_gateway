import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { beforeEach, describe, expect, it } from "vitest";
import type { ApiKeyPolicyInput, RegistrationInvitationCodeUpdateInput } from "@/api/types";
import {
  LOGICAL_CHANNEL as CHANNEL,
  REGISTRATION_INVITATION_CODE,
  USER_GROUP,
} from "@/test/fixtures";
import { seedAuthenticatedSession, server } from "@/test/msw";
import { renderConsoleApp } from "@/test/render";

beforeEach(seedAuthenticatedSession);

describe("UserGroupDetailPage", () => {
  it("protects built-in default groups from deletion", async () => {
    renderConsoleApp(`/admin/user-groups/${USER_GROUP.id}`);

    expect(await screen.findByText("Protected default group")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Delete user group" })).not.toBeInTheDocument();
  });

  it("confirms deletion and reassignment for a populated custom group", async () => {
    const customGroup = {
      ...USER_GROUP,
      id: "00000000-0000-0000-0000-000000000199",
      name: "Contractors",
      system_role: null,
      member_count: 3,
    };
    const deletes: { id: string; ifMatch: string | null }[] = [];
    server.use(
      http.get("/console/v1/user-groups/:id", () =>
        HttpResponse.json(customGroup, {
          headers: { ETag: `"${customGroup.updated_at}"` },
        }),
      ),
      http.delete("/console/v1/user-groups/:id", ({ request, params }) => {
        deletes.push({ id: String(params.id), ifMatch: request.headers.get("if-match") });
        return HttpResponse.json({
          id: customGroup.id,
          correlation_id: "00000000-0000-0000-0000-000000000054",
        });
      }),
    );
    const user = userEvent.setup();
    renderConsoleApp(`/admin/user-groups/${customGroup.id}`);

    expect(await screen.findByText("Members will be reassigned")).toBeInTheDocument();
    expect(
      screen.getByText("3 members will move to the built-in group matching their role."),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Delete user group" }));
    const confirmation = await screen.findByRole("alertdialog");
    await user.click(within(confirmation).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(deletes).toEqual([]);

    await user.click(screen.getByRole("button", { name: "Delete user group" }));
    await user.click(
      within(screen.getByRole("alertdialog")).getByRole("button", { name: "Delete user group" }),
    );

    await waitFor(() => expect(window.location.pathname).toBe("/admin/user-groups"));
    expect(deletes).toEqual([{ id: customGroup.id, ifMatch: `"${customGroup.updated_at}"` }]);
  });
});

describe("RegistrationInvitationCodeDetailPage", () => {
  it("adjusts future registration settings with If-Match", async () => {
    let submitted: RegistrationInvitationCodeUpdateInput | undefined;
    let ifMatch: string | null = null;
    server.use(
      http.put("/console/v1/registration-invitation-codes/:id", async ({ request }) => {
        submitted = (await request.json()) as RegistrationInvitationCodeUpdateInput;
        ifMatch = request.headers.get("If-Match");
        return HttpResponse.json({
          id: REGISTRATION_INVITATION_CODE.id,
          correlation_id: "00000000-0000-0000-0000-0000000000c4",
        });
      }),
    );
    const user = userEvent.setup();
    renderConsoleApp(`/admin/registration-invitation-codes/${REGISTRATION_INVITATION_CODE.id}`);

    const name = await screen.findByLabelText("Name");
    await user.clear(name);
    await user.type(name, "Adjusted launch");

    await user.click(screen.getByRole("combobox"));
    await user.click(await screen.findByRole("option", { name: USER_GROUP.name }));

    const balance = screen.getByLabelText(/initial balance/i);
    await user.clear(balance);
    await user.type(balance, "30");
    const maximumUses = screen.getByLabelText("Maximum uses");
    await user.clear(maximumUses);
    await user.type(maximumUses, "150");
    fireEvent.change(screen.getByLabelText("Expires"), {
      target: { value: "2030-01-02T03:04" },
    });
    await user.click(screen.getByRole("switch", { name: "Enabled" }));
    await user.click(screen.getByRole("button", { name: "Save registration code" }));

    await waitFor(() => {
      expect(submitted).toEqual({
        name: "Adjusted launch",
        max_uses: 150,
        expires_at: new Date("2030-01-02T03:04").toISOString(),
        enabled: false,
        user_group_id: USER_GROUP.id,
        initial_balance_amount: "30",
      });
    });
    expect(ifMatch).toBe(`"${REGISTRATION_INVITATION_CODE.updated_at}"`);
  });
});

describe("ApiKeyPolicyDetailPage", () => {
  it("stores only the groups and channels users may choose", async () => {
    let submitted: ApiKeyPolicyInput | undefined;
    server.use(
      http.post("/console/v1/api-key-policies", async ({ request }) => {
        submitted = (await request.json()) as ApiKeyPolicyInput;
        return HttpResponse.json(
          {
            id: "00000000-0000-0000-0000-000000000099",
            correlation_id: "11111111-0000-0000-0000-000000000000",
          },
          { status: 201 },
        );
      }),
    );
    const user = userEvent.setup();
    renderConsoleApp("/admin/api-key-policies/new");

    await user.type(await screen.findByLabelText(/^name$/i), "channel-only");
    expect(
      screen.queryByRole("checkbox", { name: new RegExp(`^${CHANNEL.name}`, "i") }),
    ).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: /show individual channels/i }));
    await user.click(screen.getByRole("checkbox", { name: new RegExp(`^${CHANNEL.name}`, "i") }));
    await user.click(screen.getByRole("button", { name: /create policy/i }));

    await waitFor(() => {
      expect(submitted).toEqual({
        name: "channel-only",
        allowed_group_ids: [],
        allowed_channel_ids: [CHANNEL.id],
        enabled: true,
      });
    });
  });
});

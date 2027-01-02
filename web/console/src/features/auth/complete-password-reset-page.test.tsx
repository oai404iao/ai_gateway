import { describe, expect, it } from "vitest";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { renderConsoleApp } from "@/test/render";
import { server, seedPasswordChangeSession } from "@/test/msw";
import { TEMPORARY_PASSWORD_USER, USER_ACCESS_TOKEN } from "@/test/fixtures";

describe("CompletePasswordResetPage", () => {
  it("warns about a failed sign-out after returning to sign in", async () => {
    seedPasswordChangeSession();
    server.use(http.post("/console/v1/auth/logout", () => new HttpResponse(null, { status: 500 })));
    const user = userEvent.setup();
    renderConsoleApp("/change-password");
    await user.click(await screen.findByRole("button", { name: "Sign out" }));

    await screen.findByRole("button", { name: "Sign in" });
    expect(await screen.findByText(/Reload the page and sign out again/)).toBeInTheDocument();
    expect(screen.queryByText("Signed out")).not.toBeInTheDocument();
  });

  it("redirects a restricted session and replaces the temporary password", async () => {
    seedPasswordChangeSession();
    let submitted: unknown;
    server.use(
      http.post("/console/v1/auth/complete-password-reset", async ({ request }) => {
        submitted = await request.json();
        return HttpResponse.json({
          access_token: USER_ACCESS_TOKEN,
          token_type: "Bearer",
          expires_in: 900,
          user: {
            ...TEMPORARY_PASSWORD_USER,
            password_change_required: false,
            temporary_password_expires_at: null,
          },
        });
      }),
    );
    const user = userEvent.setup();
    renderConsoleApp("/statistics");

    expect(await screen.findByText("Set a new password")).toBeInTheDocument();
    expect(window.location.pathname).toBe("/change-password");
    await user.type(screen.getByLabelText("New password"), "new-permanent-password");
    await user.type(screen.getByLabelText("Confirm new password"), "new-permanent-password");
    await user.click(screen.getByRole("button", { name: "Save new password" }));

    await waitFor(() => {
      expect(submitted).toEqual({ new_password: "new-permanent-password" });
      expect(window.location.pathname).toBe("/");
    });
  });
});

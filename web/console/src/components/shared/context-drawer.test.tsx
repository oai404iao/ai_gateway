import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { ContextDrawer } from "@/components/shared/context-drawer";

describe("ContextDrawer", () => {
  it("renders a desktop split pane with focus management, navigation, and Escape close", async () => {
    const user = userEvent.setup();
    const onClose = vi.fn();
    const onPrevious = vi.fn();
    const onNext = vi.fn();

    render(
      <MemoryRouter>
        <ContextDrawer
          open
          onClose={onClose}
          title="Channel details"
          subtitle="gpt-4o-prod"
          expandHref="/admin/channels/ch-1"
          positionLabel="2 / 10"
          hasPrevious
          hasNext
          onPrevious={onPrevious}
          onNext={onNext}
          footer={<button type="button">Save</button>}
        >
          <p>Drawer body</p>
        </ContextDrawer>
      </MemoryRouter>,
    );

    const aside = screen.getByRole("complementary", { name: "Channel details" });
    expect(aside).toBeInTheDocument();
    expect(screen.getByText("gpt-4o-prod")).toBeInTheDocument();
    expect(screen.getByText("2 / 10")).toBeInTheDocument();
    expect(screen.getByText("Drawer body")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open full page" })).toHaveAttribute(
      "href",
      "/admin/channels/ch-1",
    );

    // Focus lands on the close button when opened on desktop.
    expect(screen.getByRole("button", { name: "Close" })).toHaveFocus();

    await user.click(screen.getByRole("button", { name: "Previous item" }));
    expect(onPrevious).toHaveBeenCalledTimes(1);

    await user.click(screen.getByRole("button", { name: "Next item" }));
    expect(onNext).toHaveBeenCalledTimes(1);

    await user.keyboard("{Escape}");
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("renders nothing on desktop when closed", () => {
    render(
      <MemoryRouter>
        <ContextDrawer open={false} onClose={() => undefined} title="Hidden">
          <p>Hidden body</p>
        </ContextDrawer>
      </MemoryRouter>,
    );

    expect(screen.queryByRole("complementary")).not.toBeInTheDocument();
  });
});

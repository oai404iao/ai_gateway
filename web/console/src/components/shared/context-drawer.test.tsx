import { fireEvent, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { describe, expect, it, vi } from "vitest";
import { createI18nStore, I18nContext } from "@/app/i18n";
import { ContextDrawer } from "./context-drawer";
import { useRegisterDrawerDraft } from "./drawer-guard";

const i18nStore = createI18nStore("en-US");

function Wrapper({ children }: { children: ReactNode }) {
  return <I18nContext.Provider value={i18nStore}>{children}</I18nContext.Provider>;
}

function DirtyForm({ dirty, saving = false }: { dirty: boolean; saving?: boolean }) {
  useRegisterDrawerDraft(dirty, saving);
  return <div>Form content</div>;
}

describe("ContextDrawer guard integration", () => {
  it("intercepts Close and Escape when a registered draft is dirty", () => {
    const onClose = vi.fn();
    render(
      <Wrapper>
        <ContextDrawer open onClose={onClose} title="Edit item">
          <DirtyForm dirty />
        </ContextDrawer>
      </Wrapper>,
    );

    fireEvent.click(screen.getByRole("button", { name: "Close" }));
    expect(onClose).not.toHaveBeenCalled();
    expect(
      screen.getByRole("alertdialog", { name: "Discard unsaved changes?" }),
    ).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(onClose).not.toHaveBeenCalled();

    fireEvent.keyDown(window, { key: "Escape" });
    expect(onClose).not.toHaveBeenCalled();
    expect(
      screen.getByRole("alertdialog", { name: "Discard unsaved changes?" }),
    ).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Discard changes" }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("locks closing and navigation while saving is in progress", () => {
    const onClose = vi.fn();
    const onNext = vi.fn();
    render(
      <Wrapper>
        <ContextDrawer open onClose={onClose} onNext={onNext} hasNext title="Saving item">
          <DirtyForm dirty saving />
        </ContextDrawer>
      </Wrapper>,
    );

    expect(screen.getByRole("button", { name: "Close" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Next item" })).toBeDisabled();
    fireEvent.keyDown(window, { key: "Escape" });
    fireEvent.keyDown(window, { key: "ArrowDown" });
    expect(onClose).not.toHaveBeenCalled();
    expect(onNext).not.toHaveBeenCalled();
  });

  it("guards backAction and prev/next navigation when dirty", () => {
    const onBack = vi.fn();
    const onNext = vi.fn();
    render(
      <Wrapper>
        <ContextDrawer
          open
          onClose={vi.fn()}
          onNext={onNext}
          hasNext
          backAction={{ label: "Back to list", onClick: onBack }}
          title="Nested item"
        >
          <DirtyForm dirty />
        </ContextDrawer>
      </Wrapper>,
    );

    fireEvent.click(screen.getByRole("button", { name: "Back to list" }));
    expect(onBack).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Discard changes" }));
    expect(onBack).toHaveBeenCalledTimes(1);
  });
});

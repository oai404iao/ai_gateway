import { describe, expect, it, vi } from "vitest";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ColumnDef } from "@tanstack/react-table";
import { DataTable } from "@/components/shared/data-table";

interface Item {
  id: string;
  name: string;
  score: number;
}

const rows: Item[] = [
  { id: "a", name: "Beta", score: 20 },
  { id: "b", name: "Alpha", score: 10 },
  { id: "c", name: "Gamma", score: 30 },
];

const columns: ColumnDef<Item, unknown>[] = [
  { accessorKey: "name", header: "Name" },
  { accessorKey: "score", header: "Score" },
];

describe("DataTable", () => {
  it("sorts rows when clicking a sortable column header", async () => {
    const user = userEvent.setup();
    render(<DataTable columns={columns} data={rows} getRowId={(row) => row.id} />);

    const nameButton = screen.getByRole("button", { name: "Name" });
    await user.click(nameButton);

    const bodyRows = screen.getAllByRole("row").slice(1);
    expect(within(bodyRows[0]!).getByText("Alpha")).toBeInTheDocument();
    expect(within(bodyRows[1]!).getByText("Beta")).toBeInTheDocument();
    expect(within(bodyRows[2]!).getByText("Gamma")).toBeInTheDocument();
    expect(nameButton.closest("th")).toHaveAttribute("aria-sort", "ascending");
  });

  it("supports activeRowId highlight, pinned row actions, and keyboard navigation", async () => {
    const user = userEvent.setup();
    const onSelect = vi.fn();

    render(
      <DataTable
        columns={columns}
        data={rows}
        getRowId={(row) => row.id}
        activeRowId="b"
        onRowSelect={onSelect}
        renderRowActions={(row) => (
          <button type="button" onClick={() => undefined}>
            Inspect {row.name}
          </button>
        )}
      />,
    );

    const bodyRows = screen.getAllByRole("row").slice(1);
    expect(bodyRows[1]).toHaveAttribute("data-state", "selected");

    // Clicking an interactive button inside the pinned action cell should not trigger onRowSelect.
    await user.click(screen.getByRole("button", { name: "Inspect Beta" }));
    expect(onSelect).not.toHaveBeenCalled();

    // Keyboard ArrowDown + Enter selects the next row.
    bodyRows[0]!.focus();
    await user.keyboard("{ArrowDown}{Enter}");
    expect(onSelect).toHaveBeenCalledWith(rows[1]);
  });

  it("persists column visibility using storageKey", () => {
    const key = "test.data-table.visibility";
    window.localStorage.setItem(key, JSON.stringify({ score: false }));

    render(<DataTable columns={columns} data={rows} getRowId={(row) => row.id} storageKey={key} />);

    expect(screen.queryByRole("columnheader", { name: "Score" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Toggle columns" })).toBeInTheDocument();
    window.localStorage.removeItem(key);
  });

  it("renders empty fallback when data is empty", () => {
    render(<DataTable columns={columns} data={[]} empty={<p>No records</p>} />);
    expect(screen.getByText("No records")).toBeInTheDocument();
  });
});

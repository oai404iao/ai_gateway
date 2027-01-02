import { useState } from "react";
import { fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it, vi } from "vitest";
import { LocalDateTimeInput } from "./local-date-time-input";

it("submits 24-hour local time with seconds, blocks incomplete values and clears both fields", async () => {
  const submit = vi.fn();
  function Filter() {
    const [value, setValue] = useState("");
    return (
      <form
        onSubmit={(event) => {
          event.preventDefault();
          submit(value);
        }}
      >
        <LocalDateTimeInput id="from" label="开始时间" value={value} onValueChange={setValue} />
        <button type="submit">应用</button>
      </form>
    );
  }
  render(<Filter />);
  const user = userEvent.setup();
  const date = screen.getByLabelText("开始时间");
  const time = screen.getByRole("textbox", { name: "开始时间 (HH:mm:ss)" });
  const apply = screen.getByRole("button");
  await user.type(time, "17:42:09");
  await user.click(apply);
  expect(submit).not.toHaveBeenCalled();
  fireEvent.change(date, { target: { value: "2026-03-04" } });
  await user.click(apply);
  expect(submit).toHaveBeenCalledWith("2026-03-04T17:42:09");
  await user.clear(time);
  await user.type(time, "24:00");
  await user.click(apply);
  expect(submit).toHaveBeenCalledTimes(1);
  fireEvent.change(date, { target: { value: "" } });
  expect(time).toHaveValue("");
  await user.click(apply);
  expect(submit).toHaveBeenLastCalledWith("");
});

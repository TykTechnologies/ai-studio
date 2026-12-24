import React from "react";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import testTheme from "../../utils/testTheme";
import DateRangePicker from "./DateRangePicker";

const renderPicker = (props, onUpdate = jest.fn()) =>
  render(
    <ThemeProvider theme={testTheme}>
      <DateRangePicker
        startDate="2026-12-01"
        endDate="2026-12-07"
        onStartDateChange={() => {}}
        onEndDateChange={() => {}}
        onUpdate={onUpdate}
        updateMode="manual"
        {...props}
      />
    </ThemeProvider>,
  );

describe("DateRangePicker Update button", () => {
  it("updates on click", async () => {
    const onUpdate = jest.fn();
    renderPicker({}, onUpdate);
    await userEvent.click(screen.getByRole("button", { name: "Update" }));
    expect(onUpdate).toHaveBeenCalledTimes(1);
  });

  it("is disabled and reads Loading… while updating", () => {
    renderPicker({ updating: true });
    expect(screen.queryByRole("button", { name: "Update" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: /Loading…/ })).toBeDisabled();
  });
});

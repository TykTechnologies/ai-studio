import React, { useState } from "react";
import { render, screen, fireEvent, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import ModelChipInput from "./ModelChipInput";

const Harness = ({ initial, unique }) => {
  const [values, setValues] = useState(initial);
  return (
    <div data-testid="harness">
      <ModelChipInput values={values} onChange={setValues} unique={unique} label="Model" addLabel="Add model" inputTestId="model-input" />
    </div>
  );
};

const chips = () => within(screen.getByTestId("harness")).queryAllByText(/.+/, { selector: ".MuiChip-label" }).map((c) => c.textContent);

describe("ModelChipInput", () => {
  it("adds the trimmed value on Enter and on the add button, and ignores a blank one", () => {
    render(<Harness initial={[]} />);
    const input = screen.getByTestId("model-input");
    fireEvent.change(input, { target: { value: "  gpt-4.*  " } });
    fireEvent.keyPress(input, { key: "Enter", code: "Enter", charCode: 13 });
    fireEvent.change(input, { target: { value: "claude" } });
    fireEvent.click(screen.getByRole("button", { name: "Add model" }));
    fireEvent.change(input, { target: { value: "   " } });
    fireEvent.click(screen.getByRole("button", { name: "Add model" }));
    expect(chips()).toEqual(["gpt-4.*", "claude"]);
    expect(input).toHaveValue("   ");
  });

  it("with unique, does not add an entry twice; without it, does", () => {
    const { unmount } = render(<Harness initial={["a"]} unique />);
    fireEvent.change(screen.getByTestId("model-input"), { target: { value: "a" } });
    fireEvent.click(screen.getByRole("button", { name: "Add model" }));
    expect(chips()).toEqual(["a"]);
    unmount();
    render(<Harness initial={["a"]} />);
    fireEvent.change(screen.getByTestId("model-input"), { target: { value: "a" } });
    fireEvent.click(screen.getByRole("button", { name: "Add model" }));
    expect(chips()).toEqual(["a", "a"]);
  });

  it("removes only the deleted chip, even when its value repeats", () => {
    render(<Harness initial={["a", "b", "a"]} />);
    fireEvent.click(within(screen.getAllByText("a")[1].closest(".MuiChip-root")).getByTestId("CancelIcon"));
    expect(chips()).toEqual(["a", "b"]);
    fireEvent.click(within(screen.getByText("b").closest(".MuiChip-root")).getByTestId("CancelIcon"));
    expect(chips()).toEqual(["a"]);
  });
});

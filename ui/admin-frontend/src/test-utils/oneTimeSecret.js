import { fireEvent, screen } from "@testing-library/react";

/** Tries to close the open dialog by accident: a click outside it, then Escape. */
export const tryToDismissDialog = () => {
  const outside = screen.getByRole("dialog").parentElement;
  fireEvent.mouseDown(outside);
  fireEvent.click(outside);
  fireEvent.keyDown(screen.getByRole("dialog"), { key: "Escape", code: "Escape" });
};

import React from "react";
import { render } from "@testing-library/react";
import { tryToDismissDialog } from "../../test-utils/oneTimeSecret";
import OneTimeSecretDialog from "./OneTimeSecretDialog";

describe("OneTimeSecretDialog", () => {
  it.each([
    ["ignores a click outside and Escape while it shows a secret", true, []],
    ["closes on both without a secret", false, ["backdropClick", "escapeKeyDown"]],
  ])("%s", (_, secretShown, reasons) => {
    const onClose = jest.fn();
    render(
      <OneTimeSecretDialog open secretShown={secretShown} onClose={onClose}>
        content
      </OneTimeSecretDialog>
    );
    tryToDismissDialog();
    expect(onClose.mock.calls.map(([, reason]) => reason)).toEqual(reasons);
  });
});

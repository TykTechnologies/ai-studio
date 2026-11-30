import React from "react";
import { render, screen } from "@testing-library/react";
import PasswordCriteria from "./PasswordCriteria";
import { DEFAULT_PASSWORD_POLICY } from "../../common/passwordPolicy";

const met = (key) => screen.getByTestId(`password-criterion-${key}`).getAttribute("data-met");

describe("PasswordCriteria", () => {
  test("lists the five rules with their labels", () => {
    render(<PasswordCriteria password="" policy={DEFAULT_PASSWORD_POLICY} />);
    for (const label of [
      "At least 8 characters",
      "Contains an uppercase letter",
      "Contains a lowercase letter",
      "Contains a number",
      "Contains a special character",
    ]) {
      expect(screen.getByText(label)).toBeInTheDocument();
    }
  });

  test.each(["qwe123", "A"])("TAS-22: %p does not tick the special character", (pw) => {
    render(<PasswordCriteria password={pw} policy={DEFAULT_PASSWORD_POLICY} />);
    expect(met("special")).toBe("false");
  });

  test("marks each rule met or not", () => {
    render(<PasswordCriteria password="qweASD123" policy={DEFAULT_PASSWORD_POLICY} />);
    expect(met("length")).toBe("true");
    expect(met("upper")).toBe("true");
    expect(met("lower")).toBe("true");
    expect(met("digit")).toBe("true");
    expect(met("special")).toBe("false");
  });
});

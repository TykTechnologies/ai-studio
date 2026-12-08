import React from "react";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ThemeProvider } from "@mui/material/styles";
import testTheme from "../../../utils/testTheme";
import GroupOwnersSection from "./GroupOwnersSection";

const renderSection = (props) =>
  render(
    <ThemeProvider theme={testTheme}>
      <GroupOwnersSection {...props} />
    </ThemeProvider>,
  );

const members = [
  { id: "1", attributes: { name: "Ada", email: "ada@example.com" } },
  { id: "2", attributes: { name: "Bo", email: "bo@example.com" } },
];

describe("GroupOwnersSection", () => {
  it("shows the owners among the members and picks another member", async () => {
    const onChange = jest.fn();
    renderSection({ members, value: ["1"], onChange });
    expect(screen.getByText("Ada")).toBeInTheDocument();

    await userEvent.click(screen.getByLabelText("Owners"));
    await userEvent.click(await screen.findByRole("option", { name: "Bo" }));
    expect(onChange).toHaveBeenCalledWith(["1", "2"]);
  });

  it("offers no one until the team has members", async () => {
    renderSection({ members: [], value: [], onChange: jest.fn() });
    await userEvent.click(screen.getByLabelText("Owners"));
    expect(await screen.findByText("Add members to the team first")).toBeInTheDocument();
  });
});

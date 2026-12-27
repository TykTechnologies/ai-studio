import React from "react";
import { fireEvent, render, screen } from "@testing-library/react";
import "@testing-library/jest-dom";
import OnBehalfOfCaption from "./OnBehalfOfCaption";

describe("OnBehalfOfCaption", () => {
  it("shows who the call was for and the acting agent", () => {
    render(<OnBehalfOfCaption attributes={{ on_behalf_of: "alice@example.com", acting_agent: "agent-7" }} />);
    expect(screen.getByText("For: alice@example.com")).toBeInTheDocument();
    expect(screen.getByText("Acting agent: agent-7")).toBeInTheDocument();
  });

  it.each([
    ["verified", ""],
    ["declared", " (declared, not verified)"],
    ["asserted", " (asserted by the agent)"],
    ["none", " (not verified)"],
    ["something new", " (not verified)"],
    [undefined, ""],
  ])("marks a subject whose verification is %s", (subject_verification, mark) => {
    render(<OnBehalfOfCaption attributes={{ on_behalf_of: "alice", acting_agent: "7", identity: { subject_verification } }} />);
    expect(screen.getByTestId("on-behalf-of").textContent.trim()).toBe(`For: alice${mark || " "}Acting agent: 7`);
  });

  it("shows only what is set", () => {
    render(<OnBehalfOfCaption attributes={{ acting_agent: "agent-7", identity: { subject_verification: "none" } }} />);
    expect(screen.queryByText(/^For:/)).not.toBeInTheDocument();
    expect(screen.getByText("Acting agent: agent-7")).toBeInTheDocument();
  });

  it("shows the OAuth client and the assurance, also without a subject", () => {
    const { rerender } = render(
      <OnBehalfOfCaption attributes={{ on_behalf_of: "alice", identity: { client_id: "cli-1", assurance: "delegated", subject_verification: "verified" } }} />,
    );
    expect(screen.getByText("OAuth client: cli-1")).toBeInTheDocument();
    expect(screen.getByText("Assurance: delegated")).toBeInTheDocument();
    rerender(<OnBehalfOfCaption attributes={{ identity: { assurance: "key" } }} />);
    expect(screen.getByTestId("on-behalf-of")).toHaveTextContent(/^Assurance: key$/);
  });

  it("shows a long id whole on hover, and can be focused for it", async () => {
    const id = "0192a4c8-7f00-7000-8000-000000000001";
    render(<OnBehalfOfCaption attributes={{ acting_agent: id }} />);
    const line = screen.getByText(`Acting agent: ${id}`);
    expect(line).toHaveAttribute("tabindex", "0");
    fireEvent.mouseOver(line);
    expect(await screen.findByRole("tooltip")).toHaveTextContent(id);
  });

  it("renders nothing without either", () => {
    const { container } = render(<OnBehalfOfCaption attributes={{ vendor: "openai" }} />);
    expect(container).toBeEmptyDOMElement();
  });
});

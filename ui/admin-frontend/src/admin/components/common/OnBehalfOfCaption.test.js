import React from "react";
import { render, screen } from "@testing-library/react";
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

  it("renders nothing without either", () => {
    const { container } = render(<OnBehalfOfCaption attributes={{ vendor: "openai" }} />);
    expect(container).toBeEmptyDOMElement();
  });
});

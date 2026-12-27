import React from "react";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import "@testing-library/jest-dom";
import AgentCaption from "./AgentCaption";
import ProxyLogAgentFilters, { useProxyLogAgentFilters } from "./ProxyLogAgentFilters";

const Harness = ({ seen }) => {
  const { filters, setFilters, params } = useProxyLogAgentFilters();
  seen.add(params);
  return (
    <>
      <ProxyLogAgentFilters filters={filters} onChange={setFilters} />
      <div data-testid="params">{JSON.stringify(params)}</div>
    </>
  );
};

const params = () => JSON.parse(screen.getByTestId("params").textContent);

describe("ProxyLogAgentFilters", () => {
  it("turns the inputs into request params, once per change", async () => {
    const seen = new Set();
    const { rerender } = render(<Harness seen={seen} />);
    expect(params()).toEqual({});
    await userEvent.type(screen.getByLabelText("Agent type"), "acme_bot");
    await userEvent.type(screen.getByLabelText("Session ID"), " s 1 ");
    await userEvent.click(screen.getByLabelText("Agent type source"));
    await userEvent.click(await screen.findByRole("option", { name: "Declared by the client" }));
    await waitFor(() => expect(params()).toEqual({ agent_type_id: "acme_bot", agent_type_source: "declared", session_id: "s 1" }));
    const count = seen.size;
    rerender(<Harness seen={seen} />);
    expect(seen.size).toBe(count);
  });

  it.each([
    ["Only agent versions too old or blocked", "agent_version_flagged"],
    ["Only agent types unexpected or missing", "agent_type_mismatch"],
  ])("asks for flagged calls, without a session: %s", async (label, param) => {
    render(<Harness seen={new Set()} />);
    const box = screen.getByLabelText(label);
    await userEvent.click(box);
    await waitFor(() => expect(params()).toEqual({ [param]: true }));
    await userEvent.click(box);
    await waitFor(() => expect(params()).toEqual({}));
  });

  it("does not send an agent type the API would refuse", async () => {
    render(<Harness seen={new Set()} />);
    await userEvent.type(screen.getByLabelText("Session ID"), "x");
    await userEvent.type(screen.getByLabelText("Agent type"), "claude code");
    expect(screen.getByText("An agent type ID, such as claude_code")).toBeInTheDocument();
    await waitFor(() => expect(params()).toEqual({ session_id: "x" }));
  });
});

describe("AgentCaption", () => {
  it("shows the agent and session of a log row", () => {
    render(
      <AgentCaption
        attributes={{ identity: { agent_type_id: "codex", agent_type_version: "1.2.3", agent_type_source: "declared", session_id: "s1" } }}
      />,
    );
    expect(screen.getByText("Agent type: codex 1.2.3 (declared by the client)")).toBeInTheDocument();
    expect(screen.getByText("Session: s1")).toBeInTheDocument();
  });

  it("marks a version the catalog does not accept, without a session", () => {
    render(<AgentCaption attributes={{ agent_version_flag: "below_min", identity: { agent_type_id: "codex", agent_type_version: "0.1" } }} />);
    expect(screen.getByText("Agent type: codex 0.1")).toBeInTheDocument();
    expect(screen.getByText("Version too old")).toBeInTheDocument();
  });

  it.each([
    ["unexpected", { agent_type_id: "codex" }, "Not expected by the project"],
    ["unknown", undefined, "No agent type"],
  ])("marks a call whose agent type is %s to its project", (agent_type_mismatch, identity, text) => {
    render(<AgentCaption attributes={{ agent_type_mismatch, identity }} />);
    expect(screen.getByText(text)).toBeInTheDocument();
  });

  it.each([
    ["verified", "Policy: eng v7 (verified)"],
    ["declared", "Policy: eng v7 (declared, not verified)"],
    ["something new", "Policy: eng v7 (not verified)"],
    [undefined, "Policy: eng v7"],
  ])("shows the managed policy and how sure it is: %s", async (managed_policy_verification, text) => {
    const checksum = "sha256:2d711642b726b04401627ca9fbac32f5";
    const identity = { managed_policy_id: "eng", managed_policy_version: "7", managed_policy_checksum: checksum, managed_policy_verification };
    render(<AgentCaption attributes={{ identity }} />);
    const line = screen.getByTestId("agent-policy");
    expect(line.textContent.trim()).toBe(text);
    await userEvent.hover(line);
    expect(await screen.findByText(`Policy checksum: ${checksum}`)).toBeInTheDocument();
  });

  it("is empty for a row without them", () => {
    const { container } = render(<AgentCaption attributes={{}} />);
    expect(container).toBeEmptyDOMElement();
  });
});

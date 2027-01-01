import React from "react";
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import { SessionDetailProvider } from "./SessionDetailContext";
import { SessionHeader, SummaryStrip } from "./SessionHeader";
import SpanDrawer from "./SpanDrawer";
import { codingSessionService } from "../../services/codingSessionService";
import agentTracingService from "../../services/agentTracingService";
import { GOVERNED_FACTS, factsIn, governedSession } from "../coding-agents/governanceTestFixture";
import { SESSION_ID, detail, ids, spans } from "./testFixture";

jest.mock("../../services/agentTracingService");
jest.mock("../../services/codingSessionService");
let mockGranted = () => true;
jest.mock("../../context/PermissionsContext", () => ({ usePermissions: () => ({ can: (p) => mockGranted(p) }) }));
jest.mock("../coding-agents/useAgentTypeCatalog", () => ({ __esModule: true, default: () => [{ id: "claude_code", name: "Claude Code" }] }));

const appId = detail().session.app_id;
const show = async (ui, state = {}, trace = {}) => {
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>
        <SessionDetailProvider detail={{ ...detail(), agents: trace.agents || [] }} spans={trace.spans || spans} resources={[]} initialState={state}>
          {ui}
        </SessionDetailProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );
  // The answers of the mocked reads.
  await act(async () => {
    await Promise.resolve();
  });
};
const FAILED = "Could not look up the coding session.";
const NAME = /Open coding session/;

beforeEach(() => {
  mockGranted = () => true;
  codingSessionService.get.mockReset().mockReturnValue(new Promise(() => {}));
  agentTracingService.getSpan.mockImplementation((id) => Promise.resolve({ span: spans.find((s) => s.span_id === id), events: [], resources: [] }));
});

describe("Open coding session in the trace header", () => {
  const session = (over = {}) => ({ id: 5, parent_id: null, app_id: appId, agent_type: "claude_code", started_at: "2026-12-22T10:00:00Z", calls: 3, first_call_id: 11, ...over });
  const answer = (data, total = data.length) => agentTracingService.codingSessions.mockResolvedValue({ data, meta: { total_count: total } });

  it("links to the only one", async () => {
    answer([session()]);
    await show(<SessionHeader />);
    expect(screen.getByRole("link", { name: "Open coding session" })).toHaveAttribute("href", "/admin/coding-sessions/5");
    expect(agentTracingService.codingSessions).toHaveBeenCalledWith(SESSION_ID);
  });

  it("lists several with their agent type and start", async () => {
    answer([session(), session({ id: 6, agent_type: "" })], 101);
    await show(<SessionHeader />);
    fireEvent.click(screen.getByRole("button", { name: "Open coding session (101)" }));
    const items = screen.getAllByRole("menuitem");
    const at = new Date("2026-12-22T10:00:00Z").toLocaleString();
    expect(items.map((i) => i.textContent)).toEqual([`Claude Code · ${at}`, `Unknown · ${at}`]);
    expect(items.map((i) => i.getAttribute("href"))).toEqual(["/admin/coding-sessions/5", "/admin/coding-sessions/6"]);
    expect(screen.getByText("Only the latest 2 are listed.")).toBeInTheDocument();
  });

  it("shows nothing for a trace without one", async () => {
    answer([]);
    await show(<SessionHeader />);
    expect(screen.queryByText(NAME)).not.toBeInTheDocument();
    expect(screen.queryByText(FAILED)).not.toBeInTheDocument();
  });

  it("says when the lookup failed", async () => {
    agentTracingService.codingSessions.mockRejectedValue(new Error("down"));
    await show(<SessionHeader />);
    expect(screen.getByText(FAILED)).toBeInTheDocument();
  });

  it("asks nothing without the right to read analytics", async () => {
    mockGranted = (p) => p !== "analytics:read";
    await show(<SessionHeader />);
    expect(screen.queryByText(NAME)).not.toBeInTheDocument();
    expect(agentTracingService.codingSessions).not.toHaveBeenCalled();
  });
});

describe("The rules of the coding session in the trace header", () => {
  const sessions = (...list) =>
    agentTracingService.codingSessions.mockResolvedValue({ data: list.map((id) => ({ id, agent_type: "claude_code" })), meta: { total_count: list.length } });

  it("shows them for the only one", async () => {
    sessions(5);
    codingSessionService.get.mockResolvedValue(governedSession());
    await show(<SessionHeader />);
    expect(codingSessionService.get.mock.calls).toEqual([[5]]);
    expect(factsIn(screen.getByTestId("coding-session-facts"))).toEqual(GOVERNED_FACTS);
  });

  it.each([
    ["token", "(verified)", "(verified)"],
    ["detected", "(not verified)", "(declared, not verified)"],
  ])("says the same as the trace's own agents about whether the agent was verified: %s", async (source, facts, agents) => {
    const trace = {
      agents: [{ id: "a", name: "claude_code", declared: true }],
      spans: spans.map((s) => ({ ...s, agent_id: "a", attributes: { "tyk.identity.agent_type.id": "claude_code", "tyk.identity.agent_type.source": source } })),
    };
    const both = <><SessionHeader /><SummaryStrip /></>;
    sessions(5);
    codingSessionService.get.mockResolvedValue(governedSession({ governance: { agent_type_sources: [source] } }));
    await show(both, {}, trace);
    expect(factsIn(screen.getByTestId("coding-session-facts"))["Coding agent"]).toContain(`Claude Code 2.1.0 ${facts}`);
    expect(screen.getByTestId("summary-strip")).toHaveTextContent(`claude_code${agents}`);

    cleanup();
    mockGranted = (p) => p !== "analytics:read";
    await show(both, {}, trace);
    expect(screen.queryByTestId("coding-session-facts")).not.toBeInTheDocument();
    expect(screen.getByTestId("summary-strip")).toHaveTextContent(`claude_code${agents}`);
  });

  it("shows no summary of several", async () => {
    sessions(5, 6);
    await show(<SessionHeader />);
    expect(screen.getByRole("button", { name: "Open coding session (2)" })).toBeInTheDocument();
    expect(codingSessionService.get).not.toHaveBeenCalled();
    expect(screen.queryByTestId("coding-session-facts")).not.toBeInTheDocument();
  });

  it("asks nothing without the right to read analytics", async () => {
    sessions(5);
    mockGranted = (p) => p !== "analytics:read";
    await show(<SessionHeader />);
    expect(codingSessionService.get).not.toHaveBeenCalled();
    expect(screen.queryByTestId("coding-session-facts")).not.toBeInTheDocument();
  });

  it("says when they could not be loaded, and keeps the link", async () => {
    sessions(5);
    codingSessionService.get.mockRejectedValue(new Error("down"));
    await show(<SessionHeader />);
    expect(screen.getByText("Could not load the rules of the coding session.")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open coding session" })).toBeInTheDocument();
  });
});

describe("Open coding session in the drawer of a step", () => {
  beforeEach(() => agentTracingService.spanIntegrityAlerts.mockResolvedValue({ data: [], total_count: 0 }));
  const call = (over = {}) => ({ id: 11, coding_session_id: 5, time: "2026-12-22T10:00:00Z", llm_id: 1, model: "m", vendor: "v", last: true, ...over });
  const answer = (data) => agentTracingService.spanCalls.mockResolvedValue({ data });

  it("opens the coding session at the call", async () => {
    answer([call()]);
    await show(<SpanDrawer />, { drawerSpanId: ids.llm1 });
    expect(screen.getByRole("link", { name: "Open coding session" })).toHaveAttribute("href", "/admin/coding-sessions/5?call=11");
    expect(agentTracingService.spanCalls.mock.calls).toEqual([[ids.llm1, appId]]);
  });

  it("opens the last of the failover attempts", async () => {
    answer([call({ last: false }), call({ id: 12, last: false }), call({ id: 13 })]);
    await show(<SpanDrawer />, { drawerSpanId: ids.llm1 });
    expect(screen.getByRole("link", { name: "Open coding session" })).toHaveAttribute("href", "/admin/coding-sessions/5?call=13");
  });

  it.each([
    ["without a usage record", []],
    ["of an agent that is not a coding agent", [call({ coding_session_id: null })]],
  ])("shows nothing for a call %s", async (_, data) => {
    answer(data);
    await show(<SpanDrawer />, { drawerSpanId: ids.llm1 });
    expect(screen.queryByText(NAME)).not.toBeInTheDocument();
    expect(screen.queryByText(FAILED)).not.toBeInTheDocument();
  });

  it("says when the lookup failed", async () => {
    agentTracingService.spanCalls.mockRejectedValue(new Error("down"));
    await show(<SpanDrawer />, { drawerSpanId: ids.llm1 });
    expect(screen.getByText(FAILED)).toBeInTheDocument();
  });

  it.each([
    ["while the drawer is closed", undefined, () => true],
    ["for a step that is not a model call", ids.tool1, () => true],
    ["without the right to read analytics", ids.llm1, (p) => p !== "analytics:read"],
  ])("asks nothing %s", async (_, drawerSpanId, granted) => {
    mockGranted = granted;
    await show(<SpanDrawer />, { drawerSpanId });
    expect(screen.queryByText(NAME)).not.toBeInTheDocument();
    expect(agentTracingService.spanCalls).not.toHaveBeenCalled();
  });
});

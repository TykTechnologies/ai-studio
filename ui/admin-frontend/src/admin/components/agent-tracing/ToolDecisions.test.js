import React from "react";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import { usePermissions } from "../../context/PermissionsContext";
import agentTracingService from "../../services/agentTracingService";
import { SessionDetailProvider, useSessionDetail } from "./SessionDetailContext";
import SpanDrawer from "./SpanDrawer";
import TimelineView from "./TimelineView";
import { ToolDecisionSummary, useToolDecisions } from "./ToolDecisions";
import TranscriptView from "./TranscriptView";
import { decisionSegments, decisionsText } from "./toolDecisionModel";
import { SESSION_ID, detail, ids, spans } from "./testFixture";

jest.mock("../../services/agentTracingService");
jest.mock("../../context/PermissionsContext", () => ({ usePermissions: jest.fn() }));

const decision = (match, rule, more) => ({
  match, span_id: match === "step" ? ids.client : null, trace_id: match === "session" ? null : spans[0].trace_id,
  decided_at: "2026-10-20T10:00:05Z", agent_type: "claude_code", tool_kind: "read", mcp_server: "", tool: "",
  pack_id: "eng", pack_version: "2", rule_id: rule, outcome: "deny", mode: "enforce", gap: "", ...more,
});
const three = [decision("step", "no-env"), decision("turn", "rm", { mode: "log_only" }), decision("session", "jira", { outcome: "ask" })];

let granted;
beforeEach(() => {
  granted = ["tool-decisions:read"];
  usePermissions.mockReturnValue({ can: (p) => granted.includes(p) });
  agentTracingService.toolDecisions.mockResolvedValue({ data: three, has_more: false });
  agentTracingService.getSpan.mockImplementation((id) => Promise.resolve({ span: spans.find((s) => s.span_id === id), events: [], resources: [] }));
});

const Opened = () => <output data-testid="opened">{useSessionDetail().drawerSpanId}</output>;
const Page = ({ children, initialState }) => {
  const decisions = useToolDecisions(SESSION_ID);
  return (
    <SessionDetailProvider detail={detail()} spans={spans} resources={[]} decisions={decisions} initialState={initialState}>
      <ToolDecisionSummary />
      {children}
      <Opened />
    </SessionDetailProvider>
  );
};
const show = (children, initialState) =>
  render(
    <MemoryRouter>
      <ThemeProvider theme={testTheme}>
        <Page initialState={initialState}>{children}</Page>
      </ThemeProvider>
    </MemoryRouter>,
  );

it("lists every decision with how it was matched", async () => {
  show();
  const box = await screen.findByRole("region", { name: "Tool rule decisions" });
  expect(box).toHaveTextContent("1 at a step · 1 in a turn, step not known · 1 in the coding session only");
  expect(box).toHaveTextContent("There can be more than are matched here: see Tool decisions.");
  fireEvent.click(within(box).getByRole("button", { name: "Show" }));
  const rows = within(box).getAllByTestId("tool-decision");
  expect(rows[0]).toHaveTextContent("DenyRule no-env (eng, version 2)");
  expect(rows[0]).toHaveTextContent("Exact step: same tool call ID");
  expect(rows[1]).toHaveTextContent("Would deny");
  expect(rows[1]).toHaveTextContent("Same turn: the step is not known. Log only: nothing was applied.");
  expect(rows[2]).toHaveTextContent("Same coding session only: the step and the turn are not known");
  expect(box).toHaveTextContent("These IDs are no proof.");
  expect(within(box).getAllByRole("button", { name: "Open step" })).toHaveLength(1);
  fireEvent.click(within(box).getByRole("button", { name: "Open step" }));
  expect(screen.getByTestId("opened")).toHaveTextContent(ids.client);
});

it("says when only the latest are listed", async () => {
  agentTracingService.toolDecisions.mockResolvedValue({ data: three, has_more: true });
  show();
  expect(await screen.findByText(/Tool rule decisions \(the latest 3\)/)).toBeInTheDocument();
});

it("asks and shows nothing without the right to read tool decisions", async () => {
  granted = ["traces:read", "analytics:read"];
  show(<TranscriptView />);
  await screen.findByTestId("transcript");
  expect(agentTracingService.toolDecisions).not.toHaveBeenCalled();
  expect(screen.queryByText(/Tool rule/)).not.toBeInTheDocument();
});

it("shows nothing when there are none or the licence has none", async () => {
  agentTracingService.toolDecisions.mockRejectedValue({ response: { status: 402 } });
  show();
  await waitFor(() => expect(agentTracingService.toolDecisions).toHaveBeenCalledWith(SESSION_ID));
  expect(screen.queryByText(/tool rule/i)).not.toBeInTheDocument();
});

it.each([
  ["no_user", /cannot be matched to this trace, as its model calls name no signed-in user\. That is usually so when the agent uses an App key/],
  ["not_found", /No decisions of tool rules were matched to this trace\. Only calls that a rule denied or asked about, or would have, are shown here/],
])("says why none are matched, and that there can be some: %s", async (reason, text) => {
  agentTracingService.toolDecisions.mockResolvedValue({ data: [], has_more: false, missing_reason: reason });
  show();
  expect(await screen.findByText(text)).toHaveTextContent("There can be some under Tool decisions.");
  expect(screen.getByRole("link", { name: "Tool decisions" })).toHaveAttribute("href", "/admin/tool-decisions");
});

it("says nothing about an agent that is no coding agent", async () => {
  agentTracingService.toolDecisions.mockResolvedValue({ data: [], has_more: false, missing_reason: "no_coding_session" });
  show();
  await waitFor(() => expect(agentTracingService.toolDecisions).toHaveBeenCalled());
  expect(screen.queryByText(/tool rule/i)).not.toBeInTheDocument();
});

it("says that they could not be loaded", async () => {
  agentTracingService.toolDecisions.mockRejectedValue({ response: { status: 503 } });
  show();
  expect(await screen.findByText("Could not load the decisions of tool rules.")).toBeInTheDocument();
});

it("puts them at the step and the turn of the transcript", async () => {
  show(<TranscriptView />);
  const step = await screen.findByRole("list", { name: "Tool rule decisions about this step" });
  expect(step).toHaveTextContent("Rule no-env");
  expect(step).toHaveTextContent("Exact step");
  const turn = screen.getByRole("list", { name: "Tool rule decisions in this turn" });
  expect(turn).toHaveTextContent("Rule rm");
  expect(turn).toHaveTextContent("Same turn");
  expect(within(screen.getByTestId("transcript")).queryByText(/Rule jira/)).not.toBeInTheDocument();
});

it("shows the first of many", async () => {
  agentTracingService.toolDecisions.mockResolvedValue({ data: Array.from({ length: 7 }, (_, i) => decision("turn", `r${i}`)) });
  show(<TranscriptView />);
  const turn = await screen.findByRole("list", { name: "Tool rule decisions in this turn" });
  expect(within(turn).getAllByRole("listitem")).toHaveLength(5);
  fireEvent.click(screen.getByRole("button", { name: "Show all 7" }));
  expect(within(turn).getAllByRole("listitem")).toHaveLength(7);
});

it("marks them in the timeline", async () => {
  show(<TimelineView />);
  await waitFor(() => expect(screen.getByTitle("Tool rules: Deny")).toBeInTheDocument());
  expect(screen.getByTestId("turn-decisions")).toHaveTextContent("Would deny");
  expect(screen.getByRole("button", { name: "Turn 1, step not known: Would deny" })).toBeInTheDocument();
});

it("shows them in the drawer of their step only", async () => {
  const { unmount } = show(<SpanDrawer />, { drawerSpanId: ids.client });
  expect(await screen.findByRole("heading", { name: "Tool rule decisions" })).toBeInTheDocument();
  expect(screen.getByText(/without the command, the path or the arguments/)).toBeInTheDocument();
  unmount();
  show(<SpanDrawer />, { drawerSpanId: ids.tool1 });
  await waitFor(() => expect(agentTracingService.getSpan).toHaveBeenCalledWith(ids.tool1, 7));
  await screen.findByText("Tool rule decisions:", { exact: false });
  expect(screen.queryByRole("heading", { name: "Tool rule decisions" })).not.toBeInTheDocument();
});

it("counts equal outcomes", () => {
  expect(decisionsText([three[0], three[0], three[1]])).toBe("2 × Deny, Would deny");
});

it("numbers a turn as the transcript does, whatever range is selected", () => {
  const byTurn = new Map([["c", three]]);
  expect(decisionSegments([{ traceId: "b" }, { traceId: "c" }], byTurn, [{ trace_id: "c", turn_index: 2 }])).toEqual([{ traceId: "c", index: 2, decisions: three }]);
});

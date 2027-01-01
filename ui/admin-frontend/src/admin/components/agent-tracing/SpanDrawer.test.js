import React from "react";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { MemoryRouter } from "react-router-dom";
import { ThemeProvider } from "@mui/material/styles";
import testTheme from "../../utils/testTheme";
import { SessionDetailProvider } from "./SessionDetailContext";
import SpanDrawer from "./SpanDrawer";
import { usePermissions } from "../../context/PermissionsContext";
import agentTracingService from "../../services/agentTracingService";
import { detail, ids, spans } from "./testFixture";
import { indexDecisions } from "./toolDecisionModel";

jest.mock("../../services/agentTracingService");
jest.mock("../../context/PermissionsContext", () => ({ usePermissions: jest.fn() }));

beforeEach(() => {
  usePermissions.mockReturnValue({ can: () => false });
  agentTracingService.spanCalls.mockResolvedValue({ data: [], total_count: 0 });
  agentTracingService.spanIntegrityAlerts.mockResolvedValue({ data: [], total_count: 0 });
});

const renderDrawer = (props) =>
  render(
    <MemoryRouter>
      <ThemeProvider theme={testTheme}>
        <SessionDetailProvider detail={detail()} spans={spans} resources={[]} initialState={{ drawerSpanId: ids.llm1 }} {...props}>
          <SpanDrawer />
        </SessionDetailProvider>
      </ThemeProvider>
    </MemoryRouter>,
  );

const rowValue = async (label) => {
  const cell = await screen.findByText(label);
  return within(cell.closest("tr")).getAllByRole("cell")[1];
};

it("starts below the top bar, so that its title and Close stay visible (TAS-138 QA)", async () => {
  agentTracingService.getSpan.mockResolvedValue({ span: spans[0], events: [], resources: [] });
  renderDrawer();
  expect(await screen.findByRole("dialog")).toHaveStyle({
    top: "var(--studio-header-height)",
    height: "calc(100% - var(--studio-header-height))",
  });
});

// The Overview shows who the call was for and which agent made it, from the
// span read (GET /agent-tracing/spans/{id}), which carries on_behalf_of as
// the viewer may see it: the pseudonym without content access (znqr.109).
describe("SpanDrawer identity rows", () => {
  it("shows the span read's on_behalf_of and acting_agent", async () => {
    agentTracingService.getSpan.mockResolvedValue({
      span: { ...spans[0], on_behalf_of: "pseudo-7f3a", acting_agent: "agent-bot-7" },
      events: [],
      resources: [],
    });
    renderDrawer();
    expect(await rowValue("On behalf of")).toHaveTextContent("pseudo-7f3a");
    expect(await rowValue("Acting agent")).toHaveTextContent("agent-bot-7");
    expect(agentTracingService.getSpan).toHaveBeenCalledWith(ids.llm1, detail().session.app_id);
  });

  it.each([
    ["verified", ""],
    ["declared", "(declared, not verified)"],
    ["asserted", "(asserted by the agent)"],
    ["none", "(not verified)"],
    ["something new", "(not verified)"],
    [undefined, ""],
  ])("marks a subject whose verification is %s", async (verification, mark) => {
    const attributes = verification ? { "tyk.identity.subject.verification": verification } : {};
    agentTracingService.getSpan.mockResolvedValue({
      span: { ...spans[0], on_behalf_of: "alice", attributes },
      events: [],
      resources: [],
    });
    renderDrawer();
    const cell = await rowValue("On behalf of");
    expect(cell.textContent.trim()).toBe(`alice ${mark}`.trim());
  });

  it("leaves the rows out for a span without an identity", async () => {
    const read = Promise.resolve({ span: spans[0], events: [], resources: [] });
    agentTracingService.getSpan.mockReturnValue(read);
    renderDrawer();
    // Assert on the span read, not on the skeleton shown before it resolves.
    await act(async () => {
      await read;
    });
    expect(agentTracingService.getSpan).toHaveBeenCalledWith(ids.llm1, detail().session.app_id);
    expect(await screen.findByText("Kind")).toBeInTheDocument();
    expect(screen.queryByText("On behalf of")).not.toBeInTheDocument();
    expect(screen.queryByText("Acting agent")).not.toBeInTheDocument();
  });
});

// TAS-138: a model call carries the gateway's request id, which leads to its
// proxy log.
describe("SpanDrawer request log row", () => {
  const REQ = "tyai_0123456789abcdef0123456789abcdef";
  const read = (attributes) =>
    agentTracingService.getSpan.mockResolvedValue({ span: { ...spans[0], attributes }, events: [], resources: [] });

  it("shows the request id and links to the call's log", async () => {
    usePermissions.mockReturnValue({ can: (p) => p === "proxy-logs:read" || p === "apps:read" });
    read({ "tyk.request.id": REQ });
    renderDrawer();
    const cell = await rowValue("Request log");
    expect(cell).toHaveTextContent(REQ);
    expect(within(cell).getByRole("link", { name: "View log" })).toHaveAttribute(
      "href",
      `/admin/apps/7?log_search=${REQ}&logs_from=2026-10-20T09%3A00%3A00.000Z&logs_to=2026-10-20T11%3A00%3A00.000Z`,
    );
  });

  it.each([["proxy-logs:read"], ["apps:read"]])("shows no link to a viewer without %s", async (missing) => {
    usePermissions.mockReturnValue({ can: (p) => p !== missing });
    read({ "tyk.request.id": REQ });
    renderDrawer();
    const cell = await rowValue("Request log");
    expect(cell).toHaveTextContent(REQ);
    expect(within(cell).queryByRole("link")).not.toBeInTheDocument();
  });

  it.each([[{}], [{ "tyk.request.id": "<b>x</b>" }]])("leaves the row out without a gateway request id (%j)", async (attributes) => {
    read(attributes);
    renderDrawer();
    await waitFor(() => expect(agentTracingService.getSpan).toHaveBeenCalled());
    expect(await screen.findByText("Kind")).toBeInTheDocument();
    expect(screen.queryByText("Request log")).not.toBeInTheDocument();
  });
});

it("shows the integrity alerts and the tool rule decisions of a step", async () => {
  usePermissions.mockReturnValue({ can: () => true });
  agentTracingService.getSpan.mockResolvedValue({ span: spans[0], events: [], resources: [] });
  agentTracingService.spanIntegrityAlerts.mockResolvedValue({
    data: [{ id: 7, kind: "tool_definition", display_name: "search", status: "open", flags: ["tag_characters"] }],
    total_count: 1,
  });
  const decision = { match: "step", span_id: ids.llm1, outcome: "deny", mode: "enforce", tool_kind: "shell", rule_id: "no-push", decided_at: "2026-10-20T10:00:00Z" };
  renderDrawer({ decisions: indexDecisions({ data: [decision] }) });
  expect(await screen.findByText("Tool or instruction file with an alert")).toBeInTheDocument();
  expect(screen.getByRole("link", { name: "search" })).toHaveAttribute("href", "/admin/integrity-alerts/7");
  expect(screen.getByTestId("tool-decision")).toHaveTextContent("Rule no-push");
});

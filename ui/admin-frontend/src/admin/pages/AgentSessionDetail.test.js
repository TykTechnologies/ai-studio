import React from "react";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Route, Routes, useLocation, useNavigationType } from "react-router-dom";
import testTheme from "../utils/testTheme";
import AgentSessionDetail from "./AgentSessionDetail";
import agentTracingService from "../services/agentTracingService";
import { useEdition } from "../context/EditionContext";
import { SESSION_ID, T0, detail, ids, spans } from "../components/agent-tracing/testFixture";

jest.mock("../services/agentTracingService", () => ({
  __esModule: true,
  default: {
    getSession: jest.fn(),
    listSpans: jest.fn(),
    getSpan: jest.fn(),
    getPayload: jest.fn(),
    search: jest.fn(),
    exportSession: jest.fn(),
  },
}));
jest.mock("../context/EditionContext");
jest.mock("../../components/common/Icon", () => () => null);

const Where = () => {
  const { search } = useLocation();
  return <span data-testid="where">{`${useNavigationType()} ${search}`}</span>;
};
const where = () => screen.getByTestId("where").textContent;

const renderPage = (search = "") =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={[`/admin/agent-sessions/${SESSION_ID}${search}`]}>
        <Where />
        <Routes>
          <Route path="/admin/agent-sessions/:sessionId" element={<AgentSessionDetail />} />
        </Routes>
      </MemoryRouter>
    </ThemeProvider>,
  );

const spanById = (id) => spans.find((s) => s.span_id === id);
const row = (id) => screen.queryAllByTestId("timeline-bar").find((r) => r.getAttribute("data-span-id") === id);

// CRA resets mock implementations before each test, so they are set here.
beforeEach(() => {
  useEdition.mockReturnValue({ isEnterprise: true });
  agentTracingService.getSession.mockResolvedValue(detail());
  // Two skeleton pages, as the API pages spans by 1,000.
  agentTracingService.listSpans.mockImplementation((_id, params) =>
    Promise.resolve(
      params.cursor === "p2"
        ? { data: spans.slice(3), next_cursor: null }
        : { data: spans.slice(0, 3), next_cursor: "p2", resources: [{ type: "llm", id: "5", name: "GPT Production" }] },
    ),
  );
  agentTracingService.getSpan.mockImplementation((id) => Promise.resolve({ span: spanById(id), events: [], resources: [], session_id: SESSION_ID }));
  agentTracingService.getPayload.mockResolvedValue({
    part: "request",
    content_state: "full",
    content: '{"model":"gpt-4.1","user":"[REDACTED:EMAIL]"}',
    media_type: "application/json",
    original_bytes: 900,
    returned_bytes: 900,
    truncated: false,
  });
  agentTracingService.search.mockResolvedValue({ matches: [{ span_id: ids.tool1, field: "tool_name", snippet: "web_search" }], total: 1, truncated: false });
});

// These tests drive the shell through the Timeline (view 2), whose bars
// carry the span ids; the Transcript and Timeline have their own tests.
const loaded = async () => {
  await screen.findByText("refund flow");
  await screen.findByTestId("transcript");
  fireEvent.keyDown(document.body, { key: "2" });
  await waitFor(() => expect(row(ids.client)).toBeInTheDocument());
};

describe("AgentSessionDetail", () => {
  it("shows the Enterprise panel in the Community Edition without calling the API", () => {
    useEdition.mockReturnValue({ isEnterprise: false });
    renderPage();
    expect(screen.getByText("Agent Call Tracing")).toBeInTheDocument();
    expect(agentTracingService.getSession).not.toHaveBeenCalled();
  });

  // tkg.14: scripts and assistive tech find the views as tabs by their
  // names; the key hint is a shortcut, not part of the name.
  it("exposes the views as a tablist with named tabs that switch the panel", async () => {
    renderPage();
    await screen.findByTestId("transcript");
    const tablist = screen.getByRole("tablist", { name: "Session views" });
    const transcript = within(tablist).getByRole("tab", { name: "Transcript" });
    const timeline = within(tablist).getByRole("tab", { name: "Timeline" });
    expect(transcript).toHaveAttribute("aria-selected", "true");
    expect(transcript).toHaveAttribute("aria-keyshortcuts", "1");
    expect(timeline).toHaveAttribute("aria-selected", "false");
    expect(timeline).toHaveAttribute("aria-keyshortcuts", "2");
    expect(screen.getByRole("tabpanel", { name: "Transcript" })).toContainElement(screen.getByTestId("transcript"));
    expect(transcript).toHaveAttribute("aria-controls", screen.getByRole("tabpanel").id);

    fireEvent.click(timeline);
    expect(await screen.findByTestId("timeline-view")).toBeInTheDocument();
    expect(screen.getByRole("tab", { name: "Timeline" })).toHaveAttribute("aria-selected", "true");
    expect(screen.getByRole("tabpanel", { name: "Timeline" })).toContainElement(screen.getByTestId("timeline-view"));
    expect(screen.queryByTestId("transcript")).not.toBeInTheDocument();
  });

  it("renders the header, summary and timeline strips and loads every span page", async () => {
    renderPage();
    await loaded();
    expect(agentTracingService.listSpans).toHaveBeenCalledTimes(2);
    // A content reader asks for inline previews; the server decides.
    expect(agentTracingService.listSpans.mock.calls[0][1]).toEqual({ limit: 1000, include: "previews" });
    expect(agentTracingService.listSpans.mock.calls[1][1]).toEqual({ limit: 1000, include: "previews", cursor: "p2" });
    expect(screen.getByTestId("session-header")).toHaveTextContent("Support bot");
    expect(screen.getByTestId("summary-strip")).toHaveTextContent("web_search");
    expect(screen.getByTestId("timeline-strip")).toBeInTheDocument();
    expect(document.title).not.toContain("refund flow");
  });

  it.each([
    ["only names the client declared", [{ id: "a", name: "payroll-bot", declared: true }], "", "payroll-bot(declared, not verified)"],
    ["only the acting agent", [], "bot-59-b", "—"],
    ["both", [{ id: "a", name: "payroll-bot", declared: true }], "bot-59-b", "payroll-bot(declared, not verified)"],
    ["an inferred agent", [{ id: "a", name: "Agent 3", declared: false }], "", "Agent 3 (inferred)"],
  ])("agents in the summary strip: %s", async (_, agents, actingAgent, want) => {
    const d = { ...detail(), agents };
    d.session = { ...d.session, acting_agent: actingAgent };
    agentTracingService.getSession.mockResolvedValue(d);
    renderPage();
    await loaded();
    expect(screen.getByTestId("summary-strip").textContent).toMatch(new RegExp(`^Agents${want.replace(/[()]/g, "\\$&")}Models`));
    expect(screen.queryByTestId("session-acting-agent")?.textContent || "").toBe(actingAgent);
  });

  // The agent type is on the spans, so this needs no right to read analytics.
  it.each([
    ["verified", "token", "claude_code(verified)"],
    ["not verified", "detected", "claude_code(declared, not verified)"],
  ])("says how a coding tool was established, in the summary and the timeline: %s", async (_, source, want) => {
    const attributes = { "tyk.identity.agent_type.id": "claude_code", "tyk.identity.agent_type.source": source };
    agentTracingService.getSession.mockResolvedValue({ ...detail(), agents: [{ id: "a", name: "claude_code", declared: true }] });
    agentTracingService.listSpans.mockResolvedValue({ data: spans.map((s) => ({ ...s, agent_id: "a", attributes })), next_cursor: null });
    renderPage();
    await loaded();
    expect(screen.getByTestId("summary-strip").textContent).toMatch(new RegExp(`^Agents${want.replace(/[()]/g, "\\$&")}Models`));
    expect(screen.getAllByTestId("timeline-lane")[0].textContent).toBe(want);
  });

  it("says that only the loaded steps are verified when older ones have expired", async () => {
    const attributes = { "tyk.identity.agent_type.id": "claude_code", "tyk.identity.agent_type.source": "token" };
    agentTracingService.getSession.mockResolvedValue({ ...detail(), agents: [{ id: "a", name: "claude_code", declared: true }] });
    agentTracingService.listSpans.mockResolvedValue({ data: spans.slice(1).map((s) => ({ ...s, agent_id: "a", attributes })), next_cursor: null });
    renderPage();
    await loaded();
    expect(screen.getByTestId("summary-strip")).toHaveTextContent("claude_code(verified in the loaded steps)");
  });

  it("does not call a coding tool verified when some steps could not be loaded", async () => {
    const attributes = { "tyk.identity.agent_type.id": "claude_code", "tyk.identity.agent_type.source": "token" };
    agentTracingService.getSession.mockResolvedValue({ ...detail(), agents: [{ id: "a", name: "claude_code", declared: true }] });
    agentTracingService.listSpans.mockImplementation((_id, params) =>
      params.cursor ? Promise.reject(new Error("down")) : Promise.resolve({ data: spans.map((s) => ({ ...s, agent_id: "a", attributes })), next_cursor: "p2" }),
    );
    renderPage();
    expect(await screen.findByText("Could not load this session.")).toBeInTheDocument();
    expect(screen.getByTestId("summary-strip")).toHaveTextContent("claude_code(verified in the loaded steps)");
  });

  it("shares one selection: a click in the list selects in the timeline and opens the drawer", async () => {
    renderPage();
    await loaded();
    expect(agentTracingService.getSpan).not.toHaveBeenCalled();
    fireEvent.click(row(ids.tool1));
    const drawer = await screen.findByRole("dialog");
    expect(within(drawer).getByRole("heading", { name: "tools/call web_search" })).toBeInTheDocument();
    expect(row(ids.tool1)).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByTestId("selected-marker")).toBeInTheDocument();
    expect(agentTracingService.getSpan).toHaveBeenCalledWith(ids.tool1, 7);
  });

  // jyx.51 attributes in the drawer's overview (jyx.158).
  it("shows the catalogue match, the tools offered and calls not offered in the drawer", async () => {
    renderPage();
    await loaded();
    fireEvent.click(row(ids.tool1));
    let drawer = await screen.findByRole("dialog");
    expect(drawer).toHaveTextContent("Catalogue match by rule catalogue_ambiguous (weak confidence); candidates: tool:4, mcp_server:2");
    fireEvent.click(row(ids.llm1));
    drawer = await screen.findByRole("dialog");
    await waitFor(() => expect(drawer).toHaveTextContent("Tools offeredweb_search, fetch"));
    expect(drawer).toHaveTextContent("Calls not offeredshell");
  });

  // TAS-126: the gateway identity (on-behalf-of subject and acting agent)
  // shows next to the user in the header and on the span in the drawer; a
  // viewer without content access sees the subject as a pseudonym.
  it("shows the on-behalf-of user and the acting agent in the header and the drawer", async () => {
    const d = detail();
    d.session = { ...d.session, user_name: "Ada", user_id: 3, on_behalf_of: "jane@example.com", acting_agent: "42", on_behalf_of_verification: "verified" };
    agentTracingService.getSession.mockResolvedValue(d);
    const list = spans.map((sp) => (sp.span_id === ids.llm1 ? { ...sp, on_behalf_of: "jane@example.com", acting_agent: "42" } : sp));
    agentTracingService.listSpans.mockResolvedValue({ data: list, next_cursor: null, resources: [] });
    agentTracingService.getSpan.mockImplementation((id) => Promise.resolve({ span: list.find((sp) => sp.span_id === id), events: [], resources: [] }));
    renderPage();
    await loaded();
    expect(screen.getByTestId("session-acting-agent")).toHaveTextContent("42");
    expect(screen.getByTestId("session-header")).toHaveTextContent("App ownerAdaUserjane@example.com Acting agent42");
    fireEvent.click(row(ids.llm1));
    let drawer = await screen.findByRole("dialog");
    await waitFor(() => expect(drawer).toHaveTextContent("On behalf ofjane@example.com"));
    expect(drawer).toHaveTextContent("Acting agent42");
    fireEvent.click(row(ids.tool1));
    drawer = await screen.findByRole("dialog");
    await waitFor(() => expect(drawer).toHaveTextContent("web_search"));
    expect(drawer).not.toHaveTextContent("On behalf of");
  });

  it.each([
    ["verified", ""],
    ["declared", "(declared, not verified)"],
    ["asserted", "(asserted by the agent)"],
    ["none", "(not verified)"],
    ["something new", "(not verified)"],
    [undefined, ""],
  ])("marks a subject whose verification is %s in the header and the drawer", async (verification, mark) => {
    const d = detail();
    // X-Tyk-User-Id sets the end user and the subject. The session says it, not the loaded spans.
    d.session = { ...d.session, user_name: "", end_user: "jane", on_behalf_of: "jane", on_behalf_of_verification: verification };
    agentTracingService.getSession.mockResolvedValue(d);
    const attributes = verification ? { "tyk.identity.subject.verification": verification } : {};
    const list = spans.map((sp) => (sp.span_id === ids.llm1 ? { ...sp, on_behalf_of: "jane", attributes } : sp));
    agentTracingService.listSpans.mockResolvedValue({ data: list, next_cursor: null, resources: [] });
    agentTracingService.getSpan.mockImplementation((id) => Promise.resolve({ span: list.find((sp) => sp.span_id === id), events: [], resources: [] }));
    renderPage();
    await loaded();
    const shown = `jane ${mark}`.trim();
    // A session stands for many calls: it says so when that is not known.
    const inHeader = verification ? shown : "jane (verification not recorded)";
    expect(screen.getByTestId("session-header")).toHaveTextContent(`User${inHeader}`);
    expect(screen.getByTestId("session-header").textContent.match(/jane/g)).toHaveLength(1);
    fireEvent.click(row(ids.llm1));
    const drawer = await screen.findByRole("dialog");
    await waitFor(() => expect(drawer).toHaveTextContent(`On behalf of${shown}`));
    expect(/not verified|asserted by/.test(drawer.textContent)).toBe(Boolean(mark));
  });

  it("labels the on-behalf-of subject as a pseudonym for a viewer without content access", async () => {
    const d = detail({ can_read_content: false, can_export: false });
    d.session = { ...d.session, on_behalf_of: "0123456789abcdef0123456789abcdef" };
    agentTracingService.getSession.mockResolvedValue(d);
    renderPage();
    await loaded();
    expect(screen.getByTestId("session-header")).toHaveTextContent("User0123456789abcdef0123456789abcdef (pseudonym)");
    expect(screen.queryByTestId("session-acting-agent")).not.toBeInTheDocument();
  });

  it("shows an end user the client declared next to a different on-behalf-of user", async () => {
    const d = detail();
    d.session = { ...d.session, end_user: "client-id-9", on_behalf_of: "jane", on_behalf_of_verification: "verified" };
    agentTracingService.getSession.mockResolvedValue(d);
    renderPage();
    await loaded();
    expect(screen.getByTestId("session-header")).toHaveTextContent(/Userjane End userclient-id-9 \(declared, not verified\)/);
  });

  // jyx.166: the drawer explains withheld content. The reason comes from an
  // edge, which is not trusted: only allowlisted reasons get their wording,
  // any other value reads "Content withheld" and is never echoed.
  const withWithheld = (reason) => {
    const list = spans.map((sp) => (sp.span_id === ids.client ? { ...sp, attributes: { "tyk.content.withheld": reason } } : sp));
    agentTracingService.listSpans.mockResolvedValue({ data: list, next_cursor: null, resources: [] });
    agentTracingService.getSpan.mockImplementation((id) => Promise.resolve({ span: list.find((sp) => sp.span_id === id), events: [], resources: [] }));
  };
  for (const [reason, text] of [
    ["edge_link_unverified_tls", "Content withheld: the edge's connection to Studio is not verified TLS."],
    ["Call support at +1 555 0100", "Content withheld."],
  ]) {
    it(`explains withheld content in the drawer (${reason})`, async () => {
      withWithheld(reason);
      renderPage();
      await loaded();
      fireEvent.click(row(ids.client));
      const drawer = await screen.findByRole("dialog");
      fireEvent.click(within(drawer).getByRole("tab", { name: "Input" }));
      expect(await within(drawer).findByTestId("no-parts")).toHaveTextContent(text);
      expect(drawer).not.toHaveTextContent("555 0100");
    });
  }

  it("loads content only when a content tab is shown, and renders redaction chips", async () => {
    renderPage();
    await loaded();
    fireEvent.click(row(ids.llm1));
    const drawer = await screen.findByRole("dialog");
    expect(agentTracingService.getPayload).not.toHaveBeenCalled();
    fireEvent.click(within(drawer).getByRole("tab", { name: "Input" }));
    await waitFor(() => expect(agentTracingService.getPayload).toHaveBeenCalledWith(ids.llm1, 7, "request", 2048));
    expect(await within(drawer).findByTestId("kv-table")).toBeInTheDocument();
    expect(within(drawer).getByText("REDACTED:EMAIL")).toBeInTheDocument();
    fireEvent.click(within(drawer).getByRole("button", { name: "JSON" }));
    expect(within(drawer).getByTestId("raw-view")).toHaveTextContent('"model":"gpt-4.1"');
  });

  it("shows placeholders and requests no content for a viewer without content access", async () => {
    agentTracingService.getSession.mockResolvedValue(detail({ can_read_content: false, can_export: false }));
    renderPage();
    await loaded();
    fireEvent.click(row(ids.llm1));
    const drawer = await screen.findByRole("dialog");
    fireEvent.click(within(drawer).getByRole("tab", { name: "Input" }));
    expect(within(drawer).getByText("Captured (900 B)")).toBeInTheDocument();
    expect(within(drawer).getByTestId("no-content-permission")).toBeInTheDocument();
    fireEvent.click(within(drawer).getByRole("tab", { name: "Output" }));
    expect(within(drawer).getByText("Redacted (2 values)")).toBeInTheDocument();
    expect(agentTracingService.getPayload).not.toHaveBeenCalled();
    // The modal drawer hides the page from the accessibility tree.
    expect(screen.getByRole("button", { name: "Export", hidden: true })).toBeDisabled();
  });

  it("shows the content-state placeholders that never load content", async () => {
    renderPage();
    await loaded();
    fireEvent.click(row(ids.tool1));
    let drawer = await screen.findByRole("dialog");
    fireEvent.click(within(drawer).getByRole("tab", { name: "Input" }));
    expect(within(drawer).getByText("Hashed: only a fingerprint was stored")).toBeInTheDocument();
    fireEvent.keyDown(drawer, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    fireEvent.click(row(ids.llm2));
    drawer = await screen.findByRole("dialog");
    fireEvent.click(within(drawer).getByRole("tab", { name: "Input" }));
    expect(within(drawer).getByText(/Content not captured \(mode: metadata/)).toBeInTheDocument();
    expect(agentTracingService.getPayload).not.toHaveBeenCalled();
  });

  it("works from the keyboard alone: focus trap in the drawer and focus returned on Esc", async () => {
    renderPage();
    await loaded();
    const grid = screen.getByRole("group", { name: "Timeline" });
    act(() => grid.focus());
    fireEvent.keyDown(grid, { key: "j" });
    await waitFor(() => expect(row(ids.llm1)).toHaveAttribute("aria-pressed", "true"));
    fireEvent.keyDown(grid, { key: "Enter" });
    // The modal drawer takes focus, and gives it back when it closes.
    const drawer = await screen.findByRole("dialog");
    await waitFor(() => expect(drawer).toHaveFocus());
    fireEvent.keyDown(drawer, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await waitFor(() => expect(grid).toHaveFocus());
  });

  it("finds in the session with the term in the request body and selects the match", async () => {
    renderPage();
    await loaded();
    fireEvent.keyDown(document.body, { key: "/" });
    const input = await screen.findByLabelText("Find in session");
    fireEvent.change(input, { target: { value: "web" } });
    fireEvent.keyDown(input, { key: "Enter" });
    await waitFor(() => expect(agentTracingService.search).toHaveBeenCalledWith(SESSION_ID, "web"));
    // The count is on the page, empty, before the answer arrives.
    await waitFor(() => expect(screen.getByTestId("find-count")).toHaveTextContent("1 of 1"));
    await waitFor(() => expect(row(ids.tool1)).toHaveAttribute("aria-pressed", "true"));
  });

  it("opens a large session on a window of whole turns and steps it by turns", async () => {
    const at = (sec) => new Date(T0 + sec * 1000).toISOString();
    const big = detail();
    big.session = { ...big.session, source: "inferred", totals: { ...big.session.totals, span_count: 60000 } };
    big.traces = [
      { trace_id: "t0", turn_index: 0, started_at: at(0), ended_at: at(2), status: "error", totals: { span_count: 3000, error_count: 1 } },
      { trace_id: "t1", turn_index: 1, started_at: at(3), ended_at: at(6), status: "ok", totals: { span_count: 3000 } },
    ];
    big.previous_session_id = "0192a4c8-7f00-7000-8000-0000000000aa";
    agentTracingService.getSession.mockResolvedValue(big);
    agentTracingService.listSpans.mockImplementation((_id, params) => {
      const from = Date.parse(params.from);
      const to = Date.parse(params.to);
      return Promise.resolve({ data: spans.filter((sp) => Date.parse(sp.start_time) >= from && Date.parse(sp.start_time) < to), next_cursor: null });
    });
    renderPage();
    await screen.findByText("refund flow");
    expect(screen.getByTestId("windowed-note")).toHaveTextContent("60,000 spans");
    expect(screen.queryByRole("button", { name: "Clear range" })).not.toBeInTheDocument();
    expect(screen.getByRole("link", { name: /Continued from/ })).toHaveAttribute("href", "/admin/agent-sessions/0192a4c8-7f00-7000-8000-0000000000aa");

    // It opens on the turn with the error, and loads only that turn's spans.
    await waitFor(() => expect(agentTracingService.listSpans).toHaveBeenCalled());
    expect(agentTracingService.listSpans.mock.calls[0][1]).toEqual({ limit: 1000, include: "previews", from: at(0), to: new Date(T0 + 2001).toISOString() });
    fireEvent.keyDown(document.body, { key: "2" });
    await waitFor(() => expect(row(ids.tool1)).toBeInTheDocument());
    expect(row(ids.llm2)).toBeUndefined();
    expect(screen.getByRole("button", { name: "‹ Earlier" })).toBeDisabled();

    fireEvent.click(screen.getByRole("button", { name: "Later ›" }));
    await waitFor(() => expect(row(ids.llm2)).toBeInTheDocument());
    expect(row(ids.tool1)).toBeUndefined();
    expect(agentTracingService.listSpans).toHaveBeenLastCalledWith(SESSION_ID, { limit: 1000, include: "previews", from: at(3), to: new Date(T0 + 6001).toISOString() });
  });

  it("moves a large session's window to a find match outside it, using the match's start time", async () => {
    const at = (sec) => new Date(T0 + sec * 1000).toISOString();
    const big = detail();
    big.session = { ...big.session, totals: { ...big.session.totals, span_count: 60000 } };
    big.traces = [
      { trace_id: "t0", turn_index: 0, started_at: at(0), ended_at: at(2), status: "error", totals: { span_count: 3000, error_count: 1 } },
      { trace_id: "t1", turn_index: 1, started_at: at(3), ended_at: at(6), status: "ok", totals: { span_count: 3000 } },
    ];
    agentTracingService.getSession.mockResolvedValue(big);
    agentTracingService.listSpans.mockImplementation((_id, params) => {
      const from = Date.parse(params.from);
      const to = Date.parse(params.to);
      return Promise.resolve({ data: spans.filter((sp) => Date.parse(sp.start_time) >= from && Date.parse(sp.start_time) < to), next_cursor: null });
    });
    agentTracingService.search.mockResolvedValue({
      matches: [{ span_id: ids.client, field: "name", snippet: "read_file", start_time: at(4.5) }],
      total: 1,
      truncated: false,
    });
    renderPage();
    await screen.findByText("refund flow");
    fireEvent.keyDown(document.body, { key: "2" });
    await waitFor(() => expect(row(ids.tool1)).toBeInTheDocument());

    fireEvent.keyDown(document.body, { key: "/" });
    const input = await screen.findByLabelText("Find in session");
    fireEvent.change(input, { target: { value: "read" } });
    fireEvent.keyDown(input, { key: "Enter" });
    await waitFor(() => expect(row(ids.client)).toBeInTheDocument());
    expect(row(ids.client)).toHaveAttribute("aria-pressed", "true");
    expect(agentTracingService.listSpans).toHaveBeenLastCalledWith(SESSION_ID, { limit: 1000, include: "previews", from: at(3), to: new Date(T0 + 6001).toISOString() });
    expect(agentTracingService.getSpan).not.toHaveBeenCalledWith(ids.client, expect.anything());
  });

  describe("opened at a step with ?span=", () => {
    const dialogFor = (name) => screen.findByRole("dialog", { name });
    const at = (sec) => new Date(T0 + sec * 1000).toISOString();
    const NOT_FOUND = "The linked step is not in this session, or it has expired.";

    it("opens the step's drawer and selects it in both views", async () => {
      renderPage(`?span=${ids.tool1}`);
      await dialogFor("tools/call web_search");
      expect(agentTracingService.getSpan).toHaveBeenCalledWith(ids.tool1, 7);
      await screen.findByTestId("transcript");
      fireEvent.keyDown(document.body, { key: "2" });
      await waitFor(() => expect(row(ids.tool1)).toHaveAttribute("aria-pressed", "true"));
      expect(where()).toBe(`POP ?span=${ids.tool1}`);
    });

    it("follows the open step in the URL, replacing the history entry, and clears it on close", async () => {
      renderPage("?x=1");
      await loaded();
      fireEvent.click(row(ids.tool1));
      const drawer = await dialogFor("tools/call web_search");
      expect(where()).toBe(`REPLACE ?x=1&span=${ids.tool1}`);
      fireEvent.keyDown(drawer, { key: "j" });
      await waitFor(() => expect(where()).toBe(`REPLACE ?x=1&span=${ids.llm2}`));
      fireEvent.click(screen.getByRole("button", { name: "Close span details" }));
      await waitFor(() => expect(where()).toBe("REPLACE ?x=1"));
    });

    it("loads the part of a large session that holds the step", async () => {
      const big = detail();
      big.session = { ...big.session, totals: { ...big.session.totals, span_count: 60000 } };
      big.traces = [
        { trace_id: "t0", turn_index: 0, started_at: at(0), ended_at: at(2), status: "error", totals: { span_count: 3000, error_count: 1 } },
        { trace_id: "t1", turn_index: 1, started_at: at(3), ended_at: at(6), status: "ok", totals: { span_count: 3000 } },
      ];
      agentTracingService.getSession.mockResolvedValue(big);
      agentTracingService.listSpans.mockImplementation((_id, params) => {
        const from = Date.parse(params.from);
        const to = Date.parse(params.to);
        return Promise.resolve({ data: spans.filter((sp) => Date.parse(sp.start_time) >= from && Date.parse(sp.start_time) < to), next_cursor: null });
      });
      renderPage(`?span=${ids.client}`);
      await dialogFor("read_file");
      await waitFor(() => expect(agentTracingService.listSpans).toHaveBeenCalled());
      // Straight to the second turn, not first to the one with the error.
      expect(agentTracingService.listSpans.mock.calls.map((c) => c[1])).toEqual([
        { limit: 1000, include: "previews", from: at(3), to: new Date(T0 + 6001).toISOString() },
      ]);
      fireEvent.keyDown(document.body, { key: "2" });
      await waitFor(() => expect(row(ids.client)).toHaveAttribute("aria-pressed", "true"));
    });

    it("opens a large session as usual when the step's start time cannot be read", async () => {
      const big = detail();
      big.session = { ...big.session, totals: { ...big.session.totals, span_count: 60000 } };
      big.traces = [{ trace_id: "t0", turn_index: 0, started_at: at(0), ended_at: at(6), status: "ok", totals: { span_count: 3000 } }];
      agentTracingService.getSession.mockResolvedValue(big);
      agentTracingService.getSpan.mockResolvedValue({ span: { ...spanById(ids.tool1), start_time: "not a time" }, session_id: SESSION_ID });
      renderPage(`?span=${ids.tool1}`);
      expect(await screen.findByText("Could not look up the linked step. Reload the page to try again.")).toBeInTheDocument();
      await loaded();
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    });

    const notFound = () => Promise.reject(Object.assign(new Error("404"), { response: { status: 404 } }));
    it.each([
      ["an unknown or expired step", "00000000000000ff", notFound, NOT_FOUND],
      ["a step of another session", ids.tool1, () => Promise.resolve({ span: spanById(ids.tool1), session_id: "0192a4c8-7f00-7000-8000-0000000000bb" }), NOT_FOUND],
      ["a failed lookup", ids.tool1, () => Promise.reject(new Error("network")), "Could not look up the linked step. Reload the page to try again."],
    ])("shows a message and the session as usual for %s", async (_, id, getSpan, message) => {
      agentTracingService.getSpan.mockImplementation(getSpan);
      renderPage(`?span=${id}`);
      expect(await screen.findByText(message)).toBeInTheDocument();
      await loaded();
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    });

    it.each(["xyz", "0000000000000001/../..", "000000000000000G"])("shows a message without a request for the malformed value %s", async (value) => {
      renderPage(`?span=${encodeURIComponent(value)}`);
      await loaded();
      expect(screen.getByText("The link to a step in this session is not valid.")).toBeInTheDocument();
      expect(agentTracingService.getSpan).not.toHaveBeenCalled();
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    });
  });
});

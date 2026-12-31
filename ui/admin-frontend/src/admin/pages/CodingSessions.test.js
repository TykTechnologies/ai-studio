import React from "react";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Route, Routes, useLocation } from "react-router-dom";
import testTheme from "../utils/testTheme";
import CodingSessions from "./CodingSessions";
import CodingSessionDetail from "./CodingSessionDetail";
import { GOVERNED_FACTS, factsIn, governedSession } from "../components/coding-agents/governanceTestFixture";
import apiClient from "../utils/apiClient";
import { expectNoRemovedNotice, mockRemoved } from "../utils/retentionTestHelpers";

jest.mock("../utils/apiClient", () => ({ __esModule: true, default: { get: jest.fn() } }));
let mockGranted = () => true;
let mockGrantedAnywhere; // with roles in Workspaces; like mockGranted when not set
jest.mock("../context/PermissionsContext", () => ({ usePermissions: () => ({ can: (p) => mockGranted(p), canAnywhere: (p) => (mockGrantedAnywhere || mockGranted)(p) }) }));

let mockEnterprise = false;
jest.mock("../context/EditionContext", () => ({ useIsEnterprise: () => mockEnterprise }));

const usd = (over = {}) => ({ currency: "USD", calls: 3, total_tokens: 1200, prompt_tokens: 1000, response_tokens: 200, cost: 1.5, ...over });
const session = (over = {}) => ({
  id: 5,
  session_id: "abc-123",
  agent_type: "claude_code",
  agent_type_version: "2.1.0",
  app_id: 7,
  app_name: "Coders",
  user_id: 2,
  user_name: "Dev",
  project_id: null,
  project_name: "",
  parent_id: null,
  started_at: "2026-12-22T10:00:00Z",
  last_call_at: "2026-12-22T10:05:00Z",
  turns: 2,
  usage: [usd()],
  ...over,
});
const call = (over = {}) => ({
  id: 1,
  coding_session_id: 5,
  time: "2026-12-22T10:00:00Z",
  model: "claude-sonnet-5-6",
  vendor: "anthropic",
  turn_id: "t1",
  request_class: "main",
  agent_type: "claude_code",
  agent_type_version: "2.1.0",
  agent_type_source: "detected",
  agent_version_flag: "",
  total_tokens: 400,
  tool_calls: 1,
  cost: 0.5,
  currency: "USD",
  duration_ms: 900,
  request_id: "req-1",
  ...over,
});

let sessions;
let calls;
let repositories;
const requests = (path) => apiClient.get.mock.calls.filter(([url]) => url === path).map(([, config]) => config?.params);
const lastRequest = (path) => requests(path).pop();
const LIST = "/analytics/coding-sessions";

const Where = () => <div data-testid="where">{useLocation().pathname + useLocation().search}</div>;
const renderAt = (url) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={[url]}>
        <Where />
        <Routes>
          <Route path="/admin/coding-sessions" element={<CodingSessions />} />
          <Route path="/admin/coding-sessions/:id" element={<CodingSessionDetail />} />
        </Routes>
      </MemoryRouter>
    </ThemeProvider>,
  );

beforeEach(() => {
  jest.clearAllMocks();
  mockGranted = () => true;
  mockGrantedAnywhere = undefined;
  mockEnterprise = false;
  sessions = [session()];
  calls = [call()];
  repositories = () => Promise.resolve({ data: { rows: [] } });
  apiClient.get.mockImplementation((url) => {
    if (url === LIST) return Promise.resolve({ data: { data: sessions, meta: { total_count: 60 } } });
    if (url === `${LIST}/5`) return Promise.resolve({ data: { data: session() } });
    if (url === `${LIST}/5/calls`) return Promise.resolve({ data: { data: calls, meta: { total_count: calls.length } } });
    if (url === "/analytics/identity-usage") {
      return Promise.resolve({
        data: {
          rows: [
            { key: "claude_code", currency: "USD", requests: 9, total_tokens: 5000, cost: 4.25 },
            { key: null, currency: "USD", requests: 99, total_tokens: 1, cost: 77 },
          ],
        },
      });
    }
    if (url === "/analytics/repository-usage") return repositories();
    if (url === "/agent-types") return Promise.resolve({ data: { data: [{ id: "claude_code", name: "Claude Code" }, { id: "codex", name: "Codex" }] } });
    return Promise.reject(Object.assign(new Error("not found"), { response: { status: 404 } }));
  });
});

describe("Cost by repository", () => {
  const row = (over = {}) => ({ repository: "https://github.com/acme/shop", other: false, currency: "USD", requests: 4, total_tokens: 1200, cost: 3.5, ...over });
  const costs = () => screen.findByRole("table", { name: "Cost by repository" });

  // The page's own mocks are a Community Edition; nothing asks for tracing.
  it("lists repositories by currency, and the others as such", async () => {
    repositories = () => Promise.resolve({ data: { rows: [row(), row({ currency: "EUR", cost: 2 }), row({ repository: null, other: true, cost: 1 })] } });
    renderAt("/admin/coding-sessions?start=2026-12-01&end=2026-12-20&app=7");
    const table = await costs();
    expect(within(table).getAllByText("https://github.com/acme/shop")).toHaveLength(2);
    for (const text of ["$3.50", "€2.00", "Other repositories, not listed one by one"]) expect(within(table).getByText(text)).toBeInTheDocument();
    expect(within(table).queryByRole("link")).not.toBeInTheDocument();
    expect(requests("/analytics/repository-usage")).toEqual([{ start_date: "2026-12-01", end_date: "2026-12-20" }]);
    expect(apiClient.get.mock.calls.some(([url]) => url.includes("trac"))).toBe(false);
  });

  it("shows a few of many, and says when some are left out", async () => {
    repositories = () => Promise.resolve({ data: { truncated: true, rows: Array.from({ length: 12 }, (_, i) => row({ repository: `https://github.com/acme/r${i}` })) } });
    renderAt("/admin/coding-sessions");
    const table = await costs();
    expect(within(table).getAllByRole("row")).toHaveLength(11);
    fireEvent.click(screen.getByRole("button", { name: "Show all 12" }));
    expect(within(table).getAllByRole("row")).toHaveLength(13);
    expect(screen.getByText(/Only the most expensive repositories/)).toBeInTheDocument();

    // Another period starts with a few again, and until then without the old ones.
    let answer;
    repositories = () => new Promise((resolve) => (answer = resolve));
    fireEvent.change(screen.getByLabelText("Start Date"), { target: { value: "2026-12-02" } });
    await waitFor(() => expect(lastRequest("/analytics/repository-usage").start_date).toBe("2026-12-02"));
    expect(screen.queryByRole("table", { name: "Cost by repository" })).not.toBeInTheDocument();
    answer({ data: { rows: Array.from({ length: 11 }, (_, i) => row({ repository: `https://github.com/acme/s${i}` })) } });
    expect(await screen.findByRole("button", { name: "Show all 11" })).toBeInTheDocument();
  });

  it("tells none from an error", async () => {
    const { unmount } = renderAt("/admin/coding-sessions");
    expect(await screen.findByText("No client named a repository in this period.")).toBeInTheDocument();
    unmount();
    repositories = () => Promise.reject(Object.assign(new Error("x"), { response: { status: 500 } }));
    renderAt("/admin/coding-sessions?start=2026-12-01");
    expect(await screen.findByText("Could not load the cost by repository.")).toBeInTheDocument();
    expect(screen.queryByText("No client named a repository in this period.")).not.toBeInTheDocument();
  });
});

describe("CodingSessions", () => {
  it("lists sessions and the cost by agent type", async () => {
    sessions = [
      session(),
      session({ id: 6, user_id: null, user_name: "", turns: null, parent_id: 5, usage: [usd(), usd({ currency: "EUR", cost: 2 })] }),
    ];
    renderAt("/admin/coding-sessions");
    const table = await screen.findByRole("table", { name: "Coding sessions" });
    expect(await within(table).findByText("Dev")).toBeInTheDocument();
    expect(within(table).getByText("Unknown user")).toBeInTheDocument();
    expect(within(table).getByText("Sub-agent")).toBeInTheDocument();
    expect(within(table).getByText("$1.50 + €2.00")).toBeInTheDocument();
    const costs = await screen.findByRole("table", { name: "Cost by agent type" });
    expect(within(costs).getByText("Claude Code")).toBeInTheDocument();
    expect(within(costs).getByText("$4.25")).toBeInTheDocument();
    expect(within(costs).queryByText("$77.00")).not.toBeInTheDocument();
    expect(lastRequest("/analytics/identity-usage").group_by).toBe("catalog_agent_type");
  });

  it("reads its filters from the URL and sends them", async () => {
    renderAt("/admin/coding-sessions?start=2026-12-01&end=2026-12-02&type=codex&app=7&user=2&page=2&size=10");
    await screen.findByText("Dev");
    expect(lastRequest(LIST)).toEqual({
      start_date: "2026-12-01",
      end_date: "2026-12-02",
      agent_type_id: "codex",
      app_id: "7",
      user_id: "2",
      page: 2,
      page_size: 10,
    });
  });

  it("drops values the API would refuse", async () => {
    renderAt("/admin/coding-sessions?type=a%20b&app=x&user=-1&page=0&size=7");
    await screen.findByText("Dev");
    expect(Object.keys(lastRequest(LIST)).sort()).toEqual(["end_date", "page", "page_size", "start_date"]);
    expect(lastRequest(LIST)).toMatchObject({ page: 1, page_size: 25 });
  });

  it("filters by agent type from the cost table, from the first page", async () => {
    renderAt("/admin/coding-sessions?page=2");
    await screen.findByText("Dev");
    const costs = await screen.findByRole("table", { name: "Cost by agent type" });
    fireEvent.click(within(costs).getByText("Claude Code"));
    await waitFor(() => expect(lastRequest(LIST)).toMatchObject({ agent_type_id: "claude_code", page: 1 }));
    expect(screen.getByTestId("where")).toHaveTextContent("type=claude_code");
  });

  it("filters by unknown user, which the totals by agent type leave alone", async () => {
    renderAt("/admin/coding-sessions");
    await screen.findByText("Dev");
    fireEvent.click(screen.getByLabelText("Unknown user only"));
    await waitFor(() => expect(lastRequest(LIST)).toMatchObject({ user_id: "0" }));
    expect(requests("/analytics/identity-usage").every((p) => !p.user_id)).toBe(true);
  });

  it("filters by session, from the first page, and keeps the id out of the URL", async () => {
    renderAt("/admin/coding-sessions?page=2");
    await screen.findByText("Dev");
    fireEvent.change(screen.getByLabelText("Session ID"), { target: { value: "abc-123" } });
    await waitFor(() => expect(lastRequest(LIST)).toMatchObject({ session_id: "abc-123", page: 1 }));
    expect(screen.getByTestId("where")).not.toHaveTextContent("abc-123");
  });

  it("has no catalog and no session filter without their permissions", async () => {
    mockGranted = (p) => p === "analytics:read";
    renderAt("/admin/coding-sessions");
    await screen.findByText("Dev");
    expect(requests("/agent-types")).toHaveLength(0);
    expect(screen.queryByLabelText("Session ID")).not.toBeInTheDocument();
  });

  it("says why the list did not load", async () => {
    apiClient.get.mockRejectedValue({ response: { status: 500, data: { errors: [{ detail: "Database is away" }] } } });
    renderAt("/admin/coding-sessions");
    expect((await screen.findAllByText("Database is away")).length).toBeGreaterThan(0);
  });
});

describe("CodingSessionDetail", () => {
  it("shows the totals and the calls, with links to their logs", async () => {
    calls = [call(), call({ id: 2, coding_session_id: 6, request_class: "subagent", agent_version_flag: "below_min", request_id: "" })];
    renderAt("/admin/coding-sessions/5");
    expect(await screen.findByText("abc-123")).toBeInTheDocument();
    expect(screen.getByText("$1.50")).toBeInTheDocument();
    expect(await screen.findAllByText("Claude Code 2.1.0")).toHaveLength(3);
    const table = screen.getByRole("table", { name: "Calls" });
    expect(await within(table).findByText(/Version too old/)).toBeInTheDocument();
    expect(within(table).getByRole("link", { name: "View log" })).toHaveAttribute(
      "href",
      "/admin/apps/7?log_search=req-1&logs_from=2026-12-22T09%3A00%3A00.000Z&logs_to=2026-12-22T11%3A00%3A00.000Z",
    );
    expect(within(table).getByRole("link", { name: "Own session" })).toHaveAttribute("href", "/admin/coding-sessions/6");
  });

  it("says when the project did not expect a call's agent type, and where the type came from", async () => {
    calls = [
      call({ agent_type_mismatch: "" }),
      call({ id: 2, agent_type: "codex", agent_type_source: "declared", agent_type_mismatch: "unexpected" }),
      call({ id: 3, agent_type: "", agent_type_version: "", agent_type_source: "", agent_type_mismatch: "unknown" }),
    ];
    renderAt("/admin/coding-sessions/5");
    const table = await screen.findByRole("table", { name: "Calls" });
    expect(await within(table).findByText("Detected from the request")).toBeInTheDocument();
    expect(within(table).getByText("Declared by the client · Not expected by the project")).toBeInTheDocument();
    expect(within(table).getByText("Unknown")).toBeInTheDocument();
    expect(within(table).getByText("No agent type")).toBeInTheDocument();
  });

  it("has no log links and no client session id with only analytics", async () => {
    mockGranted = (p) => p === "analytics:read";
    const answer = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url) =>
      url === `${LIST}/5` ? Promise.resolve({ data: { data: session({ session_id: undefined }) } }) : answer(url),
    );
    renderAt("/admin/coding-sessions/5");
    const table = await screen.findByRole("table", { name: "Calls" });
    expect(await within(table).findByText("claude-sonnet-5-6")).toBeInTheDocument();
    expect(screen.getByText("Session number")).toBeInTheDocument();
    expect(screen.queryByText("Session ID")).not.toBeInTheDocument();
    expect(screen.queryByText("View log")).not.toBeInTheDocument();
    expect(screen.queryByText("Log")).not.toBeInTheDocument();
  });

  it("has no log links without access to the App's page", async () => {
    mockGranted = (p) => p !== "apps:read";
    calls = [call({ coding_session_id: 6 })];
    renderAt("/admin/coding-sessions/5");
    expect(await screen.findByRole("link", { name: "Own session" })).toBeInTheDocument();
    expect(screen.queryByText("View log")).not.toBeInTheDocument();
  });

  it("has log links with access to Apps in a Workspace only", async () => {
    mockGranted = (p) => p !== "apps:read";
    mockGrantedAnywhere = () => true;
    renderAt("/admin/coding-sessions/5");
    expect(await screen.findByRole("link", { name: "View log" })).toBeInTheDocument();
  });

  it("does not show a session's calls under the next one", async () => {
    calls = [call({ coding_session_id: 6 })];
    const answer = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url) => {
      if (url === `${LIST}/6`) return Promise.resolve({ data: { data: session({ id: 6, session_id: "next" }) } });
      if (url === `${LIST}/6/calls`) return new Promise(() => {});
      return answer(url);
    });
    renderAt("/admin/coding-sessions/5");
    expect(await screen.findByText("claude-sonnet-5-6")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("link", { name: "Own session" }));
    expect(await screen.findByText("next")).toBeInTheDocument();
    expect(screen.queryByText("claude-sonnet-5-6")).not.toBeInTheDocument();
  });

  it("shows the rules the session ran under, as the trace header does", async () => {
    const answer = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url) => (url === `${LIST}/5` ? Promise.resolve({ data: { data: governedSession() } }) : answer(url)));
    renderAt("/admin/coding-sessions/5");
    await screen.findAllByText("Claude Code 2.1.0");
    expect(factsIn(document.body)).toEqual(expect.objectContaining(GOVERNED_FACTS));
  });

  it("shows not found for a session that is not there", async () => {
    renderAt("/admin/coding-sessions/404");
    expect(await screen.findByTestId("admin-not-found")).toBeInTheDocument();
  });
});

describe("CodingSessionDetail with agent traces", () => {
  const TRACE = "0192a4c8-7f00-7000-8000-000000000001";
  const SPAN = "00f067aa0ba902b7";
  const trace = (over = {}) => ({ trace_session_id: TRACE, app_id: 7, started_at: "2026-12-22T10:00:00Z", calls: 3, first_span_id: SPAN, ...over });
  const linked = (over = {}) => call({ trace_session_id: TRACE, trace_span_id: SPAN, ...over });
  let traces;

  beforeEach(() => {
    mockEnterprise = true;
    traces = () => Promise.resolve({ data: { data: [trace()], meta: { total_count: 1 } } });
    const answer = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url) => (url === `${LIST}/5/traces` ? traces() : answer(url)));
  });

  it("links the session to its only trace", async () => {
    renderAt("/admin/coding-sessions/5");
    expect(await screen.findByRole("link", { name: "Open trace" })).toHaveAttribute("href", `/admin/agent-sessions/${TRACE}?span=${SPAN}`);
  });

  it("lists several traces with their start and calls", async () => {
    const other = trace({ trace_session_id: "0192a4c8-7f00-7000-8000-000000000002", first_span_id: "00f067aa0ba902b8", started_at: "2026-12-22T09:00:00Z", calls: 1 });
    traces = () => Promise.resolve({ data: { data: [trace(), other], meta: { total_count: 120 } } });
    renderAt("/admin/coding-sessions/5");
    fireEvent.click(await screen.findByRole("button", { name: "Open trace (120)" }));
    const items = screen.getAllByRole("menuitem");
    expect(items.map((i) => i.textContent)).toEqual([expect.stringMatching(/ · 3 calls$/), expect.stringMatching(/ · 1 call$/)]);
    expect(screen.getByText("Only the latest 2 are listed.")).toBeInTheDocument();
    fireEvent.click(items[1]);
    expect(screen.getByTestId("where")).toHaveTextContent(`/admin/agent-sessions/${other.trace_session_id}?span=${other.first_span_id}`);
  });

  it.each([
    ["tracing_off", /^Agent tracing is off/],
    ["not_traced", /^This session was not traced/],
    ["expired", /older than traces are kept/],
    ["unavailable", /^No trace found for this session\. A recent call can take a minute/],
    ["a_newer_reason", /^No trace found for this session/],
  ])("says why the session has no trace: %s", async (reason, text) => {
    traces = () => Promise.resolve({ data: { data: [], meta: { total_count: 0 }, missing_reason: reason } });
    renderAt("/admin/coding-sessions/5");
    expect(await screen.findByText(text)).toBeInTheDocument();
  });

  it("keeps the rest of the page when the trace cannot be looked up", async () => {
    traces = () => Promise.reject(new Error("down"));
    renderAt("/admin/coding-sessions/5");
    expect(await screen.findByText("Could not look up the trace.")).toBeInTheDocument();
    expect(await screen.findByText("claude-sonnet-5-6")).toBeInTheDocument();
  });

  it("opens the trace at a call's step", async () => {
    calls = [linked(), linked({ id: 2, trace_span_id: "00f067aa0ba902b9" })];
    renderAt("/admin/coding-sessions/5");
    const table = await screen.findByRole("table", { name: "Calls" });
    const links = await within(table).findAllByRole("link", { name: "Open trace" });
    expect(within(table).getAllByRole("link", { name: "View log" })).toHaveLength(2);
    fireEvent.click(links[1]);
    expect(screen.getByTestId("where")).toHaveTextContent(`/admin/agent-sessions/${TRACE}?span=00f067aa0ba902b9`);
  });

  it("says why calls have no trace, each reason once", async () => {
    calls = ["not_traced", "expired", "unavailable", "unavailable"].map((r, i) => call({ id: i + 1, trace_missing_reason: r }));
    renderAt("/admin/coding-sessions/5");
    const table = await screen.findByRole("table", { name: "Calls" });
    expect(await within(table).findAllByText("Not found")).toHaveLength(2);
    expect(within(table).getByText("Not traced")).toBeInTheDocument();
    expect(within(table).getByText("No longer kept")).toBeInTheDocument();
    expect(screen.getByText(/^Not traced: /)).toBeInTheDocument();
    expect(screen.getByText(/^No longer kept: /)).toBeInTheDocument();
    expect(screen.getByText(/^Not found: .* A recent call can take a minute to appear\.$/)).toBeInTheDocument();
  });

  it("has no trace column while tracing is off", async () => {
    traces = () => Promise.resolve({ data: { data: [], meta: { total_count: 0 }, missing_reason: "tracing_off" } });
    renderAt("/admin/coding-sessions/5");
    expect(await screen.findByText("claude-sonnet-5-6")).toBeInTheDocument();
    expect(screen.queryByRole("columnheader", { name: "Trace" })).not.toBeInTheDocument();
  });

  it.each([
    ["without the right to read traces", true, (p) => p !== "traces:read"],
    ["in the Community Edition", false, () => true],
  ])("shows nothing about traces %s", async (_, enterprise, granted) => {
    mockEnterprise = enterprise;
    mockGranted = granted;
    mockGrantedAnywhere = () => true;
    calls = [linked()];
    renderAt("/admin/coding-sessions/5");
    expect(await screen.findByText("claude-sonnet-5-6")).toBeInTheDocument();
    expect(screen.queryByText(/trace/i)).not.toBeInTheDocument();
    expect(requests(`${LIST}/5/traces`)).toHaveLength(0);
  });
});

describe("CodingSessionDetail with the context ledger", () => {
  const part = (over = {}) => ({
    category_id: 41,
    category: "tool_result.file_read",
    category_name: "File contents",
    tool: "Read",
    currency: "USD",
    blocks: 1,
    bytes: 2048,
    uncached_tokens: 100,
    cache_read_tokens: 0,
    cache_write_tokens: 0,
    output_tokens: 0,
    carried_tokens: 0,
    apportioned_tokens: 0,
    cost: 1,
    carried_cost: 0,
    ...over,
  });
  const breakdown = (over = {}) => ({
    calls: 5,
    covered_calls: 5,
    turns: 2,
    reasoning_tokens: 0,
    usage: [
      part(),
      part({ tool: "Glob", uncached_tokens: 50, cache_read_tokens: 1000, carried_tokens: 1000, apportioned_tokens: 1, cost: 2, carried_cost: 0.5 }),
      part({ category_id: 61, category_name: "Answers", tool: "", uncached_tokens: 0, output_tokens: 40, cost: 1 }),
    ],
    updated_at: "2026-12-22T10:06:00Z",
    raw_expired_on: null,
    ...over,
  });
  const toolCall = (over = {}) => ({
    call_id: 1,
    time: "2026-12-22T10:00:00Z",
    turn_id: "t1",
    sub_agent: false,
    tool: "Read",
    mcp_server: "",
    category_id: 41,
    category_name: "File contents",
    bytes: 1024,
    tokens: 300,
    tokens_estimated: false,
    carried_calls: 4,
    carried_tokens: 1200,
    costs: [{ currency: "USD", first_cost: 0.25, carried_cost: 0.75 }],
    ...over,
  });
  const toolCalls = (over = {}) => ({ data: [toolCall()], meta: { total_count: 30 }, calls: 5, covered_calls: 5, raw_expired_on: null, ...over });
  const turn = (over = {}) => ({
    turn_id: "t1",
    started_at: "2026-12-22T10:00:00Z",
    ended_at: "2026-12-22T10:01:00Z",
    calls: 2,
    covered_calls: 2,
    reasoning_tokens: 0,
    usage: [part({ tool: "", cost: 1 }), part({ category_id: 61, category_name: "Answers", tool: "", bytes: 0, cost: 0.5 })],
    ...over,
  });
  const turns = (over = {}) => ({ data: [turn()], meta: { total_count: 1 }, calls: 5, covered_calls: 5, kept_from: null, ...over });
  let ledger;
  const open = async (name) => {
    renderAt("/admin/coding-sessions/5");
    fireEvent.click(await screen.findByRole("tab", { name }));
    expect(screen.getByRole("tabpanel", { name })).toBeInTheDocument();
  };
  const cells = (row) => within(row).getAllByRole("cell").map((c) => c.textContent);

  beforeEach(() => {
    mockEnterprise = true;
    ledger = { breakdown: () => Promise.resolve({ data: { data: breakdown() } }), "tool-calls": () => Promise.resolve({ data: toolCalls() }), turns: () => Promise.resolve({ data: turns() }) };
    const answer = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url) => {
      const path = url.startsWith(`${LIST}/5/`) && ledger[url.slice(`${LIST}/5/`.length)];
      return path ? path() : answer(url);
    });
  });

  it("has no tabs in the Community Edition", async () => {
    mockEnterprise = false;
    renderAt("/admin/coding-sessions/5?call=1");
    expect(await screen.findByRole("table", { name: "Calls" })).toBeInTheDocument();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(screen.queryByRole("tab")).not.toBeInTheDocument();
    expect(screen.queryByRole("tabpanel")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "$0.50" })).not.toBeInTheDocument();
  });

  it("reads the ledger only when a tab is opened", async () => {
    renderAt("/admin/coding-sessions/5");
    await screen.findByRole("tab", { name: "Context cost" });
    expect(requests(`${LIST}/5/breakdown`)).toHaveLength(0);
    expect(requests(`${LIST}/5/tool-calls`)).toHaveLength(0);
    expect(requests(`${LIST}/5/turns`)).toHaveLength(0);
    expect(requests(`${LIST}/5/calls/1/breakdown`)).toHaveLength(0);
  });

  it("shows the cost by category, and by tool, with estimates marked", async () => {
    await open("Context cost");
    const table = await screen.findByRole("table", { name: "Context by category" });
    let rows = within(table).getAllByRole("row").slice(1);
    expect(rows.map(cells)).toEqual([
      ["File contents", "4.0 KB", "~1,150", "~1,000", "–", "~$3.00", "~$0.50", "75%"],
      ["Answers", "2.0 KB", "–", "–", "40", "$1.00", "–", "25%"],
    ]);
    expect(screen.getByText(/~ marks numbers that are partly estimated/)).toBeInTheDocument();
    expect(screen.queryByText(/The context ledger covers/)).not.toBeInTheDocument();
    fireEvent.click(screen.getByLabelText("Show tools"));
    rows = within(table).getAllByRole("row").slice(1);
    expect(rows.map((r) => cells(r).slice(0, 2))).toEqual([["File contents", "Glob"], ["File contents", "Read"], ["Answers", "–"]]);
  });

  it("keeps currencies apart", async () => {
    ledger.breakdown = () => Promise.resolve({ data: { data: breakdown({ usage: [part(), part({ currency: "EUR", cost: 4 })] }) } });
    await open("Context cost");
    const table = await screen.findByRole("table", { name: "Context by category" });
    expect(within(table).getByText("€4.00")).toBeInTheDocument();
    expect(within(table).getByText("$1.00")).toBeInTheDocument();
    expect(within(table).getAllByText("100%")).toHaveLength(2);
  });

  it("says how many calls are not covered, and shows no numbers for none", async () => {
    ledger.breakdown = () => Promise.resolve({ data: { data: breakdown({ covered_calls: 3 }) } });
    ledger["tool-calls"] = () => Promise.resolve({ data: toolCalls({ data: [], covered_calls: 0 }) });
    await open("Context cost");
    expect(await screen.findByText(/covers 3 of 5 calls\. What the context of the other 2 was made of is not known/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("tab", { name: "Tool calls" }));
    expect(await screen.findByText(/covers none of this session's calls/)).toBeInTheDocument();
    expect(screen.queryByRole("table", { name: "Tool calls" })).not.toBeInTheDocument();
  });

  it("says when there is no breakdown", async () => {
    ledger.breakdown = () => Promise.resolve({ data: { data: breakdown({ covered_calls: 0, usage: [], updated_at: null }) } });
    await open("Context cost");
    expect(await screen.findByText(/^There is no breakdown of this session/)).toBeInTheDocument();
    expect(screen.queryByRole("table", { name: "Context by category" })).not.toBeInTheDocument();
  });

  it("keeps the breakdown when the details have expired, and says why tool calls are gone", async () => {
    ledger.breakdown = () => Promise.resolve({ data: { data: breakdown({ raw_expired_on: "2026-12-29" }) } });
    ledger["tool-calls"] = () => Promise.resolve({ data: toolCalls({ data: [], raw_expired_on: "2026-12-29" }) });
    await open("Context cost");
    expect(await screen.findByRole("table", { name: "Context by category" })).toBeInTheDocument();
    expect(screen.getByText(/deleted from 2026-12-29 on\. This breakdown is kept/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("tab", { name: "Tool calls" }));
    expect(await screen.findByText(/can no longer be listed/)).toBeInTheDocument();
  });

  it("lists the tool calls by page", async () => {
    ledger["tool-calls"] = () =>
      Promise.resolve({
        data: toolCalls({
          data: [
            toolCall(),
            toolCall({ call_id: null, tool: "mcp__jira__search", mcp_server: "jira", sub_agent: true, tokens_estimated: true, carried_calls: 1 }),
          ],
        }),
      });
    await open("Tool calls");
    await screen.findByText("MCP server jira · Sub-agent");
    const rows = within(screen.getByRole("table", { name: "Tool calls" })).getAllByRole("row").slice(1);
    expect(cells(rows[0]).slice(1)).toEqual(["Read", "File contents", "1.0 KB", "300", "$0.25", "4 calls", "$0.75"]);
    expect(cells(rows[1]).slice(3)).toEqual(["1.0 KB", "~300", "Not known", "1 call", "~$0.75"]);
    fireEvent.click(screen.getByRole("button", { name: /next/i }));
    await waitFor(() => expect(lastRequest(`${LIST}/5/tool-calls`)).toEqual({ page: 2, page_size: 25 }));
  });

  it("offers another try when the server is busy", async () => {
    const busy = ledger["tool-calls"];
    ledger["tool-calls"] = () => Promise.reject({ response: { status: 503, data: { errors: [{ detail: "Try again in a few seconds." }] } } });
    await open("Tool calls");
    expect(await screen.findByText("Try again in a few seconds.")).toBeInTheDocument();
    ledger["tool-calls"] = busy;
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(await screen.findByText("4 calls")).toBeInTheDocument();
  });

  it("lists the turns, and a turn opens its categories", async () => {
    ledger.turns = () =>
      Promise.resolve({ data: turns({ data: [turn(), turn({ turn_id: "t2", calls: 3, covered_calls: 1 })], meta: { total_count: 30 } }) });
    await open("Context cost");
    const first = await screen.findByRole("button", { name: /^Turn 1 .*2 calls.*\$1\.50$/ });
    expect(screen.queryByRole("table", { name: "Context of the turn" })).not.toBeInTheDocument();
    fireEvent.click(first);
    const rows = within(screen.getByRole("table", { name: "Context of the turn" })).getAllByRole("row").slice(1);
    expect(rows.map((r) => cells(r).slice(0, 2))).toEqual([["File contents", "2.0 KB"], ["Answers", "–"]]);
    expect(screen.getByText("Turn ID t1")).toBeInTheDocument();
    fireEvent.click(first);
    fireEvent.click(screen.getByRole("button", { name: /^Turn 2 .*3 calls.*\$1\.50 for 1 of them$/ }));
    expect(screen.getByText(/covers 1 of 3 calls/)).toBeInTheDocument();
    ledger.turns = () => new Promise(() => {});
    fireEvent.click(screen.getByRole("button", { name: /next/i }));
    expect(screen.getByLabelText("Loading the turns")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "page 2" })).toBeInTheDocument();
    await waitFor(() => expect(lastRequest(`${LIST}/5/turns`)).toEqual({ page: 2, page_size: 25 }));
  });

  it("shows no cost for a turn that is not covered", async () => {
    ledger.turns = () => Promise.resolve({ data: turns({ data: [turn({ covered_calls: 0, usage: [] })] }) });
    await open("Context cost");
    fireEvent.click(await screen.findByRole("button", { name: /^Turn 1 .*Cost not known$/ }));
    expect(screen.getByText(/covers none of this turn's calls/)).toBeInTheDocument();
    expect(screen.queryByRole("table", { name: "Context of the turn" })).not.toBeInTheDocument();
  });

  it("does not number the turns when the first ones are gone", async () => {
    ledger.turns = () => Promise.resolve({ data: turns({ kept_from: "2026-09-25" }) });
    await open("Context cost");
    expect(await screen.findByText(/Turns are kept from 2026-09-25 on/)).toBeInTheDocument();
    expect(screen.queryByText("Turn 1")).not.toBeInTheDocument();
  });

  describe("insights", () => {
    const insight = (over = {}) => ({
      id: 1,
      rule: "resent_tool_result",
      rule_version: 2,
      calls: 45,
      call_ids: [1, 12],
      details: { tool: "Read", result_tokens: 6000 },
      wasted_tokens: 9000,
      wasted_cost: 1.25,
      currency: "USD",
      first_call_at: "2026-12-22T10:00:00Z",
      last_call_at: "2026-12-22T10:04:00Z",
      ...over,
    });
    const insights = (over = {}) => ({ data: [insight()], calls: 5, covered_calls: 5, updated_at: "2026-12-22T10:06:00Z", ...over });

    it("shows any rule with its version, details and calls", async () => {
      const other = insight({ id: 2, rule: "some_new_rule", rule_version: 1, calls: 1, call_ids: [7], details: { is_big: true }, wasted_cost: null, currency: "" });
      ledger.insights = () => Promise.resolve({ data: insights({ data: [insight(), other] }) });
      await open("Insights");
      const rows = within(await screen.findByRole("table", { name: "Insights" })).getAllByRole("row").slice(1);
      const shown = rows.map(cells).map((r) => [...r.slice(0, 3), ...r.slice(4)]);
      expect(shown).toEqual([
        ["Resent tool resultVersion 2", "Tool: ReadResult tokens: 6,000", "1, 12The first 2 of 45 calls", "~9,000", "~$1.25"],
        ["Some new ruleVersion 1", "Is big: yes", "71 call", "~9,000", "Not known"],
      ]);
      expect(within(rows[0]).getByRole("link", { name: "12" })).toHaveAttribute("href", "/admin/coding-sessions/5?call=12");
    });

    it("shows a hint without wasted tokens as no waste, and lists and costs in words", async () => {
      const none = { wasted_tokens: 0, wasted_cost: null, currency: "" };
      const data = [
        insight({ rule: "cache_miss", details: { cause: "prefix_changed", caused_by: "harness", changed: ["tools_or_system", "messages"] } }),
        insight({ id: 2, rule: "mcp_tool_definitions", details: { server: "my_server", unused_tools: ["a_b", "c"], changed: [] }, ...none }),
        insight({ id: 3, rule: "top_model_small_turns", details: { model: "m", cost: 1.5, currency: "USD" }, ...none }),
      ];
      ledger.insights = () => Promise.resolve({ data: insights({ data }) });
      await open("Insights");
      const rows = within(await screen.findByRole("table", { name: "Insights" })).getAllByRole("row").slice(1);
      expect(rows.map(cells).map((r) => [r[1], ...r.slice(4)])).toEqual([
        ["Cause: prefix changedCaused by: harnessChanged: tools or system, messages", "~9,000", "~$1.25"],
        ["Server: my_serverUnused tools: a_b, c", "–", "–"],
        ["Model: mCost: $1.50", "–", "–"],
      ]);
    });

    it("opens a call that a link names, and drops it from the URL when closed", async () => {
      ledger["calls/12/breakdown"] = () => Promise.resolve({ data: { data: { covered: true, usage: [part()], raw_expired_on: null } } });
      renderAt("/admin/coding-sessions/5?call=12");
      const dialog = await screen.findByRole("dialog", { name: "Context cost of call 12" });
      expect(await within(dialog).findByRole("table", { name: "Context of the call" })).toBeInTheDocument();
      fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));
      await waitFor(() => expect(screen.getByTestId("where")).toHaveTextContent(/^\/admin\/coding-sessions\/5$/));
      expect(requests(`${LIST}/5`)).toHaveLength(1);
    });

    it("says when the session was not looked at, is not covered, or has no insight", async () => {
      ledger.insights = () => Promise.resolve({ data: insights({ data: [], covered_calls: 0, updated_at: null }) });
      await open("Insights");
      expect(await screen.findByText(/was not looked at/)).toBeInTheDocument();
      ledger.insights = () => Promise.resolve({ data: insights({ data: [], covered_calls: 0 }) });
      fireEvent.click(screen.getByRole("tab", { name: "Calls" }));
      fireEvent.click(screen.getByRole("tab", { name: "Insights" }));
      expect(await screen.findByText(/covers none of this session's calls/)).toBeInTheDocument();
      ledger.insights = () => Promise.resolve({ data: insights({ data: [], covered_calls: 3 }) });
      fireEvent.click(screen.getByRole("tab", { name: "Calls" }));
      fireEvent.click(screen.getByRole("tab", { name: "Insights" }));
      expect(await screen.findByText(/^The rules found nothing/)).toBeInTheDocument();
      expect(screen.getByText(/covers 3 of 5 calls/)).toBeInTheDocument();
    });
  });

  describe("screening hits", () => {
    const hit = (over = {}) => ({
      filter: "Injection guard",
      event_type: "guardrail.prompt_attack",
      severity: "critical",
      action: "redact",
      requests: 3,
      first_at: "2026-12-22T10:00:00Z",
      last_at: "2026-12-22T10:04:00Z",
      event_id: 91,
      tool: "WebFetch",
      tool_call: { call_id: 1, time: "2026-12-22T10:00:00Z", turn_id: "t1", sub_agent: true, mcp_server: "" },
      ...over,
    });
    const hits = (over = {}) => ({ data: [hit()], meta: { total_count: 1 }, truncated: false, raw_expired_on: null, ...over });

    it("lists them with their tool call and a link to the event", async () => {
      ledger["screening-hits"] = () =>
        Promise.resolve({
          data: hits({ data: [hit(), hit({ event_id: 92, filter: "Words", event_type: "words", severity: "", action: "", requests: 1, tool: "", tool_call: null })] }),
        });
      await open("Screening hits");
      await screen.findByText("Injection guard");
      const rows = within(screen.getByRole("table", { name: "Screening hits" })).getAllByRole("row").slice(1);
      expect(cells(rows[0]).slice(1, 4)).toEqual(["Injection guardguardrail.prompt_attack", "critical", "redact"]);
      expect(cells(rows[0])[4]).toMatch(/^WebFetchSub-agent · Result sent /);
      expect(cells(rows[1]).slice(1, 6)).toEqual(["Wordswords", "–", "–", "–", "1"]);
      expect(within(rows[0]).getByRole("link", { name: "View event" })).toHaveAttribute("href", "/admin/compliance?event=91");
      expect(within(rows[0]).getByRole("link", { name: "WebFetch" })).toHaveAttribute("href", "/admin/coding-sessions/5?call=1");
      expect(within(rows[1]).getAllByRole("link")).toHaveLength(1);
      expect(requests(`${LIST}/5/screening-hits`)).toEqual([{ page: 1, page_size: 25 }]);
    });

    it("opens the call that sent the tool's result", async () => {
      ledger["screening-hits"] = () => Promise.resolve({ data: hits({ data: [hit({ tool: "" })] }) });
      ledger["calls/1/breakdown"] = () => Promise.resolve({ data: { covered: true, reasoning_tokens: 0, usage: [part()], raw_expired_on: null } });
      await open("Screening hits");
      fireEvent.click(await screen.findByRole("link", { name: "Unknown" }));
      expect(await screen.findByRole("dialog")).toBeInTheDocument();
    });

    it("has no link without that call", async () => {
      const call = hit().tool_call;
      ledger["screening-hits"] = () => Promise.resolve({ data: hits({ data: [hit({ tool_call: { ...call, call_id: null } })] }) });
      await open("Screening hits");
      expect(await screen.findByText("WebFetch")).toBeInTheDocument();
      expect(screen.queryByRole("link", { name: "WebFetch" })).not.toBeInTheDocument();
    });

    it("says what is left out", async () => {
      ledger["screening-hits"] = () => Promise.resolve({ data: hits({ truncated: true, raw_expired_on: "2026-12-29" }) });
      await open("Screening hits");
      expect(await screen.findByText(/the oldest are left out/)).toBeInTheDocument();
      expect(screen.getByText(/deleted from 2026-12-29 on, so the tool call/)).toBeInTheDocument();
    });

    it("needs the permission to read compliance events", async () => {
      mockGranted = (p) => p !== "compliance:read";
      ledger["tool-calls"] = () => Promise.resolve({ data: toolCalls({ data: [toolCall({ screening_hits: null })] }) });
      await open("Tool calls");
      expect(await screen.findByText("4 calls")).toBeInTheDocument();
      expect(screen.queryByRole("tab", { name: "Screening hits" })).not.toBeInTheDocument();
      expect(screen.queryByText("Flagged")).not.toBeInTheDocument();
    });

    it("counts them per tool call", async () => {
      ledger["tool-calls"] = () =>
        Promise.resolve({ data: toolCalls({ data: [toolCall({ screening_hits: 2 }), toolCall({ call_id: 2, screening_hits: 0 })] }) });
      await open("Tool calls");
      expect(await screen.findByText("2 hits")).toBeInTheDocument();
      const rows = within(screen.getByRole("table", { name: "Tool calls" })).getAllByRole("row");
      expect(cells(rows[2]).pop()).toBe("–");
    });
  });

  describe("of one call", () => {
    const one = (over = {}) => ({ covered: true, reasoning_tokens: 0, usage: [part()], raw_expired_on: null, ...over });
    const openCall = async (answer) => {
      ledger["calls/1/breakdown"] = answer;
      renderAt("/admin/coding-sessions/5");
      const row = within(await screen.findByRole("table", { name: "Calls" })).getAllByRole("button", { name: "$0.50" })[0];
      fireEvent.click(row);
      return screen.findByRole("dialog");
    };

    it("shows what its context was made of", async () => {
      const dialog = await openCall(() => Promise.resolve({ data: { data: one() } }));
      const table = await within(dialog).findByRole("table", { name: "Context of the call" });
      expect(cells(within(table).getAllByRole("row")[1]).slice(0, 2)).toEqual(["File contents", "Read"]);
      fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));
      await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    });

    describe("says how it was classified", () => {
      const by = (source, over = {}) => ({
        source,
        taxonomy_version_id: 4,
        taxonomy_name: "Ours",
        taxonomy_version: 3,
        min_confidence: null,
        max_confidence: null,
        ...over,
      });
      const classified = async (...rows) => {
        const usage = rows.map((r, i) => part({ tool: `tool${i}`, cost: 10 - i, classified_by: r }));
        const dialog = await openCall(() => Promise.resolve({ data: { data: one({ usage }) } }));
        const table = await within(dialog).findByRole("table", { name: "Context of the call" });
        expect(within(table).getByRole("columnheader", { name: "Classified by" })).toBeInTheDocument();
        return [dialog, within(table).getAllByRole("row").slice(1).map((r) => cells(r)[2])];
      };

      it("with the taxonomy version once", async () => {
        const [dialog, texts] = await classified(
          [by("rule")],
          [by("cache")],
          [by("model", { min_confidence: 0.7, max_confidence: 0.7 })],
          [by("rule"), by("model", { min_confidence: 0.55, max_confidence: 0.9 })],
          [],
        );
        expect(texts).toEqual(["Rule", "Reused answer", "Model (70% confidence)", "Rule; Model (55–90% confidence)", "–"]);
        expect(within(dialog).getByText(/^Taxonomy: Ours, version 3\./)).toHaveTextContent("earlier answer of the classifier model");
      });

      it("with the taxonomy version of each when they differ", async () => {
        const [dialog, texts] = await classified([by("rule"), by("rule", { taxonomy_version_id: 5, taxonomy_version: 4 })]);
        expect(texts).toEqual(["Rule – Ours, version 3; Rule – Ours, version 4"]);
        expect(within(dialog).queryByText(/^Taxonomy:/)).not.toBeInTheDocument();
      });
    });

    it("says when the call is not covered, and when its details have expired", async () => {
      let dialog = await openCall(() => Promise.resolve({ data: { data: one({ covered: false, usage: [] }) } }));
      expect(await within(dialog).findByText(/does not cover this call/)).toBeInTheDocument();
      fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));
      await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
      ledger["calls/1/breakdown"] = () => Promise.resolve({ data: { data: one({ covered: false, usage: [], raw_expired_on: "2026-12-29" }) } });
      fireEvent.click(screen.getAllByRole("button", { name: "$0.50" })[0]);
      dialog = await screen.findByRole("dialog");
      expect(await within(dialog).findByText(/deleted from 2026-12-29 on/)).toBeInTheDocument();
      expect(within(dialog).queryByText(/does not cover/)).not.toBeInTheDocument();
    });

    it("offers another try when the server is busy", async () => {
      const dialog = await openCall(() => Promise.reject({ response: { status: 503, data: { errors: [{ detail: "Try again in a few seconds." }] } } }));
      expect(await within(dialog).findByText("Try again in a few seconds.")).toBeInTheDocument();
      ledger["calls/1/breakdown"] = () => Promise.resolve({ data: { data: one() } });
      fireEvent.click(within(dialog).getByRole("button", { name: "Try again" }));
      expect(await within(dialog).findByRole("table", { name: "Context of the call" })).toBeInTheDocument();
    });
  });
});

describe("Chat records removed by retention", () => {
  const removed = (day) => mockRemoved(apiClient, { llm_chat_records: `${day}T00:00:00Z`, proxy_logs: "2026-12-30T00:00:00Z", compliance_events: null });

  it("is said above the list when the period reaches back to them", async () => {
    removed("2026-12-02");
    renderAt("/admin/coding-sessions?start=2026-12-01&end=2026-12-20");
    expect(await screen.findByText(/^Chat records from before 2026-12-02 \(UTC\) were removed by retention. They are missing from/)).toBeInTheDocument();
    expect(screen.queryByText(/Proxy logs/)).not.toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Start Date"), { target: { value: "2026-12-02" } });
    await waitFor(() => expect(screen.queryByText(/removed by retention/)).not.toBeInTheDocument());
  });

  // The session began on 22 December at 10:00.
  it("is said for a session that began before, and only then", async () => {
    removed("2026-12-23");
    const { unmount } = renderAt("/admin/coding-sessions/5");
    expect(await screen.findByText(/^Chat records from before 2026-12-23 .* This session began before that/)).toBeInTheDocument();
    unmount();
    apiClient.get.mockClear();
    removed("2026-12-22");
    renderAt("/admin/coding-sessions/5");
    await screen.findByText("Overview");
    await expectNoRemovedNotice(apiClient);
  });

  it("leaves the list as it is when it can't be read", async () => {
    renderAt("/admin/coding-sessions?start=2026-12-01&end=2026-12-20"); // answers 404
    expect(await screen.findByRole("table", { name: "Coding sessions" })).toBeInTheDocument();
    await expectNoRemovedNotice(apiClient);
  });
});
